package hub

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/proto"
)

// The prefs API carries quiet hours: off before any are set, a bad window refused, a good one stored.
func TestQuietHoursPrefsAPI(t *testing.T) {
	h := newTestHub(t)
	mux := h.routes()
	code, got := call(t, mux, "GET", "/api/v1/devices/phone-q/prefs", h.cfg.Token, "")
	if code != 200 {
		t.Fatal(code, got)
	}
	if q, _ := got["quiet"].(map[string]any); q["enabled"] != false || q["start"] != "" || q["end"] != "" {
		t.Fatalf("default quiet = %v", got["quiet"])
	}
	if code, _ := call(t, mux, "PUT", "/api/v1/devices/phone-q/prefs", h.cfg.Token, `{"quiet":{"enabled":true,"start":"9pm","end":"07:00"}}`); code != 400 {
		t.Fatalf("a bad window: %d", code)
	}
	if code, _ := call(t, mux, "PUT", "/api/v1/devices/phone-q/prefs", h.cfg.Token, `{"quiet":{"enabled":true,"start":"22:30","end":"06:45","tz":"UTC"}}`); code != 200 {
		t.Fatalf("a good window: %d", code)
	}
	// Only quiet was sent: the rest stays as it was.
	if p := h.push.Prefs("phone-q"); p.Quiet != (push.QuietHours{Enabled: true, Start: "22:30", End: "06:45", TZ: "UTC"}) || !p.Input || p.Done != push.DoneLong {
		t.Fatalf("stored prefs = %+v", p)
	}
}

// Inside the phone's window: no "Agent finished", "Needs you" without sound, an assistant's reminder as usual.
// Outside it, everything as before.
func TestQuietHoursPushes(t *testing.T) {
	h, f := testLive(t)
	disablePushGradingForTest(t, h.push)
	night := time.Date(2026, 11, 6, 2, 0, 0, 0, time.UTC)
	// The clock moves under the pusher, never swapped: a push still going out reads it (Pusher.pushed).
	var clock atomic.Int64
	clock.Store(night.UnixNano())
	setPushClock(h, func() time.Time { return time.Unix(0, clock.Load()).UTC() })
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: true, Done: push.DoneAlways,
		Quiet: push.QuietHours{Enabled: true, Start: "23:00", End: "07:00", TZ: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	done := push.Wants{Kind: "done", Took: time.Hour, Long: time.Minute}
	ix := proto.Interaction{ID: "ix1", MachineID: "m", SessionID: "s", Kind: proto.IxQuestion, Summary: "pick one"}
	aps := func(c apnsCall) map[string]any {
		t.Helper()
		var body struct {
			APS map[string]any `json:"aps"`
		}
		if err := json.Unmarshal(c.Body, &body); err != nil {
			t.Fatal(err)
		}
		return body.APS
	}

	h.notifyDone(assistantwire.AssistantID, "done", "m", "box", "s", "finished", "", done)
	h.notifyInteraction(assistantwire.AssistantID, ix, "box", false)
	c := f.calls(t, 1)
	time.Sleep(150 * time.Millisecond)
	f.mu.Lock()
	n := len(f.got)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("inside the window, %d pushes: the finished one was sent", n)
	}
	if a := aps(c[0]); a["sound"] != nil || a["interruption-level"] != "passive" || a["category"] != "INTERACTION_QUESTION" {
		t.Fatalf("the card inside the window: %v", a)
	}

	h.notifyDone(assistantwire.AssistantID, "assistant", "", "Persona", "s", "reminder", "leave now", push.Wants{})
	if a := aps(f.calls(t, 2)[1]); a["sound"] != "default" {
		t.Fatalf("an assistant reminder inside the window: %v", a)
	}

	clock.Store(night.Add(10 * time.Hour).UnixNano())
	h.notifyDone(assistantwire.AssistantID, "done", "m", "box", "s", "finished", "", done)
	h.notifyInteraction(assistantwire.AssistantID, ix, "box", false)
	for _, c := range f.calls(t, 4)[2:] {
		if a := aps(c); a["sound"] != "default" {
			t.Fatalf("outside the window: %v", a)
		}
	}
}

// On the WebSocket: the finished one is not sent inside the window, the card is marked quiet.
func TestQuietHoursWS(t *testing.T) {
	c := &client{device: "test-device", out: make(chan []byte, 8)}
	h := testPush(&Hub{clients: map[*client]struct{}{c: {}}})
	disablePushGradingForTest(t, h.push)
	setPushClock(h, func() time.Time { return time.Date(2026, 11, 6, 23, 30, 0, 0, time.UTC) })
	h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-c.out // client_hello_ack
	if err := setPrefs(h.push, c.device, push.NotifyPrefs{Input: true, Done: push.DoneAlways,
		Quiet: push.QuietHours{Enabled: true, Start: "23:00", End: "07:00", TZ: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	next := func() map[string]any {
		t.Helper()
		select {
		case raw := <-c.out:
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			return m
		default:
			return nil
		}
	}
	h.notifyDone(assistantwire.AssistantID, "done", "m", "box", "s", "finished", "", push.Wants{Kind: "done", Took: time.Hour, Long: time.Minute})
	if m := next(); m != nil {
		t.Fatalf("finished inside the window: %v", m)
	}
	h.notifyInteraction(assistantwire.AssistantID, proto.Interaction{ID: "ix1", MachineID: "m", SessionID: "s", Kind: proto.IxQuestion, Summary: "pick"}, "box", false)
	if m := next(); m["kind"] != "interaction" || m["quiet"] != true {
		t.Fatalf("card inside the window: %v", m)
	}
	h.notifyDone(assistantwire.AssistantID, "assistant", "", "Persona", "s", "reminder", "now", push.Wants{})
	if m := next(); m["kind"] != "assistant" || m["quiet"] != nil {
		t.Fatalf("reminder inside the window: %v", m)
	}
}

// Inside the window a Live Activity still starts, but without the alert that lights the screen.
func TestQuietHoursLiveActivityStartHasNoAlert(t *testing.T) {
	h, f := testLive(t)
	setPushClock(h, func() time.Time { return time.Date(2026, 11, 6, 2, 0, 0, 0, time.UTC) })
	if err := setPrefs(h.push, "phone", push.NotifyPrefs{Input: true, Done: push.DoneLong, LiveActivity: true,
		Quiet: push.QuietHours{Enabled: true, Start: "23:00", End: "07:00", TZ: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	h.live.update("phone", func(v *db.LiveActivity) { v.PushToStartToken = "p2s" })
	h.live.flush(FleetState{Phase: "needs", NeedsYou: 1, Items: []FleetItem{{ID: "m/a", Title: "api", Kind: "needs"}}}, true, false)
	c := f.calls(t, 1)
	var body struct {
		APS map[string]any `json:"aps"`
	}
	if err := json.Unmarshal(c[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if c[0].Event != "start" {
		t.Fatalf("not a start: %+v", c[0])
	}
	if _, ok := body.APS["alert"]; ok {
		t.Fatalf("a start inside the window kept its alert: %v", body.APS)
	}
}
