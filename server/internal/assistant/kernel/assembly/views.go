package assembly

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ViewsPorts are the settings, fleet, task-plan, history, boundary and send questions the cards, pages and timeline
// ask of the root. The exported alias names an unexported constructor record, keeping the composition API explicit
// without adding an exported-field record to the domain ratchet.
type ViewsPorts = viewsPorts

type viewsPorts struct {
	AgentCallerSpace              func(ctx context.Context, machine string, self string) string
	BroadcastFeedItem             func(ctx context.Context, conversation string, item assistantwire.FeedItem)
	CanonicalMachine              func(machine string) string
	ConfirmOutboundOrErr          func(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	ConversationAvailable         func(ctx context.Context, machine string, id string) error
	ConversationEvent             func(ctx context.Context, conversation string, ev any)
	LogicalTimelinePage           func(ctx context.Context, conversation *db.LogicalConversation, before *int, limit int) (items []proto.Item, hasMore bool, err error)
	MainChat                      func(ctx context.Context) (string, string)
	OpenTaskPlansForSession       func(ctx context.Context, session string) []time.Time
	PageCallerBlock               func(ctx context.Context, machine, session string, listing, full bool) views.PageCallerGuard
	PageOwnerSpaceHidden          func(ctx context.Context, callerSpace, ownerRef string) bool
	PendingInteractionsForSession func(machine string, session string) []proto.Interaction
	PrepareOwnerSend              func(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error
	RedactPageAlert               func(ctx context.Context, l i18n.Lang, ownerRef, title, body string) (string, string)
	SameMachine                   func(a string, b string) bool
	SendOnce                      func(ctx context.Context, machine string, params map[string]any) error
	ShowInSidebar                 func(ctx context.Context, keys []string) error
	ViewSettings                  func(ctx context.Context) views.SettingsView
}

// NewViews constructs the views component on the root's narrow ports and construction options. Required authorization
// ports are verified at construction time so none can be silently dropped.
func NewViews(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, p ViewsPorts, opts ...views.Option) *views.Component {
	requireViewsPorts(base, routes, sessions, p)
	return views.New(viewsHost{Base: base, Routes: routes, SessionLookup: sessions, viewsPorts: p}, opts...)
}

func requireViewsPorts(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, p ViewsPorts) {
	requirePorts("NewViews",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"SessionLookup", sessions != nil},
		portCheck{"PageCallerBlock", p.PageCallerBlock != nil},
		portCheck{"PageOwnerSpaceHidden", p.PageOwnerSpaceHidden != nil},
		portCheck{"RedactPageAlert", p.RedactPageAlert != nil},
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

func (h viewsHost) LogicalTimelinePage(ctx context.Context, conversation *db.LogicalConversation, before *int, limit int) ([]proto.Item, bool, error) {
	return h.viewsPorts.LogicalTimelinePage(ctx, conversation, before, limit)
}

func (h viewsHost) MainChat(ctx context.Context) (string, string) { return h.viewsPorts.MainChat(ctx) }

func (h viewsHost) OpenTaskPlansForSession(ctx context.Context, session string) []time.Time {
	return h.viewsPorts.OpenTaskPlansForSession(ctx, session)
}

func (h viewsHost) PageCallerBlock(ctx context.Context, machine, session string, listing, full bool) views.PageCallerGuard {
	return h.viewsPorts.PageCallerBlock(ctx, machine, session, listing, full)
}

func (h viewsHost) PageOwnerSpaceHidden(ctx context.Context, callerSpace, ownerRef string) bool {
	return h.viewsPorts.PageOwnerSpaceHidden(ctx, callerSpace, ownerRef)
}

func (h viewsHost) PendingInteractionsForSession(machine string, session string) []proto.Interaction {
	return h.viewsPorts.PendingInteractionsForSession(machine, session)
}

func (h viewsHost) PrepareOwnerSend(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error {
	return h.viewsPorts.PrepareOwnerSend(ctx, machine, conversation, params, lang, preempt)
}

func (h viewsHost) RedactPageAlert(ctx context.Context, l i18n.Lang, ownerRef, title, body string) (string, string) {
	return h.viewsPorts.RedactPageAlert(ctx, l, ownerRef, title, body)
}

func (h viewsHost) SameMachine(a string, b string) bool { return h.viewsPorts.SameMachine(a, b) }

func (h viewsHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.viewsPorts.SendOnce(ctx, machine, params)
}

func (h viewsHost) ShowInSidebar(ctx context.Context, keys []string) error {
	return h.viewsPorts.ShowInSidebar(ctx, keys)
}

func (h viewsHost) ViewSettings(ctx context.Context) views.SettingsView {
	return h.viewsPorts.ViewSettings(ctx)
}
