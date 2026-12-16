package truth

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type MatterWriter interface {
	ReconcileMatters(context.Context, []string, []string, bool) error
}

// Sweep keeps positive facts even when another source is unavailable.
// The store joins jobs at write time and checks the full open tree.
type Sweep struct {
	waits      Projection
	now        time.Time
	scheduled  map[string]bool
	seen, live []string
}

func NewSweep(waits Projection, now time.Time) *Sweep {
	return &Sweep{waits: waits, now: now, scheduled: make(map[string]bool)}
}
func (s *Sweep) Follow(id string, at time.Time) {
	if id != "" && at.After(s.now) {
		s.scheduled[id] = true
	}
}
func (s *Sweep) Observe(id string, working bool, until time.Time, w *assistantwire.TaskWaitState) {
	if !s.waits.unreachable[id] {
		s.seen = append(s.seen, id)
	}
	bounded := w != nil && w.WaitingOn.Valid() && w.WaitingOn != assistantwire.WaitUser && w.Until.After(s.now) && w.Target.Ref != ""
	if working || until.After(s.now) || bounded || s.scheduled[id] || s.waits.ids[id] {
		s.live = append(s.live, id)
	}
}
func (s *Sweep) Apply(ctx context.Context, st MatterWriter) error {
	// An unreachable worker only makes its own tree inconclusive. Other
	// missing sources (including an unscoped node error) affect every tree.
	complete := s.waits.Complete() || s.waits.scanned && len(s.waits.unreachable) > 0 && len(s.waits.missing) == 1 && s.waits.missing[0] == "agents"
	return st.ReconcileMatters(ctx, s.seen, s.live, complete)
}
