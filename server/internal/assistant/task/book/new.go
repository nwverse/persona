package book

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/tokens"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
)

// Config is the one assembly input for Book. New only builds the book; it performs no store access, locking or retry.
// Collaborators are shared instances the root owns; the book never returns them.
type Config struct {
	// store resolves the durable store the todo rows live in; nil means memory-only (the zero Service in tests).
	store func() any
	// parts resolves the same store for a write that needs only one part of it (the relation graph, repository links,
	// defaults); unlike store it also answers with one that does not hold the rows.
	parts func() any
	// cancelRework drops the rework the owner has yet to confirm for a to-do that closes or opens another rework round.
	cancelRework func(todoID string)
	// now is the clock for write checks.
	now func() time.Time
	// logf records failures of the to-do operations.
	logf func(format string, args ...any)
	// workStarted is when the round of work a to-do is in began; asked at the moment of a check, never kept.
	workStarted func(todoID string) time.Time
	// deleted keeps a to-do that just left the book for the change the extensions are told of.
	deleted func(Todo)
	// markers is the durable wake-marker family the root owns the store for.
	markers *wakemarks.Markers
	// onSupervisionRefreshed notifies the root after a CAS conflict reloads a resident ledger.
	onSupervisionRefreshed func(context.Context, string)
}

// NewConfig gathers what a book reads of its owner.
func NewConfig(opts ...func(*Config)) Config {
	var c Config
	for _, o := range opts {
		o(&c)
	}
	return c
}

// WithConfigStore sets store.
func WithConfigStore(v func() any) func(*Config) { return func(c *Config) { c.store = v } }

// WithConfigParts sets parts.
func WithConfigParts(v func() any) func(*Config) { return func(c *Config) { c.parts = v } }

// WithConfigCancelRework sets cancelRework.
func WithConfigCancelRework(v func(todoID string)) func(*Config) {
	return func(c *Config) { c.cancelRework = v }
}

// WithConfigNow sets now.
func WithConfigNow(v func() time.Time) func(*Config) { return func(c *Config) { c.now = v } }

// WithConfigLogf sets logf.
func WithConfigLogf(v func(format string, args ...any)) func(*Config) {
	return func(c *Config) { c.logf = v }
}

// WithConfigWorkStarted sets workStarted.
func WithConfigWorkStarted(v func(todoID string) time.Time) func(*Config) {
	return func(c *Config) { c.workStarted = v }
}

// WithConfigDeleted sets deleted.
func WithConfigDeleted(v func(Todo)) func(*Config) { return func(c *Config) { c.deleted = v } }

// WithConfigMarkers sets markers.
func WithConfigMarkers(v *wakemarks.Markers) func(*Config) { return func(c *Config) { c.markers = v } }

// WithConfigOnSupervisionRefreshed sets onSupervisionRefreshed.
func WithConfigOnSupervisionRefreshed(v func(context.Context, string)) func(*Config) {
	return func(c *Config) { c.onSupervisionRefreshed = v }
}

// New builds an empty book. The root wires collaborators through Config before starting loops.
func New(cfg Config) *Book {
	markers := cfg.markers
	if markers == nil {
		zero := wakemarks.New(nil, nil)
		markers = &zero
	}
	return &Book{cfg: cfg, markers: markers, tokens: &tokens.Sync{}}
}

// cancelRework runs with the locks of the write that ends the round held, as the acceptance book is the last one taken.
func (b *Book) cancelRework(id string) {
	if b.cfg.cancelRework != nil {
		b.cfg.cancelRework(id)
	}
}

// storeParts is the installed store, whichever parts of it there are.
func (b *Book) storeParts() any {
	if b.cfg.parts == nil {
		return b.storeAny()
	}
	return b.cfg.parts()
}

// workStarted is when the to-do's round of work began, zero for none.
func (b *Book) workStarted(id string) time.Time {
	if b.cfg.workStarted == nil {
		return time.Time{}
	}
	return b.cfg.workStarted(id)
}
