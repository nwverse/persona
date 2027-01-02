package source

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func testIdentities(t *testing.T, known []string) supervisionstore.Identities {
	t.Helper()
	ids, err := supervisionstore.Open(nil, "main", "", nil).Identities(context.Background(), known)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// A bound direction id is fixed-first: after x hands dir-x to y, the stored "dir-x" still leads y and is not
// re-resolved to whatever x leads now.
func TestResolveLeadFixedFirstAndUnknown(t *testing.T) {
	ids := testIdentities(t, []string{"dir-x", "lead-y"})
	target := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-x"}
	if lead, ok := ResolveLead(ids, target, "", ""); !ok || lead != "dir-x" {
		t.Fatalf("lead = %q %v, want dir-x (no takeover in this known list)", lead, ok)
	}
	// Unknown id resolves to no lead, so the caller keeps the main/feed fallback without an error.
	if _, ok := ResolveLead(ids, w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "missing"}, "", ""); ok {
		t.Fatal("unknown direction must not resolve a lead")
	}
}

func TestRelayFromByTargetKind(t *testing.T) {
	todo := w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_1"}
	if got := RelayFrom(todo, "lead-y"); got != "todo_1" {
		t.Fatalf("todo relay from = %q, want todo id", got)
	}
	direction := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-x"}
	if got := RelayFrom(direction, "lead-y"); got != "lead-y" {
		t.Fatalf("direction relay from = %q, want lead session", got)
	}
}

func TestActivityConversationKeepsTriedSession(t *testing.T) {
	target := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-x"}
	if got := ActivityConversation(target, "", false, true, "lead-y", "main", "lead-z"); got != "lead-y" {
		t.Fatalf("tried activity conversation = %q, want original session lead-y", got)
	}
	if got := ActivityConversation(target, "", false, false, "", "main", "lead-z"); got != "lead-z" {
		t.Fatalf("current-lead activity conversation = %q, want lead-z", got)
	}
	if got := ActivityConversation(target, "", false, false, "", "main", ""); got != "main" {
		t.Fatalf("fallback activity conversation = %q, want main", got)
	}
	todo := w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_1"}
	if got := ActivityConversation(todo, "origin", false, false, "", "main", ""); got != "origin" {
		t.Fatalf("todo origin conversation = %q", got)
	}
}
