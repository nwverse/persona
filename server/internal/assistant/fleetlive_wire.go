package assistant

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// The root's side of the fleet's live content (fleet_live.go, fleet_attention.go): what the counts view and the
// conversations' trays keep between the live loop's rounds, and the narrow questions the live content asks of the rest
// of the root.

// liveState is what the live loop's rounds keep: the Live Activity's own book, and the counts view's and the trays'.
type liveState struct {
	book liveBook // the Live Activity's (fleet_live.go)

	mu         sync.Mutex
	countsTold bool            // the hub has the counts view liveLoop made last (counts_view.go)
	counts     countsTeller    // liveLoop's own
	trays      traytell.Teller // the conversations' trays (counts_view.go tellTrays, #25810)
}

// forgetLiveCountsTold has the next round tell the hub the counts view again, changed or not (liveChanged(true)).
func (s *Service) forgetLiveCountsTold() {
	l := &s.fleet.live
	l.mu.Lock()
	l.countsTold = false
	l.mu.Unlock()
}

// liveMachines are the fleet's machines (fleetMachines), by id and the name people see, in their order.
func (s *Service) liveMachines() []liveMachine {
	machines := s.fleetMachines()
	out := make([]liveMachine, len(machines))
	for i, m := range machines {
		out[i] = newLiveMachine(m.ID, m.Name)
	}
	return out
}

// liveTurnStarts says when the turn in progress of a "machine/session" started (zero: unknown), from one look at the
// fleet's turns for a whole round.
func (s *Service) liveTurnStarts() func(key string) time.Time { return s.turnsBook().startOf }

// liveTodoCounts are the to-do list's counts as the manager last worked them out (countsTodos.kept).
func (s *Service) liveTodoCounts() opt.Option[assistantwire.TodoCounts] {
	return s.fleet.live.counts.todos.kept()
}
