package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// xrTestArena is a hub with a wearing XR headset, a phone notify socket (and APNs registration from testLive)
// and a connected Mac desktop.
type xrTestArena struct {
	h       *Hub
	f       *fakeAPNs
	headset *client
	phone   *client
	mac     *client
}

func newXRArena(t *testing.T) *xrTestArena {
	t.Helper()
	h, f := testLive(t)
	disablePushGradingForTest(t, h.push)
	if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		h.xr.mu.Lock()
		for _, hs := range h.xr.headsets {
			if hs.expiryTimer != nil {
				hs.expiryTimer.Stop()
			}
		}
		for k, lease := range h.xr.leases {
			if lease.timer != nil {
				lease.timer.Stop()
			}
			delete(h.xr.leases, k)
		}
		h.xr.mu.Unlock()
		h.push.sends.Wait()
	})
	headset := &client{device: "headset-cred", role: roleFull, out: make(chan []byte, 32)}
	phone := &client{device: "phone-cred", role: roleFull, out: make(chan []byte, 32)}
	mac := &client{device: "mac-cred", role: roleFull, desktop: true, out: make(chan []byte, 32)}
	addTestClient(h, headset, phone, mac)
	xrTestHello(t, h, headset, []string{"ws_notify", featureXRPresence}, xrDeviceFormFactor, "headset-1")
	xrTestHello(t, h, phone, []string{"ws_notify", featureXRPresence}, "phone", "phone-1")
	xrTestHello(t, h, mac, []string{"ws_notify", featureXRPresence}, "mac", "mac-1")
	xrTestWearing(t, h, headset, xrStateOnHead, true, 1, 45000)
	return &xrTestArena{h: h, f: f, headset: headset, phone: phone, mac: mac}
}

func xrTestHello(t *testing.T, h *Hub, c *client, features []string, formFactor, deviceID string) {
	t.Helper()
	msg := map[string]any{"type": "client_hello", "features": features, "device_id": deviceID}
	if formFactor != "" {
		msg["device_form_factor"] = formFactor
	}
	b, _ := json.Marshal(msg)
	h.onClientMessage(context.Background(), c, b)
	select {
	case raw := <-c.out:
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil || m["type"] != "client_hello_ack" {
			t.Fatalf("first frame after client_hello = %s, want client_hello_ack", raw)
		}
	default:
		t.Fatal("no client_hello_ack")
	}
}

func xrTestWearing(t *testing.T, h *Hub, c *client, state string, canPresent bool, seq, ttlMS int64) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"type": "wearing_state", "state": state, "can_present": canPresent, "seq": seq, "ttl_ms": ttlMS,
	})
	h.onClientMessage(context.Background(), c, b)
}

func xrTestSeen(t *testing.T, h *Hub, c *client, id, engagement string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"type": "interaction_seen", "interaction_id": id, "engagement": engagement, "surface": "xr_card",
	})
	h.onClientMessage(context.Background(), c, b)
}

func xrTestNotify(h *Hub, id string, expiresAt time.Time) proto.Interaction {
	ix := proto.Interaction{ID: id, MachineID: "box", SessionID: "s1", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "run a command", ExpiresAt: expiresAt}
	h.notifyInteractionFor(assistantwire.AssistantID, "", ix, "box", false, "", "", "", "", "")
	return ix
}

func xrTestFrame(t *testing.T, c *client, timeout time.Duration, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case raw := <-c.out:
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("bad frame %s: %v", raw, err)
			}
			if match == nil || match(m) {
				return m
			}
		case <-deadline:
			t.Fatalf("timed out waiting for frame")
			return nil
		}
	}
}

func xrTestNoMatchingFrame(t *testing.T, c *client, d time.Duration, match func(map[string]any) bool) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case raw := <-c.out:
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil && match(m) {
				t.Fatalf("unexpected matching frame: %s", raw)
			}
		case <-deadline:
			return
		}
	}
}

func xrTestNoNotify(t *testing.T, c *client, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case raw := <-c.out:
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil && m["type"] == "notify" {
				t.Fatalf("unexpected notify frame: %s", raw)
			}
		case <-deadline:
			return
		}
	}
}

func xrTestNoFrame(t *testing.T, c *client, d time.Duration) {
	t.Helper()
	select {
	case raw := <-c.out:
		t.Fatalf("unexpected frame: %s", raw)
	case <-time.After(d):
	}
}

func xrTestAPNsCount(f *fakeAPNs) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.got)
}

func xrTestWaitAPNs(t *testing.T, f *fakeAPNs, min int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if xrTestAPNsCount(f) >= min {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("APNs calls = %d, want at least %d", xrTestAPNsCount(f), min)
}

func xrTestActiveHeadset(h *Hub) *xrHeadset {
	h.xr.mu.Lock()
	defer h.xr.mu.Unlock()
	return h.xrActiveHeadsetLocked(h.xrNow())
}

// The headset reports wearing state as a heartbeat: on_head is present until 45s expires, seq drops stale
// heartbeats, and off_head invalidates immediately.
func TestXRWearingHeartbeatAndExpiry(t *testing.T) {
	h, _ := testLive(t)
	disablePushGradingForTest(t, h.push)
	t.Cleanup(func() {
		h.xr.mu.Lock()
		for _, hs := range h.xr.headsets {
			if hs.expiryTimer != nil {
				hs.expiryTimer.Stop()
			}
		}
		h.xr.mu.Unlock()
	})
	base := time.Date(2026, time.December, 29, 9, 0, 0, 0, time.UTC)
	now := base
	h.xr.now = func() time.Time { return now }
	headset := &client{device: "hs", role: roleFull, out: make(chan []byte, 16)}
	addTestClient(h, headset)
	xrTestHello(t, h, headset, []string{"ws_notify", featureXRPresence}, xrDeviceFormFactor, "headset-1")
	if xrTestActiveHeadset(h) != nil {
		t.Fatal("headset without wearing_state must not be present")
	}
	xrTestWearing(t, h, headset, xrStateOnHead, true, 1, 45000)
	if xrTestActiveHeadset(h) == nil {
		t.Fatal("on_head headset should be present")
	}
	now = base.Add(44 * time.Second)
	if xrTestActiveHeadset(h) == nil {
		t.Fatal("presence expired before 45s")
	}
	now = base.Add(46 * time.Second)
	if xrTestActiveHeadset(h) != nil {
		t.Fatal("presence still valid after 45s")
	}
	// A fresh heartbeat brings it back; ttl_ms is capped at 45s.
	xrTestWearing(t, h, headset, xrStateOnHead, true, 2, 999000)
	now = base.Add(46*time.Second + 44*time.Second)
	if xrTestActiveHeadset(h) == nil {
		t.Fatal("capped 45s ttl expired early")
	}
	now = base.Add(46*time.Second + 46*time.Second)
	if xrTestActiveHeadset(h) != nil {
		t.Fatal("ttl_ms longer than 45s must be capped at 45s")
	}
	// Out-of-order seq is dropped.
	xrTestWearing(t, h, headset, xrStateOnHead, true, 3, 45000)
	xrTestWearing(t, h, headset, xrStateOffHead, true, 2, 45000) // stale
	if xrTestActiveHeadset(h) == nil {
		t.Fatal("stale off_head heartbeat was accepted")
	}
	xrTestWearing(t, h, headset, xrStateOffHead, true, 4, 45000)
	if xrTestActiveHeadset(h) != nil {
		t.Fatal("off_head must invalidate immediately")
	}
	xrTestWearing(t, h, headset, xrStateOnHead, true, 5, 45000)
	xrTestWearing(t, h, headset, xrStateOnHead, false, 6, 45000)
	if xrTestActiveHeadset(h) != nil {
		t.Fatal("can_present=false must not arbitrate")
	}
}

// A shown receipt within 2s holds the phone push and tells the Mac to mute banners (keeping the list).
func TestXRShownReceiptHoldsPhoneAndMutesMac(t *testing.T) {
	a := newXRArena(t)
	a.h.xr.shownWait = 300 * time.Millisecond
	a.h.xr.holdFor = 250 * time.Millisecond
	a.h.xr.holdMax = time.Second
	ix := xrTestNotify(a.h, "ix_shown", time.Now().Add(5*time.Minute))
	got := xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	if got["kind"] != "interaction" || got["interaction_id"] != "ix_shown" || got["proactive_surface"] != "card" {
		t.Fatalf("headset notify = %v", got)
	}
	// Phone and Mac banners are held while waiting for the display receipt.
	xrTestNoNotify(t, a.phone, 40*time.Millisecond)
	xrTestNoFrame(t, a.mac, 20*time.Millisecond)
	if n := xrTestAPNsCount(a.f); n != 0 {
		t.Fatalf("phone APNs sent before display receipt: %d", n)
	}
	// First-frame receipt: hold starts and the Mac is told to mute its banner.
	xrTestSeen(t, a.h, a.headset, "ix_shown", xrEngagementShown)
	lease := xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool { return m["type"] == "alert_lease" })
	if lease["phase"] != xrLeaseHeld || lease["mute_mac_banner"] != true || lease["interaction_id"] != "ix_shown" {
		t.Fatalf("Mac lease = %v", lease)
	}
	xrTestNoNotify(t, a.phone, 40*time.Millisecond)
	if n := xrTestAPNsCount(a.f); n != 0 {
		t.Fatalf("phone APNs sent while lease held: %d", n)
	}
	// No action for 15s (scaled here): escalate to the phone and unmute the Mac banner.
	phoneNotify := xrTestFrame(t, a.phone, 2*time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	if phoneNotify["kind"] != "interaction" || phoneNotify["interaction_id"] != "ix_shown" {
		t.Fatalf("escalated phone notify = %v", phoneNotify)
	}
	xrTestWaitAPNs(t, a.f, 1)
	released := xrTestFrame(t, a.mac, 2*time.Second, func(m map[string]any) bool {
		return m["type"] == "alert_lease" && m["phase"] == xrLeaseReleased
	})
	if released["mute_mac_banner"] != false {
		t.Fatalf("Mac release = %v, want mute_mac_banner=false", released)
	}
	_ = ix
}

// The Space Pro client's own frames, byte for byte as SpatialResidentAssistantTest expects them: a wearing headset that
// reports the first drawn frame holds the phone for exactly that occurrence.
func TestXRKotlinFramesHoldThePhone(t *testing.T) {
	const (
		wearing = `{"type":"wearing_state","state":"on_head","can_present":true,"seq":1800000000000,"ttl_ms":45000,"source":"screen"}`
		shown   = `{"type":"interaction_seen","interaction_id":"card-1","created_at":"2026-12-29T08:00:00.123456789Z","surface":"headset_card","engagement":"shown"}`
	)
	a := newXRArena(t)
	xrTestWearing(t, a.h, a.headset, xrStateOffHead, false, 2, 45000)
	if xrTestActiveHeadset(a.h) != nil {
		t.Fatal("headset still active after off_head")
	}
	a.h.onClientMessage(context.Background(), a.headset, []byte(wearing))
	if xrTestActiveHeadset(a.h) == nil {
		t.Fatal("the client's wearing_state frame did not make the headset active")
	}

	created, err := time.Parse(time.RFC3339Nano, "2026-12-29T08:00:00.123456789Z")
	if err != nil {
		t.Fatal(err)
	}
	a.h.xr.shownWait = 300 * time.Millisecond
	ix := proto.Interaction{ID: "card-1", MachineID: "box", SessionID: "s1", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "run a command", CreatedAt: created, ExpiresAt: time.Now().Add(5 * time.Minute)}
	a.h.notifyInteractionFor(assistantwire.AssistantID, "", ix, "box", false, "", "", "", "", "")
	xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })

	a.h.onClientMessage(context.Background(), a.headset, []byte(shown))
	lease := xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool { return m["type"] == "alert_lease" })
	if lease["phase"] != xrLeaseHeld || lease["interaction_id"] != "card-1" {
		t.Fatalf("Mac lease = %v", lease)
	}
	// Longer than the receipt wait: the phone stays quiet only because the receipt matched.
	xrTestNoNotify(t, a.phone, 400*time.Millisecond)
	if n := xrTestAPNsCount(a.f); n != 0 {
		t.Fatalf("phone APNs sent while lease held: %d", n)
	}
}

// No display receipt within 2s: push the phone immediately and never mute the Mac.
func TestXRShownTimeoutPushesPhone(t *testing.T) {
	a := newXRArena(t)
	a.h.xr.shownWait = 50 * time.Millisecond
	a.h.xr.holdFor = 500 * time.Millisecond
	a.h.xr.holdMax = time.Second
	xrTestNotify(a.h, "ix_timeout", time.Now().Add(5*time.Minute))
	xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	xrTestNoNotify(t, a.phone, 20*time.Millisecond)
	phoneNotify := xrTestFrame(t, a.phone, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	if phoneNotify["interaction_id"] != "ix_timeout" {
		t.Fatalf("phone notify = %v", phoneNotify)
	}
	xrTestWaitAPNs(t, a.f, 1)
	// Mac saw release (mute false) and never held/muted.
	released := xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
		return m["type"] == "alert_lease"
	})
	if released["phase"] != xrLeaseReleased || released["mute_mac_banner"] != false {
		t.Fatalf("Mac lease = %v, want released/false", released)
	}
}

// An engaged receipt extends the hold up to 60s total; the phone waits until the extended deadline.
func TestXREngagedExtendsHoldToMax(t *testing.T) {
	a := newXRArena(t)
	a.h.xr.shownWait = 300 * time.Millisecond
	a.h.xr.holdFor = 60 * time.Millisecond
	a.h.xr.holdMax = 180 * time.Millisecond
	started := time.Now()
	xrTestNotify(a.h, "ix_engaged", time.Now().Add(5*time.Minute))
	xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	xrTestSeen(t, a.h, a.headset, "ix_engaged", xrEngagementShown)
	lease := xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool { return m["type"] == "alert_lease" })
	if lease["phase"] != xrLeaseHeld || lease["mute_mac_banner"] != true {
		t.Fatalf("Mac lease = %v", lease)
	}
	xrTestSeen(t, a.h, a.headset, "ix_engaged", xrEngagementEngaged)
	// Past the 60ms default hold, but within the 180ms total cap: still held.
	time.Sleep(100 * time.Millisecond)
	xrTestNoNotify(t, a.phone, 10*time.Millisecond)
	if n := xrTestAPNsCount(a.f); n != 0 {
		t.Fatalf("phone APNs sent during engaged extension: %d", n)
	}
	// After the total cap, the phone is pushed.
	remaining := time.Until(started.Add(260 * time.Millisecond))
	if remaining > 0 {
		time.Sleep(remaining)
	}
	xrTestFrame(t, a.phone, 2*time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
}

// off_head hands over immediately; disconnect and presence expiry do too.
func TestXROffHeadDisconnectAndExpiryEscalate(t *testing.T) {
	t.Run("off_head", func(t *testing.T) {
		a := newXRArena(t)
		a.h.xr.shownWait = time.Second
		a.h.xr.holdFor = 2 * time.Second
		a.h.xr.holdMax = 5 * time.Second
		xrTestNotify(a.h, "ix_off", time.Now().Add(5*time.Minute))
		xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
		xrTestSeen(t, a.h, a.headset, "ix_off", xrEngagementShown)
		xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
			return m["type"] == "alert_lease" && m["mute_mac_banner"] == true
		})
		xrTestWearing(t, a.h, a.headset, xrStateOffHead, true, 2, 45000)
		phoneNotify := xrTestFrame(t, a.phone, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
		if phoneNotify["interaction_id"] != "ix_off" {
			t.Fatalf("phone notify = %v", phoneNotify)
		}
		released := xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
			return m["type"] == "alert_lease" && m["phase"] == xrLeaseReleased
		})
		if released["mute_mac_banner"] != false {
			t.Fatalf("Mac release = %v", released)
		}
		// Once off head, a new card goes to the phone and no longer to the off-head headset.
		xrTestNotify(a.h, "ix_after_off", time.Now().Add(5*time.Minute))
		xrTestFrame(t, a.phone, time.Second, func(m map[string]any) bool { return m["type"] == "notify" && m["interaction_id"] == "ix_after_off" })
		xrTestNoNotify(t, a.headset, 50*time.Millisecond)
	})
	t.Run("disconnect", func(t *testing.T) {
		a := newXRArena(t)
		a.h.xr.shownWait = time.Second
		a.h.xr.holdFor = 2 * time.Second
		a.h.xr.holdMax = 5 * time.Second
		xrTestNotify(a.h, "ix_gone", time.Now().Add(5*time.Minute))
		xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
		xrTestSeen(t, a.h, a.headset, "ix_gone", xrEngagementShown)
		xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool { return m["type"] == "alert_lease" })
		a.h.dropClient(a.headset)
		xrTestFrame(t, a.phone, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
		released := xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
			return m["type"] == "alert_lease" && m["phase"] == xrLeaseReleased
		})
		if released["mute_mac_banner"] != false {
			t.Fatalf("Mac release = %v", released)
		}
	})
	t.Run("presence expiry", func(t *testing.T) {
		a := newXRArena(t)
		a.h.xr.presenceTTL = 80 * time.Millisecond
		a.h.xr.shownWait = time.Second
		a.h.xr.holdFor = 2 * time.Second
		a.h.xr.holdMax = 5 * time.Second
		xrTestWearing(t, a.h, a.headset, xrStateOnHead, true, 2, 0) // uses the 80ms test TTL
		xrTestNotify(a.h, "ix_expired", time.Now().Add(5*time.Minute))
		xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
		xrTestSeen(t, a.h, a.headset, "ix_expired", xrEngagementShown)
		xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool { return m["type"] == "alert_lease" })
		xrTestFrame(t, a.phone, 2*time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
		if xrTestActiveHeadset(a.h) != nil {
			t.Fatal("presence should have expired")
		}
	})
}

// A card with less than 60 seconds left before expiry rings on headset and phone together.
func TestXRExpiringCardRingsBoth(t *testing.T) {
	a := newXRArena(t)
	a.h.xr.shownWait = time.Second
	a.h.xr.holdFor = 2 * time.Second
	a.h.xr.holdMax = 5 * time.Second
	xrTestNotify(a.h, "ix_expiring", time.Now().Add(30*time.Second))
	headsetFrame := xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	if headsetFrame["interaction_id"] != "ix_expiring" {
		t.Fatalf("headset notify = %v", headsetFrame)
	}
	phoneFrame := xrTestFrame(t, a.phone, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	if phoneFrame["interaction_id"] != "ix_expiring" {
		t.Fatalf("phone notify = %v", phoneFrame)
	}
	xrTestWaitAPNs(t, a.f, 1)
	// No Mac lease was ever created.
	xrTestNoMatchingFrame(t, a.mac, 100*time.Millisecond, func(m map[string]any) bool {
		return m["type"] == "alert_lease" && m["mute_mac_banner"] == true
	})
}

// Resolving the card ends the lease without ringing the phone.
func TestXRResolvedEndsLeaseWithoutRingingPhone(t *testing.T) {
	a := newXRArena(t)
	a.h.xr.shownWait = time.Second
	a.h.xr.holdFor = 120 * time.Millisecond
	a.h.xr.holdMax = time.Second
	ix := xrTestNotify(a.h, "ix_resolved", time.Now().Add(5*time.Minute))
	xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	xrTestSeen(t, a.h, a.headset, "ix_resolved", xrEngagementShown)
	xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
		return m["type"] == "alert_lease" && m["mute_mac_banner"] == true
	})
	a.h.broadcastInteractionResolved(ix, interactionResolvedEvent(ix))
	ended := xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
		return m["type"] == "alert_lease" && m["phase"] == xrLeaseEnded
	})
	if ended["mute_mac_banner"] != false {
		t.Fatalf("Mac ended = %v", ended)
	}
	xrTestNoNotify(t, a.phone, 250*time.Millisecond)
	if n := xrTestAPNsCount(a.f); n != 0 {
		t.Fatalf("resolved card still pushed phone: %d", n)
	}
}

// Deferred: this occurrence does not ring and releases the Mac banner.
func TestXRDeferredDoesNotRing(t *testing.T) {
	a := newXRArena(t)
	a.h.xr.shownWait = time.Second
	a.h.xr.holdFor = 80 * time.Millisecond
	a.h.xr.holdMax = time.Second
	xrTestNotify(a.h, "ix_deferred", time.Now().Add(5*time.Minute))
	xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	xrTestSeen(t, a.h, a.headset, "ix_deferred", xrEngagementShown)
	xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool { return m["type"] == "alert_lease" })
	xrTestSeen(t, a.h, a.headset, "ix_deferred", xrEngagementDeferred)
	xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
		return m["type"] == "alert_lease" && m["phase"] == xrLeaseEnded
	})
	xrTestNoNotify(t, a.phone, 200*time.Millisecond)
	if n := xrTestAPNsCount(a.f); n != 0 {
		t.Fatalf("deferred card rang phone: %d", n)
	}
}

// A reminder decision card uses the same headset-first lease path.
func TestXRDecideReminderArbitration(t *testing.T) {
	a := newXRArena(t)
	a.h.xr.shownWait = 50 * time.Millisecond
	a.h.xr.holdFor = 50 * time.Millisecond
	a.h.xr.holdMax = time.Second
	todo := assistantwire.NotifyTodo{ID: "td_xr", AskedAt: time.Now().UTC(), Recommend: "yes"}
	card := assistantwire.TodoAskCardID(todo.ID)
	if held := a.h.notifyDecideFor(assistantwire.AssistantID, "n_xr", "box", "box", "s1", "Decide", "Do it?", todo, ""); held != "" {
		t.Fatalf("decide held = %q", held)
	}
	got := xrTestFrame(t, a.headset, time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
	if got["kind"] != "assistant" {
		t.Fatalf("headset decide notify = %v", got)
	}
	xrTestNoNotify(t, a.phone, 20*time.Millisecond)
	// Shown receipt holds; then hold timeout escalates.
	xrTestSeen(t, a.h, a.headset, card, xrEngagementShown)
	xrTestFrame(t, a.mac, time.Second, func(m map[string]any) bool {
		return m["type"] == "alert_lease" && m["mute_mac_banner"] == true
	})
	xrTestFrame(t, a.phone, 2*time.Second, func(m map[string]any) bool { return m["type"] == "notify" })
}

// ---- voice-source L2 safety gate ----

func xrTestResolveMux(h *Hub) *http.ServeMux {
	mux := http.NewServeMux()
	h.fleetRoutesRelayed(mux)
	return mux
}

func xrTestPost(t *testing.T, mux *http.ServeMux, p principal, path, body string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, p))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestVoiceL2GateRejectsVoiceApprovalsAndAllowsPinch(t *testing.T) {
	h, m := handoffBusHub(t)
	mux := xrTestResolveMux(h)
	ixL2 := proto.Interaction{ID: "ix_l2", MachineID: "box", SessionID: "s1", Kind: proto.IxPermission,
		ToolName: "send_mail", Summary: "send an email", DecisionClass: proto.DecisionOutward, OutwardWrite: true}
	ixMoney := proto.Interaction{ID: "ix_money", MachineID: "box", SessionID: "s1", Kind: proto.IxPermission,
		ToolName: "pay", Summary: "pay", DecisionClass: proto.DecisionMoney}
	ixQuestion := proto.Interaction{ID: "ix_q", MachineID: "box", SessionID: "s1", Kind: proto.IxQuestion, Summary: "pick one"}
	for _, ix := range []proto.Interaction{ixL2, ixMoney, ixQuestion} {
		ix.Manager = assistantwire.AssistantID
		h.reported.mu.Lock()
		if h.reported.interactions == nil {
			h.reported.interactions = map[string]proto.Interaction{}
		}
		h.reported.interactions[ix.ID] = ix
		h.reported.mu.Unlock()
	}
	phone := principal{ID: "d1", Name: "iPhone", Role: roleFull}
	voiceExt := principal{ID: "x1", Role: roleExtension, Extension: "voice", Manager: assistantwire.AssistantID}

	refuse := []struct {
		name   string
		id     string
		body   string
		header map[string]string
		who    principal
	}{
		{"voice header approves outward", "ix_l2", `{"allow":true}`, map[string]string{"X-Persona-Input-Source": "voice"}, phone},
		{"voice body approves outward", "ix_l2", `{"allow":true,"voice_utterance":{"utterance_id":"u1","tier_hint":"L1"}}`, nil, phone},
		{"voice source field approves money", "ix_money", `{"allow":true,"source":"voice"}`, nil, phone},
		{"voice extension principal approves L2", "ix_l2", `{"allow":true}`, nil, voiceExt},
		{"voice always shortcut", "ix_q", `{"allow":true,"always":true}`, map[string]string{"X-Persona-Input-Source": "voice"}, phone},
		{"voice always_allow shortcut", "ix_q", `{"allow":true,"always_allow":{"scope":"once"}}`, map[string]string{"X-Persona-Input-Source": "voice"}, phone},
		{"voice approval of unknown card fails closed", "ix_unknown", `{"allow":true}`, map[string]string{"X-Persona-Input-Source": "voice"}, phone},
	}
	for _, c := range refuse {
		code, out := xrTestPost(t, mux, c.who, "/api/v1/interactions/"+c.id+"/resolve", c.body, c.header)
		if code != http.StatusForbidden || out["code"] != codeVoiceGestureRequired {
			t.Fatalf("%s: %d %v, want 403 %s", c.name, code, out, codeVoiceGestureRequired)
		}
		reason, _ := out["error"].(string)
		if !strings.Contains(strings.ToLower(reason), "pinch") && !strings.Contains(strings.ToLower(reason), "gesture") {
			t.Fatalf("%s: reason %q does not mention pinch/gesture", c.name, reason)
		}
		if relayed, _, _ := m.took(); len(relayed) != 0 {
			t.Fatalf("%s: refused voice resolve reached the manager: %+v", c.name, relayed)
		}
	}

	// A pinch/gesture source (no voice marker) approves L2 normally.
	if code, out := xrTestPost(t, mux, phone, "/api/v1/interactions/ix_l2/resolve", `{"allow":true}`, nil); code != http.StatusOK {
		t.Fatalf("pinch approval = %d %v, want 200", code, out)
	}
	if relayed, _, _ := m.took(); len(relayed) != 1 {
		t.Fatalf("pinch approval relayed = %d, want 1", len(relayed))
	}
	// Voice may decline an L2 card.
	if code, out := xrTestPost(t, mux, phone, "/api/v1/interactions/ix_l2/resolve", `{"allow":false}`, map[string]string{"X-Persona-Input-Source": "voice"}); code != http.StatusOK {
		t.Fatalf("voice deny = %d %v, want 200", code, out)
	}
	// Voice may answer an ordinary question card.
	if code, out := xrTestPost(t, mux, phone, "/api/v1/interactions/ix_q/resolve", `{"answers":{"q":"a"},"voice_utterance":{"utterance_id":"u2"}}`, nil); code != http.StatusOK {
		t.Fatalf("voice question answer = %d %v, want 200", code, out)
	}
	if relayed, _, _ := m.took(); len(relayed) != 2 {
		t.Fatalf("allowed resolves relayed = %d, want 2", len(relayed))
	}
}

func TestVoiceOutwardWriteGate(t *testing.T) {
	userDevice := principal{ID: "d1", Role: roleFull, registeredDevice: true}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messaging/lark/messages", strings.NewReader(`{}`))
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, userDevice))
	req.Header.Set("X-Persona-Input-Source", "voice")
	w := httptest.NewRecorder()
	if !refuseMessagingWrite(w, req, userDevice) {
		t.Fatal("voice outward messaging write was allowed")
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusForbidden || out["code"] != codeVoiceGestureRequired {
		t.Fatalf("voice outward write = %d %v, want 403 %s", w.Code, out, codeVoiceGestureRequired)
	}
	// A pinch/gesture source from the user's own device is still allowed by this gate.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/messaging/lark/messages", strings.NewReader(`{}`))
	req2 = req2.WithContext(context.WithValue(req2.Context(), principalKey{}, userDevice))
	if refuseMessagingWrite(httptest.NewRecorder(), req2, userDevice) {
		t.Fatal("pinch outward messaging write from a user device was refused")
	}
}
