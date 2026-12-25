package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type ruleFixture struct {
	t              *testing.T
	e              *engine
	bank           string
	items          []directive
	entry          wire.AssistantLedgerEntry
	patches, posts int
	fail           string
}

func newRuleFixture(t *testing.T) *ruleFixture {
	f := &ruleFixture{t: t, items: []directive{}}
	s := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(s.Close)
	cfg, err := normalizeConfig(config{Enabled: true, AllowWrites: true, OwnerID: "owner", Endpoint: s.URL, TimeoutSeconds: 2}, "")
	if err != nil {
		t.Fatal(err)
	}
	f.e = &engine{cfg: cfg, client: newClient(cfg, "", s.Client()), dir: t.TempDir(), ledger: f.call}
	b, err := f.e.openBank(t.Context(), f.e.configuredPartition("main"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	f.bank = b.id
	b.state.Created = true
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	f.entry = wire.AssistantLedgerEntry{ID: "one", Type: "rule", Status: "active", Text: "Long explanation", Rule: &wire.AssistantEntryRule{Rulebook: "main-work", Key: "example", CompactText: "Short version", Priority: 20}}
	return f
}

func (f *ruleFixture) serve(w http.ResponseWriter, r *http.Request) {
	path := "/v1/default/banks/" + f.bank + "/directives"
	if r.Method == "GET" {
		if f.fail == "offline" {
			w.WriteHeader(503)
			return
		}

		q := r.URL.Query()
		if r.URL.Path != path || q.Get("tags") != managedTag || q.Get("limit") != "100" || q.Get("active_only") != "false" || q.Get("tags_match") != "all_strict" {
			f.t.Error("wrong directive query")
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		end := min(len(f.items), offset+1)
		if f.fail == "short" {
			end = offset
		}
		json.NewEncoder(w).Encode(map[string]any{"items": f.items[offset:end], "total": len(f.items), "offset": offset})
		return
	}
	var d directive
	if json.NewDecoder(r.Body).Decode(&d) != nil {
		w.WriteHeader(400)
		return
	}
	d.Bank = f.bank
	if r.Method == "POST" && r.URL.Path == path {
		f.posts++
		d.ID = "item"
		f.items = append(f.items, d)
	} else if r.Method == "PATCH" && r.URL.Path == path+"/item" {
		d.ID = "item"
		f.patches++
		f.items[0] = d
	} else {
		w.WriteHeader(400)
		return
	}
	if f.fail == "tamper" {
		f.items[0].Content = "changed externally"
	}
	if f.fail == "lost" {
		w.WriteHeader(503)
		return
	}
	json.NewEncoder(w).Encode(d)
}

func (f *ruleFixture) call(ctx context.Context, method string, in, out any) error {
	switch method {
	case "assistant.rulebooks.list":
		out.(*wire.AssistantRulebooksListResult).Rulebooks = []wire.AssistantRulebookConfig{{Slug: "main-work"}}
	case "assistant.entries.list":
		q := in.(wire.AssistantEntriesParams)
		if q.Type != "rule" || q.Status != "active" || q.Tag != "rulebook:main-work" || q.Limit != 200 {
			f.t.Fatal(q)
		}
		page := out.(*wire.AssistantEntriesResult)
		page.Entries = []wire.AssistantLedgerEntry{}
		if f.entry.ID != "" {
			page.Entries = append(page.Entries, f.entry)
		}
		if f.fail == "partial" || f.fail == "cycle" {
			if q.After != "" && f.fail == "cycle" {
				page.Entries[0].Rule = &wire.AssistantEntryRule{Rulebook: "main-work", Key: "second"}
			}
			if q.After != "" && f.fail == "partial" {
				return context.DeadlineExceeded
			}
			page.HasMore = true
			page.After = "next"
		}
	default:
		f.t.Fatalf("unexpected ledger method %s", method)
	}
	return nil
}

func (f *ruleFixture) sync(t *testing.T) {
	t.Helper()
	if err := f.e.syncRules(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestDirectiveLedgerMirror(t *testing.T) {
	f := newRuleFixture(t)
	f.sync(t)
	f.sync(t)
	if f.posts != 1 || f.patches != 0 || len(f.items) != 1 || !f.items[0].Active || f.items[0].Content != "Short version" || !slices.Equal(f.items[0].Tags, ruleTags("main-work", "example")) {
		t.Fatal(f.items)
	}
	f.entry.Rule.CompactText = ""
	f.entry.Rule.Priority = 44
	f.sync(t)
	if f.items[0].Content != f.entry.Text || f.items[0].Priority != 44 || f.patches != 1 {
		t.Fatal(f.items)
	}
	f.items[0].Content = "external edit"
	f.sync(t)
	if f.items[0].Content != f.entry.Text || f.patches != 2 {
		t.Fatal(f.items)
	}
	f.entry.ID = ""
	f.sync(t)
	f.sync(t)
	if f.items[0].Active || f.patches != 3 {
		t.Fatal(f.items)
	}
	f.entry.ID = "again"
	f.sync(t)
	if !f.items[0].Active || f.posts != 1 || f.patches != 4 {
		t.Fatal(f.items)
	}
}

func TestDirectiveLostReply(t *testing.T) {
	f := newRuleFixture(t)
	f.fail = "lost"
	if err := f.e.syncRules(t.Context()); err == nil || f.posts != 1 {
		t.Fatal(err)
	}
	f.fail = ""
	f.sync(t)
	if f.posts != 1 || f.patches != 0 {
		t.Fatal("repeated a committed write")
	}
}

func TestDirectiveIncompleteSnapshot(t *testing.T) {
	for _, fail := range []string{"partial", "cycle", "short", "offline"} {
		t.Run(fail, func(t *testing.T) {
			f := newRuleFixture(t)
			f.sync(t)
			f.fail = fail
			f.entry.Rule.Key = "other"
			if err := f.e.syncRules(t.Context()); err == nil || f.patches != 0 || f.posts != 1 {
				t.Fatal(err)
			}
		})
	}
}

func TestDirectiveTagIsolation(t *testing.T) {
	f := newRuleFixture(t)
	f.items = []directive{
		{ID: "extra", Bank: f.bank, Active: true, Content: "extra", Tags: append(ruleTags("main-work", "example"), "other")},
		{ID: "foreign", Bank: f.bank, Active: true, Content: "foreign", Tags: ruleTags("unknown", "example")},
		{ID: "model", Bank: f.bank, Active: true, Content: "model", Tags: []string{managedTag, "model:example"}},
	}
	f.entry.ID = ""
	f.sync(t)
	if f.posts+f.patches != 0 {
		t.Fatal(f.items)
	}
	f.items[0].Bank = "wrong"
	if err := f.e.syncRules(t.Context()); err != errConflict {
		t.Fatal(err)
	}
}

func TestDirectiveAccess(t *testing.T) {
	f := newRuleFixture(t)
	f.e.cfg.AllowWrites = false
	if err := f.e.syncRules(t.Context()); err != errDenied {
		t.Fatal(err)
	}
	f.e.cfg.AllowWrites = true
	f.entry.OriginSpace = "other"
	f.sync(t)
	f.entry.OriginSpace = ""
	f.entry.Scope.Personal = true
	f.sync(t)
	f.entry.Scope.Personal = false
	f.entry.Category = []string{"sensitive"}
	f.sync(t)
	if f.posts != 0 {
		t.Fatal("private rule leaked")
	}
	f.e.ledger = nil
	if err := f.e.syncRules(t.Context()); err != errDenied {
		t.Fatal(err)
	}
}

func TestDirectiveReadback(t *testing.T) {
	f := newRuleFixture(t)
	f.fail = "tamper"
	if err := f.e.syncRules(t.Context()); err != errConflict {
		t.Fatal(err)
	}
	f.fail = ""
	f.sync(t)
	if f.posts != 1 || f.patches != 1 {
		t.Fatal(f.items)
	}
}

func TestDirectiveStatusOnly(t *testing.T) {
	var m struct {
		Permissions struct{ Hub []string }
		Contributes struct {
			Connectors []struct {
				Capabilities []string
				Confirm      []string          `json:"confirm_always"`
				Policies     []json.RawMessage `json:"write_policies"`
			}
		}
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	c := m.Contributes.Connectors[0]
	if !slices.Equal(c.Capabilities, []string{"status"}) || len(c.Confirm)+len(c.Policies) != 0 || !slices.Equal(m.Permissions.Hub, []string{"assistant.entries.read"}) {
		t.Fatal(m)
	}
	h := program(nil).Namespaces["connector"]
	for _, method := range []string{"actions.list", "actions.describe", "actions.do", "status"} {
		_, err := h(t.Context(), method, json.RawMessage(`{"contribution":"hindsight"}`))
		if (err == nil) != (method == "status") {
			t.Fatal(method, err)
		}
	}
}

func TestDirectiveBackgroundLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls atomic.Int32
		e := &engine{cfg: config{Enabled: true, AllowWrites: true, TimeoutSeconds: 1}}
		e.ledger = func(_ context.Context, method string, _, _ any) error {
			if method != "assistant.rulebooks.list" {
				t.Error(method)
			}
			calls.Add(1)
			return errDenied
		}
		go e.runRuleSync(ctx)
		synctest.Wait()
		if calls.Load() != 0 {
			t.Fatal("callback before startup delay")
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if calls.Load() != 1 || !e.syncFailed.Load() {
			t.Fatal("missing first attempt or failure state")
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatal("missing retry")
		}
		cancel()
		synctest.Wait()
		time.Sleep(5 * time.Minute)
		if calls.Load() != 2 {
			t.Fatal("callback after shutdown")
		}
	})
}
