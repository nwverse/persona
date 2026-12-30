package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func standingRequest(project string) entriesEnvelope {
	env := entriesV2Params("", nil, "")
	env.ExperimentalEvidence = originals{"global": {""}, "project:alpha": {"alpha", "decision"}, "project:beta": {"beta", "decision"}, ext.ExperimentalConversationSource("alpha", "alpha"): {"alpha"}, ext.ExperimentalConversationSource("beta", "beta"): {"beta"}, "remember-private": {""}}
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
	rule := fixtureGlobalRetain("legacy-md:rule", "Keep receipts", "assistant_only")
	bankID := retainComplete(t, e, rule).BankID
	for i := range 36 {
		retainComplete(t, e, fixtureGlobalRetain(fmt.Sprintf("legacy-md:rule%d", i), "Another rule", "assistant_only"))
	}
	e.cfg.ConversationSources = "alpha=alpha,beta=beta,personal=personal"
	for _, project := range []string{"alpha", "beta", "personal"} {
		req := fixtureGlobalRetain(ext.ExperimentalConversationSource(project, project), "In review", "private")
		req.Project = project
		retainComplete(t, e, req)
	}
	private := fixtureGlobalRetain("remember-private", "Private", "private")
	retainComplete(t, e, private)
	retainComplete(t, e, fixtureRetain("default", "project:alpha", "alpha", "Summary", 1))
	env := standingRequest("alpha")
	step := func() {
		t.Helper()
		if _, err := e.advancePages(t.Context(), env); err != nil {
			t.Fatal(err)
		}
	}
	start := len(f.calls)
	if _, err := e.advancePages(t.Context(), env); err == nil {
		t.Fatal("off accepted write")
	}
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
		if m.MaxTokens != map[string]int{"Standing rules": 8192, "Project status": 4096}[m.Name] || len(m.Tags) != 2 || !m.Trigger.Chunks || m.Trigger.Auto || m.Trigger.Budget != "low" || m.Trigger.Mode != "delta" {
			t.Fatal(m)
		}
	}
	start = len(f.calls)
	step()
	if len(f.calls) != start {
		t.Fatal("unchanged page refreshed")
	}
	rows := standingRead(t, e, standingRequest("alpha"))
	if len(rows) != 2 || rows[0].ID != (scope{"global", "main"}).pageID() || rows[1].ID != (scope{"project", "alpha"}).pageID() || rows[1].Text != "Synthetic model" || !rows[1].Standing {
		t.Fatal(rows)
	}
	for _, call := range f.calls[start:] {
		if !strings.HasPrefix(call, "GET ") || !strings.Contains(call, "/mental-models/") {
			t.Fatal(call)
		}
	}
	if rows := standingRead(t, e, standingRequest("personal")); len(rows) != 1 || rows[0].ID != (scope{"global", "main"}).pageID() {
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
	b, err := e.openBank(t.Context(), rule.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, d := range b.state.Documents {
		counts[d.Original]++
		if d.Original != "" && !hasTags(bank.docs[d.Source.documentID()].Tags, []string{d.Original}) {
			t.Fatal("missing provider tag")
		}
	}
	if counts[scope{"global", "main"}.originalTag()] != 38 || counts[scope{"project", "alpha"}.originalTag()] != 1 || counts[""] != 2 {
		t.Fatal(counts)
	}
	m := b.state.Models[old.ID]
	m.Page.Attempt = 0
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b.close()
	step()
	if len(standingRead(t, e, standingRequest(""))) != 0 {
		t.Fatal("refreshing page exposed")
	}
	old.Content = strings.Repeat("New rule. ", 2200)
	bank.models[old.ID] = old
	step()
	if got := standingRead(t, e, standingRequest("")); len(got) != 1 || got[0].Text != old.Content {
		t.Fatal("lost long page")
	}
	withdrawn := standingRequest("")
	delete(withdrawn.ExperimentalEvidence, private.Source.ID)
	if len(standingRead(t, e, withdrawn)) != 0 {
		t.Fatal("grant revoked")
	}
	if _, err := e.advancePages(t.Context(), withdrawn); err != nil {
		t.Fatal(err)
	}
	if hasTags(bank.docs[private.Source.documentID()].Tags, old.Tags) || len(standingRead(t, e, withdrawn)) != 0 {
		t.Fatal("old page after tag removal")
	}
}

func TestStandingPageBudgetAndFailure(t *testing.T) {
	f, e := newFake(t)
	e.cfg.StandingPages = true
	req := fixtureGlobalRetain("legacy-md:policy", "Keep receipts", "shared")
	retainComplete(t, e, req)
	b, err := e.openBank(t.Context(), req.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-25 * time.Hour)
	for range 24 {
		b.state.PageCharges = append(b.state.PageCharges, time.Now().Unix())
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b.close()
	if _, err := e.advancePages(t.Context(), standingRequest("")); err != nil || len(f.banks[b.id].models) != 0 {
		t.Fatal("daily cap bypassed", err)
	}
	b, err = e.openBank(t.Context(), req.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := range b.state.PageCharges {
		b.state.PageCharges[i] = now.Unix()
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b.close()
	for range 2 {
		if _, err := e.advancePages(t.Context(), standingRequest("")); err != nil {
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
