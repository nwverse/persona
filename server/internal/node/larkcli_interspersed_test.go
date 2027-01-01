package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Pure white-box parsing and route-encoding tests live in internal/node/larkgate/larkcli_interspersed_test.go.
// The two tests below exercise the *Node approval flow end to end.

// TestBotSendCardNeverNamesARouteAlwaysKey locks the actor-reuse hardening: the session Always key is route-only
// (LarkPattern drops --as), so even the documented --as bot send must not be remembered as an Always key that a
// later --as user call of the same shortcut could replay. The bot shortcut still auto-approves in Full access.
func TestBotSendCardNeverNamesARouteAlwaysKey(t *testing.T) {
	needsLarkGate(t)
	n, fh, _, work := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{}, proto.ModeDefault, false)
	res := autoApproveCheck(t, n, work, `lark-cli im +messages-send --as bot --chat-id oc_1 --text hi --json`)
	cards := fh.interactions()
	if len(cards) != 1 || res.Decision() == "allow" {
		t.Fatalf("default-mode bot send: decision=%q cards=%d, want one card", res.Decision(), len(cards))
	}
	for _, card := range cards {
		if len(card.AlwaysKeys) != 0 || len(card.FamilyKeys) != 0 {
			t.Fatalf("bot send card must not offer a reusable route/family key: always=%v family=%v", card.AlwaysKeys, card.FamilyKeys)
		}
	}
}

// TestFullAccessInterspersedAndEncodedSendsStillConfirm is the end-to-end red line for C1/H1: every obfuscated
// owner-send spelling raises exactly one card and offers no persistent key in Full access.
func TestFullAccessInterspersedAndEncodedSendsStillConfirm(t *testing.T) {
	needsLarkGate(t)
	cases := []string{
		`lark-cli im --as user +messages-send --chat-id oc_1 --text hi`,
		`lark-cli im messages --as user send --chat-id oc_1`,
		`lark-cli mail --as user user_mailboxes messages send`,
		`lark-cli drive --as user files comments create`,
		// Real lark-cli 1.0.100 comment/reply/share/urgent spellings (review #28424).
		`lark-cli drive +add-comment --doc d1 --content hi`,
		`lark-cli drive +add-reply --comment c1 --content hi`,
		`lark-cli drive file.comments create_v2 --file-token f1`,
		`lark-cli okr +comment-create --cycle c1 --content hi`,
		`lark-cli task +comment --task t1 --content hi`,
		`lark-cli mail +share-to-chat --message-id m1 --chat-id oc_1`,
		`lark-cli im messages urgent_app --message-id om_1`,
		`lark-cli apps +chat --app a1 --message hi`,
		`ol POST /conversations/c1/%6dessages '{"text":"hi"}'`,
		`ol POST /conversations/c1/%4dessages '{"text":"hi"}'`,
		`ol POST /docx/../conversations/c1/messages '{"text":"hi"}'`,
	}
	for _, cmd := range cases {
		t.Run(cmd, func(t *testing.T) {
			n, fh, _, work := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{}, proto.ModeBypass, false)
			res := autoApproveCheck(t, n, work, cmd)
			cards := fh.interactions()
			if len(cards) != 1 || res.Decision() == "allow" {
				t.Fatalf("decision=%q cards=%d, want one confirmation card", res.Decision(), len(cards))
			}
			for _, card := range cards {
				if len(card.AlwaysKeys) != 0 || len(card.FamilyKeys) != 0 {
					t.Fatalf("obfuscated send card must offer no persistent key: always=%v family=%v", card.AlwaysKeys, card.FamilyKeys)
				}
			}
		})
	}
}
