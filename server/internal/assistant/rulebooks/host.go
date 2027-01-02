// Package rulebooks is the assistant's managed rulebooks (docs/assistant/rulebooks.md): the assistant.rulebooks and
// assistant.factbooks settings, the extensions' managed calls (list, write, withdraw) with their writer checks and the
// factbooks component's dispatch, the rulebook_read tool, the rendering every reader shares, and the read-only copies
// a computer's node keeps of a rulebook, and a leader's rulebooks in its context (leader_rulebooks.go). It moved out of
// the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest of
// the assistant only through its Host and wired collaborators, and the root reaches it only through its exported methods.
//
//persona:layer application
package rulebooks

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SettingsSnapshot holds the owner's rulebook/factbook settings and ids from one Service.settings(ctx) read.
type SettingsSnapshot struct {
	rulebooks  []assistantwire.RulebookConfig
	factbooks  []assistantwire.FactbookConfig
	ownMachine string
	main       string
}

// NewSettingsSnapshot builds a SettingsSnapshot from one Service.settings(ctx) read.
func NewSettingsSnapshot(rulebooks []assistantwire.RulebookConfig, factbooks []assistantwire.FactbookConfig, ownMachine, main string) SettingsSnapshot {
	return SettingsSnapshot{rulebooks: rulebooks, factbooks: factbooks, ownMachine: ownMachine, main: main}
}

// EntriesEventPublisher publishes assistant.entries.changed notices to subscribed extensions.
type EntriesEventPublisher interface {
	EntriesEvent(event string, params any) error
}

// Host is what the rulebooks ask of the assistant root beyond platform.Base and wired collaborators
// (docs/server/architecture.md "The assistant root package"). kernel/assembly/rulebooks.go implements it.
type Host interface {
	platform.Base

	// NodeCall is Service.nodeCall: a call to one of the user's computers, its answer read into out.
	NodeCall(ctx context.Context, machine string, method string, params any, out any) error
	// Settings reads saved rulebooks, factbooks, own machine and main conversation in one Service.settings(ctx) call.
	Settings(ctx context.Context) SettingsSnapshot
	// SaveRulebooks writes assistant.rulebooks and triggers Service.settingsChanged on success.
	SaveRulebooks(ctx context.Context, books []assistantwire.RulebookConfig) error
	// SaveFactbooks writes assistant.factbooks and triggers Service.settingsChanged on success.
	SaveFactbooks(ctx context.Context, books []assistantwire.FactbookConfig) error
	// IsLeader reports Service.supervisionRoleOf(ctx, id).IsLeader().
	IsLeader(ctx context.Context, id string) bool
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// Component is the rulebooks on a Host, with the views state the Service held before the move.
type Component struct {
	host    hostDeps
	views   rulebookViews
	advisor *advisor
}

// New is the rulebooks on h with its construction-time collaborators.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: hostDeps{Host: h}}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Change is a change of the rulebooks' or factbooks' setting as the root's settings tool takes it (its ownChange).
type Change struct {
	summary  string
	cardText func(l i18n.Lang) string
	apply    func(ctx context.Context) (string, error)
	digest   string
}

// Parts are the change's summary, the card's text and what approving it applies; each is empty when it has none.
func (c *Change) Parts() (summary string, cardText func(l i18n.Lang) string, apply func(ctx context.Context) (string, error)) {
	return c.summary, c.cardText, c.apply
}

// Digest tells this change from any other (settings.ProposalDigest), by what it stores: the card's text names rulebooks
// only, and the conversation that leads a direction when the card is shown may lead another when it is approved. Empty
// for a change that only its card's text tells.
func (c *Change) Digest() string { return c.digest }
