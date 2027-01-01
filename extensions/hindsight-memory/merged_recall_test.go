package main

import "testing"

func TestSharedSearchReservesRerankingForFacts(t *testing.T) {
	f, e := newFake(t)
	seedReadDocs(t, f, e, []seedReadDoc{{project: "atlas", text: "Release decision"}})
	env := entriesV2Params("", nil, "decision")
	env.Scope, env.Visibility, env.AllSharedProjects = "worker", "shared", true
	if _, err := e.answerEntries(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	body := f.recallBodies[0]
	if string(body["types"]) != `["world","experience"]` || body["prefer_observations"] != nil || body["include"] != nil {
		t.Fatal("shared search spent its reranking budget on observations")
	}
}

func TestMergedRecallRequiresEveryParent(t *testing.T) {
	for _, name := range []string{"deleted", "revoked", "unauthorized", "project", "visibility", "truncated", "invalidated", "retired"} {
		t.Run(name, func(t *testing.T) {
			a := access{allTopics: true, separate: true, Visibility: []string{"shared"}}
			d := documentRecord{SourceScoped: true, Source: sourceRef{ID: "thread", Revision: 1}, Scope: scope{"project", "atlas"}, Project: "atlas", Visibility: "shared", Digest: "current"}
			b := bank{state: bankState{Documents: map[string]documentRecord{}}}
			m := providerMemory{ID: "merged", Type: "observation", Text: "Decision", SourceFacts: []string{"one", "two"}}
			facts := map[string]providerMemory{}
			add := func(id string, doc documentRecord) {
				doc.Source.Segment = id
				key := doc.Source.documentID()
				b.state.Documents[key] = doc
				facts[id] = providerMemory{ID: id, Type: "world", DocumentID: key, Tags: doc.tags(), Metadata: map[string]string{"persona_source_revision": "1", "persona_digest": doc.Digest}}
				m.Tags = append(m.Tags, doc.observationTags()...)
			}
			add("one", d)
			add("two", d)
			if c, ok := b.candidate(a, m, facts); !ok || len(c.Sources) != 2 {
				t.Fatal("complete authorized lineage rejected")
			}
			switch name {
			case "deleted":
				delete(b.state.Documents, facts["two"].DocumentID)
			case "revoked":
				d.Purged = true
				add("two", d)
			case "unauthorized":
				d.Categories = []string{"health"}
				add("two", d)
			case "project":
				d.Project = "beta"
				add("two", d)
			case "visibility":
				a.Visibility = append(a.Visibility, "private")
				d.Visibility = "private"
				add("two", d)
			case "truncated":
				delete(facts, "two")
			case "invalidated":
				f := facts["two"]
				f.State = "invalid"
				facts["two"] = f
			case "retired":
				d.Superseded = true
				add("two", d)
			}
			if _, ok := b.candidate(a, m, facts); ok {
				t.Fatal("accepted incomplete or unauthorized lineage")
			}
		})
	}
}
