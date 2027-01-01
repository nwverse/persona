package hooks

import (
	"sync"
)

// State keeps one connection's turns, outbox and flight counts together.
// The resident hands the next connection its pending asks and standby spool.
type State struct {
	turns   *Turns
	out     Observer
	ahead   ReplayAhead
	spool   *Spool
	local   ActiveAsks
	shared  *ActiveAsks
	flights hookFlights
	folds   FoldGrantTable
	briefs  Briefs
}

func NewState(turns *Turns) State                       { return State{turns: turns} }
func (s *State) Connect(asks *ActiveAsks, spool *Spool) { s.shared, s.spool = asks, spool }
func (s *State) Asks() *ActiveAsks {
	if s.shared != nil {
		return s.shared
	}
	return &s.local
}
func (s *State) Turns() *Turns                { return s.turns }
func (s *State) Outbox() *Observer            { return &s.out }
func (s *State) Ahead() *ReplayAhead          { return &s.ahead }
func (s *State) Spool() *Spool                { return s.spool }
func (s *State) Folds() *FoldGrantTable       { return &s.folds }
func (s *State) EnterFlight(id string) func() { return s.flights.enter(id) }
func (s *State) InFlight(id string) bool      { return s.flights.active(id) }

// hookFlights counts each session's hook calls in progress (Handle): a permission, question or plan card, or any
// other hook Claude Code waits on, means its process is not idle, whatever its turn state says.
type hookFlights struct {
	mu sync.Mutex
	n  map[string]int
}

func (h *hookFlights) enter(id string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.n == nil {
		h.n = map[string]int{}
	}
	h.n[id]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.n[id]--; h.n[id] <= 0 {
			delete(h.n, id)
		}
	}
}

func (h *hookFlights) active(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n[id] > 0
}
