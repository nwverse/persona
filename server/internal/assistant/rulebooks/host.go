// Package rulebooks is the assistant's managed rulebooks (docs/assistant/rulebooks.md): the assistant.rulebooks and
// assistant.factbooks settings, the extensions' managed calls (list, write, withdraw) with their writer checks and the
// factbooks component's dispatch, the rulebook_read tool, the rendering every reader shares, and the read-only copies
// a computer's node keeps of a rulebook, and a leader's rulebooks in its context (leader_rulebooks.go). It moved out of
// the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest of
// the assistant only through its Host, and the root reaches it only through its exported methods. The root's
// leader_rulebooks.go keeps the names its callers use for a leader's section, and hands LeaderSection the root's
// memory keys and its owner check.
//
//persona:layer application
package rulebooks

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host supplies the assistant services used by rulebooks.
// The implementation lives in kernel/assembly/rulebooks.go
// (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base

	// NodeCall decodes a nonempty reply when out is provided.
	NodeCall(ctx context.Context, machine string, method string, params any, out any) error
	// Running reports whether Service.Run has started. By default, view pushes wait for startup.
	Running() bool
	// StoreInstalled checks for a store accessor. A bare Service has none.
	StoreInstalled() bool
	// SavedRulebooks is the setting assistant.rulebooks as saved, unchecked (Service.settings).
	SavedRulebooks(ctx context.Context) []assistantwire.RulebookConfig
	// SavedFactbooks is the setting assistant.factbooks as saved, unchecked (Service.settings).
	SavedFactbooks(ctx context.Context) []assistantwire.FactbookConfig
	// SaveRulebooks writes the setting assistant.rulebooks (Service.updateSettings).
	SaveRulebooks(ctx context.Context, books []assistantwire.RulebookConfig) error
	// SaveFactbooks writes the setting assistant.factbooks (Service.updateSettings).
	SaveFactbooks(ctx context.Context, books []assistantwire.FactbookConfig) error
	// SettingsChanged follows a settings write.
	SettingsChanged(ctx context.Context)
	// OwnMachine is the owner's own computer, the assistant's machine (Service.settings).
	OwnMachine(ctx context.Context) string
	// MainConversation is the main conversation's id (Service.settings).
	MainConversation(ctx context.Context) string
	// OwnerReader excludes guest conversations and those that write to other people.
	OwnerReader(ctx context.Context, machine string, session string) bool
	// IsLeader checks the supervision role, independent of the leaders listed in settings.
	IsLeader(ctx context.Context, id string) bool
	// DirectionProject returns the project and whether the direction is open, or "", false if absent.
	DirectionProject(ctx context.Context, id string) (project string, open bool)
	// EntriesReadAccess is the ledger API's ReadAccess: whether the extension's live grant reads the ledger.
	EntriesReadAccess(id string) (bool, bool)
	// EntriesChanged notifies subscribed extensions through EntriesEvent. A hub without event support returns nil.
	EntriesChanged(ev assistantwire.AssistantEntriesChanged) error
}

// Component is the rulebooks on a Host, with the state the Service held before the move: the views' (rulebookViews).
// A Service gets it at its first use (the root's settings_tool.go).
type Component struct {
	host    Host
	views   rulebookViews
	advisor *advisor
}

// New is the rulebooks on h.
func New(h Host) *Component { return &Component{host: h} }

// Change is a change of the rulebooks' or factbooks' setting as the root's settings tool takes it (its ownChange):
// only a summary when nothing changes, else the card's text and what approving the card applies.
type Change struct {
	summary  string
	cardText func(l i18n.Lang) string
	apply    func(ctx context.Context) (string, error)
}

// Parts are the change's summary, the card's text and what approving it applies; each is empty when it has none.
func (c *Change) Parts() (summary string, cardText func(l i18n.Lang) string, apply func(ctx context.Context) (string, error)) {
	return c.summary, c.cardText, c.apply
}
