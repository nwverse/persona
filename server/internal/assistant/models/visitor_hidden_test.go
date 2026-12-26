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
		{"a fallback that names none", map[string]ModelRecord{conversations: on("kiro", "")}, conversations, []string{"kiro"}},
		{"one of what conversations follow", map[string]ModelRecord{"assistant": on("opencode", "", "kiro")}, conversations, []string{"opencode", "kiro"}},
		{"one of the Agents' setting", map[string]ModelRecord{agents: on("kiro", "")}, agents, []string{"kiro"}},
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

// OpenCode runs a visitor's conversation where it is Persona's own on a computer that can hold one, hidden or not. The user's
// own server, and one that the computer's list does not tell what it is, are refused, and so is every other one while the
// list cannot be read, as something to ask again.
func TestAVisitorsOpenCodeIsToldByItsSource(t *testing.T) {
	able, old := func(string) bool { return true }, func(capability string) bool { return capability != nodeproto.VisitorOpencode }
	listed := func(source string) []proto.Launcher { return []proto.Launcher{ownRuntime("opencode", source)} }
	for _, c := range []struct {
		name      string
		launchers []proto.Launcher // nil: the list cannot be read
		announced func(string) bool
		agent     string
		runs      bool
	}{
		{"Persona's own", listed("opencode"), able, "opencode", true},
		{"a computer that is too old", listed("opencode"), old, "opencode", false},
		{"the user's own server", listed("opencode-4242"), able, "", false},
		{"the user's own server on an old computer", listed("opencode-4242"), old, "", false},
		{"a script of that name", listed("path"), able, "", false},
		{"an alias of that name on an old computer", listed("zshrc"), old, "", false},
		{"no source", listed(""), able, "", false},
		{"not in the list", []proto.Launcher{ownRuntime("kiro", "kiro")}, able, "", false},
		{"a list that cannot be read", nil, able, UnreadLauncher, false},
		{"a list that cannot be read, on an old computer", nil, old, UnreadLauncher, false},
	} {
		for _, hidden := range [][]string{{}, {"opencode"}} {
			s := hiding(t, map[string]ModelRecord{"assistant": on("opencode")}, c.launchers...)
			if err := s.PutSetting(t.Context(), LaunchersHiddenKey, hidden); err != nil {
				t.Fatal(err)
			}
			if c.launchers == nil {
				s.host.(*serviceHost).zshrc = nil
			}
			agent, _, own := s.VisitorStartLauncher(WithVisitorStart(t.Context(), PurposeLarkxGuest), "server", "opencode", "", false, true, true, c.announced)
			if agent != c.agent || own == c.runs {
				t.Errorf("%s, hidden %v: runs as %q (its own id: %v), want %q, run: %v", c.name, hidden, agent, own, c.agent, c.runs)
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
