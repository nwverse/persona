package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// imessageSurface is what the /api/v1/imessage routes use for one Messages provider (#16271, slice T16271-6): the
// status the app shows, the app's own conversation and message pages, the localized words for a failure and the
// "Hand to Persona" switch. The same JSON fields, states and HTTP codes come from either implementation, so every
// client keeps working with no client change when the official package supplies iMessage.
//
//   - moduleIMessageSurface wraps the compiled-in module's imessagewire.Remote (the built-in row); its explanations
//     are the module's existing Chinese byte-parity text and ignore the request language.
//   - *providerReader is the host bridge for the approved official package row: it asks the picked Mac directly with
//     the scoped reader reads (connector.list, connector.chats, connector.older, never keep) and renders the new
//     hub-imessage.* catalog keys in the request language.
type imessageSurface interface {
	Machine() string
	Check(ctx context.Context)
	Detail(ctx context.Context, lang i18n.Lang) imessagewire.Detail
	ChatsPage(ctx context.Context, limit int, before string) (any, error)
	MessagesPage(ctx context.Context, chat string, limit int, before string) (any, error)
	Explain(err error, lang i18n.Lang) string
	SetAI(on bool)
	AI() bool
}

// moduleIMessageSurface adapts the built-in module Remote to imessageSurface. The Remote already owns its status
// loop, its Chinese explanations and its AI state; lang is accepted for interface symmetry and intentionally ignored
// so the built-in answers are byte-identical to before this slice.
type moduleIMessageSurface struct {
	r imessagewire.Remote
}

var _ imessageSurface = moduleIMessageSurface{}

func (s moduleIMessageSurface) Machine() string { return s.r.Machine() }

func (s moduleIMessageSurface) Check(ctx context.Context) { s.r.Check(ctx) }

func (s moduleIMessageSurface) Detail(ctx context.Context, _ i18n.Lang) imessagewire.Detail {
	return s.r.Detail(ctx)
}

func (s moduleIMessageSurface) ChatsPage(ctx context.Context, limit int, before string) (any, error) {
	return s.r.ChatsPage(ctx, limit, before)
}

func (s moduleIMessageSurface) MessagesPage(ctx context.Context, chat string, limit int, before string) (any, error) {
	return s.r.MessagesPage(ctx, chat, limit, before)
}

func (s moduleIMessageSurface) Explain(err error, _ i18n.Lang) string { return s.r.Explain(err) }

func (s moduleIMessageSurface) SetAI(on bool) { s.r.SetAI(on) }

func (s moduleIMessageSurface) AI() bool { return s.r.AI() }

// imessageSurface returns the surface the routes serve now, or nil when no Messages provider is configured (the
// routes answer 404 not_configured exactly as before). It takes imessageSettingsMu to read h.imessageProvider; callers
// that already hold the lock (the settings/delete transitions and applyIMessage) use imessageSurfaceLocked.
func (h *Manager) imessageSurface() imessageSurface {
	if err := h.imessageSettingsMu.lock(context.Background()); err != nil {
		return nil
	}
	defer h.imessageSettingsMu.unlock()
	return h.imessageSurfaceLocked()
}

// imessageSurfaceLocked is imessageSurface with imessageSettingsMu held by the caller. Selection prefers the
// registered module Remote whenever the registry holds one: that is the built-in row's connector and it is also
// retained atomically until the approved package's proc.Conn swaps it in the hand-off, so the routes never observe a
// gap. With no module Remote registered, the providerReader serves only when it was filled for the current approved
// official row (applyIMessageProvider stops and nils it for every other row or a missing Mac).
func (h *Manager) imessageSurfaceLocked() imessageSurface {
	if c := h.imessage(); c != nil {
		return moduleIMessageSurface{r: c}
	}
	p := h.imessageProvider
	if p == nil {
		return nil
	}
	row := h.imessageRow()
	if row == nil || !approvedIMessageProvider(row.Record, h.marketSpec) {
		return nil
	}
	return p
}

// imessageProviderMachineOnline pokes the providerReader's status loop when the Mac it reads just connected, the same
// event the connector registry delivers to the module Remote via Registry.MachineOnline (NodeConnected in serve.go).
// The bridge is not itself a registered connector (the package's proc.Conn is), so it needs the event source hooked
// explicitly.
func (h *Manager) imessageProviderMachineOnline(machine string) {
	if err := h.imessageSettingsMu.lock(context.Background()); err != nil {
		return
	}
	defer h.imessageSettingsMu.unlock()
	if p := h.imessageProvider; p != nil {
		p.MachineOnline(machine)
	}
}
