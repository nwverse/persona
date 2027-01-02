// Package sentstore persists outbound target aliases and the sent-as-user ledger
// in PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package sentstore

import (
	"sync"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

type (
	// SentAsUser is one write that went out through a connector's gate.
	SentAsUser = connectorwire.SentAsUser
	// OutboundTargetAliasEndpoint identifies one connector-scoped destination within
	// an (AccountScope, TargetKind) namespace.
	OutboundTargetAliasEndpoint = connectorwire.OutboundTargetAliasEndpoint
	// OutboundTargetAlias is one canonical, scoped cross-connector alias edge persisted
	// in outbound_target_aliases.
	OutboundTargetAlias = connectorwire.OutboundTargetAlias
	// SendFactTargetFilter matches one scoped connector target (and optional thread) in QuerySendFacts.
	SendFactTargetFilter = connectorwire.SendFactTargetFilter
	// SendFactQuery parameterizes authoritative Postgres reads over sent_as_user.
	SendFactQuery = connectorwire.SendFactQuery
)

// Store owns PostgreSQL persistence for outbound_target_aliases and sent_as_user
// without expanding *db.DB.
type Store struct {
	exec db.Executor
}

// New builds a Store over any db.Executor implementation.
func New(exec db.Executor) *Store {
	if h, ok := exec.(*db.SQLHandle); ok {
		if h == nil {
			return &Store{}
		}
		return &Store{exec: *h}
	}
	return &Store{exec: exec}
}

// NewFromDB wraps database through db.NewExecutor so every statement and
// transaction uses the guarded pool, role bulkheads, and manager writer-lease
// fence.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, or db.Executor, adapts it to a *Store.
// Returns nil when raw cannot provide a sent-as-user store.
func StoreOf(raw any) *Store {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case *Store:
		return v
	case *db.DB:
		if v == nil {
			return nil
		}
		return NewFromDB(v)
	case db.SQLHandle:
		return New(v)
	case *db.SQLHandle:
		if v == nil {
			return nil
		}
		return New(v)
	}
	if p, ok := raw.(interface{ SentStore() *Store }); ok {
		return p.SentStore()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		return New(exec)
	}
	return nil
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	if h, ok := s.exec.(*db.SQLHandle); ok {
		if h == nil {
			return nil, db.ErrNilExecutor
		}
		return *h, nil
	}
	return s.exec, nil
}

// Resolve returns raw as a T when raw already implements T, else adapts raw via
// StoreOf and asserts T on the resulting *Store. It preserves custom test fakes
// and wrappers while seamlessly adapting raw *db.DB / db.SQLHandle stores.
func Resolve[T any](raw any) (T, bool) {
	var zero T
	if raw == nil {
		return zero, false
	}
	if direct, ok := raw.(T); ok {
		return direct, true
	}
	if s := StoreOf(raw); s != nil {
		if v, ok := any(s).(T); ok {
			return v, true
		}
	}
	return zero, false
}

// Cache caches one adapted *Store per underlying raw store pointer so callers
// that adapt raw *db.DB handles preserve *Store pointer identity across calls.
type Cache struct {
	mu      sync.Mutex
	raw     any
	adapted *Store
}

// For returns raw directly when raw does not need adaptation (or already
// provides a *Store), and otherwise caches one StoreOf(raw) instance per raw.
func (c *Cache) For(raw any) any {
	if raw == nil {
		return nil
	}
	if s, ok := raw.(*Store); ok {
		return s
	}
	if p, ok := raw.(interface{ SentStore() *Store }); ok {
		return p.SentStore()
	}
	switch v := raw.(type) {
	case *db.DB:
		if v == nil {
			return nil
		}
	case db.SQLHandle:
	case *db.SQLHandle:
		if v == nil {
			return nil
		}
	default:
		return raw
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.adapted != nil && c.raw == raw {
		return c.adapted
	}
	s := StoreOf(raw)
	if s != nil {
		c.raw = raw
		c.adapted = s
		return s
	}
	return raw
}
