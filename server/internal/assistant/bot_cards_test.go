package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A card sent to the apps says whose chat asks, as the session's row does now: a card of an older Persona Link, which
// names no bot, and one from before the bot was renamed. A row that does not know the bot's id yet takes nothing from a
// card that does, and the card of any other session names no bot.
func TestCardNamesTheBotWhoseChatAsks(t *testing.T) {
	ft := newFleetTest(t)
	side := proto.Session{SessionID: "side", Agent: "claude", Cwd: "/w/bot", Status: proto.StatusIdle}
	side.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper"})
	early := proto.Session{SessionID: "early", Agent: "claude", Cwd: "/w/bot", Status: proto.StatusIdle}
	early.SetBot(&proto.BotRef{Name: "Helper"})
	ft.sessions("mac", side, early, proto.Session{SessionID: "plain", Agent: "claude", Cwd: "/w/app", Status: proto.StatusIdle})
	waitUntil(t, func() bool { _, ok := ft.s.nodeSession("mac", "plain"); return ok })
	for name, tc := range map[string]struct {
		session   string
		said, get *proto.BotRef
	}{
		"an older Link's card":      {"side", nil, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"renamed since":             {"side", &proto.BotRef{ID: "bot-1", Name: "Old"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"the row has no id yet":     {"early", &proto.BotRef{ID: "bot-1", Name: "Helper"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"nor has the card":          {"early", nil, &proto.BotRef{Name: "Helper"}},
		"a session that is no bots": {"plain", nil, nil},
	} {
		if got := ft.s.withTask(proto.Interaction{MachineID: "mac", SessionID: tc.session, Bot: tc.said}).Bot; !got.Equal(tc.get) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.get)
		}
	}
}
