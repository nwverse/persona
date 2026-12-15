package nodekit

import (
	"testing"
	"time"
)

// The hooks' turn counters decide whether a Claude that runs Persona's hooks is working (hookturn.go): prompts
// outnumbering Stops is an open turn, a Stop with nothing after it is a finished one, and Esc (no Stop) is told from
// the transcript and the title. Every row is one moment of one session.
func TestJudgeHookTurn(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }

	for _, tc := range []struct {
		name string
		s    HookObservation
		want HookVerdict
	}{
		{"nothing counted: the heuristics decide", HookObservation{}, HookVerdict{}},
		{"only a pid known", HookObservation{spinner: true}, HookVerdict{}},

		{"a prompt no Stop answered, herdr on done", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), hasFile: true, fileMod: ago(2 * time.Second), turnOpen: true}, HookVerdict{working: true}},
		{"the prompt is not in the transcript yet", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), hasFile: true, fileMod: ago(time.Hour), turnClosed: true}, HookVerdict{working: true}},
		{"no transcript at all, just prompted", HookObservation{open: true, promptAt: ago(time.Second)}, HookVerdict{working: true}},
		{"a long silent tool call: the spinner", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), spinner: true, hasFile: true, fileMod: ago(10 * time.Minute), turnOpen: true}, HookVerdict{working: true}},
		{"interrupted: the transcript closed after the prompt", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), hasFile: true, fileMod: ago(3 * time.Second), turnClosed: true, waiting: true}, HookVerdict{resting: true}},
		{"interrupted: even with a stale spinner title", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), spinner: true, hasFile: true, fileMod: ago(3 * time.Second), turnClosed: true}, HookVerdict{resting: true}},
		{"Esc, title says waiting, quiet long enough", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), waiting: true, hasFile: true, fileMod: ago(30 * time.Second), turnOpen: true}, HookVerdict{resting: true}},
		{"title says waiting, written to a moment ago", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), waiting: true, hasFile: true, fileMod: ago(2 * time.Second), turnOpen: true}, HookVerdict{working: true}},
		{"quiet but no title to tell: not yet", HookObservation{open: true, stopped: true, promptAt: ago(20 * time.Second), stopAt: ago(10 * time.Minute), hasFile: true, fileMod: ago(60 * time.Second), turnOpen: true}, HookVerdict{working: true}},
		{"quiet for minutes, no spinner, no title", HookObservation{open: true, stopped: true, promptAt: ago(8 * time.Minute), stopAt: ago(20 * time.Minute), hasFile: true, fileMod: ago(5 * time.Minute), turnOpen: true}, HookVerdict{resting: true}},
		{"a prompt hook with no Stop ever (a local command)", HookObservation{open: true, promptAt: ago(time.Minute), waiting: true}, HookVerdict{resting: true}},

		{"answered", HookObservation{open: false, stopped: true, promptAt: ago(time.Minute), stopAt: ago(30 * time.Second), hasFile: true, fileMod: ago(30 * time.Second), turnClosed: true}, HookVerdict{resting: true}},
		{"answered, a stale spinner in the title", HookObservation{open: false, stopped: true, promptAt: ago(time.Minute), stopAt: ago(30 * time.Second), spinner: true, hasFile: true, fileMod: ago(30 * time.Second), turnClosed: true}, HookVerdict{resting: true}},
		{"answered, the closing lines are flushed just after the Stop", HookObservation{open: false, stopped: true, promptAt: ago(time.Minute), stopAt: ago(30 * time.Second), hasFile: true, fileMod: ago(28 * time.Second), turnOpen: true}, HookVerdict{resting: true}},
		{"answered, no transcript", HookObservation{open: false, stopped: true, promptAt: ago(time.Minute), stopAt: ago(30 * time.Second)}, HookVerdict{resting: true}},
		{"a Stop after a node restart", HookObservation{stopped: true, stopAt: ago(time.Second), spinner: true}, HookVerdict{resting: true}},
		{"woken by a background task: an open turn written after the Stop", HookObservation{open: false, stopped: true, promptAt: ago(time.Minute), stopAt: ago(30 * time.Second), hasFile: true, fileMod: ago(2 * time.Second), turnOpen: true}, HookVerdict{working: true}},
		{"woken, a long tool call: the spinner", HookObservation{open: false, stopped: true, promptAt: ago(30 * time.Minute), stopAt: ago(10 * time.Minute), spinner: true, hasFile: true, fileMod: ago(5 * time.Minute), turnOpen: true}, HookVerdict{working: true}},
		{"woken, but quiet and no spinner", HookObservation{open: false, stopped: true, promptAt: ago(30 * time.Minute), stopAt: ago(10 * time.Minute), hasFile: true, fileMod: ago(5 * time.Minute), turnOpen: true}, HookVerdict{resting: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.s.now = now
			if got := JudgeHookTurn(tc.s, 45*time.Second); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestStopSignature(t *testing.T) {
	a, b := StopSignature("All done."), StopSignature("  All done.\n")
	if a == "" || a != b {
		t.Fatalf("whitespace changed the signature: %q %q", a, b)
	}
	if StopSignature("All done!") == a || StopSignature("") != "" || StopSignature(" \n") != "" {
		t.Fatal("signatures")
	}
}
