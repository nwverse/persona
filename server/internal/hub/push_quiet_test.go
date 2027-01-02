//go:build !hub_shard || hub_push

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
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The switch reaches the manager over the bus, end to end: the hub's hello carries it (Hello.QuietPush), and turning
// it on or off through its route sends manager.updated, which the connected assistant takes. The manager never reads
// the hub's settings itself.
func TestQuietSwitchReachesTheManagerOverTheHello(t *testing.T) {
	h := newTestHub(t)
	a := connectAssistant(t, h)
	quietPush := func() bool { hello, _ := a.bh.Hello(context.Background()); return hello.QuietPush }
	if !quietPush() {
		t.Fatal("the manager's hello says off when push grading defaults on")
	}
	mux := http.NewServeMux()
	h.pushGradingRoutes(mux)
	put := func(on bool) {
		t.Helper()
		body := `{"enabled":false}`
		if on {
			body = `{"enabled":true}`
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/push/ln-mode", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
		}
	}
	put(false)
	if hello, _ := (assistantLink{h}).Hello(context.Background()); hello.QuietPush {
		t.Fatal("the hub's hello did not clear the switch")
	}
	eventually(t, 5*time.Second, "the manager told the switch is off", func() bool { return !quietPush() })
	put(true)
	if hello, _ := (assistantLink{h}).Hello(context.Background()); !hello.QuietPush {
		t.Fatal("the hub's hello does not carry the switch")
	}
	eventually(t, 5*time.Second, "the manager told the switch is on", quietPush)
}

// Held pushes (P1, P2, and 12h dedup repeats) must skip WS notify, offline notifyring, and closed-browser Web Push
// while grading is on; with grading off, all levels deliver through WS notify and Web Push as before.
func TestPushGradingGatesWebSocketAndWebPush(t *testing.T) {
	f := newFakePushService(t)
	h := webPushHub(t, f)
	mux := h.routes()
	b := f.browser(t, "/push/grading")
	subscribe(t, h, mux, "web-closed", b, "")
	if err := setPrefs(h.push, "web-closed", push.NotifyPrefs{Input: true, Done: push.DoneAlways}); err != nil {
		t.Fatal(err)
	}
	wsClient := &client{device: "web-open", out: make(chan []byte, 16), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	addTestClient(h, wsClient)
	if err := setPrefs(h.push, "web-open", push.NotifyPrefs{Input: true, Done: push.DoneAlways}); err != nil {
		t.Fatal(err)
	}
	offlineDevice := &push.Device{DeviceID: "web-offline", Name: "Offline Web"}
	register(h.push, *offlineDevice)
	if err := setPrefs(h.push, "web-offline", push.NotifyPrefs{Input: true, Done: push.DoneAlways}); err != nil {
		t.Fatal(err)
	}
	h.rings.remember("web-offline", i18n.Default, map[string]bool{"ws_notify": true}, time.Now())

	readWS := func() (map[string]any, bool) {
		select {
		case raw := <-wsClient.out:
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			return m, true
		default:
			return nil, false
		}
	}

	if err := h.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	// Drain push_grading broadcast frame emitted by setPushGrading.
	if msg, ok := readWS(); !ok || msg["type"] != "push_grading" || msg["enabled"] != true {
		t.Fatalf("expected push_grading enabled frame, got %v %v", ok, msg)
	}

	// P1 card: held -> no WS notify, no notifyring, no Web Push; recorded in held pushes.
	p1Card := proto.Interaction{ID: "ix_p1_ws", MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission, Summary: "git status"}
	h.notifyInteractionAt(assistantwire.AssistantID, p1Card, "box", false, assistantwire.LevelP1, "")
	if msg, ok := readWS(); ok {
		t.Fatalf("P1 card leaked over WS notify: %+v", msg)
	}
	if kept := h.rings.devices["web-offline"].events; len(kept) != 0 {
		t.Fatalf("P1 card buffered in notifyring: %+v", kept)
	}
	f.none(t)

	// P2 done turn: silent -> no WS notify, no Web Push.
	outcome := func(n assistantwire.Notification) push.Outcome {
		t.Helper()
		n.DeviceID, n.Subtitle, n.SessionID = "m1", "box", "s1"
		out, err := h.deliverPushFrom(assistantwire.AssistantID, n)
		if err != nil {
			t.Fatal(err)
		}
		return *out
	}
	doneOut := outcome(assistantwire.Notification{Kind: assistantwire.NotifyDone, Title: "Task", Body: "Finished", TookMS: time.Hour.Milliseconds(), LongMS: time.Minute.Milliseconds()})
	if doneOut.Held != interceptReasonP2 || doneOut.Devices != 0 {
		t.Fatalf("done outcome = %+v, want held P2 with 0 devices", doneOut)
	}
	if msg, ok := readWS(); ok {
		t.Fatalf("P2 done leaked over WS notify: %+v", msg)
	}
	f.none(t)

	// POST /api/v1/notify P1 and P2: held and gated on WS + Web Push; P0 delivers.
	for _, tc := range []struct {
		level  string
		reason string
	}{
		{assistantwire.LevelP1, interceptReasonP1},
		{assistantwire.LevelP2, interceptReasonP2},
	} {
		out, err := h.deliverNotify(extwire.NotifyRequest{Title: "Held " + tc.level, Body: "b", Level: extwire.LevelActive, PushLevel: tc.level}, "box", "", assistantwire.AssistantID)
		if err != nil || out.Sent || !out.Held || out.Reason != tc.reason {
			t.Fatalf("deliverNotify %s = %+v, %v", tc.level, out, err)
		}
		if msg, ok := readWS(); ok {
			t.Fatalf("%s notify leaked over WS: %+v", tc.level, msg)
		}
		f.none(t)
	}
	p0Out, err := h.deliverNotify(extwire.NotifyRequest{Title: "Urgent", Body: "act now", ID: "k1", Level: extwire.LevelActive, PushLevel: assistantwire.LevelP0}, "box", "", assistantwire.AssistantID)
	if err != nil || !p0Out.Sent {
		t.Fatalf("deliverNotify P0 = %+v, %v", p0Out, err)
	}
	if msg, ok := readWS(); !ok || msg["type"] != "notify" || msg["title"] != "Urgent" {
		t.Fatalf("P0 notify missing from WS: %v %+v", ok, msg)
	}
	if got := webOpened(t, b, f.next(t)); got["title"] != "Urgent" {
		t.Fatalf("P0 Web Push = %+v", got)
	}

	// 12h dedup: repeated P1 under same relatedKey skips WS + Web Push.
	dupOut, err := h.deliverNotify(extwire.NotifyRequest{Title: "Urgent repeat", Body: "later", ID: "k1", Level: extwire.LevelActive, PushLevel: assistantwire.LevelP1}, "box", "", assistantwire.AssistantID)
	if err != nil || dupOut.Sent || !dupOut.Held || dupOut.Reason != interceptReasonDedup {
		t.Fatalf("dedup deliverNotify = %+v, %v", dupOut, err)
	}
	if msg, ok := readWS(); ok {
		t.Fatalf("dedup notify leaked over WS: %+v", msg)
	}
	f.none(t)

	// Reply reminder + decision: P0 alerts immediately via WS + Web Push; any P1 follow-up under the same key is deduped.
	h.notifyReplyKeyed(assistantwire.AssistantID, "m1", "box", "s1", "Agent", "Pick branch", "reply:s1@1")
	if msg, ok := readWS(); !ok || msg["kind"] != "reply" {
		t.Fatalf("reply P0 missing from WS: %v %+v", ok, msg)
	}
	if got := webOpened(t, b, f.next(t)); got["kind"] != "reply" {
		t.Fatalf("reply Web Push = %+v", got)
	}
	repDedup := outcome(assistantwire.Notification{Kind: assistantwire.NotifyPush, Title: "Follow-up", Body: "still waiting", Level: assistantwire.LevelP1, RelatedKey: "reply:s1@1"})
	if repDedup.Held != interceptReasonDedup || repDedup.Devices != 0 {
		t.Fatalf("reply follow-up = %+v, want ln_dedup_12h", repDedup)
	}
	if msg, ok := readWS(); ok {
		t.Fatalf("dedup follow-up leaked over WS: %+v", msg)
	}
	f.none(t)

	askedAt := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	todo := assistantwire.NotifyTodo{ID: "td1", AskedAt: askedAt, Recommend: "yes"}
	h.notifyDecide(assistantwire.AssistantID, "m1", "box", "s1", "Approve", "Ship?", todo)
	if msg, ok := readWS(); !ok || msg["kind"] != "assistant" {
		t.Fatalf("decide P0 missing from WS: %v %+v", ok, msg)
	}
	if got := webOpened(t, b, f.next(t)); got["kind"] != "assistant" {
		t.Fatalf("decide Web Push = %+v", got)
	}
	decideKey := "todo:" + todo.ID + "@" + askedAt.UTC().Format(time.RFC3339Nano)
	decDedup := outcome(assistantwire.Notification{Kind: assistantwire.NotifyPush, Title: "Approve", Body: "note", Level: assistantwire.LevelP1, RelatedKey: decideKey})
	if decDedup.Held != interceptReasonDedup || decDedup.Devices != 0 {
		t.Fatalf("decide follow-up = %+v, want ln_dedup_12h", decDedup)
	}
	if msg, ok := readWS(); ok {
		t.Fatalf("dedup decide leaked over WS: %+v", msg)
	}
	f.none(t)

	// Turn grading OFF: P1 card and done turn notify through WS and Web Push again.
	if err := h.setPushGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if msg, ok := readWS(); !ok || msg["type"] != "push_grading" || msg["enabled"] != false {
		t.Fatalf("expected push_grading disabled frame, got %v %v", ok, msg)
	}
	h.notifyInteractionAt(assistantwire.AssistantID, proto.Interaction{ID: "ix_p1_off", MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission, Summary: "git push"}, "box", false, assistantwire.LevelP1, "")
	if msg, ok := readWS(); !ok || msg["kind"] != "interaction" {
		t.Fatalf("grading off P1 card missing from WS: %v %+v", ok, msg)
	}
	if got := webOpened(t, b, f.next(t)); got["interaction_id"] != "ix_p1_off" {
		t.Fatalf("grading off Web Push = %+v", got)
	}
}

func TestPushGradingHelloAndLiveBroadcast(t *testing.T) {
	h := newTestHub(t)
	c := &client{device: "web-1", out: make(chan []byte, 4)}
	addTestClient(h, c)
	if !h.hello().PushGrading {
		t.Fatal("hello push_grading = false when default on")
	}
	mux := http.NewServeMux()
	h.pushGradingRoutes(mux)
	put := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/push/grading", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	put(`{"enabled":false}`)
	if h.hello().PushGrading {
		t.Fatal("hello push_grading = true after disabling")
	}
	var msg map[string]any
	if err := json.Unmarshal(<-c.out, &msg); err != nil || msg["type"] != "push_grading" || msg["enabled"] != false {
		t.Fatalf("broadcast = %+v, err=%v", msg, err)
	}
	put(`{"enabled":true}`)
	if !h.hello().PushGrading {
		t.Fatal("hello push_grading = false after enabling")
	}
	if err := json.Unmarshal(<-c.out, &msg); err != nil || msg["type"] != "push_grading" || msg["enabled"] != true {
		t.Fatalf("broadcast = %+v, err=%v", msg, err)
	}
}
