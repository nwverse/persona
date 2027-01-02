// Package sessionreview is the assistant's independent review of one Agent session's work (#1808,
// docs/assistant/agent-work.md "Independent review of a session's work"): disposable read-only snapshots, CAS review
// book, tick/turn-end completion, and one-shot Send/Dismiss cards.
//
//persona:layer application
package sessionreview

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what session review asks of the root Service beyond platform.Base, platform.Routes, platform.ModelSource,
// and its construction-time collaborators (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base
	platform.Routes
	platform.ModelSource

	AwaitListed(ctx context.Context, id string) error
	FleetMachine(id string) (string, bool)
	HasPendingSessionInteraction(machine string, sid string) bool
	PendingIx(id string) (proto.Interaction, bool)
	ResolveAnswer(ctx context.Context, id string, r proto.Resolution, approver *assistantwire.HandoffApprover) error
	StartResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, parentMachine, parentSession string) (proto.Session, error)
}

// Option configures direct subpackage collaborators and runtime hooks on Component at construction.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators onto Component without routing them through Host.
// Nil or nil-returning collaborators fail closed where required.
func WithCollaborators(
	modelsOf func() *models.Component,
	codeReviewCoordOf func() *codereview.Coordinator,
	codeReviewHostOf func() codereview.RunnerHost,
	storeFn *atomic.Pointer[func() platform.Store],
	publishSoon func(),
) Option {
	return func(c *Component) {
		c.modelsOf, c.codeReviewCoordOf, c.codeReviewHostOf = modelsOf, codeReviewCoordOf, codeReviewHostOf
		c.storeFn, c.publishSoonFn = storeFn, publishSoon
	}
}

// Component is the independent session review: the review book it keeps between calls.
type Component struct {
	host              Host
	sessionReviews    sessionReviewBook
	modelsOf          func() *models.Component
	codeReviewCoordOf func() *codereview.Coordinator
	codeReviewHostOf  func() codereview.RunnerHost
	storeFn           *atomic.Pointer[func() platform.Store]
	publishSoonFn     func()
}

// New is the session review on h configured with opts.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
