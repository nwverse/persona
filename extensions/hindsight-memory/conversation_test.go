package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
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
	a.projects = []string{"work", "other"}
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
		if !a.trialAllows(documentRecord{Source: sourceRef{ID: ref}, Project: "other"}) {
			t.Fatal(ref)
		}
	}
	for _, ref := range []string{"project:other", "archive-digest", "remember-doc"} {
		if !a.trialAllows(documentRecord{Source: sourceRef{ID: ref}}) {
			t.Fatal(ref)
		}
	}
	digests := a.evidence["project:work"]
	a.evidence["project:work"] = []string{"inactive"}
	if summary.ContentHash = "timeline"; !a.trialAllows(summary) {
		t.Fatal("an unbound project lost its ordinary records")
	}
	a.evidence["project:work"] = digests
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

func TestConversationLostAcknowledgementRequiresPrivateGrant(t *testing.T) {
	_, e := newFake(t)
	p := receiptRequest{OperationID: "retain-missing", Project: "work", Reconcile: true, access: access{
		partition: fixturePartition("default"), Scopes: []scope{{Kind: "global", ID: "main"}}, Visibility: []string{"private"},
	}}
	if _, err := e.operationReceipt(t.Context(), p); err == nil {
		t.Fatal("trial disabled")
	}
	e.cfg.ConversationSources = "work=leader"
	r, err := e.operationReceipt(t.Context(), p)
	if err != nil || r.Status != "absent" || r.OperationID != p.OperationID {
		t.Fatal(r, err)
	}
	p.Visibility = []string{"shared"}
	if _, err := e.operationReceipt(t.Context(), p); err == nil {
		t.Fatal("shared access")
	}
	p.Visibility, p.Reconcile = []string{"private"}, false
	if _, err := e.operationReceipt(t.Context(), p); err == nil {
		t.Fatal("ordinary receipts must still reject missing operations")
	}
}

// Editing a summary leaves its last delivered version in recall until the new
// text has been read back. Withdrawing it hides it at once.
func TestSummaryStaysUntilItsReplacementIsDelivered(t *testing.T) {
	f, e := newFake(t)
	e.cfg.ConversationSources = "atlas=leader"
	req := fixtureRetain("default", "project:atlas", "atlas", "Synthetic gate code one", 1)
	req.Source.Segment = "summary"
	bank := retainComplete(t, e, req).BankID
	timeline := req
	timeline.OperationID, timeline.Source.Segment, timeline.Content = "timeline", "timeline", "Synthetic gate code history"
	retainComplete(t, e, timeline)
	a := fixtureAccess("default", "atlas")
	hash := func(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }
	current := func(text string) { a.evidence = map[string][]string{"project:atlas": {hash(text), "segment:summary"}} }
	expect := func(when string, want ...string) {
		t.Helper()
		var got []string
		for _, c := range recallFixture(t, e, a).Candidates {
			got = append(got, c.Text)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", when, got, want)
		}
	}
	// The provider keeps the old facts until it has extracted the new ones.
	submit := func(text string, revision uint64) (deliver func()) {
		t.Helper()
		f.mu.Lock()
		before := maps.Clone(f.banks[bank].units)
		f.pauseRetain = true
		f.mu.Unlock()
		req.OperationID, req.Content, req.Source.Revision, req.Async = fmt.Sprint("edit-", revision), text, revision, true
		if r, err := e.retain(t.Context(), req); err != nil || r.Status != "submitted" {
			t.Fatal(r, err)
		}
		f.mu.Lock()
		after := f.banks[bank].units
		f.banks[bank].units = before
		f.mu.Unlock()
		return func() {
			f.mu.Lock()
			f.banks[bank].units, f.pauseRetain = after, false
			f.mu.Unlock()
			r, err := e.operationReceipt(t.Context(), receiptRequest{access: access{partition: req.partition, Scopes: []scope{req.Scope}, Visibility: []string{req.Visibility}}, OperationID: req.OperationID})
			mustComplete(t, r, err)
		}
	}

	current(req.Content)
	expect("delivered", "Synthetic gate code one")
	current("Synthetic gate code two")
	expect("edited", "Synthetic gate code one")
	deliver := submit("Synthetic gate code two", 2)
	expect("submitted", "Synthetic gate code one")
	deliver()
	expect("replaced", "Synthetic gate code two")

	allowed := a.evidence
	a.evidence = map[string][]string{"project:atlas": nil}
	expect("no longer shared")
	a.evidence = allowed
	current("Synthetic gate code three")
	submit("Synthetic gate code three", 3)
	expect("submitted again", "Synthetic gate code two")
	raw, err := json.Marshal(ext.MemoryRetainParams{Contribution: contributionID, ContractVersion: 2, OwnerID: req.OwnerID, DatasetID: req.DatasetID, SpaceID: "main", Space: "main", Project: "atlas",
		Scope: ext.MemoryRetainScope(req.Scope), Visibility: "shared", OperationID: "withdraw", SourceRef: ext.MemoryRetainSourceRef(req.Source)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.handleMemory(t.Context(), "experimental_supersede", raw); err != nil {
		t.Fatal(err)
	}
	expect("withdrawn")
}
