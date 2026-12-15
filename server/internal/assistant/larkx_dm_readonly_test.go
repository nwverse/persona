//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
)

// A private-DM guest on the read-only tier may call exactly its persisted allowlist: the curated hub reads pass
// guestRefuses, while every write/execute/outbound/mail/settings/secret tool is refused even if the model names it.
func TestLarkxDMReadOnlyTierGuestRefusesNonAllowlistedTools(t *testing.T) {
	_, s, _ := guestService(t)
	ctx := context.Background()
	const machine, session, key = "server", "sess_larkx_ro", "u1/oc1"
	tools := larkxdm.StartToolNames(true, nil)
	if err := s.guestSetLarkxDM(ctx, machine, session, key, tools); err != nil {
		t.Fatal(err)
	}
	for _, allowed := range append([]string{larkxdm.ReplyTool}, larkxdm.ReadOnlyToolNames...) {
		if res, refused := s.guestRefuses(ctx, machine, session, allowed, true); refused {
			t.Fatalf("allowlisted %q must pass: %+v", allowed, res)
		}
	}
	for _, denied := range []string{
		"kb_update", "todo_create", "todo_update", "todo_complete", "todo_delete",
		"task_create", "task_update", "task_complete", "agent_send", "agent_start",
		"message_send", "mail_send", "inbox_post", "persona_settings", "secret_run",
		"skill_import", "interaction_answer", "Bash", "Write", "Edit",
		"workspace_code_read", // not granted on a read-only-only turn
	} {
		if res, refused := s.guestRefuses(ctx, machine, session, denied, true); !refused || !res.IsError {
			t.Fatalf("non-allowlisted %q must be refused: refused=%v res=%+v", denied, refused, res)
		}
	}
}

// The reply-only legacy tier stays restricted to its single tool even when the read-only catalog exists.
func TestLarkxDMLegacyTierKeepsReplyOnly(t *testing.T) {
	_, s, _ := guestService(t)
	ctx := context.Background()
	const machine, session, key = "server", "sess_larkx_plain", "u2/oc2"
	if err := s.guestSetLarkxDM(ctx, machine, session, key, []string{larkxdm.ReplyTool}); err != nil {
		t.Fatal(err)
	}
	if _, refused := s.guestRefuses(ctx, machine, session, "kb_search", true); !refused {
		t.Fatal("kb_search must be refused for a reply-only larkx DM guest")
	}
	if _, refused := s.guestRefuses(ctx, machine, session, larkxdm.ReplyTool, true); refused {
		t.Fatal("the reply tool must pass")
	}
}
