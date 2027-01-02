package availability

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/db"
)

type roundRecord struct {
	source  string
	started time.Time
}

// RoundBook tracks each assistant conversation's open round and latest ended round in memory.
// A restart loses the round under way. All methods are safe for concurrent use and nil receivers.
type RoundBook struct {
	mu     sync.Mutex
	rounds map[[2]string]roundRecord
	ended  map[[2]string]roundRecord
}

func (b *RoundBook) init() {
	if b.rounds == nil {
		b.rounds, b.ended = map[[2]string]roundRecord{}, map[[2]string]roundRecord{}
	}
}

// Open returns the round under way in machine's conversation session, or open=false when none is.
func (b *RoundBook) Open(machine, session string) (source string, started time.Time, open bool) {
	if b == nil {
		return "", time.Time{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.rounds[[2]string{machine, session}]
	return r.source, r.started, ok
}

// Start notes a round from source starting in machine's conversation session at at, replacing any open round.
func (b *RoundBook) Start(machine, session, source string, at time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	b.rounds[[2]string{machine, session}] = roundRecord{source: source, started: at}
}

// Rename changes the source of machine's conversation session round from from to to: the open round, else the latest
// ended round when none is open. Returns false when no matching round exists.
func (b *RoundBook) Rename(machine, session, from, to string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	k := [2]string{machine, session}
	book := b.rounds
	r, found := book[k]
	if !found {
		book = b.ended
		r, found = book[k]
	}
	if !found || r.source != from {
		return false
	}
	r.source = to
	book[k] = r
	return true
}

// Close moves machine's conversation session round from open to ended and returns its source and start time.
func (b *RoundBook) Close(machine, session string) (source string, started time.Time, ok bool) {
	if b == nil {
		return "", time.Time{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]string{machine, session}
	r, ok := b.rounds[k]
	if !ok {
		return "", time.Time{}, false
	}
	b.init()
	delete(b.rounds, k)
	b.ended[k] = r
	return r.source, r.started, true
}

// LastEnded returns machine's conversation session's latest round that ended, or ok=false when none ended.
func (b *RoundBook) LastEnded(machine, session string) (source string, started time.Time, ok bool) {
	if b == nil {
		return "", time.Time{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.ended[[2]string{machine, session}]
	return r.source, r.started, ok
}

// RecordEnded stores an ended round directly; used by tests seeding a conversation's latest ended round.
func (b *RoundBook) RecordEnded(machine, session, source string, started time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	b.ended[[2]string{machine, session}] = roundRecord{source: source, started: started}
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators onto Component without routing them through Host.
// Every collaborator may be nil or return nil; call sites fail closed without panicking.
func WithCollaborators(rounds *RoundBook, modelsOf func() *models.Component) Option {
	return func(c *Component) {
		c.rounds = rounds
		c.modelsOf = modelsOf
	}
}

func (c *Component) isMain(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	return c.host.ConversationRole(ctx, id) == supervisionrole.RoleMain()
}

func (c *Component) modelsComp() *models.Component {
	if c.modelsOf == nil {
		return nil
	}
	return c.modelsOf()
}

// workEventsReader is the store's work-events history read (db.DB has it); asserted against the shared Store so the
// availability Host stays narrow.
type workEventsReader interface {
	WorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, error)
}

func (c *Component) workEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error) {
	st := c.host.Store()
	if st == nil {
		return nil, false, nil
	}
	reader, ok := st.(workEventsReader)
	if !ok {
		return nil, false, nil
	}
	events, err := reader.WorkEvents(ctx, since)
	return events, true, err
}
