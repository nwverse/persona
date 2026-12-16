package inboxcontext

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func msg(id, sender, text, replyTo string, mine bool) SettleMessage {
	return NewSettleMessage(id, strings.TrimPrefix(id, "m"), "", sender, text, replyTo, "", mine)
}

func namesLex(text string) bool { return strings.Contains(strings.ToLower(text), "lex") }

// The recheck asks the model only when a later message concerns the owner: in a group a reply to the event, a message
// of whoever wrote it, the owner's own, a reply in a chain under the event or under the owner's message, or one naming
// the owner; in a direct chat any message; with others (no grouping model reads the group) any message. The group's
// own talk asks nothing.
func TestSettleConcernsOwner(t *testing.T) {
	event := msg("m100", "Asker", "@Alex Example can you deploy?", "", false)
	cases := []struct {
		name          string
		group, others bool
		seen          string
		later         []SettleMessage
		want          bool
	}{
		{"group chatter", true, false, "", []SettleMessage{msg("m101", "Bob", "lunch at noon?", "", false)}, false},
		{"a reply to the event", true, false, "", []SettleMessage{msg("m101", "Bob", "I can take it", "m100", false)}, true},
		{"the event's writer follows up", true, false, "", []SettleMessage{msg("m101", "Asker", "never mind, done", "", false)}, true},
		{"the owner's own message", true, false, "", []SettleMessage{msg("m101", "Me", "on it", "", true)}, true},
		{"a message naming an alias", true, false, "", []SettleMessage{msg("m101", "Bob", "Lex is out today", "", false)}, true},
		{"a direct chat's message", false, false, "", []SettleMessage{msg("m101", "Bob", "ok", "", false)}, true},
		// H5: a reply to a reply the model already saw is still in the event's exchange.
		{"a chained reply after what the model saw", true, false, "101", []SettleMessage{
			msg("m101", "Bob", "I can help check", "m100", false),
			msg("m102", "Carol", "Already deployed and verified, all done", "m101", false),
		}, true},
		{"a reply to the owner's earlier message", true, false, "", []SettleMessage{
			msg("m099", "Me", "I will do it after lunch", "", true),
			msg("m101", "Carol", "thanks, no rush", "m099", false),
		}, true},
		// H5: when no grouping model reads the group, a third party closing the event unquoted is asked about.
		{"a third party closes it, no grouping model", true, true, "", []SettleMessage{msg("m101", "Dana", "already deployed, no need", "", false)}, true},
		{"a third party closes it, the grouping model reads it", true, false, "", []SettleMessage{msg("m101", "Dana", "already deployed, no need", "", false)}, false},
		{"only what the model saw", true, true, "101", []SettleMessage{msg("m101", "Dana", "ok", "", false)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs := append([]SettleMessage{event}, tc.later...)
			if got := SettleConcernsOwner("m100", "(id=m100)", "100", "", "", tc.seen, tc.group, tc.others, msgs, namesLex); got != tc.want {
				t.Fatalf("SettleConcernsOwner = %v, want %v", got, tc.want)
			}
		})
	}
}

// AddressesOwner reads the Lark plugin's notes: a reply to or in the topic of the owner's own message, and the
// sender's "@ me" note, among the lines new since the last sort only.
func TestAddressesOwner(t *testing.T) {
	ctx := "飞书群「Team」里的一件事：\n" +
		"[12-14 09:00] Alice：can someone look (id=om_1)\n" +
		"[12-14 09:01] 我：I will take the rollout (id=om_2, 回复 om_1)\n" +
		"[12-14 09:02] Bob：lunch? (id=om_3)\n"
	for fresh, want := range map[string]bool{
		"[12-14 09:03] Carol：done on my side (id=om_4, 回复 om_2)":       true,
		"[12-14 09:03] Carol：following up (id=om_4, 回复 om_3, 话题 om_2)": true,
		"[12-14 09:03] Carol（@了我）：hi (id=om_4)":                        true,
		"[12-14 09:03] Carol：replying to Alice (id=om_4, 回复 om_1)":     false,
		"[12-14 09:03] Carol：plain chatter (id=om_4)":                  false,
		"": false,
	} {
		if got := AddressesOwner(ctx, fresh); got != want {
			t.Errorf("AddressesOwner(%q) = %v, want %v", fresh, got, want)
		}
	}
	if !AddressesOwner("我（10-30 07:58）：在吗 (id=a1)\n", "张三：回你 (id=a2, 回复 a1)") {
		t.Error("the older owner-line form was not read")
	}
}

func TestKnownReadErrorAndToolUnsupported(t *testing.T) {
	if KnownReadError(assistantwire.ReadTimeout) != assistantwire.ReadTimeout || KnownReadError("brand_new") != assistantwire.ReadFailed {
		t.Fatal("KnownReadError")
	}
	if SettleToolUnsupported(nil) || !SettleToolUnsupported(errors.New("lark does not relate batches")) || SettleToolUnsupported(errors.New("timeout")) {
		t.Fatal("SettleToolUnsupported")
	}
}
