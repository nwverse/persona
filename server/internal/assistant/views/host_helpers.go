package views

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errOutboundGateUnavailable         = errors.New("outbound confirmation gate unavailable")
	errConversationDeliveryUnavailable = errors.New("conversation delivery unavailable")
	errSidebarUnavailable              = errors.New("sidebar navigation unavailable")
)

// WithAssistantID wires the manager-id reader (Service.id) so AssistantID leaves Host.
// A nil reader defaults to "" (built-in assistant).
func WithAssistantID(fn func() string) Option {
	return func(c *Component) { c.assistantIDFn = fn }
}

// WithPageRoutines wires the page-routine collaborator (pageroutine.Component with request-scoped capture).
func WithPageRoutines(fn func() PageRoutines) Option {
	return func(c *Component) { c.pageRoutinesFn = fn }
}

// WithSchedule wires the narrow schedule collaborator for watch-page manual refresh (*schedule.Component).
func WithSchedule(fn func() ScheduleRefresh) Option {
	return func(c *Component) { c.scheduleFn = fn }
}

// WithTimelineModels wires the narrow models collaborator for the timeline importance judge (*models.Component).
func WithTimelineModels(fn func() TimelineModels) Option {
	return func(c *Component) { c.timelineModelsFn = fn }
}

// WithTimelineHistory wires the durable conversation history store reader (durablehistory.Component.DB).
func WithTimelineHistory(fn func(context.Context) TimelineHistoryStore) Option {
	return func(c *Component) { c.timelineHistoryFn = fn }
}

// WithModuleCardAction wires the module-owned card-action dispatcher (Health and owner-words progress).
func WithModuleCardAction(fn ModuleCardActionHandler) Option {
	return func(c *Component) { c.moduleCardActionFn = fn }
}

// WithLogicalHistory wires the independent logical-history collaborator (*logicalhistory.Component) for logical
// timeline paging, canonical machine ids, and physical machine equivalence.
func WithLogicalHistory(fn func() LogicalHistory) Option {
	return func(c *Component) { c.logicalHistoryFn = fn }
}

// WithOutboundGate wires the independent outbound confirmation gate (*outboundonce.Gate) for dashboard mutations.
// Omitting it or returning nil fails closed with an error without mutating any dashboard.
func WithOutboundGate(fn func() OutboundConfirmer) Option {
	return func(c *Component) { c.outboundGateFn = fn }
}

// WithTimelineSignals wires the live fleet pending-interaction and open-task-plan readers used to anchor timeline
// highlights. Either reader may be nil and defaults to returning no items.
func WithTimelineSignals(
	pending func(machine, session string) []proto.Interaction,
	openPlans func(ctx context.Context, session string) []time.Time,
) Option {
	return func(c *Component) {
		c.pendingInteractionsFn = pending
		c.openTaskPlansFn = openPlans
	}
}

// WithMainChat wires the main-conversation reader (machine, session) from effective assistant settings.
// Omitting it returns ("", ""), failing closed so no conversation is mistaken for main and no tap redirects blindly.
func WithMainChat(fn func(ctx context.Context) (string, string)) Option {
	return func(c *Component) { c.mainChatFn = fn }
}

// WithViewSettings wires the read-only assistant settings snapshot reader (dashboards, timeline highlights, timezone).
// Omitting it or passing nil fails closed with the zero SettingsView (dashboards off, timeline highlights off, UTC).
func WithViewSettings(fn func(ctx context.Context) SettingsView) Option {
	return func(c *Component) { c.viewSettingsFn = fn }
}

// WithConversationDelivery wires the conversation availability check, conversation-scoped event publisher, owner send
// preparation, and session.send_once sender. Omitting it or passing nil callbacks fails closed with an unavailable
// error for availability/send calls and treats event publishing as a safe no-op.
func WithConversationDelivery(
	available func(ctx context.Context, machine string, id string) error,
	event func(ctx context.Context, conversation string, ev any),
	prepareOwnerSend func(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error,
	sendOnce func(ctx context.Context, machine string, params map[string]any) error,
) Option {
	return func(c *Component) {
		c.conversationAvailableFn = available
		c.conversationEventFn = event
		c.prepareOwnerSendFn = prepareOwnerSend
		c.sendOnceFn = sendOnce
	}
}

// WithSidebar wires the sidebar navigation updater for kept or pinned dashboard pages.
// Omitting it or passing nil fails closed with an unavailable error.
func WithSidebar(fn func(ctx context.Context, keys []string) error) Option {
	return func(c *Component) { c.showInSidebarFn = fn }
}

// WithCallerSpace wires the caller-space resolver for dashboard tool invocations.
// Omitting it or passing nil returns "" (no space claimed), preserving PageOwnerSpaceHidden space isolation.
func WithCallerSpace(fn func(ctx context.Context, machine string, self string) string) Option {
	return func(c *Component) { c.agentCallerSpaceFn = fn }
}

func (c *Component) assistantID() string {
	if c.assistantIDFn != nil {
		return c.assistantIDFn()
	}
	return ""
}

func (c *Component) pageRoutines() PageRoutines {
	if c.pageRoutinesFn == nil {
		panic("views.Component: nil PageRoutines collaborator")
	}
	pr := c.pageRoutinesFn()
	if pr == nil {
		panic("views.Component: nil PageRoutines collaborator")
	}
	return pr
}

func (c *Component) schedule() ScheduleRefresh {
	if c.scheduleFn == nil {
		panic("views.Component: nil ScheduleRefresh collaborator")
	}
	return c.scheduleFn()
}

func (c *Component) timelineModels() TimelineModels {
	if c.timelineModelsFn == nil {
		panic("views.Component: nil TimelineModels collaborator")
	}
	return c.timelineModelsFn()
}

func (c *Component) timelineHistory(ctx context.Context) TimelineHistoryStore {
	if c.timelineHistoryFn == nil {
		return nil
	}
	return c.timelineHistoryFn(ctx)
}

func (c *Component) handleModuleCardAction(w http.ResponseWriter, r *http.Request, st ViewActionStore, conversation, key string, in wire.ViewActionInput) bool {
	if c.moduleCardActionFn == nil {
		return false
	}
	return c.moduleCardActionFn(w, r, st, conversation, key, in)
}

func (c *Component) logicalHistory() LogicalHistory {
	if c == nil || c.logicalHistoryFn == nil {
		return nil
	}
	return c.logicalHistoryFn()
}

func (c *Component) canonicalMachine(machine string) string {
	if lh := c.logicalHistory(); lh != nil {
		return lh.CanonicalMachine(machine)
	}
	return machine
}

func (c *Component) sameMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if lh := c.logicalHistory(); lh != nil {
		if phys := lh.PhysicalDevices(); phys != nil {
			return conversationhistory.SamePhysicalMachine(phys, a, b)
		}
	}
	return a == b
}

func (c *Component) logicalTimelinePage(ctx context.Context, conv *db.LogicalConversation, before *int, limit int) ([]proto.Item, bool, error) {
	if c == nil || c.host == nil || conv == nil {
		return nil, false, nil
	}
	lh := c.logicalHistory()
	if lh == nil {
		return nil, false, nil
	}
	st, ok := c.host.Store().(ports.LogicalConversationStore)
	if !ok {
		return nil, false, nil
	}
	page, err := lh.Page(ctx, st, conv, durablehistory.Params{SessionID: conv.SessionID, Before: before, Limit: limit, LazyImages: true})
	if err != nil {
		return nil, false, err
	}
	return page.Items, page.HasMore != nil && *page.HasMore, nil
}

func (c *Component) confirmOutboundOrErr(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error {
	if c == nil || c.outboundGateFn == nil {
		return errOutboundGateUnavailable
	}
	gate := c.outboundGateFn()
	if gate == nil {
		return errOutboundGateUnavailable
	}
	ok, outcome, err := gate.ConfirmTo(ctx, machine, self, targetMachine, targetSession, false, tool, text, summary, args)
	if err == nil && !ok {
		return errors.New(outboundonce.NotDone(outcome, "The user declined on the phone: "+nothing+".", nothing))
	}
	return err
}

func (c *Component) pendingInteractionsForSession(machine, session string) []proto.Interaction {
	if c == nil || c.pendingInteractionsFn == nil {
		return nil
	}
	return c.pendingInteractionsFn(machine, session)
}

func (c *Component) openTaskPlansForSession(ctx context.Context, session string) []time.Time {
	if c == nil || c.openTaskPlansFn == nil {
		return nil
	}
	return c.openTaskPlansFn(ctx, session)
}

func (c *Component) mainChat(ctx context.Context) (string, string) {
	if c == nil || c.mainChatFn == nil {
		return "", ""
	}
	return c.mainChatFn(ctx)
}

func (c *Component) viewSettings(ctx context.Context) SettingsView {
	if c == nil || c.viewSettingsFn == nil {
		return SettingsView{}
	}
	return c.viewSettingsFn(ctx)
}

func (c *Component) conversationAvailable(ctx context.Context, machine, id string) error {
	if c == nil || c.conversationAvailableFn == nil {
		return errConversationDeliveryUnavailable
	}
	return c.conversationAvailableFn(ctx, machine, id)
}

func (c *Component) conversationEvent(ctx context.Context, conversation string, ev any) {
	if c == nil || c.conversationEventFn == nil {
		return
	}
	c.conversationEventFn(ctx, conversation, ev)
}

func (c *Component) prepareOwnerSend(ctx context.Context, machine, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error {
	if c == nil || c.prepareOwnerSendFn == nil {
		return errConversationDeliveryUnavailable
	}
	return c.prepareOwnerSendFn(ctx, machine, conversation, params, lang, preempt)
}

func (c *Component) sendOnce(ctx context.Context, machine string, params map[string]any) error {
	if c == nil || c.sendOnceFn == nil {
		return errConversationDeliveryUnavailable
	}
	return c.sendOnceFn(ctx, machine, params)
}

func (c *Component) showInSidebar(ctx context.Context, keys []string) error {
	if c == nil || c.showInSidebarFn == nil {
		return errSidebarUnavailable
	}
	return c.showInSidebarFn(ctx, keys)
}

func (c *Component) agentCallerSpace(ctx context.Context, machine, self string) string {
	if c == nil || c.agentCallerSpaceFn == nil {
		return ""
	}
	return c.agentCallerSpaceFn(ctx, machine, self)
}
