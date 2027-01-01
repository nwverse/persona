package hub

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/proto"
)

// hub/push owns the pushes: the devices, their settings, grading, delivery, withdrawal and the browsers' Web Push. This
// file gives it the hub's facts (who is connected, whose a conversation is, what the owner muted) and tells the apps and
// managers what changed.

// pushConfig is what the hub's pusher is made with.
func (h *Hub) pushConfig(database *db.DB) push.Config {
	return push.Config{
		Store: h.store, WebStore: h.store, CardStore: database, Logf: h.logf,
		APNs: push.OwnAPNs(h.cfg.dir, h.logf), Relay: push.RelayClient(), Now: time.Now, Sleep: time.Sleep,
		Gate: h.quiesce.writeGate(), HeldContext: withQuiesceHeld, Life: h.deployCtx, Workers: &h.nodeWorkers,
		PrivateOnly: h.cfg.Security.PrivateNetworkOnly, // own APNs key only, sealed
		HubID:       h.hubID, UserLang: h.userLang, UserLoc: h.userLocation,
		Attention:     func() *assistantwire.Attention { return h.assistantProfile().Attention },
		DesktopOnline: h.desktopOnline, DesktopOpen: h.desktopOpen,
		Revoked: h.devtok.devices.Revoked, DRQuarantined: h.admin.dr.Quarantined,
		DevicesChanged: func() {
			go h.fleetClientsChanged() // a phone that takes MCP forms by push (fleet_link.go)
			h.phoneToolsChanged()
		},
		AssistantUpdated: h.assistantUpdated,
		OnZeroAccepted:   h.pushZeroAccepted,
		Traffic:          h.recordPushTraffic, Identity: trafficIdentity,
	}
}

// pushZeroAccepted reports an alert push no device accepted to the manager that asked for it.
func (h *Hub) pushZeroAccepted(manager string, ev assistantwire.PushDeliveryFailed) {
	if h == nil || manager == "" {
		return
	}
	h.asstOf(manager).notify(assistantwire.EventPushDeliveryFailed, ev)
}

// resumePushWriters wakes Live Activity, Pusher, Web Push, and extension
// grading reconciliation after quiesce.resume(), keeping each lock independent.
func (h *Hub) resumePushWriters() {
	h.live.resumeWrites()
	h.push.ResumeWrites()
}

// revokePushCredential ends Live Activities while push routes exist, then
// forgets the credential's devices and Web Push subscriptions.
func (h *Hub) revokePushCredential(credential string) {
	if h == nil || credential == "" {
		return
	}
	h.live.endCredential(credential)
	h.push.SignedOut(credential)
}

// leaveToOrca ends what is still to alert about ix, about to be told as a blocked bot's, and lists what was held back without its words.
func (h *Hub) leaveToOrca(ix proto.Interaction) {
	if ix.Bot != nil && ix.Bot.Blocked {
		h.reported.headsets.End(ix.ID, ix.CreatedAt)
	}
	h.push.CardToldInOrca(ix)
}

// notices delivers alerts with this hub's cards, conversations and connected screens.
func (h *Hub) notices() push.Notices {
	return h.push.Notices(push.NoticeHost{
		OwnsRef: h.reg().OwnsRef, RefMuted: h.mutedPushRef, SessionMuted: h.muted,
		Card:             h.reported.cards.Find,
		MainConversation: h.isMainForManager, ModuleOff: h.moduleChoiceOff, LinkDesktopOnline: h.linkDesktopOnline,
		AgentFinished: func(manager, machineID, machine, sessionID, title string) {
			if !extsocket.SessionHiddenFromExtensions(machineID, sessionID, h.extensionSessionSpace) { // only of a session the extensions are shown (extension_private.go)
				h.emitToExtensions(manager, "agent.finished", map[string]any{"machine_id": machineID, "machine": machine, "session_id": sessionID, "title": title})
			}
		},
		AgentNeedsYou: func(manager, machine string, ix proto.Interaction, summary string) {
			if !extsocket.HiddenFromExtensions(ix, h.extensionSessionSpace) { // only of a card the extensions are shown (extension_private.go)
				h.emitToExtensions(manager, "agent.needs_you", map[string]any{"machine_id": ix.MachineID, "machine": machine, "session_id": ix.SessionID,
					"interaction_id": ix.ID, "kind": ix.Kind, "summary": summary})
			}
		},
		Live:         func(n push.LiveNotice) push.Reach { return h.notifyLive(n, nil) },
		OfferHeadset: h.offerHeadset,
	})
}

// deliverPushFrom delivers what manager from asks (notify.request) and answers where it went.
func (h *Hub) deliverPushFrom(from string, n assistantwire.Notification) (*push.Outcome, error) {
	if n.Kind == assistantwire.NotifyHealthWater {
		// Legacy manager notification (built-in Health through v0.27.0; producer removed in #42426): keep until the first stable containing #42426 plus the next N-1 stable (docs/operations/n1-compatibility.md).
		return h.notifyHealthWater(from, n)
	}
	return h.notices().Deliver(from, n)
}

func isFullCredential(p principal) bool {
	return p.Role == "" || p.Role == roleFull
}

// interceptReaderAllowed says whether the extension token r carries is on the hub's explicit allow-list
// (hub.json intercept_readers). The scope gate already proved it has notify; this names the extension by ID.
func (h *Hub) interceptReaderAllowed(r *http.Request) bool {
	if h == nil || h.cfg == nil {
		return false
	}
	return slices.Contains(h.cfg.InterceptReaders, principalOf(r.Context()).Extension)
}

// setPushGrading turns the switch on or off: the route's PUT (the apps' Settings › Notifications) and persona_settings
// notifications.low_distraction once the owner approved it on the phone (self_settings_push_grading.go). The managers are told
// at once, since they hold back their own cards by the switch too (Hello.QuietPush).
func (h *Hub) setPushGrading(ctx context.Context, on bool) error {
	if err := h.push.SetGrading(ctx, on); err != nil {
		return err
	}
	h.broadcast(map[string]any{"type": "push_grading", "enabled": on})
	h.assistantUpdated()
	return nil
}

// pushGradingLegacyRoutes serves the retired ln-mode aliases. Their live registrations stay in this file because
// upgrade/testdata/retirements.json (hub.push-ln-mode-get/put) pins the provider spans to it. The handlers reuse the
// GET/PUT implementation in hub/push.
func (h *Hub) pushGradingLegacyRoutes(api *http.ServeMux) {
	deps := h.pushGradingDeps()
	api.HandleFunc("GET /api/v1/push/ln-mode", func(w http.ResponseWriter, r *http.Request) {
		push.GetGrading(w, r, deps)
	})
	api.HandleFunc("PUT /api/v1/push/ln-mode", func(w http.ResponseWriter, r *http.Request) {
		push.PutGrading(w, r, deps)
	})
}

func (h *Hub) pushGradingDeps() push.GradingDeps {
	return h.push.GradingRoutes(push.GradingHost{
		Principal: func(r *http.Request) push.Principal {
			p := principalOf(r.Context())
			return push.Principal{
				ExtensionToken: p.Role == roleExtension,
				FullCredential: isFullCredential(p),
				Extension:      p.Extension,
				Manager:        extensionManager(r),
			}
		},
		NamedManager:           namedManager,
		InterceptReaderAllowed: h.interceptReaderAllowed,
		RejectOtherManager: func(w http.ResponseWriter) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		},
		OwnsRef: h.reg().OwnsRef, MainConversation: h.isMainForManager,
		SetGrading: h.setPushGrading, AssistantUpdated: h.assistantUpdated,
	})
}
