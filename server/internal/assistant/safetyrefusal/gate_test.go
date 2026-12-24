package safetyrefusal

import (
	"errors"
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
		if got := Refused(c.row); got != c.want {
			t.Errorf("%s: refused=%v, want %v", name, got, c.want)
		}
	}
}

// Whatever happens in a conversation, each resume opens its gate for at most one turn, and a turn that ends normally
// leaves neither a resume nor a notice behind.
func TestOneTurnForEachResume(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var g Gate
		told := map[string][]string{"c": {"launcher_missing"}}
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
			if g.Resumed("c") != open || len(told["c"]) != 1 {
				t.Fatalf("after %s: resumed=%v open=%v told=%v", step, g.Resumed("c"), open, told)
			}
		}
	})
}

// Only an automatic message into a refused conversation needs a resume, takes it, and gives it back when it started
// no turn.
func TestAdmitTakesAResumeOnce(t *testing.T) {
	params := map[string]any{"session_id": "c"}
	doubtful, failed := errors.New("in doubt"), errors.New("busy")
	inDoubt := func(err error) bool { return errors.Is(err, doubtful) }
	refused := func(string) bool { return true }
	auto := Automatic(t.Context())
	for _, c := range []struct {
		err  error
		left bool
	}{{nil, false}, {doubtful, false}, {failed, true}} {
		var g Gate
		if _, err := g.Admit(auto, params, refused, inDoubt); !errors.Is(err, ErrWaits) {
			t.Fatalf("without a resume: %v", err)
		}
		g.Resume("c")
		if done, err := g.Admit(t.Context(), params, refused, inDoubt); err != nil || !g.Resumed("c") {
			t.Fatalf("a person's message: %v, resume left %v", err, g.Resumed("c"))
		} else if done(&failed); !g.Resumed("c") {
			t.Fatal("a person's failed message took the resume")
		}
		if _, err := g.Admit(auto, params, func(string) bool { return false }, inDoubt); err != nil || !g.Resumed("c") {
			t.Fatalf("into an open conversation: %v, resume left %v", err, g.Resumed("c"))
		}
		done, err := g.Admit(auto, params, refused, inDoubt)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.Admit(auto, params, refused, inDoubt); !errors.Is(err, ErrWaits) {
			t.Fatalf("a second one while the first is sent: %v", err)
		}
		if done(&c.err); g.Resumed("c") != c.left {
			t.Fatalf("after %v: resume left %v, want %v", c.err, g.Resumed("c"), c.left)
		}
	}
}

// A row that stands in for a conversation whose computer is away is no finished turn.
func TestOnlyAFinishedTurnIsOver(t *testing.T) {
	for name, c := range map[string]struct {
		row  proto.Session
		over bool
	}{
		"done":        {proto.Session{Status: proto.StatusDone}, true},
		"idle":        {proto.Session{Status: proto.StatusIdle}, true},
		"placeholder": {proto.Session{Status: proto.StatusIdle, LogicalPlaceholder: true}, false},
		"offline":     {proto.Session{Status: proto.StatusOffline}, false},
		"working":     {proto.Session{Status: proto.StatusWorking}, false},
		"starting":    {proto.Session{Status: proto.StatusIdle, Starting: true}, false},
		"failed":      {proto.Session{Status: proto.StatusDone, TurnError: refusal}, false},
	} {
		var g Gate
		g.Resume("c")
		told, _ := MarkTold(nil, "c")
		c.row.SessionID = "c"
		if _, over := g.Over([]proto.Session{c.row}, told); over != c.over || g.Resumed("c") == c.over {
			t.Errorf("%s: over=%v, resume left %v", name, over, g.Resumed("c"))
		}
	}
}
