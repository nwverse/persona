// Package externalsources is the assistant's external sources (docs/protocol/protocol.md "External source
// bindings"): the bindings that route an external source (a Lark chat, a mail folder, a GitHub repository) to a to-do,
// a direction or a watch, and the policies that say how its new items reach the owner, with their routes, the main
// conversation's external_sources_read and external_sources_write tools and the write's durable approval; and the
// watch rules, with the watch_source tool and the plain-language routes the apps manage them through. It moved out of
// the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through its exported names. The Inbox's
// delivery of a watch's matches stays in the root (inbox_external_watch.go).
//
//persona:layer application
package externalsources

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host supplies the assistant services used by external source bindings and watches.
// The implementation lives in kernel/assembly/externalsources.go
// (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base
	platform.Request

	// AuditFleetAutonomy records a cardless change and its undo details before attempting the save.
	AuditFleetAutonomy(ctx context.Context, machine string, session string, toolName string, op string, setting string, summary string, before json.RawMessage, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error
	// CardWait returns the approval card's lifetime.
	CardWait() time.Duration
	// Direction distinguishes a missing direction from an unreadable direction book.
	Direction(ctx context.Context, id string) (name string, exists, loaded bool)
	DispatchScheduleGuard(ctx context.Context, machine string, self string) error
	EnsureTodosLoaded(ctx context.Context) error
	InternalFleetAutonomyCallerOK(ctx context.Context, machine string, session string) bool
	IsGuest(ctx context.Context, machine string, session string) bool
	IsPageRoutineConversation(ctx context.Context, machine string, session string) bool
	// KnownSpace returns the caller's conversation space.
	KnownSpace(ctx context.Context, self string) (string, error)
	// Leaders are the directions the saved settings name; false when the settings could not be read.
	Leaders(ctx context.Context) ([]string, bool)
	// MainOn says whether session on machine is the main conversation, on the machine the saved settings route it to.
	MainOn(ctx context.Context, machine string, session string) bool
	// OwnerTurnTexts are the words of the latest turn of (machine, session) that the owner verifiably sent (#21455).
	OwnerTurnTexts(ctx context.Context, machine string, session string) ([]string, bool)
	// TodoTitle is the title of to-do id as it is now; false when there is no such to-do.
	TodoTitle(id string) (string, bool)
	TodosChanged(ctx context.Context)
	// ToolsNamed are the MCP tools of these names, in the tool language.
	ToolsNamed(ctx context.Context, names ...string) []proto.Tool
	// TrackTitle is the title of the registered track slug, archived or not; false when there is none.
	TrackTitle(ctx context.Context, slug string) (string, bool)
	// WaitPreparedCard pairs an approval card with the operation it authorizes.
	WaitPreparedCard(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error)
	// WatchesChanged tells the apps that the watch rules changed.
	WatchesChanged(ctx context.Context)
}

// Component is the external sources on a Host. It holds no state of its own: the bindings, the policies and the watch
// rules are the store's.
type Component struct {
	host           Host
	onSendFact     func(connectorwire.SentAsUser, int64)
	isLeaderCaller func(context.Context, string, string) bool
}

// New is the external sources on h.
func New(h Host) *Component { return &Component{host: h} }

// WithSendFactNotifier registers an async post-settlement send fact observer.
func (c *Component) WithSendFactNotifier(fn func(connectorwire.SentAsUser, int64)) *Component {
	c.onSendFact = fn
	return c
}

// WithLeaderCaller registers a predicate identifying direction leaders permitted to call external_sources_read.
func (c *Component) WithLeaderCaller(fn func(context.Context, string, string) bool) *Component {
	c.isLeaderCaller = fn
	return c
}

func (c *Component) notifySendFact(row connectorwire.SentAsUser, settledSeq int64) {
	if c == nil || c.onSendFact == nil {
		return
	}
	c.onSendFact(row, settledSeq)
}
