package assembly

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ViewsPorts are the settings, fleet, task-plan, schedule, history and send questions the cards, pages and timeline
// ask of the root. The exported alias names an unexported constructor record, keeping the composition API explicit
// without adding an exported-field record to the domain ratchet.
type ViewsPorts = viewsPorts

type viewsPorts struct {
	AgentCallerSpace              func(ctx context.Context, machine string, self string) string
	AssistantID                   func() string
	BroadcastFeedItem             func(ctx context.Context, conversation string, item assistantwire.FeedItem)
	CanonicalMachine              func(machine string) string
	ConfirmOutboundOrErr          func(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	ConversationAvailable         func(ctx context.Context, machine string, id string) error
	ConversationEvent             func(ctx context.Context, conversation string, ev any)
	ConversationSpace             func(ctx context.Context, id string) (string, bool)
	DenyMainRead                  func(ctx context.Context, space string) bool
	ExitRedacts                   func(ctx context.Context, text string, sid string, space string) bool
	GuestOf                       func(ctx context.Context, machine string, session string) ([]string, bool, error)
	HandleModuleCardAction        func(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation string, key string, in wire.ViewActionInput) bool
	IsBackgroundSupervisor        func(ctx context.Context, session string) bool
	TimelineHistory               func(ctx context.Context) views.TimelineHistoryStore
	MainChat                      func(ctx context.Context) (string, string)
	OpenTaskPlansForSession       func(ctx context.Context, session string) []time.Time
	OutwardReader                 func(ctx context.Context, machine string, session string) bool
	PrepareOwnerSend              func(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error
	PageRoutines                  func() views.PageRoutines
	PendingInteractionsForSession func(machine string, session string) []proto.Interaction
	LogicalTimelinePage           func(ctx context.Context, conversation *db.LogicalConversation, before *int, limit int) (items []proto.Item, hasMore bool, err error)
	RedactedNotice                func(ctx context.Context, l i18n.Lang, space string) (string, string)
	SameMachine                   func(a string, b string) bool
	Schedule                      func() views.ScheduleRefresh
	SendOnce                      func(ctx context.Context, machine string, params map[string]any) error
	ShowInSidebar                 func(ctx context.Context, keys []string) error
	StartingPageScope             func(ctx context.Context, machine, session string) (outward, routine, starting bool)
	TimelineModels                func() views.TimelineModels
	ViewSettings                  func(ctx context.Context) views.SettingsView
}

// NewViews constructs the views component on the root's narrow ports. Required collaborator and authorization ports
// are verified at construction time so none can be silently dropped.
func NewViews(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, p ViewsPorts) *views.Component {
	requireViewsPorts(base, routes, sessions, p)
	return views.New(viewsHost{Base: base, Routes: routes, SessionLookup: sessions, viewsPorts: p})
}

func requireViewsPorts(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, p ViewsPorts) {
	requirePorts("NewViews",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"SessionLookup", sessions != nil},
		portCheck{"PageRoutines", p.PageRoutines != nil},
		portCheck{"StartingPageScope", p.StartingPageScope != nil},
	)
}

type viewsHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	viewsPorts
}

var _ views.Host = viewsHost{}

func (h viewsHost) AgentCallerSpace(ctx context.Context, machine string, self string) string {
	return h.viewsPorts.AgentCallerSpace(ctx, machine, self)
}

func (h viewsHost) AssistantID() string { return h.viewsPorts.AssistantID() }

func (h viewsHost) BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem) {
	h.viewsPorts.BroadcastFeedItem(ctx, conversation, item)
}

func (h viewsHost) CanonicalMachine(machine string) string {
	return h.viewsPorts.CanonicalMachine(machine)
}

func (h viewsHost) ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error {
	return h.viewsPorts.ConfirmOutboundOrErr(ctx, machine, self, targetMachine, targetSession, tool, text, summary, args, nothing)
}

func (h viewsHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.viewsPorts.ConversationAvailable(ctx, machine, id)
}

func (h viewsHost) ConversationEvent(ctx context.Context, conversation string, ev any) {
	h.viewsPorts.ConversationEvent(ctx, conversation, ev)
}

func (h viewsHost) ConversationSpace(ctx context.Context, id string) (string, bool) {
	return h.viewsPorts.ConversationSpace(ctx, id)
}

func (h viewsHost) DenyMainRead(ctx context.Context, space string) bool {
	return h.viewsPorts.DenyMainRead(ctx, space)
}

func (h viewsHost) ExitRedacts(ctx context.Context, text string, sid string, space string) bool {
	return h.viewsPorts.ExitRedacts(ctx, text, sid, space)
}

func (h viewsHost) GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error) {
	return h.viewsPorts.GuestOf(ctx, machine, session)
}

func (h viewsHost) HandleModuleCardAction(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation string, key string, in wire.ViewActionInput) bool {
	return h.viewsPorts.HandleModuleCardAction(w, r, st, conversation, key, in)
}

func (h viewsHost) IsBackgroundSupervisor(ctx context.Context, session string) bool {
	return h.viewsPorts.IsBackgroundSupervisor(ctx, session)
}

func (h viewsHost) TimelineHistory(ctx context.Context) views.TimelineHistoryStore {
	return h.viewsPorts.TimelineHistory(ctx)
}

func (h viewsHost) MainChat(ctx context.Context) (string, string) { return h.viewsPorts.MainChat(ctx) }

func (h viewsHost) OpenTaskPlansForSession(ctx context.Context, session string) []time.Time {
	return h.viewsPorts.OpenTaskPlansForSession(ctx, session)
}

func (h viewsHost) OutwardReader(ctx context.Context, machine string, session string) bool {
	return h.viewsPorts.OutwardReader(ctx, machine, session)
}

func (h viewsHost) PrepareOwnerSend(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error {
	return h.viewsPorts.PrepareOwnerSend(ctx, machine, conversation, params, lang, preempt)
}

func (h viewsHost) PageRoutines() views.PageRoutines {
	pr := h.viewsPorts.PageRoutines()
	if pr == nil {
		panic("assembly.viewsHost: nil PageRoutines collaborator")
	}
	return pr
}

func (h viewsHost) PendingInteractionsForSession(machine string, session string) []proto.Interaction {
	return h.viewsPorts.PendingInteractionsForSession(machine, session)
}

func (h viewsHost) LogicalTimelinePage(ctx context.Context, conversation *db.LogicalConversation, before *int, limit int) ([]proto.Item, bool, error) {
	return h.viewsPorts.LogicalTimelinePage(ctx, conversation, before, limit)
}

func (h viewsHost) RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	return h.viewsPorts.RedactedNotice(ctx, l, space)
}

func (h viewsHost) SameMachine(a string, b string) bool { return h.viewsPorts.SameMachine(a, b) }

func (h viewsHost) Schedule() views.ScheduleRefresh { return h.viewsPorts.Schedule() }

func (h viewsHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.viewsPorts.SendOnce(ctx, machine, params)
}

func (h viewsHost) ShowInSidebar(ctx context.Context, keys []string) error {
	return h.viewsPorts.ShowInSidebar(ctx, keys)
}

func (h viewsHost) StartingPageScope(ctx context.Context, machine, session string) (outward, routine, starting bool) {
	return h.viewsPorts.StartingPageScope(ctx, machine, session)
}

func (h viewsHost) TimelineModels() views.TimelineModels { return h.viewsPorts.TimelineModels() }

func (h viewsHost) ViewSettings(ctx context.Context) views.SettingsView {
	return h.viewsPorts.ViewSettings(ctx)
}
