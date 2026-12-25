package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestScopedMemoryRoundTrip(t *testing.T) {
	f, e := newFake(t)
	call := func(method string, params map[string]any) any {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		result, err := e.handleMemory(t.Context(), method, raw)
		if err != nil {
			t.Fatal(method, err)
		}
		return result
	}
	write := func(grant, space, id, topic, visibility string) {
		t.Helper()
		p := rpcParams(fixtureGlobalRetain(id, id, visibility))
		p["scope"], p["space_id"], p["topic"], p["context"] = grant, space, topic, "Planning"
		if r := call("retain", p).(receipt); r.Status != "complete" {
			t.Fatal(r)
		}
	}
	write("owner", "main", "private", "atlas", "assistant_only")
	write("worker", "", "shared", "atlas", "shared_with_workers")
	write("owner", "main", "other", "other", "shared_with_workers")
	write("space:red", "red", "space", "atlas", "shared_with_workers")
	write("guest:red", "guest-red", "guest", "atlas", "shared_with_workers")
	f.mu.Lock()
	context, banks := f.retainContext, len(f.banks)
	f.mu.Unlock()
	if context != "Planning" || banks != 3 {
		t.Fatal(context, banks)
	}
	read := func(grant, space, topic string, want ...string) {
		t.Helper()
		p := rpcParams(entriesV2Params(space, nil, "planning"))
		p["scope"], p["topic"], p["include_assistant_only"] = grant, topic, grant != "owner"
		if topic != "" {
			p["projects"] = []string{topic}
		}
		page := call("entries", p).(entriesAnswer)
		var got []string
		for _, entry := range page.Entries {
			if topic != "" && entry.Topic != topic || entry.OriginSpace != space {
				t.Fatal(entry)
			}
			got = append(got, entry.Text)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%q/%q got %v want %v", grant, topic, got, want)
		}
	}
	read("owner", "", "", "other", "private", "shared")
	read("worker", "", "", "other", "shared")
	read("space:red", "red", "atlas", "space")
	read("guest:red", "guest-red", "atlas", "guest")
	read("guest:blue", "guest-blue", "atlas")
	read("owner", "", "atlas", "private", "shared")
	read("worker", "", "atlas", "shared")
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.Contains(string(f.recallBodies[len(f.recallBodies)-1]["tag_groups"]), topicTag("atlas")) {
		t.Fatal("missing provider topic filter")
	}
}

func TestScopedMemoryLegacyTopics(t *testing.T) {
	_, e := newFake(t)
	for _, id := range []string{"project:atlas", "entity:projects:atlas", "kb-backfill:topics:atlas:part", "entity:topics:other"} {
		p := fixtureGlobalRetain(id, id, "shared_with_workers")
		retainComplete(t, e, p)
		if id == "project:atlas" {
			params := rpcParams(p)
			params["topic"] = "atlas"
			raw, _ := json.Marshal(params)
			if _, err := e.handleMemory(t.Context(), "retain", raw); err != nil {
				t.Fatal("legacy replay", err)
			}
		}
	}
	retainComplete(t, e, fixtureRetain("default", "old", "atlas", "old", 1))
	env := entriesV2Params("", nil, "planning")
	env.Scope, env.Topic = "worker", "atlas"
	page, err := e.answerEntries(t.Context(), env)
	if err != nil || len(page.Entries) != 4 {
		t.Fatal(page, err)
	}
	for _, entry := range page.Entries {
		if entry.Topic != "atlas" {
			t.Fatal(entry)
		}
	}
}

func TestScopedMemoryRejectsConflicts(t *testing.T) {
	f, e := newFake(t)
	for _, pair := range [][2]string{{"owner", "red"}, {"worker", "red"}, {"space:main", ""}, {"space:red", "blue"}, {"space:guest-red", ""}, {"guest:red", "guest-blue"}, {"guest:", ""}, {"unknown", ""}} {
		for _, method := range []string{"entries", "retain"} {
			p := rpcParams(entriesV2Params("", nil, "planning"))
			if method == "retain" {
				p = rpcParams(fixtureGlobalRetain("one", "test", "shared_with_workers"))
			}
			p["scope"], p["space_id"] = pair[0], pair[1]
			raw, _ := json.Marshal(p)
			if _, err := e.handleMemory(t.Context(), method, raw); err == nil {
				t.Fatal(method, pair)
			}
		}
	}
	p := rpcParams(fixtureGlobalRetain("one", "test", "assistant_only"))
	p["scope"] = "worker"
	raw, _ := json.Marshal(p)
	if _, err := e.handleMemory(t.Context(), "retain", raw); err == nil {
		t.Fatal("worker wrote private memory")
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
}

func TestScopedMemoryObservationParents(t *testing.T) {
	a := fixtureAccess("default", "atlas")
	a.topic = "atlas"
	b := bank{state: bankState{Documents: map[string]documentRecord{}}}
	facts := map[string]providerMemory{}
	obs := providerMemory{ID: "summary", Type: "observation", Text: "Combined facts"}
	for _, topic := range []string{"atlas", "other"} {
		d := documentRecord{Source: sourceRef{ID: topic, Revision: 1}, Scope: a.Scopes[0], Visibility: a.Visibility[0], Topic: topic}
		id := d.Source.documentID()
		b.state.Documents[id] = d
		facts[topic] = providerMemory{ID: topic, Type: "world", DocumentID: id, Metadata: d.metadata(), Tags: d.tags()}
		obs.SourceFacts = append(obs.SourceFacts, topic)
		obs.Tags = append(obs.Tags, d.tags()...)
	}
	if _, ok := b.candidate(a, obs, facts); ok {
		t.Fatal("mixed-topic observation passed")
	}
	a.topic = ""
	if c, ok := b.candidate(a, obs, facts); !ok || c.topic != "" {
		t.Fatal("unfiltered observation", c, ok)
	}
}

func TestScopedMemoryLegacyAndDisabled(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("private", "Planning", "assistant_only")
	retainComplete(t, e, p)
	env := entriesV2Params("", nil, "planning")
	env.SpaceID = "main"
	env.IncludeAssistantOnly = true
	page, err := e.answerEntries(t.Context(), env)
	if err != nil || len(page.Entries) != 1 {
		t.Fatal(page, err)
	}
	env.SpaceID = "blue"
	page, err = e.answerEntries(t.Context(), env)
	if err != nil || len(page.Entries) != 0 {
		t.Fatal("space_id widened", page, err)
	}
	env.Scope, env.SpaceID = "owner", "main"
	env.ContractVersion = 0
	if _, err = e.answerEntries(t.Context(), env); err == nil {
		t.Fatal("legacy grant widened")
	}
	env.ContractVersion = 2
	env.Topic, env.Projects = "other", []string{"atlas"}
	if _, err = e.answerEntries(t.Context(), env); err == nil {
		t.Fatal("conflicting topic")
	}
	env.Topic, env.Projects = "", nil
	calls := len(f.calls)
	e.cfg.Enabled = false
	if _, err = e.answerEntries(t.Context(), env); err == nil {
		t.Fatal("disabled read")
	}
	params := rpcParams(p)
	params["scope"] = "owner"
	raw, _ := json.Marshal(params)
	if _, err = e.handleMemory(t.Context(), "retain", raw); err == nil || len(f.calls) != calls {
		t.Fatal("disabled engine", err)
	}
}

func TestScopedMemoryMalformedGrant(t *testing.T) {
	f, e := newFake(t)
	p := rpcParams(entriesV2Params("", nil, "planning"))
	p["include_assistant_only"] = true
	for _, grant := range []any{nil, "", true, "unknown", map[string]string{"kind": "global", "id": "main"}} {
		p["scope"] = grant
		raw, _ := json.Marshal(p)
		if _, err := e.handleMemory(t.Context(), "entries", raw); err == nil {
			t.Fatal("invalid grant accepted", grant)
		}
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
	p["scope"] = "worker"
	raw, _ := json.Marshal(p)
	if _, err := e.handleMemory(t.Context(), "entries", raw); err != nil {
		t.Fatal(err)
	}
}
