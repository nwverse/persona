package botguard_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
)

func TestTopicsCommandText(t *testing.T) {
	bot := []botcard.Mention{{Key: "@_user_1", Name: "Persona"}}
	for _, c := range []struct {
		text     string
		on, isIt bool
	}{
		{"/topics", true, true}, {"/Topics on", true, true}, {"  /topics off ", false, true}, {"／topics", true, true},
		{"/话题群", true, true}, {"/话题群 关", false, true}, {"@_user_1 /topics", true, true}, {"@Persona /topics off", false, true},
		{"/topics now", false, false}, {"/topics off now", false, false}, {"/topicsoff", false, false}, {"topics", false, false},
		{"@_user_1 请 /topics", false, false}, {"/new", false, false}, {"", false, false},
	} {
		cmd, _, isIt := botguard.ParseTopicsCommand(c.text, bot)
		if on := cmd == "on" || cmd == "home"; on != c.on || isIt != c.isIt { // "home" is on too
			t.Errorf("topicsCmd(%q) on = %v, %v; want %v, %v", c.text, on, isIt, c.on, c.isIt)
		}
	}
}
