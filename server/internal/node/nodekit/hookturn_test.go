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
		{"nothing counted: the heuristics decide", HookObservation{}, HookSilent},
		{"only a pid known", HookObservation{Spinner: true}, HookSilent},

		{"a prompt no Stop answered, herdr on done", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), HasFile: true, FileMod: ago(2 * time.Second), TurnOpen: true}, HookWorking},
		{"the prompt is not in the transcript yet", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), HasFile: true, FileMod: ago(time.Hour), TurnClosed: true}, HookWorking},
		{"no transcript at all, just prompted", HookObservation{Open: true, PromptAt: ago(time.Second)}, HookWorking},
		{"a long silent tool call: the spinner", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), Spinner: true, HasFile: true, FileMod: ago(10 * time.Minute), TurnOpen: true}, HookWorking},
		{"interrupted: the transcript closed after the prompt", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), HasFile: true, FileMod: ago(3 * time.Second), TurnClosed: true, Waiting: true}, HookResting},
		{"interrupted: even with a stale spinner title", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), Spinner: true, HasFile: true, FileMod: ago(3 * time.Second), TurnClosed: true}, HookResting},
		{"Esc, title says waiting, quiet long enough", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), Waiting: true, HasFile: true, FileMod: ago(30 * time.Second), TurnOpen: true}, HookResting},
		{"title says waiting, written to a moment ago", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), Waiting: true, HasFile: true, FileMod: ago(2 * time.Second), TurnOpen: true}, HookWorking},
		{"quiet but no title to tell: not yet", HookObservation{Open: true, Stopped: true, PromptAt: ago(20 * time.Second), StopAt: ago(10 * time.Minute), HasFile: true, FileMod: ago(60 * time.Second), TurnOpen: true}, HookWorking},
		{"quiet for minutes, no spinner, no title", HookObservation{Open: true, Stopped: true, PromptAt: ago(8 * time.Minute), StopAt: ago(20 * time.Minute), HasFile: true, FileMod: ago(5 * time.Minute), TurnOpen: true}, HookResting},
		{"a prompt hook with no Stop ever (a local command)", HookObservation{Open: true, PromptAt: ago(time.Minute), Waiting: true}, HookResting},

		{"answered", HookObservation{Open: false, Stopped: true, PromptAt: ago(time.Minute), StopAt: ago(30 * time.Second), HasFile: true, FileMod: ago(30 * time.Second), TurnClosed: true}, HookResting},
		{"answered, a stale spinner in the title", HookObservation{Open: false, Stopped: true, PromptAt: ago(time.Minute), StopAt: ago(30 * time.Second), Spinner: true, HasFile: true, FileMod: ago(30 * time.Second), TurnClosed: true}, HookResting},
		{"answered, the closing lines are flushed just after the Stop", HookObservation{Open: false, Stopped: true, PromptAt: ago(time.Minute), StopAt: ago(30 * time.Second), HasFile: true, FileMod: ago(28 * time.Second), TurnOpen: true}, HookResting},
		{"answered, no transcript", HookObservation{Open: false, Stopped: true, PromptAt: ago(time.Minute), StopAt: ago(30 * time.Second)}, HookResting},
		{"a Stop after a node restart", HookObservation{Stopped: true, StopAt: ago(time.Second), Spinner: true}, HookResting},
		{"woken by a background task: an open turn written after the Stop", HookObservation{Open: false, Stopped: true, PromptAt: ago(time.Minute), StopAt: ago(30 * time.Second), HasFile: true, FileMod: ago(2 * time.Second), TurnOpen: true}, HookWorking},
		{"woken, a long tool call: the spinner", HookObservation{Open: false, Stopped: true, PromptAt: ago(30 * time.Minute), StopAt: ago(10 * time.Minute), Spinner: true, HasFile: true, FileMod: ago(5 * time.Minute), TurnOpen: true}, HookWorking},
		{"woken, but quiet and no spinner", HookObservation{Open: false, Stopped: true, PromptAt: ago(30 * time.Minute), StopAt: ago(10 * time.Minute), HasFile: true, FileMod: ago(5 * time.Minute), TurnOpen: true}, HookResting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.s.Now = now
			if got := JudgeHookTurn(tc.s, 45*time.Second); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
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
