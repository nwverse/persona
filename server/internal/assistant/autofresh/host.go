// Package autofresh opens a fresh segment for Assistant conversations after a permanent
// compaction refusal or under the optional idle rotation policy for long-lived conversations
// (docs/assistant/assistant.md "Automatic idle fresh-segment rotation"): a loop that once a minute looks at the main
// conversation and the direction leaders the policy names, finds those idle enough, probes their active segment's
// compactions and items, and opens an automatic conversations_switch batch that moves each onto a clean empty physical
// segment under the same logical conversation; what a settled batch leaves (cooldown, backoff, pruning); and the last
// rotation's receipt a conversation shows. It moved out of the root package as one component (#7891): it reaches the
// rest of the assistant only through its Host and direct subpackage collaborators, and the root reaches it only through
// its exported names. It holds no state of its own: its book is the conversation switch book's (convswitch's Rotations),
// and the policy it runs under stays in the root, read from the owner's settings and the manager's config
// (auto_fresh_segment_settings.go).
//
//persona:layer application
package autofresh

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autocompact"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the rotation asks of the assistant root beyond platform.Base and direct subpackage collaborators
// (docs/server/architecture.md "The assistant root package"). The root's auto_fresh_segment_settings.go supplies the
// narrow ports; kernel/assembly implements the Host and registers the minute loop.
type Host interface {
	platform.Base

	// Policy is the rotation policy in force: the owner's saved settings over the manager's config; the zero Policy
	// (off) when they cannot be read or are invalid.
	Policy() segmentrotate.Policy
	// Roles is the owner's settings as the rotation reads them.
	Roles(ctx context.Context) Roles
	// Rotates says whether the owner's settings, with the manager's config, rotate conversation sid on machine.
	Rotates(ctx context.Context, machine string, sid string) bool
	// TargetMachine is the machine conversation sid runs on, or "" when sid is an outside direction's or one that has
	// ended, which the rotation leaves alone.
	TargetMachine(ctx context.Context, sid string) string
}

// Option configures direct subpackage collaborators and runtime readers on a Component.
type Option func(*Component)

// Component is the idle rotation on its Host. It holds no state: a sweep's cooldowns and probes live in the
// conversation switch book's Rotations, and its batches in the switch book's saved state.
type Component struct {
	host             Host
	convswitchOf     func() *convswitch.Component
	logicalHistoryOf func() *logicalhistory.Component
	modelsOf         func() *models.Component
	mainAutoCompact  *maincompact.Book
	autoCompactOf    func() *autocompact.Component
	relaysOf         func() *relay.Ledger
	meetingHooksOf   func() *meetingbook.Hooks
	guestsOf         func() *meetingbook.Port
	stopping         *atomic.Bool
	historyTimeoutOf func() time.Duration

	// Package-internal test hooks; nil in production.
	busyHook     func(machine, id string, row proto.Session) bool
	preparedHook func(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool
	guestHook    func(ctx context.Context, machine, session string) bool
	meetingHook  func(machine, session string) bool
	questionHook func(machine, sid string) bool
	queuedHook   func(id string) int
}

// New is the component on h with its wired collaborators.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
