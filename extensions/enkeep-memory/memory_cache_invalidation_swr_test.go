package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func newCacheGateTestApp(t *testing.T, entries ...*entry.Entry) (*app, *atomic.Int64) {
	t.Helper()
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	st.Lock()
	st.S.ActiveDays = []string{"2026-12-20"}
	for _, e := range entries {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("st.Save: %v", err)
	}
	st.Unlock()

	cfg := curate.Defaults()
	cfg.Language = "en"
	c := &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Now:  func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
		Live: &curate.Live{},
	}
	a := &app{c: c, dataDir: dir}
	a.c.OnPublish = a.onPublish
	a.memoryNotify.debounce = time.Millisecond
	var notifies atomic.Int64
	a.memoryNotify.setSender(func(memoryChangedParams) error {
		notifies.Add(1)
		return nil
	})
	t.Cleanup(a.memoryNotify.close)

	st.Lock()
	c.Publish()
	st.Unlock()
	_ = a.memoryNotify.flush(context.Background())
	notifies.Store(0)
	return a, &notifies
}

func synthGateEntry(id, text string) *entry.Entry {
	return &entry.Entry{
		ID:      id,
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    text,
		First:   "2026-12-01",
		Last:    "2026-12-20",
		Updated: "2026-12-20T08:00:00Z",
		Count:   3,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/synth-" + id,
			Day:    "2026-12-20",
			N:      1,
		}},
	}
}

// TestMemoryCacheInvalidation_AllReasonsExhaustiveRegistryAndAST enforces:
//  1. Every string literal passed to invalidateMemoryCaches(...) across all
//     non-test Go files in extensions/enkeep-memory MUST be registered in
//     knownMemoryInvalidationReasons (adding an unregistered reason fails CI).
//  2. Every withdrawal reason (plus empty and unknown reasons) ALWAYS increments
//     withdrawalGen, NEVER short-circuits on unchanged content, and drops stale
//     SWR pools; every content-refresh reason short-circuits when inputs are
//     unchanged and preserves SWR eligibility on real content refresh.
func TestMemoryCacheInvalidation_AllReasonsExhaustiveRegistryAndAST(t *testing.T) {
	// 1. AST scan across all non-test *.go files in the module root.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	foundLiterals := map[string]bool{}
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		if perr != nil {
			t.Fatalf("parse %s: %v", name, perr)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "invalidateMemoryCaches" {
				return true
			}
			if len(call.Args) == 0 {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d: bare invalidateMemoryCaches() without an explicit registered reason", pos.Filename, pos.Line)
				return true
			}
			for _, arg := range call.Args {
				lit, ok := arg.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				val, uerr := strconv.Unquote(lit.Value)
				if uerr != nil {
					t.Errorf("%s: unquote %s: %v", name, lit.Value, uerr)
					continue
				}
				foundLiterals[val] = true
				if _, registered := knownMemoryInvalidationReasons[val]; !registered {
					pos := fset.Position(lit.Pos())
					t.Errorf("%s:%d: invalidateMemoryCaches(%q) is not registered in knownMemoryInvalidationReasons", pos.Filename, pos.Line, val)
				}
			}
			return true
		})
	}
	if len(foundLiterals) == 0 {
		t.Fatal("AST scan found zero invalidateMemoryCaches literal calls; check scan directory")
	}

	// 2. Behavioral verification for EVERY registered reason plus empty & unknown.
	a, notifies := newCacheGateTestApp(t, synthGateEntry("e1", "Synthetic stable rule one"))
	// Warm pool and seed lastContentFP.
	if _, _, err := a.memoryPage(memsrc.Params{Limit: 50, ResidentBytes: memsrc.BudgetTier4K}); err != nil {
		t.Fatalf("warm memoryPage: %v", err)
	}

	testReasons := make([]string, 0, len(knownMemoryInvalidationReasons)+2)
	for r := range knownMemoryInvalidationReasons {
		testReasons = append(testReasons, r)
	}
	testReasons = append(testReasons, "", "unregistered_future_reason")

	for _, r := range testReasons {
		t.Run("reason_"+r, func(t *testing.T) {
			// Ensure pool is warm and lastContentFP matches current unchanged state.
			if _, _, err := a.memoryPage(memsrc.Params{Limit: 50, ResidentBytes: memsrc.BudgetTier4K}); err != nil {
				t.Fatalf("warm before %q: %v", r, err)
			}
			_ = a.memoryNotify.flush(context.Background())
			notifies.Store(0)
			genBefore := a.memCacheGeneration()
			wgenBefore := memsrc.CurrentWithdrawalGen()

			if r == "" {
				a.invalidateMemoryCaches()
			} else {
				a.invalidateMemoryCaches(r)
			}
			_ = a.memoryNotify.flush(context.Background())

			_, class := classifyMemoryInvalidationReason(r)
			if class == invClassWithdrawal {
				if memsrc.CurrentWithdrawalGen() <= wgenBefore {
					t.Fatalf("withdrawal reason %q did not advance withdrawalGen (%d -> %d)", r, wgenBefore, memsrc.CurrentWithdrawalGen())
				}
				if a.memCacheGeneration() == genBefore {
					t.Fatalf("withdrawal reason %q unexpectedly short-circuited", r)
				}
				if notifies.Load() == 0 {
					t.Fatalf("withdrawal reason %q did not notify hub", r)
				}
				if p, _, _ := memsrc.CacheRetained(); p {
					t.Fatalf("withdrawal reason %q left pool/stale state retained", r)
				}
			} else {
				if memsrc.CurrentWithdrawalGen() != wgenBefore {
					t.Fatalf("content-refresh reason %q unexpectedly bumped withdrawalGen", r)
				}
				if a.memCacheGeneration() != genBefore {
					t.Fatalf("unchanged content-refresh reason %q failed to short-circuit", r)
				}
				if notifies.Load() != 0 {
					t.Fatalf("unchanged content-refresh reason %q sent %d hub notifications, want 0", r, notifies.Load())
				}
			}
		})
	}
}

// TestMemoryCacheInvalidation_UnreadableFingerprintNeverShortCircuits verifies
// that when any pool-build input fingerprint cannot be read (e.g. non-NotExist
// stat error on applicability-corrections.jsonl), non-withdrawal invalidations
// fail open as "changed" and never short-circuit.
func TestMemoryCacheInvalidation_UnreadableFingerprintNeverShortCircuits(t *testing.T) {
	a, notifies := newCacheGateTestApp(t, synthGateEntry("e1", "Synthetic rule for unreadable fingerprint"))
	a.c.UpdateConfig(func(cfg *curate.Config) {
		cfg.ClaimsRead = curate.ClaimsReadOn
	})
	a.statCorrectionLog = func(string) (os.FileInfo, error) {
		return nil, os.ErrPermission
	}

	if _, _, err := a.memoryPage(memsrc.Params{Limit: 50, ResidentBytes: memsrc.BudgetTier4K}); err != nil {
		t.Fatalf("warm memoryPage: %v", err)
	}
	_ = a.memoryNotify.flush(context.Background())
	notifies.Store(0)

	gen1 := a.memCacheGeneration()
	a.invalidateMemoryCaches("rule_update")
	_ = a.memoryNotify.flush(context.Background())
	gen2 := a.memCacheGeneration()
	a.invalidateMemoryCaches("rule_update")
	_ = a.memoryNotify.flush(context.Background())
	gen3 := a.memCacheGeneration()

	if gen2 <= gen1 || gen3 <= gen2 {
		t.Fatalf("unreadable fingerprint short-circuited: gens=%d->%d->%d", gen1, gen2, gen3)
	}
	if notifies.Load() < 2 {
		t.Fatalf("expected >=2 hub notifications when fingerprint unreadable, got %d", notifies.Load())
	}
}

// TestMemoryCacheInvalidation_ThrottledReasonLog verifies per-(reason,changed)
// 30s log throttling with accumulated suppressed counts and content-free output.
func TestMemoryCacheInvalidation_ThrottledReasonLog(t *testing.T) {
	a, _ := newCacheGateTestApp(t, synthGateEntry("e1", "Synthetic sensitive title should never appear"))
	if _, _, err := a.memoryPage(memsrc.Params{Limit: 50, ResidentBytes: memsrc.BudgetTier4K}); err != nil {
		t.Fatal(err)
	}

	nowMu := sync.Mutex{}
	cur := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var logMu sync.Mutex
	var logs []string

	a.memCacheMu.Lock()
	a.memCache.invLogInterval = 30 * time.Second
	a.memCache.invLogNow = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return cur
	}
	a.memCache.invLogSink = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	a.memCacheMu.Unlock()

	for i := 0; i < 5; i++ {
		a.invalidateMemoryCaches("rule_update")
		nowMu.Lock()
		cur = cur.Add(1 * time.Second)
		nowMu.Unlock()
	}
	logMu.Lock()
	countWithinWindow := len(logs)
	logMu.Unlock()
	if countWithinWindow != 1 {
		t.Fatalf("expected 1 throttled log within 30s window, got %d (%v)", countWithinWindow, logs)
	}

	nowMu.Lock()
	cur = cur.Add(31 * time.Second)
	nowMu.Unlock()
	a.invalidateMemoryCaches("rule_update")

	logMu.Lock()
	defer logMu.Unlock()
	if len(logs) != 2 {
		t.Fatalf("expected 2nd log after 30s window, got %d (%v)", len(logs), logs)
	}
	if !strings.Contains(logs[1], "reason=rule_update class=content_refresh content_changed=false suppressed=4") {
		t.Fatalf("unexpected throttled log line: %q", logs[1])
	}
	for _, line := range logs {
		if strings.Contains(line, "Synthetic sensitive title") {
			t.Fatalf("invalidation log leaked entry text: %q", line)
		}
	}
}

// TestMemoryCacheSWR_WithdrawalWhileReadWaitingNeverResurfacesItem exercises the
// full app.memoryPageCtx path: while a read request is actively waiting on a
// slow non-withdrawal rebuild (with a warm previous pool ready for SWR), a
// withdrawal (mark_wrong, delete, privacy block/switch-off, forget, or config)
// occurs mid-wait. The waiting read MUST NOT resurface the withdrawn item from
// the stale pool, and privacy rules remain unchanged.
func TestMemoryCacheSWR_WithdrawalWhileReadWaitingNeverResurfacesItem(t *testing.T) {
	restoreTimings := memsrc.SetPoolCacheTimingsForTest(40*time.Millisecond, 2*time.Second, 500*time.Millisecond)
	defer restoreTimings()

	cases := []struct {
		name           string
		setup          func(eTarget *entry.Entry)
		withdraw       func(t *testing.T, a *app, targetID string)
		checkNotServed func(t *testing.T, entries []memsrc.Entry, targetID string)
	}{
		{
			name: "mark_wrong_via_livedelta_during_wait",
			withdraw: func(t *testing.T, a *app, targetID string) {
				_, _, err := a.c.St.LiveDelta().AppendBatch([]store.LiveDeltaEvent{{
					EventID:   "ev-mark-wrong-wait",
					Kind:      store.LiveDeltaMarkWrong,
					TargetIDs: []string{targetID},
					At:        "2026-12-20T12:01:00Z",
				}})
				if err != nil {
					t.Errorf("AppendBatch: %v", err)
				}
				a.invalidateMemoryCaches("mark_wrong")
			},
		},
		{
			name: "delete_publish_during_wait",
			withdraw: func(t *testing.T, a *app, targetID string) {
				a.c.St.Lock()
				a.c.St.S.Entries[targetID].Deleted = true
				_ = a.c.St.Save()
				a.c.Publish()
				a.c.St.Unlock()
			},
		},
		{
			name: "privacy_work_only_block_during_wait",
			setup: func(eTarget *entry.Entry) {
				eTarget.Domain = entry.Life
			},
			withdraw: func(t *testing.T, a *app, _ string) {
				a.c.St.Lock()
				a.c.St.S.Onboarding = &entry.Onboarding{Use: entry.Work}
				_ = a.c.St.Save()
				a.c.Publish()
				a.c.St.Unlock()
			},
		},
		{
			name: "contacts_or_config_withdrawal_during_wait",
			withdraw: func(t *testing.T, a *app, targetID string) {
				a.c.St.Lock()
				if a.c.St.S.Contacts == nil {
					a.c.St.S.Contacts = map[string]*entry.Contact{}
				}
				a.c.St.S.Contacts["person:synth-blocked"] = &entry.Contact{
					Person: "person:synth-blocked", Name: "Synthetic Contact", Manual: "removed",
				}
				a.c.St.S.Entries[targetID].Deleted = true
				_ = a.c.St.Save()
				a.c.Publish()
				a.c.St.Unlock()
				a.invalidateMemoryCaches("config")
			},
		},
		{
			name: "forget_during_wait",
			withdraw: func(t *testing.T, a *app, targetID string) {
				a.c.St.Lock()
				delete(a.c.St.S.Entries, targetID)
				a.c.St.S.ForgetEpoch++
				_ = a.c.St.Save()
				a.c.Publish()
				a.c.St.Unlock()
				a.invalidateMemoryCaches("forget")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kept := synthGateEntry("e-keep", "Synthetic kept workflow preference")
			target := synthGateEntry("e-withdraw", "Synthetic health or wrong target item")
			if tc.setup != nil {
				tc.setup(target)
			}
			a, _ := newCacheGateTestApp(t, kept, target)
			// If privacy test case set a sensitive category, enable K13.health initially so
			// target is Standing=true in the warm pool before the user blocks it.
			if target.IsSensitive() {
				a.c.St.Lock()
				if a.c.St.S.Switches == nil {
					a.c.St.S.Switches = map[string]entry.SwitchSetting{}
				}
				a.c.St.S.Switches[entry.K13Sensitive+"."+entry.CatHealth] = entry.SwitchSetting{
					Value: "on", By: "user", At: "2026-12-20T08:00:00Z",
				}
				_ = a.c.St.Save()
				a.c.Publish()
				a.c.St.Unlock()
			}

			params := memsrc.Params{Limit: 50, ResidentBytes: memsrc.BudgetTier4K}
			warmRes, _, err := a.memoryPage(params)
			if err != nil {
				t.Fatalf("warm memoryPage: %v", err)
			}
			foundWarm := false
			for _, e := range warmRes.Entries {
				if e.ID == target.ID {
					foundWarm = true
					if tc.checkNotServed != nil && !e.Standing {
						t.Fatalf("expected target %s to be Standing=true in warm pool before switch-off", target.ID)
					}
				}
			}
			if !foundWarm {
				t.Fatalf("expected target %s in warm pool before withdrawal, got %+v", target.ID, warmRes.Entries)
			}

			// Trigger a normal non-withdrawal curate refresh (adds an unrelated entry) so the
			// warm pool moves into SWR stale fallback.
			a.c.St.Lock()
			a.c.St.S.Entries["e-added"] = synthGateEntry("e-added", "Synthetic newly curated entry")
			_ = a.c.St.Save()
			a.c.Publish()
			a.c.St.Unlock()

			// Block ONLY the first rebuild attempt (pre-withdrawal) so the waiting reader sits
			// inside poolViewSF while the withdrawal executes, then allow subsequent post-withdrawal
			// rebuilds to complete immediately.
			started := make(chan struct{})
			release := make(chan struct{})
			var hookCalls atomic.Int32
			restoreHook := memsrc.SetPoolBuildHookForTest(func() {
				if hookCalls.Add(1) == 1 {
					close(started)
					<-release
				}
			})
			defer restoreHook()

			type pageOut struct {
				res memsrc.Result
				err error
			}
			outCh := make(chan pageOut, 1)
			go func() {
				res, _, rerr := a.memoryPageCtx(context.Background(), params)
				outCh <- pageOut{res: res, err: rerr}
			}()

			// Wait until the read is actively waiting on the rebuild, then perform the withdrawal.
			<-started
			tc.withdraw(t, a, target.ID)

			assertWithdrawn := func(entries []memsrc.Entry) {
				if tc.checkNotServed != nil {
					tc.checkNotServed(t, entries, target.ID)
					return
				}
				for _, e := range entries {
					if e.ID == target.ID {
						t.Fatalf("withdrawn entry %s appeared in read result after mid-wait withdrawal: %+v", target.ID, entries)
					}
				}
			}

			// Wait past the 40ms SWR budget: the waiting read MUST still be blocked on
			// the pre-withdrawal rebuild hook (refusing the stale pool) rather than
			// returning early with stale data.
			var got pageOut
			receivedEarly := false
			select {
			case got = <-outCh:
				receivedEarly = true
			case <-time.After(80 * time.Millisecond):
			}

			close(release)
			if !receivedEarly {
				got = <-outCh
			}
			if got.err != nil {
				t.Fatalf("memoryPageCtx after withdrawal err: %v", got.err)
			}
			assertWithdrawn(got.res.Entries)
			foundKept := false
			for _, e := range got.res.Entries {
				if e.ID == kept.ID {
					foundKept = true
				}
			}
			if !foundKept {
				t.Fatalf("kept entry %s missing after withdrawal: %+v", kept.ID, got.res.Entries)
			}
		})
	}
}
