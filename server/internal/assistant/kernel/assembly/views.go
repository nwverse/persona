package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ViewsPorts are the settings, boundary, sidebar and send questions the cards, pages and timeline
// ask of the root. The exported alias names an unexported constructor record, keeping the composition API explicit
// without adding an exported-field record to the domain ratchet.
type ViewsPorts = viewsPorts

type viewsPorts struct {
	AgentCallerSpace      func(ctx context.Context, machine string, self string) string
	ConversationAvailable func(ctx context.Context, machine string, id string) error
	ConversationEvent     func(ctx context.Context, conversation string, ev any)
	PageCallerBlock       func(ctx context.Context, machine, session string, listing, full bool) views.PageCallerGuard
	PageOwnerSpaceHidden  func(ctx context.Context, callerSpace, ownerRef string) bool
	PrepareOwnerSend      func(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error
	RedactPageAlert       func(ctx context.Context, l i18n.Lang, ownerRef, title, body string) (string, string)
	SendOnce              func(ctx context.Context, machine string, params map[string]any) error
	ShowInSidebar         func(ctx context.Context, keys []string) error
	ViewSettings          func(ctx context.Context) views.SettingsView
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

func (h viewsHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.viewsPorts.ConversationAvailable(ctx, machine, id)
}

func (h viewsHost) ConversationEvent(ctx context.Context, conversation string, ev any) {
	h.viewsPorts.ConversationEvent(ctx, conversation, ev)
}

func (h viewsHost) PageCallerBlock(ctx context.Context, machine, session string, listing, full bool) views.PageCallerGuard {
	return h.viewsPorts.PageCallerBlock(ctx, machine, session, listing, full)
}

func (h viewsHost) PageOwnerSpaceHidden(ctx context.Context, callerSpace, ownerRef string) bool {
	return h.viewsPorts.PageOwnerSpaceHidden(ctx, callerSpace, ownerRef)
}

func (h viewsHost) PrepareOwnerSend(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error {
	return h.viewsPorts.PrepareOwnerSend(ctx, machine, conversation, params, lang, preempt)
}

func (h viewsHost) RedactPageAlert(ctx context.Context, l i18n.Lang, ownerRef, title, body string) (string, string) {
	return h.viewsPorts.RedactPageAlert(ctx, l, ownerRef, title, body)
}

func (h viewsHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.viewsPorts.SendOnce(ctx, machine, params)
}

func (h viewsHost) ShowInSidebar(ctx context.Context, keys []string) error {
	return h.viewsPorts.ShowInSidebar(ctx, keys)
}

func (h viewsHost) ViewSettings(ctx context.Context) views.SettingsView {
	return h.viewsPorts.ViewSettings(ctx)
}
