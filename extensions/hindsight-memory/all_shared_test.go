package main

import (
	"encoding/json"
	"testing"
)

func TestWorkerAllSharedProjectsRPC(t *testing.T) {
	f, e := newFake(t)
	seedReadDocs(t, f, e, []seedReadDoc{{project: "atlas", text: "Atlas browser gate"}, {project: "beta", text: "Beta browser gate"}, {project: "personal", text: "Private browser gate", visibility: "private"}, {project: "restricted", text: "Restricted browser gate", categories: []string{"health"}}})
	env := entriesV2Params("", nil, "browser gate")
	env.Scope, env.Visibility = "worker", "shared"
	env.AllSharedProjects = true
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.handleMemory(t.Context(), "entries", raw)
	if err != nil {
		t.Fatal(err)
	}
	page := result.(entriesAnswer)
	if !page.AllSharedProjects || len(page.labels) != 2 || len(page.Entries) != 2 {
		t.Fatalf("shared project hits=%d want 2", len(page.Entries))
	}
	for _, v := range page.labels {
		if v.Visibility != "shared" || (v.Project != "atlas" && v.Project != "beta") {
			t.Fatal(v)
		}
	}
}

func TestSharedProjectGrantBoundaries(t *testing.T) {
	_, e := newFake(t)
	base := entriesV2Params("", nil, "gate")
	base.Visibility, base.Scope, base.AllSharedProjects = "shared", "worker", true
	for name, change := range map[string]func(*entriesEnvelope){
		"v1":        func(p *entriesEnvelope) { p.ContractVersion = 0 },
		"owner":     func(p *entriesEnvelope) { p.Scope = "owner" },
		"assistant": func(p *entriesEnvelope) { p.IncludeAssistantOnly = true },
		"guest":     func(p *entriesEnvelope) { p.Scope = "guest:example" },
		"space":     func(p *entriesEnvelope) { p.Space = "other" },
		"space_id":  func(p *entriesEnvelope) { p.SpaceID = "other" },
		"private":   func(p *entriesEnvelope) { p.Visibility = "private" },
		"missing":   func(p *entriesEnvelope) { p.Visibility = "" },
		"project":   func(p *entriesEnvelope) { p.Project = "beta" },
		"projects":  func(p *entriesEnvelope) { p.Projects = []string{"beta"} },
		"topic":     func(p *entriesEnvelope) { p.Topic = "beta" },
	} {
		t.Run(name, func(t *testing.T) {
			p := base
			change(&p)
			if _, err := e.answerEntries(t.Context(), p); err == nil {
				t.Fatal("grant accepted")
			}
		})
	}
	a, err := e.entriesAccess(base)
	if err != nil || a.permits(scope{"personal", "home"}, "shared") || a.permits(scope{"direction", "beta"}, "shared") || a.permits(scope{"project", "beta"}, "private") {
		t.Fatal(a, err)
	}
	for _, d := range []documentRecord{{Purged: true}, {Uncommitted: true}, {Superseded: true}, {Categories: []string{"health"}}} {
		d.Scope = scope{"project", "beta"}
		d.Visibility = "shared"
		if a.allowsDocument(d) {
			t.Fatal(d)
		}
	}
}

func TestSharedProjectCursorIsolation(t *testing.T) {
	_, e := newFake(t)
	for _, name := range []string{"first", "second"} {
		retainComplete(t, e, fixtureGlobalRetain(name, "Global "+name, "shared_with_workers"))
	}
	env := entriesV2Params("", nil, "global")
	env.Scope, env.Visibility, env.AllSharedProjects, env.Limit = "worker", "shared", true, 1
	page, err := e.answerEntries(t.Context(), env)
	if err != nil || !page.HasMore || !page.AllSharedProjects || page.After == "" {
		t.Fatal(page, err)
	}
	env.After = page.After
	next, err := e.answerEntries(t.Context(), env)
	if err != nil || !next.AllSharedProjects || len(next.Entries) != 1 {
		t.Fatal(next, err)
	}
	// Both reads would see the same global facts. Only the grant changed.
	env.AllSharedProjects = false
	if _, err := e.answerEntries(t.Context(), env); err == nil {
		t.Fatal("reused a cross-project cursor without the grant")
	}
}
