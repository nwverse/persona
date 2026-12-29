package main

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestConversationTrialRecallAndRollback(t *testing.T) {
	id := ext.ExperimentalConversationSource("work", "leader")
	a := access{partition: partition{SpaceID: "main"}, Visibility: []string{"private", "shared"}}
	dialog := documentRecord{Project: "work", Source: sourceRef{ID: id}, Visibility: "private"}
	summary := documentRecord{Source: sourceRef{ID: "project:work"}, ContentHash: "current"}
	if a.trialAllows(dialog) || !a.trialAllows(summary) {
		t.Fatal("default")
	}
	a.trial = ext.ExperimentalConversationSources("work=leader")
	a.projects = []string{"work"}
	a.evidence = map[string][]string{id: {"work"}, "project:work": {"current", "new-choice"}}
	if !a.trialAllows(dialog) || !a.trialAllows(summary) {
		t.Fatal("missing private source or current summary")
	}
	for _, hash := range []string{"timeline", "old-choice", "old-summary"} {
		summary.ContentHash = hash
		if a.trialAllows(summary) {
			t.Fatal(hash)
		}
	}
	for _, ref := range []string{"chat:a", "person:b", "topic:c", "entity:people:d"} {
		if a.trialAllows(documentRecord{Source: sourceRef{ID: ref}}) {
			t.Fatal(ref)
		}
	}
	for _, ref := range []string{"project:other", "archive-digest", "remember-doc"} {
		if !a.trialAllows(documentRecord{Source: sourceRef{ID: ref}}) {
			t.Fatal(ref)
		}
	}
	a.Visibility = []string{"shared"}
	if a.trialAllows(dialog) {
		t.Fatal("worker")
	}
	a.Visibility = []string{"private", "shared"}
	delete(a.evidence, id)
	if a.trialAllows(dialog) {
		t.Fatal("revoked binding")
	}
	a.trial = nil
	if a.trialAllows(dialog) || !a.trialAllows(summary) {
		t.Fatal("rollback")
	}
}

func TestConversationStrategyRequiresPrivateGrant(t *testing.T) {
	p := retainRequest{partition: partition{SpaceID: "main"}, Visibility: "private", Project: "work", Source: sourceRef{ID: ext.ExperimentalConversationSource("work", "leader")}}
	if !conversationStrategy(p, "work=leader") || conversationStrategy(p, "") || conversationStrategy(p, "other=leader") {
		t.Fatal("selection")
	}
	p.Categories = []string{"health"}
	if conversationStrategy(p, "work=leader") {
		t.Fatal("sensitive")
	}
	p.Categories, p.Visibility = nil, "shared"
	if conversationStrategy(p, "work=leader") {
		t.Fatal("worker visibility")
	}
}
