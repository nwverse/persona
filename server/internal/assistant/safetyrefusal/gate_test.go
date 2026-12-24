package safetyrefusal

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const refusal = "The model's safeguards flagged this request."

func TestClosedOnlyOnARefusal(t *testing.T) {
	for name, c := range map[string]struct {
		row  proto.Session
		want bool
	}{
		"refused":          {proto.Session{Status: proto.StatusDone, TurnError: refusal}, true},
		"refused, offline": {proto.Session{Status: proto.StatusOffline, TurnError: refusal}, true},
		"no fallback left": {proto.Session{Status: proto.StatusDone, TurnError: "x", TurnErrorCode: proto.TurnErrorModelFallbackUnavailable}, true},
		"working":          {proto.Session{Status: proto.StatusWorking, TurnError: refusal}, false},
		"starting":         {proto.Session{Status: proto.StatusIdle, Starting: true, TurnError: refusal}, false},
		"answered":         {proto.Session{Status: proto.StatusDone, LastText: "I can't help with that."}, false},
		"rate limit":       {proto.Session{Status: proto.StatusDone, TurnError: "API Error: 429 too many requests"}, false},
		"overloaded":       {proto.Session{Status: proto.StatusDone, TurnError: "API Error: 529 overloaded_error"}, false},
		"network":          {proto.Session{Status: proto.StatusDone, TurnError: "API Error: Connection error."}, false},
	} {
		if got := new(Gate).Closed(c.row); got != c.want {
			t.Errorf("%s: closed=%v, want %v", name, got, c.want)
		}
	}
}

// Whatever happens in a conversation, each resume opens its gate for at most one turn, and a turn that ends normally
// leaves neither a resume nor a notice behind.
func TestOneTurnForEachResume(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var g Gate
		told := map[string][]string{"c": {"launcher_missing"}}
		refused := proto.Session{SessionID: "c", Status: proto.StatusDone, TurnError: refusal}
		open := false
		for _, step := range rapid.SliceOf(rapid.SampledFrom([]string{"resume", "take", "tell", "answered"})).Draw(t, "steps") {
			switch step {
			case "resume":
				g.Resume("c")
				open = true
			case "take":
				if g.Take("c") != open {
					t.Fatalf("a turn went in: open=%v", open)
				}
				open = false
			case "tell":
				before := len(Waiting(told, func(string) int { return 1 }))
				next, newly := MarkTold(told, "c")
				if told = next; newly != (before == 0) {
					t.Fatalf("told again=%v with %d notices", newly, before)
				}
			case "answered":
				told, _ = g.Over([]proto.Session{{SessionID: "c", Status: proto.StatusDone}}, told)
				if open = false; len(Waiting(told, func(string) int { return 1 })) != 0 {
					t.Fatal("the notice is still there")
				}
			}
			if g.Closed(refused) == open || len(told["c"]) != 1 {
				t.Fatalf("after %s: closed=%v open=%v told=%v", step, g.Closed(refused), open, told)
			}
		}
	})
}
