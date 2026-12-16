package truth

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type capture struct {
	complete bool
	live     []string
}

func (c *capture) ReconcileMatters(_ context.Context, _, live []string, complete bool) error {
	c.live, c.complete = live, complete
	return nil
}
func TestSweepCarriers(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)
	for _, source := range []string{"", "agents", "questions", "schedule"} {
		p := Read(t.Context(), scan(func(p *Projection) {
			p.Ask("question", "answer")
			if source != "" {
				p.Missing(source)
			}
		}))
		s := NewSweep(p, now)
		s.Follow("scheduled", later)
		s.Follow("expired", now)
		s.Observe("working", true, time.Time{}, nil)
		s.Observe("park", false, later, nil)
		w := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Until: later, Target: assistantwire.TaskWaitTarget{Ref: "event"}}
		s.Observe("external", false, time.Time{}, w)
		w.WaitingOn = assistantwire.WaitUser
		s.Observe("unverified", false, time.Time{}, w)
		for _, id := range []string{"scheduled", "expired", "answer", "stopped"} {
			s.Observe(id, false, now, nil)
		}
		var got capture
		if err := s.Apply(t.Context(), &got); err != nil || got.complete != (source == "") || !slices.Equal(got.live, []string{"working", "park", "external", "scheduled", "answer"}) {
			t.Fatalf("%s: %+v %v", source, got, err)
		}
	}
}

func TestNodeFailureIsLocalToItsTree(t *testing.T) {
	p := Read(t.Context(), scan(func(p *Projection) { p.Unreachable("offline") }))
	s := NewSweep(p, time.Now())
	s.Observe("offline", false, time.Time{}, nil)
	s.Observe("other", false, time.Time{}, nil)
	if p.Complete() || !slices.Equal(s.seen, []string{"other"}) {
		t.Fatal(s.seen)
	}
	var got capture
	if err := s.Apply(t.Context(), &got); err != nil || !got.complete {
		t.Fatal(err)
	}
}
