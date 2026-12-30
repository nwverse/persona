package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func standingRequest(project string) entriesEnvelope {
	env := entriesV2Params("", nil, "")
	env.Scope, env.Visibility, env.IncludeAssistantOnly = "owner", "private", true
	env.CallerScene = wire.MemoryCallerSceneOwnerMain
	env.Layers = []string{"interaction_rule", "domain_principle"}
	if project != "" {
		env.Project = project
		env.Projects = []string{project}
		env.CallerScene = wire.MemoryCallerSceneOwnerLeader
	}
	return env
}
func standingRead(t *testing.T, e *engine, env entriesEnvelope) []wire.MemoryEntry {
	t.Helper()
	raw, _ := json.Marshal(env)
	r, err := e.handleMemory(t.Context(), "entries", raw)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	var page wire.MemoryEntriesResult
	if err != nil || json.Unmarshal(data, &page) != nil || !page.Tagged {
		t.Fatal(string(data), err)
	}
	return page.Entries
}

func TestStandingPageLifecycleAndIsolation(t *testing.T) {
	f, e := newFake(t)
	rule := fixtureGlobalRetain("shared:"+strings.Repeat("a", 24)+":policy", "Keep receipts", "shared")
	bankID := retainComplete(t, e, rule).BankID
	for _, project := range []string{"alpha", "beta", "personal"} {
		req := fixtureRetain("default", "shared:"+strings.Repeat("b", 24)+":"+project, project, "In review", 1)
		req.Visibility, req.Project = "shared", project
		retainComplete(t, e, req)
	}
	private := fixtureGlobalRetain("remember-private", "Private", "private")
	retainComplete(t, e, private)
	summary := fixtureRetain("default", "project:alpha", "alpha", "Summary", 1)
	summary.Visibility, summary.Project = "shared", "alpha"
	retainComplete(t, e, summary)
	now := time.Now()
	step := func() {
		t.Helper()
		if err := e.advancePages(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	start := len(f.calls)
	step()
	if got := standingRead(t, e, standingRequest("alpha")); len(got) != 0 || len(f.calls) != start {
		t.Fatal("off contacted provider")
	}
	e.cfg.StandingPages, e.cfg.StandingProjects = true, "alpha,beta"
	step()
	if len(standingRead(t, e, standingRequest(""))) != 0 {
		t.Fatal("pending page exposed")
	}
	step()
	step()
	step()
	bank := f.banks[bankID]
	if len(bank.models) != 3 {
		t.Fatalf("models=%d", len(bank.models))
	}
	for _, m := range bank.models {
		if len(m.Trigger.Groups) != 1 || len(m.Trigger.Groups[0].Tags) != 1 || m.Trigger.Auto || m.Trigger.Budget != "low" || m.Trigger.Mode != "full" {
			t.Fatal(m)
		}
	}
	start = len(f.calls)
	step()
	if len(f.calls) != start {
		t.Fatal("unchanged page refreshed")
	}
	rows := standingRead(t, e, standingRequest("alpha"))
	if len(rows) != 2 || rows[0].SourceRef != rule.Source.ID || !strings.HasSuffix(rows[1].SourceRef, ":alpha") || rows[1].Text != "Synthetic model" || !rows[1].Standing {
		t.Fatal(rows)
	}
	for _, call := range f.calls[start:] {
		if !strings.HasPrefix(call, "GET ") || !strings.Contains(call, "/mental-models/") {
			t.Fatal(call)
		}
	}
	if rows := standingRead(t, e, standingRequest("personal")); len(rows) != 1 || rows[0].SourceRef != rule.Source.ID {
		t.Fatal(rows)
	}
	worker := standingRequest("alpha")
	worker.Scope, worker.Visibility, worker.IncludeAssistantOnly = "worker", "shared", false
	worker.CallerScene = wire.MemoryCallerSceneDevAgentHandoff
	if rows := standingRead(t, e, worker); len(rows) != 0 {
		t.Fatal(rows)
	}
	old := bank.models[rows[0].ID]
	stale := old
	stale.Stale = true
	bank.models[old.ID] = stale
	if len(standingRead(t, e, standingRequest(""))) != 0 {
		t.Fatal("stale page exposed")
	}
	if got := standingRead(t, e, standingRequest("alpha")); len(got) != 1 || got[0].ID != rows[1].ID {
		t.Fatal("one stale page hid healthy sibling", got)
	}
	bank.models[old.ID] = old
	changed := fixtureGlobalRetain("shared:"+strings.Repeat("c", 24)+":policy", "Use new rule", "shared")
	changed.Source.Revision = 2
	retainComplete(t, e, changed)
	if len(standingRead(t, e, standingRequest(""))) != 0 {
		t.Fatal("old page after edit")
	}
	start = len(f.calls)
	step()
	if len(f.calls) != start {
		t.Fatal("hourly cap bypassed")
	}
	now = now.Add(time.Hour)
	e = learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
		if req.Method == http.MethodPatch {
			var next providerModel
			if err := json.NewDecoder(req.Body).Decode(&next); err != nil {
				t.Fatal(err)
			}
			old.Trigger = next.Trigger
			old.Content = strings.Repeat("New rule. ", 180)
			bank.models[old.ID] = old
		}
		return nil, false, nil
	})
	step()
	if len(standingRead(t, e, standingRequest(""))) != 0 {
		t.Fatal("refreshing page exposed")
	}
	step()
	got := standingRead(t, e, standingRequest(""))
	if len(got) != 1 || got[0].Text != old.Content || !slices.Equal(got[0].SourceRefs, []string{changed.Source.ID}) {
		t.Fatal(got)
	}
	b, err := e.openBank(t.Context(), rule.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	id := changed.Source.documentID()
	d := b.state.Documents[id]
	d.Superseded = true
	b.state.Documents[id] = d
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b.close()
	if len(standingRead(t, e, standingRequest(""))) != 0 {
		t.Fatal("withdrawal resurrected prior revision")
	}
}

func TestStandingPageBudgetAndFailure(t *testing.T) {
	f, e := newFake(t)
	e.cfg.StandingPages = true
	req := fixtureGlobalRetain("shared:"+strings.Repeat("a", 24)+":policy", "Keep receipts", "shared")
	retainComplete(t, e, req)
	b, err := e.openBank(t.Context(), req.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for range 24 {
		b.state.PageCharges = append(b.state.PageCharges, now.Unix())
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b.close()
	start := len(f.calls)
	if err := e.advancePages(t.Context(), now); err != nil || len(f.calls) != start {
		t.Fatal("daily cap bypassed", err)
	}
	now = now.Add(25 * time.Hour)
	for range 2 {
		if err := e.advancePages(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	slow := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
		<-req.Context().Done()
		return nil, true, req.Context().Err()
	})
	then := time.Now()
	if got := standingRead(t, slow, standingRequest("")); len(got) != 0 || time.Since(then) > 400*time.Millisecond {
		t.Fatal(got)
	}
	t.Logf("slow engine skipped in %s", time.Since(then))
	concurrent := learningTransport(t, e, func(reqHTTP *http.Request) (*http.Response, bool, error) {
		b, err := e.openBank(t.Context(), req.partition, true)
		if err != nil {
			t.Fatal(err)
		}
		defer b.close()
		id := req.Source.documentID()
		d := b.state.Documents[id]
		d.Superseded = true
		b.state.Documents[id] = d
		if err := b.save(); err != nil {
			t.Fatal(err)
		}
		// Even a successful but late response cannot restore this page.
		return nil, false, nil
	})
	if got := standingRead(t, concurrent, standingRequest("")); len(got) != 0 {
		t.Fatal("withdrawn during read", got)
	}
}
