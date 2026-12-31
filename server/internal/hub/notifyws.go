package hub

import (
	"cmp"
	"maps"

	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/push/headsetalert"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// offerHeadset leases a card to the headset the owner wears (hub/push/headsetalert).
func (h *Hub) offerHeadset(card push.HeadsetCard, n push.LiveNotice, ring func(push.Headset)) (reach push.Reach, ok bool) {
	show := func(worn *client) bool {
		reach = h.notifyLive(n, worn)
		return reach.Selected > 0
	}
	ok = h.reported.headsets.Offer(card.ID, card.CreatedAt, card.ExpiresAt, show, h.tellAlertLease, func(worn *client) {
		ring(push.Headset{Device: worn.device, PushDevice: worn.pushDevice})
	})
	return reach, ok
}

// alertsSocket reports whether n goes to c: to only alone when a headset was leased it, else to every socket but a
// headset nobody wears and the headset that had it first.
func alertsSocket(n push.LiveNotice, only, c, worn *client) bool {
	switch {
	case only != nil:
		return c == only
	case c.isHeadset():
		return c == worn && n.Without == nil
	}
	return n.Without == nil || c.device == "" || c.device != n.Without.Device
}

// tellAlertLease queues an alert_lease for the desktops, which mute their banner by it, and the clients that know it.
func (h *Hub) tellAlertLease(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.desktop || c.has(headsetalert.Feature) {
			queue(c, b)
		}
	}
}

// notifyLive shows n on the connected screens, keeps it for those away and hands it to the browsers; only is the worn
// headset it is leased to (nil: everyone). What each device takes is hub/push's choice.
func (h *Hub) notifyLive(n push.LiveNotice, only *client) push.Reach {
	msgIn, msgFor := pushburst.Messages(n.Kind, n.Build)
	wantsOn := h.push.Choice(n) // before h.mu: it reads the desktops and the user's time zone
	away := func(ids ...string) bool { return only == nil && !n.Without.Is(ids...) }
	var reach push.Reach
	socket := n.Log.Sockets()
	defer socket.Save()
	worn := h.reported.headsets.Worn()
	h.mu.Lock()
	defer h.mu.Unlock()
	capability := ""
	if len(n.Features) > 0 {
		capability = n.Features[0]
	}
	replaySockets := map[string]bool{}
	for c := range h.clients {
		if c.takesNotify(capability) && c.has(proto.FeatureNotifyReplay) && alertsSocket(n, only, c, worn) {
			replaySockets[c.device] = true
		}
	}
	pending := h.notifyRingCandidates(capability, replaySockets)
	maps.DeleteFunc(pending, func(device string, _ ringedNotify) bool { return !away(device) })
	live := map[string]bool{} // devices whose ws_notify socket accepted this event
	for c := range h.clients {
		if !c.takesNotify(capability) || !alertsSocket(n, only, c, worn) {
			continue
		}
		event, retained := pending[c.device]
		if (retained && c.meta.notifyHold != nil) ||
			(event.deliveryID != "" && replaySockets[c.device] && !c.has(proto.FeatureNotifyReplay)) {
			continue
		}
		reach.Reachable++
		ok, quiet := wantsOn(cmp.Or(c.pushDevice, c.helloDevice()), c.device)
		if !ok {
			continue
		}
		if b := msgFor(c.lang(), quiet); b != nil {
			b = pushburst.DeliveryFrame(event.deliveryID, b, c.has(proto.FeatureNotifyReplay))
			if socket.Queued(c.meta.notifyHold.Send(b, c.queue)) {
				live[c.device] = true
			}
		}
		reach.Selected++
	}
	for device, event := range pending {
		if live[device] && (event.deliveryID == "" || !replaySockets[device]) {
			continue
		}
		ok, quiet := wantsOn("", device)
		if !ok {
			continue
		}
		ring := h.rings.devices[device]
		event.msg = msgFor(ring.lang, quiet)
		if event.msg == nil {
			continue
		}
		payload := msgIn(ring.lang)
		event.card, _ = payload["interaction_id"].(string)
		event.occurrence, _ = payload["interaction_created_at"].(string)
		ring.add(event)
		if !live[device] {
			reach.Kept++
			socket.Buffered()
		}
	}
	reach.Delivered = len(live) != 0
	if only != nil {
		return reach
	}
	return plusBrowsers(reach, h.push.NotifyBrowsers(n, wantsOn, nil, h.openWebDevicesLocked))
}

// plusBrowsers adds what the browsers took to a notice's sockets and rings.
func plusBrowsers(screens, web push.Reach) push.Reach {
	screens.Selected += web.Selected
	screens.Reachable += web.Reachable
	screens.Delivered = screens.Delivered || web.Delivered
	return screens
}

func (c *client) takesNotify(required string) bool {
	return c.role != roleReadOnly && c.role != roleScoped && c.has("ws_notify") && (required == "" || c.has(required))
}

// notifyWSForCredentials delivers a security notification across live WebSocket
// clients, offline notify rings, and Web Push strictly to enrolled credentials in allowed.
func (h *Hub) notifyWSForCredentials(kind string, build push.Localized, allowed map[string]bool) push.Reach {
	if len(allowed) == 0 {
		return push.Reach{}
	}
	_, encode := pushburst.Messages(kind, build)
	msgFor := func(l i18n.Lang) []byte { return encode(l, false) }
	var reach push.Reach
	h.mu.Lock()
	defer h.mu.Unlock()
	replaySockets := map[string]bool{}
	for c := range h.clients {
		if c.takesNotify("") && allowed[c.device] && c.has(proto.FeatureNotifyReplay) {
			replaySockets[c.device] = true
		}
	}
	pending := h.notifyRingCandidates("", replaySockets)
	live := map[string]bool{}
	for c := range h.clients {
		if !c.takesNotify("") || !allowed[c.device] {
			continue
		}
		event, retained := pending[c.device]
		if (retained && c.meta.notifyHold != nil) ||
			(event.deliveryID != "" && replaySockets[c.device] && !c.has(proto.FeatureNotifyReplay)) {
			continue
		}
		reach.Reachable++
		if b := msgFor(c.lang()); b != nil {
			b = pushburst.DeliveryFrame(event.deliveryID, b, c.has(proto.FeatureNotifyReplay))
			if c.meta.notifyHold.Send(b, c.queue) {
				live[c.device] = true
			}
		}
		reach.Selected++
	}
	for device, event := range pending {
		if !allowed[device] {
			continue
		}
		if live[device] && (event.deliveryID == "" || !replaySockets[device]) {
			continue
		}
		ring := h.rings.devices[device]
		event.msg = msgFor(ring.lang)
		if event.msg == nil {
			continue
		}
		ring.add(event)
		if !live[device] {
			reach.Kept++
		}
	}
	reach.Delivered = len(live) != 0
	return plusBrowsers(reach, h.push.NotifyBrowsers(push.LiveNotice{Kind: kind, Build: build}, func(string, string) (ok, quiet bool) { return true, false },
		func(credential string) bool { return credential != "" && allowed[credential] }, h.openWebDevicesLocked))
}
