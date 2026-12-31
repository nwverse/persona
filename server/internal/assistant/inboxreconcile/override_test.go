package inboxreconcile_test

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
)

func TestOwnerOverrideRetainsHardGuardsAndMarksOnlyExceptions(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	req, err := inboxreconcile.ParseAndValidateRequest([]byte(`{"item_id":"item","version":"v1","reason":"resolved","evidence_ref":"case-1","resolved_at":"2026-12-20T12:00:00Z"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	var missing inboxreconcile.ItemSnapshot
	if err := inboxreconcile.EvaluateDoneGuard(req, missing.WithOwnerOverride(true)); !errors.Is(err, inboxreconcile.ErrNotFound) {
		t.Fatal(err)
	}
	closed := inboxreconcile.NewItemSnapshot(false, false, false, false, false, "v1", now, "user")
	if err := inboxreconcile.EvaluateDoneGuard(req, closed.WithOwnerOverride(true)); !errors.Is(err, inboxreconcile.ErrAlreadyDone) {
		t.Fatal(err)
	}
	open := inboxreconcile.NewItemSnapshot(true, false, false, false, false, "v1", now, "").WithOwnerOverride(true)
	if err := inboxreconcile.EvaluateDoneGuard(req, open); err != nil || open.DoneDetail("normal") != "normal" {
		t.Fatalf("ordinary closure: %v, %q", err, open.DoneDetail("normal"))
	}
	if err := inboxreconcile.EvaluateDoneGuard(req, open.WithWorkflow(true, true, true)); err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("in-flight work: %v", err)
	}
	pending := open.WithWorkflow(false, true, true)
	long := strings.Repeat("x", 600)
	if detail := pending.DoneDetail(long); !strings.HasPrefix(detail, "override=true · ") || utf8.RuneCountInString(detail) > 600 {
		t.Fatalf("audit: %q", detail)
	}
	if pending.WithOwnerOverride(false).DoneDetail(long) != long {
		t.Fatal("changed the default audit")
	}

	// An owed external reply no longer blocks closure: the guard passes and the audit carries a reminder.
	owed := open.WithReply(true, "dm", "lark", "action", false, false, false, false, "")
	if err := inboxreconcile.EvaluateDoneGuard(req, owed); err != nil {
		t.Fatalf("owed reply should be a reminder, not a refusal: %v", err)
	}
	if !inboxreconcile.OwesExternalReply(owed) {
		t.Fatal("OwesExternalReply = false for an unanswered human DM")
	}
	if detail := owed.DoneDetail("resolved"); !strings.Contains(detail, "reply_owed=true") {
		t.Fatalf("audit detail %q missing reply reminder", detail)
	}
}
