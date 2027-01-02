// Package autocompact runs automatic idle compaction of the main conversation and direction leads (#14686) for
// the assistant: it notes input and turn ends, watches tracked session lists, schedules and runs attempts, holds
// preemptible relays while one runs, and checks what holds a conversation back. The policy, transcript-load
// evaluation and per-session book live in internal/assistant/maincompact; the root's main_auto_compact.go supplies
// settings, Host and construction-time collaborators.
//
//persona:layer application
package autocompact

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what automatic compaction asks of the assistant root beyond its wired collaborators
// (docs/server/architecture.md "The assistant root package"). main_auto_compact.go implements it (autoCompactHost).
type Host interface {
	Call(ctx context.Context, device, method string, params, out any) error
	Logf(format string, args ...any)
	Settings(ctx context.Context) View
	ReadSession(ctx context.Context, machine, sid string) (proto.Session, bool)
}

// Option configures construction-time collaborators on Component.
type Option func(*Component)

// View is one read of automatic compaction settings: policy, turn-end settle delay, role, and optional window override.
type View struct {
	policy maincompact.Policy
	settle time.Duration
	role   func(machine, sid string) string
	window func(machine, sid string) (int, bool)
}

// NewView builds a View with policy and a lazy conversation-role resolver.
func NewView(policy maincompact.Policy, role func(machine, sid string) string) View {
	return View{policy: policy, role: role}
}

// WithSettleDelay returns a copy carrying the turn-end settle delay.
func (v View) WithSettleDelay(d time.Duration) View { v.settle = d; return v }

// WithWindow returns a copy resolving a per-conversation main_compact_window override before computing the threshold.
func (v View) WithWindow(window func(machine, sid string) (int, bool)) View {
	v.window = window
	return v
}

// Component runs automatic compaction over a Host, the Service's book, and wired collaborators.
type Component struct {
	host Host
	book *maincompact.Book
	collaborators
}

// New constructs automatic compaction on h, keeping per-session state in book and configured with opts.
func New(h Host, book *maincompact.Book, opts ...Option) *Component {
	c := &Component{host: h, book: book}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
