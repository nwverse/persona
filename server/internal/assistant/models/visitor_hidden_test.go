package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func on(launcher string, fallbacks ...string) ModelRecord {
	r := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: LauncherProvider(launcher)}}
	if len(fallbacks) > 0 {
		var list []assistantwire.PurposeFallbackBinding
		for _, name := range fallbacks {
			list = append(list, assistantwire.PurposeFallbackBinding{Provider: LauncherProvider(name)})
		}
		r.Fallbacks = &list
	}
	return r
}

// hiding is a computer that has launchers, each hidden, with the owner's settings.
func hiding(t *testing.T, settings map[string]ModelRecord, launchers ...proto.Launcher) *Component {
	t.Helper()
	f, hidden := newFakeHub().withMachine(), []string{}
	f.zshrc = map[string][]proto.Launcher{"server": launchers}
	for _, l := range launchers {
		hidden = append(hidden, l.Name)
	}
	s := newTestService(t, f)
	for id, r := range settings {
		if err := s.PutSetting(t.Context(), ModelRecordKey(id), r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutSetting(t.Context(), LaunchersHiddenKey, hidden); err != nil {
		t.Fatal(err)
	}
	return s
}

func ownRuntime(name, source string) proto.Launcher {
	return proto.Launcher{Name: name, Source: source, Agent: name, Assistant: true}
}

// A visitor's start runs on a hidden launcher where the setting it is under does, the one that setting follows while it is
// empty included. Any other hidden one is refused, whatever launcher it is.
func TestAVisitorsStartRunsOnAHiddenLauncherOnlyWhereItsSettingDoes(t *testing.T) {
	conversations, agents := PurposeLarkxGuest, PurposeLarkxGuestAgent
	for _, c := range []struct {
		name     string
		settings map[string]ModelRecord
		start    string
		runs     []string
	}{
		{"set for conversations", map[string]ModelRecord{conversations: on("kiro")}, conversations, []string{"kiro"}},
		{"their fallbacks", map[string]ModelRecord{conversations: on("codex", "opencode", "kiro")}, conversations, []string{"codex", "opencode", "kiro"}},
		{"what conversations follow", map[string]ModelRecord{"assistant": on("opencode", "kiro")}, conversations, []string{"opencode", "kiro"}},
		{"not followed once set", map[string]ModelRecord{"assistant": on("opencode", "kiro"), conversations: on("codex")}, conversations, []string{"codex"}},
		{"set for Agents", map[string]ModelRecord{agents: on("kiro"), conversations: on("opencode")}, agents, []string{"kiro"}},
		{"what Agents follow", map[string]ModelRecord{"agent.new": on("codex"), conversations: on("opencode")}, agents, []string{"codex"}},
		{"nothing is set", nil, conversations, []string{"claude"}},
		{"no visitor's setting", map[string]ModelRecord{"assistant": on("kiro")}, "", nil},
	} {
		s := hiding(t, c.settings, proto.Launcher{Name: "claude", Source: "path", Agent: "claude"}, proto.Launcher{Name: "codex", Source: "path", Agent: "codex"}, ownRuntime("opencode", "opencode"), ownRuntime("kiro", "kiro"))
		runs := map[string]bool{}
		for _, name := range c.runs {
			runs[name] = true
		}
		for _, name := range []string{"claude", "codex", "opencode", "kiro"} {
			agent, _, own := s.VisitorStartLauncher(WithVisitorStart(t.Context(), c.start), "server", name, "", false, true, true, func(string) bool { return true })
			if (agent == name && !own) != runs[name] {
				t.Errorf("%s: %s runs as %q (its own id: %v), want it run: %v", c.name, name, agent, own, runs[name])
			}
		}
	}
}

// Hiding a launcher does not hide what it is: a computer that cannot hold a visitor's conversation, and the user's own
// OpenCode server, refuse one as they do when it is not hidden.
func TestAHiddenLauncherIsCheckedAsAShownOne(t *testing.T) {
	old := func(capability string) bool { return capability != nodeproto.VisitorOpencode }
	for _, c := range []struct {
		name, source, agent string
		announced           func(string) bool
	}{
		{"a computer that is too old", "opencode", "opencode", old},
		{"the user's own server", "opencode-4242", "", func(string) bool { return true }},
	} {
		s := hiding(t, map[string]ModelRecord{"assistant": on("opencode")}, ownRuntime("opencode", c.source))
		for _, hidden := range [][]string{{}, {"opencode"}} {
			if err := s.PutSetting(t.Context(), LaunchersHiddenKey, hidden); err != nil {
				t.Fatal(err)
			}
			if agent, _, own := s.VisitorStartLauncher(WithVisitorStart(t.Context(), PurposeLarkxGuest), "server", "opencode", "", false, true, true, c.announced); agent != c.agent || !own {
				t.Errorf("%s, hidden %v: runs as %q (its own id: %v)", c.name, hidden, agent, own)
			}
		}
	}
}

// A visitor's start moves on to a hidden fallback of its setting when the first launcher is not there. The owner's own
// conversations and Agents still pass over hidden ones.
func TestOnlyVisitorsMoveOnToAHiddenFallback(t *testing.T) {
	for id, want := range map[string]string{PurposeLarkxGuest: "kiro", PurposeLarkxGuestAgent: "kiro", "assistant": "codex", "agent.new": "codex"} {
		s := hiding(t, map[string]ModelRecord{id: on("codex", "kiro")}, ownRuntime("kiro", "kiro"))
		params := map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(t.Context(), id, params, false); err != nil {
			t.Fatal(err)
		}
		if params["launcher"] != want {
			t.Errorf("%s runs on %v, want %s", id, params["launcher"], want)
		}
	}
}
