package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestAppPrivacyIndex_Startup_UserEdits_SlimParity_AndConcurrentRace(t *testing.T) {
	dir := t.TempDir()

	// Seed store with v0 legacy health text in a tools entry (tests SlimServeEntries parity on app startup)
	// plus a plain work entry referenced by ledger/overview/portrait.
	st, err := store.OpenWithOptions(dir, store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	st.NoEvents = true
	st.S.DomainRelabelVersion = 0
	st.PutNewEntry(&entry.Entry{
		ID: "e-work", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Stable, Domain: entry.Work,
		Text: "run targeted tests before pushing commits", Count: 3, Last: "2026-12-20",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chat/1", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "always run tests"}},
	})
	st.PutNewEntry(&entry.Entry{
		ID: "e-slim-health", Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable, Domain: entry.Work,
		Text: "sync tool retry loop", Why: "avoid dropping resting heart rate records", Count: 2, Last: "2026-12-20",
	})
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}

	ledH, err := ledger.Open(dir)
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	if err := ledH.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-1"] = &ledger.LedgerRule{
			ID: "lr-1", Kind: entry.LedgerKindGuardrail, Status: ledger.StatusHard, Origin: "extracted",
			ConfirmedBy: "user", LastEvidenceAt: "2026-12-20",
			EvidenceIDs: []string{"e-work"}, EvidenceCount: 3, Text: "run tests before push",
		}
		ls.Rules["lr-auto"] = &ledger.LedgerRule{
			ID: "lr-auto", Kind: entry.LedgerKindGuardrail, Status: ledger.StatusActive, Origin: "extracted",
			LastEvidenceAt: "2026-12-20",
			EvidenceIDs:    []string{"e-work"}, EvidenceCount: 3, Text: "keep build logs clean",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ledH.Update: %v", err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovH.Update(func(os *overview.State) (bool, error) {
		os.Patterns["ov-1"] = &overview.Pattern{
			ID: "ov-1", Facet: string(entry.Workflow), Lifecycle: overview.Core,
			EvidenceIDs: []string{"e-work"}, Text: "verify builds cleanly",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ovH.Update: %v", err)
	}

	ptInit := &portrait.Portrait{
		Lang: "en",
		Sections: []portrait.DimensionSection{{
			Dimension: entry.PortraitDimGuardrails,
			Claims: []portrait.PortraitClaim{{
				ID: "cl-1", Status: "confirmed", Dimension: entry.PortraitDimGuardrails,
				LedgerRef: "lr-1", EvidenceIDs: []string{"cl-1", "lr-1"}, Text: "verify builds cleanly",
			}},
		}},
	}
	if _, _, _, err := portrait.SaveBytes(dir, ptInit); err != nil {
		t.Fatalf("portrait.SaveBytes: %v", err)
	}

	a := newApp()
	if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	defer a.Close()

	// Startup must populate PrivacyIndex and all derived snapshots BEFORE read paths observe them.
	stSnap := a.c.Live.Snapshot().State
	if stSnap.PrivacyIndex() == nil {
		t.Fatalf("startup State.PrivacyIndex() is nil")
	}
	if got, _ := stSnap.PrivacyLookup()("e-slim-health"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("startup slimmed e-slim-health = %q, want owner_health", got)
	}
	ledSnap0 := a.ledgerSnapshot()
	if ledSnap0.Rules["lr-1"].PrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("startup lr-1 PrivacyTier = %q, want work_or_general", ledSnap0.Rules["lr-1"].PrivacyTier)
	}
	ovSnap0 := a.ov.Snapshot()
	if ovSnap0.Patterns["ov-1"].PrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("startup ov-1 PrivacyTier = %q, want work_or_general", ovSnap0.Patterns["ov-1"].PrivacyTier)
	}
	findClaimTier := func(p *portrait.Portrait, ref string) entry.PrivacyTier {
		if p == nil {
			return entry.PrivacyUnset
		}
		for _, sec := range p.Sections {
			for _, cl := range sec.Claims {
				if cl.ID == ref || cl.LedgerRef == ref {
					return cl.PrivacyTier
				}
			}
		}
		return entry.PrivacyUnset
	}
	ptSnap0 := a.portraitLoadedSnapshot()
	if got := findClaimTier(ptSnap0, "lr-1"); got != entry.PrivacyWorkOrGeneral {
		t.Fatalf("startup cl-1/lr-1 PrivacyTier = %q, want work_or_general", got)
	}

	// Concurrent readers holding snapshots while hot entry is reclassified and derived tiers refresh.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil && snap.State.PrivacyLookup() != nil {
						_, _ = snap.State.PrivacyLookup()("e-work")
					}
					if ls := a.ledgerSnapshot(); ls != nil && ls.Rules["lr-1"] != nil {
						_ = ls.Rules["lr-1"].PrivacyTier
					}
					if os := a.ov.Snapshot(); os != nil && os.Patterns["ov-1"] != nil {
						_ = os.Patterns["ov-1"].PrivacyTier
					}
					_ = findClaimTier(a.portraitLoadedSnapshot(), "lr-1")
				}
			}
		}()
	}

	// Mutate e-work -> Domain=Health, Save, Publish, DrainPublish.
	a.c.St.Lock()
	a.c.St.MutateEntry("e-work").Domain = entry.Health
	if err := a.c.St.Save(); err != nil {
		a.c.St.Unlock()
		close(stop)
		wg.Wait()
		t.Fatalf("Save after reclassify: %v", err)
	}
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	// Also exercise user portrait edit path (saveAndSetPortrait) on a claim.
	ptCur := a.portraitLoadedSnapshot()
	ptEdited := *ptCur
	ptEdited.Sections = slices.Clone(ptCur.Sections)
	for i := range ptEdited.Sections {
		if len(ptEdited.Sections[i].Claims) > 0 {
			ptEdited.Sections[i].Claims = slices.Clone(ptEdited.Sections[i].Claims)
			ptEdited.Sections[i].Claims[0].UserEdit = &entry.UserEdit{Text: "edited wording"}
			break
		}
	}
	if err := a.saveAndSetPortrait(dir, &ptEdited, false); err != nil {
		close(stop)
		wg.Wait()
		t.Fatalf("saveAndSetPortrait: %v", err)
	}

	close(stop)
	wg.Wait()

	// Verify old snapshot pointers were NEVER mutated in place.
	if ledSnap0.Rules["lr-1"].PrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("old ledger snapshot mutated in place: %q", ledSnap0.Rules["lr-1"].PrivacyTier)
	}
	if ovSnap0.Patterns["ov-1"].PrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("old overview snapshot mutated in place: %q", ovSnap0.Patterns["ov-1"].PrivacyTier)
	}
	if got := findClaimTier(ptSnap0, "lr-1"); got != entry.PrivacyWorkOrGeneral {
		t.Fatalf("old portrait snapshot mutated in place: %q", got)
	}

	// Verify all live snapshots updated to owner_health.
	if got, _ := a.c.Live.Snapshot().State.PrivacyLookup()("e-work"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("updated e-work = %q, want owner_health", got)
	}
	if got := a.ledgerSnapshot().Rules["lr-1"].PrivacyTier; got != entry.PrivacyOwnerHealth {
		t.Fatalf("updated lr-1 = %q, want owner_health", got)
	}
	if got := a.ledgerSnapshot().Rules["lr-auto"].PrivacyTier; got != entry.PrivacyOwnerHealth {
		t.Fatalf("updated lr-auto = %q, want owner_health", got)
	}
	if got := a.ov.Snapshot().Patterns["ov-1"].PrivacyTier; got != entry.PrivacyOwnerHealth {
		t.Fatalf("updated ov-1 = %q, want owner_health", got)
	}
	if got := findClaimTier(a.portraitLoadedSnapshot(), "lr-1"); got != entry.PrivacyOwnerHealth {
		t.Fatalf("updated lr-1 portrait claim = %q, want owner_health", got)
	}
}

type privacyStatRow struct {
	ID                 string            `json:"id"`
	Kind               string            `json:"kind"`
	Facet              string            `json:"facet,omitempty"`
	Status             string            `json:"status,omitempty"`
	Location           string            `json:"location"`
	OriginSpace        string            `json:"origin_space,omitempty"`
	CurrentWorkAllowed bool              `json:"current_work_allowed"`
	NewWorkAllowed     bool              `json:"new_work_allowed"`
	NewOwnSpaceAllowed bool              `json:"new_own_space_allowed,omitempty"`
	Tier               entry.PrivacyTier `json:"tier"`
	Reason             string            `json:"reason"`
	MixedWorkLifeKept  bool              `json:"mixed_work_life_kept,omitempty"`
}

type privacyKindBucket struct {
	Total              int            `json:"total"`
	CurrentWorkAllowed int            `json:"current_work_allowed"`
	NewWorkAllowed     int            `json:"new_work_allowed"`
	NewOwnSpaceAllowed int            `json:"new_own_space_allowed,omitempty"`
	DroppedFromWork    int            `json:"dropped_from_work,omitempty"`
	AddedToWork        int            `json:"added_to_work,omitempty"`
	MixedWorkLifeKept  int            `json:"mixed_work_life_kept,omitempty"`
	ByTier             map[string]int `json:"by_tier"`
	ByReason           map[string]int `json:"by_reason,omitempty"`
}

func addStatRow(b *privacyKindBucket, r privacyStatRow) {
	b.Total++
	if r.CurrentWorkAllowed {
		b.CurrentWorkAllowed++
	}
	if r.NewWorkAllowed {
		b.NewWorkAllowed++
	}
	if r.NewOwnSpaceAllowed {
		b.NewOwnSpaceAllowed++
	}
	if r.CurrentWorkAllowed && !r.NewWorkAllowed {
		b.DroppedFromWork++
	}
	if !r.CurrentWorkAllowed && r.NewWorkAllowed {
		b.AddedToWork++
	}
	if r.MixedWorkLifeKept {
		b.MixedWorkLifeKept++
	}
	if b.ByTier == nil {
		b.ByTier = map[string]int{}
	}
	b.ByTier[string(r.Tier)]++
	if r.CurrentWorkAllowed != r.NewWorkAllowed {
		if b.ByReason == nil {
			b.ByReason = map[string]int{}
		}
		b.ByReason[r.Reason]++
	}
}

func sha256JSON(v any) (string, int, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), len(raw), nil
}

func currentMaxRSSBytes() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return ru.Maxrss
	}
	return ru.Maxrss * 1024
}

// TestPrivacyStatsGauge is a gated diagnostic tool run locally on a snapshot copy via
// ENKEEP_PRIVACY_SNAPSHOT_DIR (never runs in CI). It emits zero private text: only IDs,
// tiers, reasons, counts, performance metrics, SlimServe parity, and 13 outbound exit hashes.
func TestPrivacyStatsGauge(t *testing.T) {
	snapDir := strings.TrimSpace(os.Getenv("ENKEEP_PRIVACY_SNAPSHOT_DIR"))
	if snapDir == "" {
		t.Skip("set ENKEEP_PRIVACY_SNAPSHOT_DIR to run snapshot privacy stats & 13-exit verification")
	}
	explicit := map[string]string{"life-space": entry.Life, "health": entry.Health}

	// 1. Startup probe via real app.init (SlimServeEntries=true) + DrainPublish + 13 outbound exits.
	if os.Getenv("ENKEEP_PRIVACY_SKIP_EXITS") == "" {
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		peakHeap := m0.HeapAlloc
		stopSample := make(chan struct{})
		var sampleWG sync.WaitGroup
		sampleWG.Add(1)
		go func() {
			defer sampleWG.Done()
			var ms runtime.MemStats
			tk := time.NewTicker(2 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-stopSample:
					return
				case <-tk.C:
					runtime.ReadMemStats(&ms)
					if ms.HeapAlloc > peakHeap {
						peakHeap = ms.HeapAlloc
					}
				}
			}
		}()
		tStart := time.Now()
		a := newApp()
		if _, err := a.init(context.Background(), testSplitInitParams(snapDir), nil); err != nil {
			close(stopSample)
			sampleWG.Wait()
			t.Fatalf("app.init: %v", err)
		}
		initDur := time.Since(tStart)
		a.DrainPublish()
		drainDur := time.Since(tStart)
		close(stopSample)
		sampleWG.Wait()
		runtime.ReadMemStats(&m1)
		if m1.HeapAlloc > peakHeap {
			peakHeap = m1.HeapAlloc
		}
		maxRSS := currentMaxRSSBytes()
		a.rebuildRecallIndexAfterPublish(a.c.Live.Snapshot().State)

		type exitDigest struct {
			Name   string `json:"name"`
			SHA256 string `json:"sha256"`
			Bytes  int    `json:"bytes"`
		}
		var exits []exitDigest
		addExit := func(name string, v any, err error) {
			if err != nil {
				t.Fatalf("exit %s: %v", name, err)
			}
			h, n, merr := sha256JSON(v)
			if merr != nil {
				t.Fatalf("marshal %s: %v", name, merr)
			}
			exits = append(exits, exitDigest{Name: name, SHA256: h, Bytes: n})
		}

		ctx := context.Background()
		for _, tc := range []struct {
			name string
			req  string
		}{
			{"memory.entries[default]", `{"contribution":"memory","limit":500}`},
			{"memory.entries[work_space]", `{"contribution":"memory","limit":500,"space":"work-team"}`},
			{"memory.entries[life_space]", `{"contribution":"memory","limit":500,"space":"life-space"}`},
			{"memory.entries[health_space]", `{"contribution":"memory","limit":500,"space":"health"}`},
		} {
			res, err := a.memory(ctx, "entries", json.RawMessage(tc.req))
			addExit(tc.name, res, err)
		}
		for _, tc := range []struct {
			name string
			req  string
		}{
			{"memory.recall[work_space_workflow]", `{"contribution":"memory","trigger":"turn_open","domain":"work","query":"workflow verify test","space":"work-team"}`},
			{"memory.recall[owner_private_true]", `{"contribution":"memory","trigger":"turn_open","domain":"life","query":"family dinner weekend","is_owner_private_space":true}`},
			{"memory.recall[health_query]", `{"contribution":"memory","trigger":"turn_open","domain":"health","query":"heart rate sleep","space":"health"}`},
			{"memory.recall[empty_space]", `{"contribution":"memory","trigger":"turn_open","domain":"work","query":"workflow verify test"}`},
		} {
			res, err := a.memory(ctx, "recall", json.RawMessage(tc.req))
			addExit(tc.name, res, err)
		}
		for _, tc := range []struct {
			name string
			req  string
		}{
			{"memory.tension_brief[work_default]", `{"contribution":"memory","domain":"work","current_fork":"workflow verify"}`},
			{"memory.tension_brief[owner_private]", `{"contribution":"memory","domain":"life","is_owner_private_space":true,"current_fork":"workflow verify"}`},
		} {
			res, err := a.memory(ctx, "tension_brief", json.RawMessage(tc.req))
			if tb, ok := res.(*analogy.TensionBriefResponse); ok && tb != nil {
				cp := *tb
				cp.TraceID = ""
				res = &cp
			}
			addExit(tc.name, res, err)
		}

		stSnap := a.c.Live.Snapshot().State
		profItems := (profile.EntriesProvider{}).Items(stSnap)
		slices.SortFunc(profItems, func(a, b profile.CandidateItem) int {
			if c := strings.Compare(a.ID, b.ID); c != 0 {
				return c
			}
			return strings.Compare(a.Text, b.Text)
		})
		addExit("profile.EntriesProvider", profItems, nil)
		fixedNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		addExit("portrait.Build", portrait.Build(stSnap, portrait.BuildOptions{
			Now:         fixedNow,
			Lang:        "zh",
			LedgerItems: a.ledgerResidentItems(stSnap),
			RuleLookup:  a.rulePrivacyLookup(stSnap, a.ledgerSnapshot()),
		}), nil)
		addExit("people.ExportPersonPortraits", exportPersonPortraitsFromStateWithClaims(
			stSnap, "2026-12-26", 52, "zh", true, sharedClaimsInput{}, nil,
		), nil)
		a.Close()

		probeReport := map[string]any{
			"init_ms":        initDur.Milliseconds(),
			"init_drain_ms":  drainDur.Milliseconds(),
			"heap_alloc_mib": float64(m1.HeapAlloc) / (1 << 20),
			"peak_heap_mib":  float64(peakHeap) / (1 << 20),
			"heap_sys_mib":   float64(m1.HeapSys) / (1 << 20),
			"max_rss_mib":    float64(maxRSS) / (1 << 20),
			"exits":          exits,
		}
		out, _ := json.MarshalIndent(probeReport, "", "  ")
		fmt.Printf("EXITS_PROBE_JSON:\n%s\n", string(out))
		if outPath := strings.TrimSpace(os.Getenv("ENKEEP_PRIVACY_EXITS_OUT")); outPath != "" {
			if err := os.WriteFile(outPath, append(out, '\n'), 0o600); err != nil {
				t.Fatalf("write exits out: %v", err)
			}
		}
	}

	if os.Getenv("ENKEEP_PRIVACY_EXITS_ONLY") != "" {
		return
	}

	// 2. Full vs Slim parity + cold build / warm load / resident perf + de-identified stats.
	_ = os.Remove(filepath.Join(snapDir, store.PrivacyIndexFilename))
	fullSt, err := store.OpenWithOptions(snapDir, store.OpenOptions{LazyLedgers: true, SlimServeEntries: false})
	if err != nil {
		t.Fatalf("Open full: %v", err)
	}
	fullSt.NoEvents = true
	runtime.GC()
	runtime.GC()
	var cBefore, cPeak, cAfter runtime.MemStats
	runtime.ReadMemStats(&cBefore)
	tCold := time.Now()
	coldIdx, err := store.BuildColdPrivacyIndex(fullSt.S, explicit)
	if err != nil {
		t.Fatalf("BuildColdPrivacyIndex: %v", err)
	}
	fullIdx := store.BuildPrivacyIndexFromCold(fullSt.S, coldIdx, explicit)
	coldDur := time.Since(tCold)
	runtime.ReadMemStats(&cPeak)
	if err := coldIdx.Save(snapDir); err != nil {
		t.Fatalf("coldIdx.Save: %v", err)
	}
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&cAfter)
	runtime.KeepAlive(coldIdx)
	runtime.KeepAlive(fullIdx)

	slimSt, err := store.OpenWithOptions(snapDir, store.OpenOptions{LazyLedgers: true, SlimServeEntries: true, PrivacyExplicit: explicit})
	if err != nil {
		t.Fatalf("Open slim: %v", err)
	}
	slimSt.NoEvents = true
	runtime.GC()
	runtime.GC()
	var wBefore, wAfter runtime.MemStats
	runtime.ReadMemStats(&wBefore)
	tWarm := time.Now()
	loadedCold, err := store.LoadColdPrivacyIndex(snapDir)
	if err != nil {
		t.Fatalf("LoadColdPrivacyIndex: %v", err)
	}
	loadColdDur := time.Since(tWarm)
	tOverlay := time.Now()
	slimIdx := store.BuildPrivacyIndexFromCold(slimSt.S, loadedCold, explicit)
	overlayDur := time.Since(tOverlay)
	warmDur := time.Since(tWarm)
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&wAfter)
	runtime.KeepAlive(loadedCold)
	runtime.KeepAlive(slimIdx)
	// Also verify slimSt.S.PrivacyIndex() built during OpenWithOptions matches fullIdx!
	openSlimIdx := slimSt.S.PrivacyIndex()
	if openSlimIdx == nil {
		t.Fatalf("slimSt.S.PrivacyIndex() is nil after OpenWithOptions")
	}

	// Verify 100% item-by-item parity between SlimServeEntries=true and false across ALL hot + cold entries.
	allEntries := map[string]*entry.Entry{}
	coldSet := map[string]bool{}
	if err := fullSt.S.StreamColdEntries(false, func(e *entry.Entry) error {
		if e != nil && e.ID != "" {
			allEntries[e.ID] = e
			coldSet[e.ID] = true
		}
		return nil
	}); err != nil {
		t.Fatalf("StreamColdEntries: %v", err)
	}
	for id, e := range fullSt.S.Entries {
		if e != nil && id != "" {
			allEntries[id] = e
			delete(coldSet, id)
		}
	}
	var slimDiffs []string
	for id := range allEntries {
		ft, fk := fullIdx.Lookup(id)
		st, sk := slimIdx.Lookup(id)
		ot, ok := openSlimIdx.Lookup(id)
		if ft != st || fk != sk || ft != ot || fk != ok {
			slimDiffs = append(slimDiffs, fmt.Sprintf("%s:full=%s/%d,slim=%s/%d,open=%s/%d", id, ft, fk, st, sk, ot, ok))
		}
	}
	if len(slimDiffs) > 0 {
		t.Fatalf("SlimServe parity failed (%d diffs): %v", len(slimDiffs), slimDiffs[:min(10, len(slimDiffs))])
	}

	// Optional watch sets (frozen 140, temp 13).
	loadIDSet := func(envKey string) map[string]bool {
		p := strings.TrimSpace(os.Getenv(envKey))
		if p == "" {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", envKey, err)
		}
		var doc struct {
			IDs []string `json:"ids"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", envKey, err)
		}
		m := make(map[string]bool, len(doc.IDs))
		for _, id := range doc.IDs {
			m[id] = true
		}
		return m
	}
	frozen140 := loadIDSet("ENKEEP_PRIVACY_FROZEN140")
	temp13 := loadIDSet("ENKEEP_PRIVACY_TEMP13")

	byKind := map[string]*privacyKindBucket{
		"entry":              {},
		"entry_hot_live":     {},
		"rule":               {},
		"rule_active":        {},
		"pattern":            {},
		"pattern_live":       {},
		"portrait_claim":     {},
		"portrait_confirmed": {},
		"person_fact":        {},
		"person_private":     {},
	}
	watchGroups := map[string]*privacyKindBucket{
		"frozen_140":      {},
		"temp_blocked_13": {},
	}
	var detailRows []privacyStatRow
	var fiveEngRules []privacyStatRow

	sortedIDs := make([]string, 0, len(allEntries))
	for id := range allEntries {
		sortedIDs = append(sortedIDs, id)
	}
	slices.Sort(sortedIDs)
	rv := fullSt.S.DomainRelabelVersion

	for _, id := range sortedIDs {
		e := allEntries[id]
		if entry.IsUnknownBackingEntry(e) {
			continue
		}
		tier, _ := fullIdx.Lookup(id)
		_, reason := entry.ClassifyEntryOwn(e, rv, explicit)
		if tier != entry.PrivacyWorkOrGeneral && reason == "work" {
			reason = "graph:" + string(tier)
		}
		curWork := !e.IsSensitive() && !strings.EqualFold(e.Domain, entry.Life) && !strings.EqualFold(e.Domain, entry.Health)
		newWork := entry.AllowInScene(tier, e.OriginSpace, entry.SceneRequest{CallerScene: entry.SceneWorkSpace, Space: "_other_work_space_"})
		ownSp := e.OriginSpace != "" && entry.AllowInScene(tier, e.OriginSpace, entry.SceneRequest{CallerScene: entry.SceneWorkSpace, Space: e.OriginSpace})
		loc := "hot"
		if coldSet[id] {
			loc = "cold"
		}
		row := privacyStatRow{
			ID: id, Kind: "entry", Facet: string(e.Facet), Status: string(e.Status),
			Location:           loc,
			CurrentWorkAllowed: curWork, NewWorkAllowed: newWork, NewOwnSpaceAllowed: ownSp,
			Tier: tier, Reason: reason,
		}
		detailRows = append(detailRows, row)
		addStatRow(byKind["entry"], row)
		if loc == "hot" && e.Live() {
			addStatRow(byKind["entry_hot_live"], row)
		}
		if frozen140[id] {
			addStatRow(watchGroups["frozen_140"], row)
		}
		if temp13[id] {
			addStatRow(watchGroups["temp_blocked_13"], row)
		}
	}

	// Rules.
	ledH, err := ledger.Open(snapDir)
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	ledSnap := ledH.Snapshot()
	ruleIDs := make([]string, 0, len(ledSnap.Rules))
	for id := range ledSnap.Rules {
		ruleIDs = append(ruleIDs, id)
	}
	slices.Sort(ruleIDs)
	for _, id := range ruleIDs {
		r := ledSnap.Rules[id]
		if r == nil {
			continue
		}
		tier, reason := ledger.ComputeRulePrivacyTier(r, fullIdx.Lookup, rv, explicit)
		active := r.Status == ledger.StatusActive || r.Status == ledger.StatusHard
		curWork := active && len(r.Categories) == 0 && r.OriginSpace == ""
		newWork := active && tier == entry.PrivacyWorkOrGeneral
		row := privacyStatRow{
			ID: id, Kind: "rule", Status: string(r.Status), Location: "derived",
			CurrentWorkAllowed: curWork, NewWorkAllowed: newWork, Tier: tier, Reason: reason,
		}
		detailRows = append(detailRows, row)
		addStatRow(byKind["rule"], row)
		if active {
			addStatRow(byKind["rule_active"], row)
			if curWork && !newWork {
				fiveEngRules = append(fiveEngRules, row)
			}
		}
	}

	// Overview patterns.
	ovH, err := overview.Open(snapDir)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	ovSnap := ovH.Snapshot()
	patIDs := make([]string, 0, len(ovSnap.Patterns))
	for id := range ovSnap.Patterns {
		patIDs = append(patIDs, id)
	}
	slices.Sort(patIDs)
	for _, id := range patIDs {
		p := ovSnap.Patterns[id]
		if p == nil {
			continue
		}
		tier, reason, mixed := overview.ComputePatternPrivacyTier(p, fullIdx.Lookup, rv, explicit)
		live := p.Lifecycle == overview.Core || p.Lifecycle == overview.Scoped || p.Lifecycle == overview.Drifting
		curWork := live && len(p.Categories) == 0
		newWork := live && tier == entry.PrivacyWorkOrGeneral
		row := privacyStatRow{
			ID: id, Kind: "pattern", Facet: p.Facet, Status: p.Lifecycle, Location: "derived",
			CurrentWorkAllowed: curWork, NewWorkAllowed: newWork, Tier: tier, Reason: reason, MixedWorkLifeKept: mixed,
		}
		detailRows = append(detailRows, row)
		addStatRow(byKind["pattern"], row)
		if live {
			addStatRow(byKind["pattern_live"], row)
		}
	}

	// Portrait claims.
	ruleLookup := ledger.RulePrivacyLookup(ledSnap, fullIdx.Lookup, rv, explicit)
	if pt, perr := portrait.Load(snapDir); perr == nil && pt != nil {
		for _, sec := range pt.Sections {
			for _, cl := range sec.Claims {
				tier, reason := portrait.ComputeClaimPrivacyTier(cl, fullIdx.Lookup, ruleLookup, rv, explicit)
				confirmed := cl.Status == "confirmed"
				curWork := confirmed && !entry.IsSensitivePortraitDim(cl.Dimension) && len(cl.Categories) == 0
				newWork := confirmed && tier == entry.PrivacyWorkOrGeneral
				row := privacyStatRow{
					ID: cl.ID, Kind: "portrait_claim", Facet: cl.Dimension, Status: cl.Status, Location: "derived",
					CurrentWorkAllowed: curWork, NewWorkAllowed: newWork, Tier: tier, Reason: reason,
				}
				detailRows = append(detailRows, row)
				addStatRow(byKind["portrait_claim"], row)
				if confirmed {
					addStatRow(byKind["portrait_confirmed"], row)
				}
			}
		}
	}

	// Person portraits (attach fullIdx to fullSt.S via EnsurePrivacyIndex; hash person names to keep output de-identified).
	if _, err := fullSt.EnsurePrivacyIndex(explicit); err != nil {
		t.Fatalf("fullSt.EnsurePrivacyIndex: %v", err)
	}
	pExports := exportPersonPortraitsFromStateWithClaims(fullSt.S, "2026-12-26", 2000, "zh", true, sharedClaimsInput{}, nil)
	for _, pe := range pExports {
		psum := sha256.Sum256([]byte(pe.Person))
		pid := "person:" + hex.EncodeToString(psum[:6])
		if len(pe.Facts) > 0 || len(pe.Commitments) > 0 || pe.Advice != "" {
			row := privacyStatRow{
				ID: pid, Kind: "person_fact", Location: "derived",
				CurrentWorkAllowed: true, NewWorkAllowed: pe.FactPrivacyTier == entry.PrivacyWorkOrGeneral,
				Tier: pe.FactPrivacyTier, Reason: string(pe.FactPrivacyTier),
			}
			detailRows = append(detailRows, row)
			addStatRow(byKind["person_fact"], row)
		}
		if len(pe.UserEvals) > 0 || len(pe.Inferred) > 0 || pe.PortraitSummary != "" {
			row := privacyStatRow{
				ID: pid, Kind: "person_private", Location: "derived",
				CurrentWorkAllowed: false, NewWorkAllowed: false,
				Tier: pe.PrivatePrivacyTier, Reason: string(pe.PrivatePrivacyTier),
			}
			detailRows = append(detailRows, row)
			addStatRow(byKind["person_private"], row)
		}
	}

	var coldPeakDelta, residentDelta int64
	if cPeak.HeapAlloc > cBefore.HeapAlloc {
		coldPeakDelta = int64(cPeak.HeapAlloc - cBefore.HeapAlloc)
	}
	if wAfter.HeapAlloc > wBefore.HeapAlloc {
		residentDelta = int64(wAfter.HeapAlloc - wBefore.HeapAlloc)
	}
	summary := map[string]any{
		"cold_build_ms":        coldDur.Milliseconds(),
		"cold_peak_mib":        float64(coldPeakDelta) / (1 << 20),
		"warm_load_ms":         warmDur.Milliseconds(),
		"warm_load_cold_ms":    loadColdDur.Milliseconds(),
		"warm_overlay_ms":      overlayDur.Milliseconds(),
		"resident_mib":         float64(residentDelta) / (1 << 20),
		"slim_diffs":           len(slimDiffs),
		"by_kind":              byKind,
		"watch_groups":         watchGroups,
		"dropped_active_rules": fiveEngRules,
	}
	sumJSON, _ := json.MarshalIndent(summary, "", "  ")
	fmt.Printf("PRIVACY_STATS_SUMMARY:\n%s\n", string(sumJSON))

	if outSum := strings.TrimSpace(os.Getenv("ENKEEP_PRIVACY_SUMMARY_OUT")); outSum != "" {
		if err := os.WriteFile(outSum, append(sumJSON, '\n'), 0o600); err != nil {
			t.Fatalf("write summary: %v", err)
		}
	}
	if outDet := strings.TrimSpace(os.Getenv("ENKEEP_PRIVACY_DETAIL_OUT")); outDet != "" {
		var sb strings.Builder
		for _, r := range detailRows {
			b, _ := json.Marshal(r)
			sb.Write(b)
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(outDet, []byte(sb.String()), 0o600); err != nil {
			t.Fatalf("write detail: %v", err)
		}
	}
}
