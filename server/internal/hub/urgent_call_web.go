package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push"
)

// Urgent calls on the computers (docs/assistant/urgent-call.md "Who rings"): when the manager says the computers ring
// too (the owner's Ring computers too, on by default), a ring reaches, besides the phones, every Persona page open now
// that rings for calls (it shows the incoming call when the manager tells the apps the call rings: the urgent_call
// event) and every browser with Web Push and no page open that rings for calls (a push of kind call). Each declares
// it with urgentCallRingFeature: a page in its client_hello, a browser in its push subscription. One that does not (an
// older page) is not counted, so a call is never taken as rung where nothing shows it. The first device to answer has
// the call (POST /api/v1/assistant/calls/{id}/state); the others stop on the urgent_call event, or on the next page
// load for a browser's notification.

// urgentCallRingFeature is what a page or a browser declares when it rings for an urgent call.
const urgentCallRingFeature = "urgent_call_ring"

// ringCall rings the phones and, when call.Computers, the computers that ring; Devices counts both (a browser's open
// pages once). The reason stays the phones' only when no computer rang either.
func (h *Hub) ringCall(ctx context.Context, manager string, call assistantwire.CallRing) assistantwire.CallRingResult {
	if h.admin.dr.Quarantined() {
		return assistantwire.CallRingResult{Reason: assistantwire.CallNoPhone}
	}
	computers := 0
	if call.Computers {
		computers = h.ringComputers(call)
	}
	res := h.push.RingCall(ctx, manager, call)
	if computers > 0 {
		res.Devices += computers
		res.Reason = ""
	}
	return res
}

// ringComputers counts the full-role pages open now that ring for calls (by the browser each belongs to), and pushes
// the call to each subscribed browser that rings for calls and has no page open; it answers how many browsers that is.
func (h *Hub) ringComputers(call assistantwire.CallRing) int {
	if h.admin.dr.Quarantined() {
		return 0
	}
	h.mu.Lock()
	pages := push.OpenPages{}
	for c := range h.clients {
		if c.role == roleFull && c.wants(urgentCallRingFeature) {
			pages.Add(c.helloDevice(), c.device)
		}
	}
	open := h.openWebDevicesLocked()
	h.mu.Unlock()
	return len(pages) + h.push.RingBrowsers(call, open)
}
