package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ViewsPorts are the required page-policy authorization checks the views component asks of the root. The exported
// alias names an unexported constructor record, keeping the composition API explicit without adding an exported-field
// record to the domain ratchet.
type ViewsPorts = viewsPorts

type viewsPorts struct {
	PageCallerBlock      func(ctx context.Context, machine, session string, listing, full bool) views.PageCallerGuard
	PageOwnerSpaceHidden func(ctx context.Context, callerSpace, ownerRef string) bool
	RedactPageAlert      func(ctx context.Context, l i18n.Lang, ownerRef, title, body string) (string, string)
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

func (h viewsHost) PageCallerBlock(ctx context.Context, machine, session string, listing, full bool) views.PageCallerGuard {
	return h.viewsPorts.PageCallerBlock(ctx, machine, session, listing, full)
}

func (h viewsHost) PageOwnerSpaceHidden(ctx context.Context, callerSpace, ownerRef string) bool {
	return h.viewsPorts.PageOwnerSpaceHidden(ctx, callerSpace, ownerRef)
}

func (h viewsHost) RedactPageAlert(ctx context.Context, l i18n.Lang, ownerRef, title, body string) (string, string) {
	return h.viewsPorts.RedactPageAlert(ctx, l, ownerRef, title, body)
}
