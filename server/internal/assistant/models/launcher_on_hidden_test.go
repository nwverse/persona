package models

import (
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// Hiding a launcher takes it out of the pickers and nothing more (#4659): whatever a computer lists and whatever is
// hidden, it has the launchers it lists, and claude (#41754).
func TestLauncherOnIsTheSameHiddenOrNot(t *testing.T) {
	names := []string{"claude", "codex", "gateway", "agy", "agy@work"}
	rapid.Check(t, func(rt *rapid.T) {
		listed := rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[string]).Draw(rt, "listed")
		hidden := rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[string]).Draw(rt, "hidden")
		f := newFakeHub().withMachine()
		list := make([]proto.Launcher, 0, len(listed))
		for _, name := range listed {
			list = append(list, proto.Launcher{Name: name, Agent: "claude"})
		}
		f.zshrc = map[string][]proto.Launcher{"server": list}
		s := newTestService(t, f)
		if err := s.PutSetting(t.Context(), LaunchersHiddenKey, hidden); err != nil {
			rt.Fatal(err)
		}
		for _, name := range names {
			if got, want := s.LauncherOn(t.Context(), "server", name), name == "claude" || slices.Contains(listed, name); got != want {
				rt.Fatalf("LauncherOn(%s) = %v, want %v", name, got, want)
			}
		}
		shown, err := s.MachineLaunchers(t.Context(), "server")
		if err != nil {
			rt.Fatal(err)
		}
		for _, l := range shown {
			if slices.Contains(hidden, l.Name) {
				rt.Fatalf("the pickers show %s, which is hidden", l.Name)
			}
		}
	})
}
