package hub

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/scriptnotify"
)

// POST /api/v1/notify lets extensions with the notify scope, full credentials and peer components alert the user's
// devices. The caller decides what deserves a nudge and the Hub handles delivery.

// extensionOf is the extension a caller is, "" for any other credential.
func extensionOf(p principal) string {
	if p.Role == roleExtension {
		return p.Extension
	}
	return ""
}

// machineNameFor is the name shown under a notification that opens a session: its machine's.
func (h *Hub) machineNameFor(in extwire.NotifyRequest) string {
	if in.SessionID == "" {
		return ""
	}
	return h.machineName(in.MachineID.String())
}

// scriptNotify is a node's `personad notify` (node/scriptcli.go), attributed to the machine's manager (machineOwner).
func (m *Machine) scriptNotify(params json.RawMessage) (any, error) {
	in, loc, err := scriptnotify.DecodeScript(params, m.cfg.ID, m.name(), push.FitNotifyBody)
	if err != nil {
		return nil, err
	}
	return m.hub.notices().DeliverRequest(in, m.name(), "", m.hub.reg().MachineOwner(m.cfg.ID), loc)
}

type notifyOccurrenceStore interface {
	AcceptNotifyOccurrence(context.Context, string, string, wire.NotifyOccurrenceKey) (bool, error)
}

// notifyDeps binds the moved POST /api/v1/notify handler to the Hub root's delivery, category and ownership
// adapters. Registration, decoding, validation, typed request/response shapes and error mapping live in hub/push.
func (h *Hub) notifyDeps() push.NotifyDeps {
	return push.NotifyDeps{
		Principal: func(r *http.Request) push.NotifyPrincipal {
			p := principalOf(r.Context())
			return push.NotifyPrincipal{
				Extension:    p.Role == roleExtension,
				Component:    p.Role == bus.RoleComponent,
				ExtensionID:  extensionOf(p),
				Manager:      p.Manager,
				Installation: p.notifyInstallation,
			}
		},
		AlertCategory:   h.alertCategory,
		CategoryMessage: categoryCodeMessage,
		OwnsRef:         h.reg().OwnsRef,
		RejectOtherManager: func(w http.ResponseWriter) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		},
		MachineExists: func(id string) bool { return h.reg().MachineByID(id) != nil },
		MachineOwner:  h.reg().MachineOwner,
		MachineName:   h.machineNameFor,
		OccurrenceStoreAvailable: func() bool {
			_, ok := h.store.(notifyOccurrenceStore)
			return ok
		},
		AcceptOccurrence: func(ctx context.Context, manager, installation string, key wire.NotifyOccurrenceKey) (bool, error) {
			store, _ := h.store.(notifyOccurrenceStore)
			return store.AcceptNotifyOccurrence(ctx, manager, installation, key)
		},
		Deliver: func(in extwire.NotifyRequest, machine, extID, manager string) (wire.NotifyResult, error) {
			return h.notices().DeliverRequest(in, machine, extID, manager, nil)
		},
	}
}

// notifyRoutes is the thin root bridge used by production registration and the root's white-box tests.
func (h *Hub) notifyRoutes(api *http.ServeMux) {
	push.RegisterNotifyRoutes(api, h.notifyDeps())
}
