// Package logicalhistory is a conversation's history as the manager reads it across the conversation's segments, and
// the branches it keeps of it (docs/assistant/assistant.md "Logical assistant conversations", docs/protocol/protocol.md
// "History branches and in-place edit projection (#18238)"): a logical conversation's pages, single items and images,
// user-input index, user-input previews, window of items around a position and handoff, each read from its physical
// sources and checked against a switch that moved them; and the branches a rewind or an edit leaves (the snapshot taken
// before a rewind reaches the node, the overlay of versions on session.items, an archived item a client still asks for,
// the feed cards a branch hides, and the branch route). It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only through its
// Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package logicalhistory

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/contextbudget"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what logical history takes from the rest of the assistant: the platform's base and routes, and what it asks
// of the other parts in its own words (docs/server/architecture.md "The assistant root package"). The kernel/assembly
// logical-history adapter implements it.
type Host interface {
	platform.Base
	platform.Routes

	// ConversationAvailable refuses a conversation that is deleted or protected.
	ConversationAvailable(ctx context.Context, machine string, id string) error
	// HistoryAnswer is durable history's answer to a read of machine's conversation; false when it does not answer it.
	HistoryAnswer(ctx context.Context, machine string, method string, raw json.RawMessage) (json.RawMessage, bool, error)
	// ListedSession is machine's session sid as it lists it, marked an assistant's by its machine; false when the
	// machine lists none.
	ListedSession(ctx context.Context, machine string, sid string) (proto.Session, bool)
	// LogicalRewind hands a rewind to the logical conversation the call names, through its own transport; false when
	// the call is not a logical conversation's.
	LogicalRewind(ctx context.Context, machine string, call devicewire.NodeCall) (json.RawMessage, bool, error)
	// ReadPhysical reads one physical source of a logical conversation on machine, without writing to it.
	ReadPhysical(ctx context.Context, machine string, method string, params any) (json.RawMessage, error)
	// Refusal is a logical conversation's refusal with its code, in the request's language.
	Refusal(ctx context.Context, code string) error
}

// PendingInteractionsFunc enumerates the live fleet interactions for one session. The root supplies it from its
// in-memory fleet mirror so the background fold's O(1) active-card boundary needs no extra database scan. A nil
// function means the component folds with transcript-intrinsic boundaries only (unpaired calls and terminal signals).
type PendingInteractionsFunc func(machine, sid string) []proto.Interaction

// OpenPlanIDsFunc enumerates the task-plan ids still open and awaiting the owner's Start for one session.
type OpenPlanIDsFunc func(ctx context.Context, machine, sid string) []string

// Option configures a Component at construction.
type Option func(*Component)

// WithPendingInteractions supplies the live fleet interactions used to keep active approval/decision/plan rounds
// visible during background folding.
func WithPendingInteractions(f PendingInteractionsFunc) Option {
	return func(c *Component) { c.pendingInteractions = f }
}

// WithOpenPlanIDs supplies the open task-plan ids used to keep a waiting Start card visible during background folding.
func WithOpenPlanIDs(f OpenPlanIDsFunc) Option {
	return func(c *Component) { c.openPlanIDs = f }
}

// OwnerSettingFunc reads one on/off setting of the owner.
type OwnerSettingFunc func(ctx context.Context) bool

// WithReplyMarks marks the formal replies of automated rounds on live pushes (reply_marks.go) while the owner folds
// those rounds in the conversation and does not move them to Notifications. Without it pushes go out as they came.
func WithReplyMarks(folds, detaches OwnerSettingFunc) Option {
	return func(c *Component) {
		c.replyMarksOn = func(ctx context.Context) bool { return folds(ctx) && !detaches(ctx) }
	}
}

// WithDeviceServices supplies the device, physical-call and machine-identity port.
func WithDeviceServices(d DeviceServices) Option {
	return func(c *Component) { c.devices = d }
}

// WithDeliveryServices supplies the relay, wake and execution-snapshot port.
func WithDeliveryServices(d DeliveryServices) Option {
	return func(c *Component) { c.delivery = d }
}

// WithHistoryFeedServices supplies the history wake, feed and node-session projection port.
func WithHistoryFeedServices(d HistoryFeedServices) Option {
	return func(c *Component) { c.historyFeed = d }
}

// WithModelServices supplies the model-selection and execution-target port.
func WithModelServices(d ModelServices) Option {
	return func(c *Component) { c.models = d }
}

// WithSupervisionServices supplies the supervision-role, visitor and authoritative pending-interaction port.
func WithSupervisionServices(d SupervisionServices) Option {
	return func(c *Component) { c.supervision = d }
}

// WithSpaceDirectionServices supplies the direction, space, process-policy and fallback port.
func WithSpaceDirectionServices(d SpaceDirectionServices) Option {
	return func(c *Component) { c.spaces = d }
}

// WithScheduleServices supplies the schedule wake and follow-up guard port.
func WithScheduleServices(d ScheduleServices) Option {
	return func(c *Component) { c.schedule = d }
}

// WithSwitchPlatformServices supplies switch settings, enablement and shared error sentinels.
func WithSwitchPlatformServices(d SwitchPlatformServices) Option {
	return func(c *Component) { c.platform = d }
}

// WithCollaborators wires independent Core collaborators onto Component without routing them through Host:
// durableHistory marks rewound sessions changed and wakes its sweep; hub supplies the hub transport for live node
// events and device-less fallback calls. Any nil or nil-returning collaborator fails closed without panicking.
func WithCollaborators(durableHistory func() *durablehistory.Component, hub func() ports.Hub) Option {
	return func(c *Component) {
		c.durableHistory = durableHistory
		c.hubOf = hub
	}
}

// WithBranchFeed wires branch feed collaborators onto Component without routing them through Host:
// cached copies feed cards from the in-memory feed without a database, raw reads a conversation's stored feed cards
// since a time, and present transforms a branch's feed cards in place before returning them. Nil callbacks are no-ops.
func WithBranchFeed(
	cached func(conversation string, ids []proto.FeedID) []assistantwire.FeedItem,
	raw func(ctx context.Context, conversation string, since time.Time) ([]assistantwire.FeedItem, error),
	present func(ctx context.Context, items []assistantwire.FeedItem),
) Option {
	return func(c *Component) {
		c.cachedFeedFn = cached
		c.rawFeedFn = raw
		c.presentFeedFn = present
	}
}

// WithSupersedeQuotes wires quote invalidation for items truncated by a rewind or in-place edit.
// A nil callback is a no-op.
func WithSupersedeQuotes(f func(ctx context.Context, conversation string, truncatedIDs []string)) Option {
	return func(c *Component) { c.supersedeQuotesFn = f }
}

// WithHiddenFromExtension wires extension-visibility gating for branch reads.
// When unset or nil, extension requests fail closed (treated as hidden) so privacy boundaries never weaken.
func WithHiddenFromExtension(f func(ctx context.Context, id string) bool) Option {
	return func(c *Component) { c.hiddenFromExtensionFn = f }
}

// WithConversationRoles wires main-conversation and supervisor-role predicates onto Component.
// Nil predicates fail closed (returning false).
func WithConversationRoles(
	isMain func(ctx context.Context, machine, sid string) bool,
	supervises func(ctx context.Context, id string) bool,
) Option {
	return func(c *Component) {
		c.isMainFn = isMain
		c.supervisesFn = supervises
	}
}

// Component is logical history and the logical write core, with the branches' book: the edit groups a send names for a
// while, the branches kept in memory when the assistant runs without a database, and the logical device state (the
// cached index, running switches, watches and follow handoffs) this component alone writes.
type Component struct {
	host                  Host
	devices               DeviceServices
	delivery              DeliveryServices
	historyFeed           HistoryFeedServices
	models                ModelServices
	supervision           SupervisionServices
	spaces                SpaceDirectionServices
	schedule              ScheduleServices
	platform              SwitchPlatformServices
	durableHistory        func() *durablehistory.Component
	hubOf                 func() ports.Hub
	cachedFeedFn          func(conversation string, ids []proto.FeedID) []assistantwire.FeedItem
	rawFeedFn             func(ctx context.Context, conversation string, since time.Time) ([]assistantwire.FeedItem, error)
	presentFeedFn         func(ctx context.Context, items []assistantwire.FeedItem)
	supersedeQuotesFn     func(ctx context.Context, conversation string, truncatedIDs []string)
	hiddenFromExtensionFn func(ctx context.Context, id string) bool
	isMainFn              func(ctx context.Context, machine, sid string) bool
	supervisesFn          func(ctx context.Context, id string) bool
	branches              branchBook
	rewound               rewoundMessages
	logical               LogicalDeviceState
	pendingInteractions   PendingInteractionsFunc
	openPlanIDs           OpenPlanIDsFunc
	replyMarksOn          OwnerSettingFunc
	replyMarks            replyMarkBook
	contexts              contextbudget.Book // each conversation's last assistant.context answer
	events                eventQueue
	backfillSlots         chan struct{} // bounded concurrent session.echo receipt item_id writes
}

// New is logical history on h with empty books; write/switch ports are injected per domain via With*Services options.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h, backfillSlots: make(chan struct{}, 4)}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) canonical(machine string) string {
	if c != nil && c.devices != nil {
		if d := c.devices.DeviceLayer(); d != nil {
			return d.Canonical(machine)
		}
	}
	return machine
}

// CanonicalMachine returns the canonical machine id as the manager keeps it through the active device layer
// (preserving logical conversation root ids when wrapped by LogicalDevices), or machine itself without a device layer.
func (c *Component) CanonicalMachine(machine string) string { return c.canonical(machine) }

func (c *Component) physicalLogicalConversation(ctx context.Context, st ports.LogicalConversationStore, machine, session string) (*db.LogicalConversation, error) {
	if st == nil {
		return nil, nil
	}
	return conversationhistory.PhysicalConversation(ctx, st.LogicalConversation, conversationhistory.PhysicalAliases(c.PhysicalDevices(), machine), session)
}

func (c *Component) historyRewound(machine, sid string) {
	if c == nil || c.durableHistory == nil {
		return
	}
	if dh := c.durableHistory(); dh != nil {
		dh.MarkChanged(machine, sid)
		dh.Wake()
	}
}

func (c *Component) hub() ports.Hub {
	if c == nil || c.hubOf == nil {
		return nil
	}
	return c.hubOf()
}

func (c *Component) cachedFeed(conversation string, ids []proto.FeedID) []assistantwire.FeedItem {
	if c == nil || c.cachedFeedFn == nil {
		return nil
	}
	return c.cachedFeedFn(conversation, ids)
}

func (c *Component) rawFeed(ctx context.Context, conversation string, since time.Time) ([]assistantwire.FeedItem, error) {
	if c == nil || c.rawFeedFn == nil {
		return nil, nil
	}
	return c.rawFeedFn(ctx, conversation, since)
}

func (c *Component) presentFeed(ctx context.Context, items []assistantwire.FeedItem) {
	if c == nil || c.presentFeedFn == nil {
		return
	}
	c.presentFeedFn(ctx, items)
}

func (c *Component) supersedeQuotes(ctx context.Context, conversation string, truncatedIDs []string) {
	if c == nil || c.supersedeQuotesFn == nil {
		return
	}
	c.supersedeQuotesFn(ctx, conversation, truncatedIDs)
}

func (c *Component) hiddenFromExtension(ctx context.Context, id string) bool {
	if c == nil || c.hiddenFromExtensionFn == nil {
		return true
	}
	return c.hiddenFromExtensionFn(ctx, id)
}

func (c *Component) isMain(ctx context.Context, machine, sid string) bool {
	if c == nil || c.isMainFn == nil {
		return false
	}
	return c.isMainFn(ctx, machine, sid)
}

func (c *Component) supervises(ctx context.Context, id string) bool {
	if c == nil || c.supervisesFn == nil {
		return false
	}
	return c.supervisesFn(ctx, id)
}

func (sw *Component) switchStore() LogicalSwitchStore {
	if sw == nil || sw.host == nil {
		return nil
	}
	st, _ := sw.host.Store().(LogicalSwitchStore)
	return st
}
