package trust

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust/truststore"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// State is the hub's in-memory view of machine_trust. No row means confirmed,
// including computers from before enrollment and those added by an admin.
// Its zero value is ready for use. Only Load publishes a whole store snapshot.
type State struct {
	mu      sync.Mutex
	pending map[string]time.Time
	leaving map[string]*departure
	unknown bool

	// change orders confirm, reject and expiry. Publish the next turn under the
	// lock, then wait and run outside it, including keeper RPCs and store writes.
	change sync.Mutex
	tail   chan struct{}
}

func (t *State) beginChange() func() {
	done := make(chan struct{})
	t.change.Lock()
	prev := t.tail
	t.tail = done
	t.change.Unlock()
	if prev != nil {
		<-prev
	}
	return func() { close(done) }
}

// Pending is the status shown to the user. It is not an access check.
func (t *State) Pending(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.pending[id]
	return ok
}

// Untrusted also covers a rejected machine still reported by its manager,
// and every machine while the pending rows are unreadable.
func (t *State) Untrusted(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.pending[id]
	return ok || t.leaving[id] != nil || t.unknown
}

func (t *State) Leaving(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.leaving[id] != nil
}

// Each departure has an identity so an older report cannot clear a later
// rejection while checking the registry generation outside mu.
type departure struct{ id string }

func (t *State) MarkLeaving(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.leaving == nil {
		t.leaving = make(map[string]*departure)
	}
	t.leaving[id] = &departure{id}
}

func (t *State) ClearLeaving(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.leaving, id)
}

// FleetLeft clears departures after the manager stops reporting the entry
// (including absorbed entries). The predicate also checks report currency.
func (t *State) FleetLeft(in func(string) bool) {
	t.mu.Lock()
	departures := slices.Collect(maps.Values(t.leaving))
	t.mu.Unlock()
	for _, d := range departures {
		if in(d.id) {
			continue
		}
		t.mu.Lock()
		if t.leaving[d.id] == d {
			delete(t.leaving, d.id)
		}
		t.mu.Unlock()
	}
}

func (t *State) PendingIDs() []string {
	t.mu.Lock()
	ids := slices.Collect(maps.Keys(t.pending))
	t.mu.Unlock()
	slices.Sort(ids)
	return ids
}

func (t *State) Unknown() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.unknown
}

func (t *State) due(now time.Time) []string {
	t.mu.Lock()
	var due []string
	if !t.unknown {
		for id, since := range t.pending {
			if now.Sub(since) >= pendingFor {
				due = append(due, id)
			}
		}
	}
	t.mu.Unlock()
	slices.Sort(due)
	return due
}

// Load publishes a complete read or fails closed, retaining the previous
// rows for display until a successful retry. It reports recovery from failure.
func (t *State) Load(ctx context.Context, read func(context.Context) ([]truststore.PendingMachine, error)) (bool, error) {
	rows, err := read(ctx)
	if err != nil {
		t.mu.Lock()
		t.unknown = true
		t.mu.Unlock()
		return false, err
	}
	pending := make(map[string]time.Time, len(rows))
	for _, p := range rows {
		pending[p.ID] = p.CreatedAt
	}
	t.mu.Lock()
	was := t.unknown
	t.pending = pending
	t.unknown = false
	t.mu.Unlock()
	return was, nil
}

func (t *State) mark(id string, since time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending == nil {
		t.pending = make(map[string]time.Time)
	}
	t.pending[id] = since
	delete(t.leaving, id)
}

func (t *State) clear(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.pending, id)
}

// Decorate keeps the pending explanation before the machine's own error
// for older clients that only display the error field.
func (t *State) Decorate(s *proto.Machine, kind string, lang func() i18n.Lang) {
	s.ErrorCode = machinecards.ErrorCode(*s, kind)
	if !t.Pending(s.ID) {
		return
	}
	s.Trust = truststore.TrustPending
	if s.Error == "" {
		s.Error = i18n.T(lang(), "hub-machine_trust.pending")
	} else {
		s.Error = i18n.T(lang(), "hub-machine_trust.pending_error", i18n.Args{"error": s.Error})
	}
}
