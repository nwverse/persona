package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A visitor's start finds a hidden launcher only under the setting that names it, first or as a fallback.
func TestAVisitorsStartFindsAHiddenLauncherUnderItsOwnSetting(t *testing.T) {
	first := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.kiro"}}
	fallback := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.codex"},
		Fallbacks: &[]assistantwire.PurposeFallbackBinding{{Provider: "launcher.agy"}, {Provider: "launcher.kiro"}}}
	other := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.codex"}}
	for _, c := range []struct {
		name, set, start string
		record           ModelRecord
		found            bool
	}{
		{"set for conversations", PurposeLarkxGuest, PurposeLarkxGuest, first, true},
		{"their fallback", PurposeLarkxGuest, PurposeLarkxGuest, fallback, true},
		{"set for their Agents", PurposeLarkxGuestAgent, PurposeLarkxGuestAgent, first, true},
		{"another is set", PurposeLarkxGuest, PurposeLarkxGuest, other, false},
		{"an Agent on the conversations' one", PurposeLarkxGuest, PurposeLarkxGuestAgent, first, false},
		{"a conversation on the Agents' one", PurposeLarkxGuestAgent, PurposeLarkxGuest, first, false},
		{"no visitor's start", PurposeLarkxGuest, "", first, false},
	} {
		f := newFakeHub().withMachine()
		f.zshrc = map[string][]proto.Launcher{"server": {{Name: "kiro", Source: "kiro", Agent: "kiro", Assistant: true}}}
		s := newTestService(t, f)
		for key, v := range map[string]any{LaunchersHiddenKey: []string{"kiro"}, ModelRecordKey(c.set): c.record} {
			if err := s.PutSetting(t.Context(), key, v); err != nil {
				t.Fatal(err)
			}
		}
		agent, _, own := s.VisitorStartLauncher(WithVisitorStart(t.Context(), c.start), "server", "kiro", "", false, true, true, func(string) bool { return true })
		if (agent == "kiro" && !own) != c.found {
			t.Errorf("%s: runs as %q (its own id: %v), want it found: %v", c.name, agent, own, c.found)
		}
	}
}
