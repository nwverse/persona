package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeliverNotifyNoDevice(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*Hub)
	}{
		{"no pusher", func(h *Hub) { h.push = nil }},
		{"no registration", func(*Hub) {}},
		{"token without transport", func(h *Hub) {
			register(h.push, push.Device{DeviceID: "phone", APNSToken: "test-token"})
		}},
		{"direct without token", func(h *Hub) {
			testPush(h, withAPNs(&apns.Client{}))
			register(h.push, push.Device{DeviceID: "phone"})
		}},
		{"relay without key", func(h *Hub) {
			register(h.push, push.Device{DeviceID: "phone", RelayURL: "https://relay.example.com", RelayGrant: "test-grant"})
		}},
		{"preferences without transport", func(h *Hub) {
			requireNoError(t, setPrefs(h.push, "phone", push.NotifyPrefs{Input: false}))
		}},
		{"client without notify capability", func(h *Hub) {
			addTestClient(h, &client{out: make(chan []byte, 1)})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			tc.setup(h)
			if h.push != nil {
				disablePushGradingForTest(t, h.push)
			}
			got, err := h.deliverNotify(extwire.NotifyRequest{Title: "Build finished", Level: extwire.LevelActive}, "", "", "")
			if err != nil || got.Sent || got.Reason != "no_device" {
				t.Fatalf("notify = %v, %v; want not sent with no_device", got, err)
			}
		})
	}
}

func TestDeliverNotifyFiltered(t *testing.T) {
	for _, transport := range []string{"apns", "websocket", "both"} {
		for _, tc := range []struct {
			name    string
			prefs   push.NotifyPrefs
			desktop bool
		}{
			{name: "needs you off", prefs: push.NotifyPrefs{Input: false}},
			{name: "manager muted", prefs: push.NotifyPrefs{Input: true, MutedManagers: []string{"manager-example"}}},
			{name: "phone muted", prefs: push.NotifyPrefs{Input: true, MuteWhileDesktop: true}, desktop: true},
		} {
			t.Run(transport+"/"+tc.name, func(t *testing.T) {
				h, f := testLive(t)
				if transport == "websocket" {
					testPush(h)
				}
				disablePushGradingForTest(t, h.push)
				if transport != "apns" {
					c := &client{device: "phone", out: make(chan []byte, 1), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
					addTestClient(h, c)
				}
				if tc.desktop {
					addTestClient(h, &client{desktop: true})
				}
				requireNoError(t, setPrefs(h.push, "phone", tc.prefs))
				got, err := h.deliverNotify(extwire.NotifyRequest{Title: "Build finished", Level: extwire.LevelActive}, "", "", "manager-example")
				if err != nil || got.Sent || got.Reason != "filtered" {
					t.Fatalf("notify = %v, %v; want not sent with filtered", got, err)
				}
				for c := range h.clients {
					if len(c.out) != 0 {
						t.Fatal("filtered notification reached a WebSocket")
					}
				}
				if calls := f.calls(t, 0); len(calls) != 0 {
					t.Fatalf("filtered notification reached APNs: %v", calls)
				}
			})
		}
	}
}

func TestDeliverNotifyEitherChannel(t *testing.T) {
	for _, tc := range []struct {
		name string
		push bool
		ws   bool
	}{
		{"push selected and websocket filtered", true, false},
		{"websocket selected and push filtered", false, true},
		{"both selected", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := testLive(t)
			disablePushGradingForTest(t, h.push)
			c := &client{device: "android", out: make(chan []byte, 1), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
			addTestClient(h, c)
			for id, input := range map[string]bool{"phone": tc.push, "android": tc.ws} {
				requireNoError(t, setPrefs(h.push, id, push.NotifyPrefs{Input: input}))
			}
			got, err := h.deliverNotify(extwire.NotifyRequest{Title: "Build finished", Level: extwire.LevelActive}, "", "", "")
			if err != nil || !got.Sent || got.Reason != "" {
				t.Fatalf("notify = %v, %v; want sent", got, err)
			}
			if tc.push {
				f.calls(t, 1)
			}
			if (len(c.out) == 1) != tc.ws {
				t.Fatalf("WebSocket notifications = %d, wanted notification: %v", len(c.out), tc.ws)
			}
		})
	}
}

func TestDeliverNotifyOpenDesktopFiltered(t *testing.T) {
	h, f := testLive(t)
	disablePushGradingForTest(t, h.push)
	register(h.push, push.Device{DeviceID: "phone", Kind: "mac", APNSToken: "devtok", Topic: "app.example"})
	addTestClient(h, &client{desktop: true, pushDevice: "phone"})
	requireNoError(t, setPrefs(h.push, "phone", push.NotifyPrefs{Input: true}))
	got, err := h.deliverNotify(extwire.NotifyRequest{Title: "Build finished", Level: extwire.LevelActive}, "", "", "")
	if err != nil || got.Sent || got.Reason != "filtered" {
		t.Fatalf("open desktop = %v, %v; want not sent with filtered", got, err)
	}
	if calls := f.calls(t, 0); len(calls) != 0 {
		t.Fatalf("open desktop received an APNs alert: %v", calls)
	}
}

// A push in the place of an Agent's card is taken as that would be: a phone that wants no cards gets none, and nobody does once it is
// over. Any other still comes.
func TestPushForACardFollowsItsSettings(t *testing.T) {
	h, _ := testLive(t)
	disablePushGradingForTest(t, h.push)
	announcePending(t, h, proto.Interaction{ID: "plan", Kind: proto.IxPlan})
	for i, tc := range []struct {
		cards, forCard bool
		card           string
		devices        int
	}{{true, true, "plan", 1}, {false, true, "plan", 0}, {true, true, "over", -1}, {false, false, "own", 1}} {
		requireNoError(t, setPrefs(h.push, "phone", push.NotifyPrefs{Input: tc.cards}))
		out, err := h.deliverPushFrom(assistantwire.AssistantID, assistantwire.Notification{Kind: assistantwire.NotifyPush, ID: string(rune('a' + i)), CardID: tc.card, ForCard: tc.forCard, Title: "Plan"})
		if (err != nil) != (tc.devices < 0) || err == nil && out.Devices != tc.devices {
			t.Errorf("%+v: %+v, %v", tc, out, err)
		}
	}
}

func TestNotifyWSRecipientCounts(t *testing.T) {
	h := newTestHub(t)
	for _, id := range []string{"selected", "filtered", "legacy"} {
		c := &client{device: id, out: make(chan []byte, 1), meta: clientMeta{features: map[string]bool{"ws_notify": id != "legacy"}}}
		addTestClient(h, c)
		requireNoError(t, setPrefs(h.push, id, push.NotifyPrefs{Input: id != "filtered"}))
	}
	build := func(i18n.Lang) map[string]any {
		return pushburst.NotifyPayload(extwire.NotifyRequest{Title: "Build finished", Level: extwire.LevelActive}, "", "")
	}
	reach := h.notifyWSFrom("", push.KindAlert, build, push.Wants{Kind: "input"}.Takes(), push.QuietNone)
	if reach.Selected != 1 || reach.Reachable != 2 {
		t.Fatalf("WebSocket counts = %d, %d; want 1, 2", reach.Selected, reach.Reachable)
	}
	for c := range h.clients {
		select {
		case raw := <-c.out:
			var msg map[string]any
			if err := json.Unmarshal(raw, &msg); err != nil || c.device != "selected" || msg["kind"] != push.KindAlert {
				t.Fatalf("WebSocket recipient %s got %s (%v)", c.device, raw, err)
			}
		default:
			if c.device == "selected" {
				t.Fatal("selected WebSocket got no notification")
			}
		}
	}
}

// An extension's id replaces only that extension's earlier alert, on the push and the WebSocket alike: the same id
// from another extension, from the same extension of another manager, or from a user's credential goes out under an
// id of its own, and no caller's own id can be the extension's. A user's id goes out as it came.
func TestDeliverNotifyExtensionIDIsTheExtensions(t *testing.T) {
	h, f := testLive(t)
	disablePushGradingForTest(t, h.push)
	c := &client{device: "android", out: make(chan []byte, 1), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	addTestClient(h, c)
	for _, id := range []string{"phone", "android"} {
		requireNoError(t, setPrefs(h.push, id, push.NotifyPrefs{Input: true}))
	}
	sent := 0
	send := func(extID, manager, id string) (push, ws string) {
		t.Helper()
		got, err := h.deliverNotify(extwire.NotifyRequest{Title: "Build finished", Level: extwire.LevelActive, ID: extwire.NotifyCollapseID(id)}, "", extID, manager)
		if err != nil || !got.Sent {
			t.Fatalf("notify from %q of %q: %v, %v", extID, manager, got, err)
		}
		sent++
		var m map[string]any
		requireNoError(t, json.Unmarshal(<-c.out, &m))
		ws, _ = m["id"].(string)
		return f.calls(t, sent)[sent-1].Collapse, ws
	}
	push, ws := send("gateway", "manager-a", "progress")
	if !strings.HasPrefix(ws, "ext:") || len(ws) <= extwire.NotifyIDMost || push != "notify-ext:"+ws[len("ext:"):len("ext:")+32] {
		t.Fatalf("an extension's id: push %q, WebSocket %q", push, ws)
	}
	if againPush, againWS := send("gateway", "manager-a", "progress"); againPush != push || againWS != ws {
		t.Fatalf("the same id again: push %q, WebSocket %q; want %q, %q", againPush, againWS, push, ws)
	}
	for _, other := range [][2]string{{"other", "manager-a"}, {"gateway", "manager-b"}} {
		if otherPush, otherWS := send(other[0], other[1], "progress"); otherPush == push || otherWS == ws {
			t.Fatalf("%s of %s: push %q, WebSocket %q, the same as gateway of manager-a's", other[0], other[1], otherPush, otherWS)
		}
	}
	if userPush, userWS := send("", "manager-a", "progress"); userPush != "notify:progress" || userWS != "progress" {
		t.Fatalf("a user's id: push %q, WebSocket %q, want it as it came", userPush, userWS)
	}
	if nonePush, noneWS := send("gateway", "manager-a", ""); !strings.HasPrefix(nonePush, "p_") || noneWS != "" {
		t.Fatalf("an extension's alert without an id: push %q, WebSocket %q", nonePush, noneWS)
	}
}

// ownerAskedNotice is the owner's one-time request that notify_user quotes (owner_quote) in the tests over the bus: a
// notice the owner asked for, verified against their words, rings under the decision-rights gate, where a P0 the model
// sets alone is held (#39151, push_decision_gate_test.go).
const ownerAskedNotice = "Tell me when the delivery check is done"

// notify_user over the real hub stack (#8138): the hub's HTTP and WebSocket, the assistant manager over the bus with
// its state in Postgres, a fake node for the assistant's machine. The owner asked for these notices (ownerAskedNotice).
// With no device that takes notifications the tool says the user was not alerted, and the north star does not count
// it as an interruption; with an app connected it says it was sent to that device, and that one counts. A P0 the model
// sets alone is held by the decision-rights gate even then: not sent, and not counted.
func TestNotifyUserSaysWhetherADeviceGotItOverTheBus(t *testing.T) {
	h, srv, _ := newBusHub(t)
	store := managerDB(t, h)
	ctx := context.Background()
	keys := []string{"assistant", "assistant.tasks", "assistant.routines", "assistant.followups", "assistant.runs"}
	clear := func() {
		for _, k := range keys {
			_ = store.PutSetting(context.Background(), k, nil)
		}
	}
	clear()
	t.Cleanup(clear)
	n := newAssistantNode(t, h)
	n.m.info.Home = "/home/me"
	asked := proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: ownerAskedNotice, TS: time.Now().UTC()}
	n.items = []proto.Item{asked, {Seq: 2, Role: "user", Kind: proto.KindText, Text: ownerAskedNotice, TS: asked.TS}} // one notice each
	editSessions(n.m, func([]proto.Session) []proto.Session {
		return []proto.Session{{SessionID: "main-1", Cwd: convDir, Title: "Main", UpdatedAt: time.Now().UTC()}}
	})
	n.known["main-1"] = true
	if err := store.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "server", Main: "main-1", Zone: zoneNamed("UTC")}); err != nil {
		t.Fatal(err)
	}
	dialAssistant(t, h, srv.URL, false)

	do := func(path string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}
	type reading struct {
		notify int
		missed map[string]int
	}
	// The day's readout (shared database: the test reads what it added, not the totals).
	northStar := func() reading {
		t.Helper()
		code, body := do("/api/v1/assistant/north-star?tz=UTC")
		if code != http.StatusOK {
			t.Fatalf("north-star: %d %s", code, body)
		}
		var ns assistant.NorthStar
		requireNoError(t, json.Unmarshal(body, &ns))
		r := reading{missed: ns.Interruptions.Excluded.NotifyMissed}
		if c := ns.Interruptions.Categories["notify_user"]; c != nil {
			r.notify = c.Count
		}
		return r
	}
	notify := func(title, quote string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"title": title, "body": "The report is ready.", "push_level": "P0", "owner_quote": quote})
		params, _ := json.Marshal(map[string]any{"name": "notify_user", "args": json.RawMessage(raw), "session_id": "main-1", "assistant": true})
		res, err := nodeAsks(ctx, n.m, "mcp.call", params)
		if err != nil {
			t.Fatal(err)
		}
		r := res.(proto.ToolResult)
		if r.IsError {
			t.Fatalf("notify_user: %+v", r)
		}
		return textOf(r)
	}
	inAnyLanguage := func(key string, args ...i18n.Args) []string {
		var out []string
		for _, l := range []i18n.Lang{"en", "zh-Hans", "ja"} {
			out = append(out, i18n.T(l, key, args...))
		}
		return out
	}

	before := northStar()

	// No phone, computer or browser: not "Notification sent.", and the model is told the user was not alerted.
	got := notify("Nobody gets this", ownerAskedNotice)
	if want := inAnyLanguage("assistant-notify.no_device_notice"); !slices.Contains(want, got) {
		t.Fatalf("with no device notify_user said %q, want one of %q", got, want)
	}

	// An app that takes notify events: it gets it, and the tool says one device did.
	app := dialTestApp(t, h, srv)
	app.wait(t, "the client hello acknowledgment", func(m map[string]any) bool {
		return m["type"] == "client_hello_ack"
	})
	got = notify("The app gets this", ownerAskedNotice)
	if want := inAnyLanguage("assistant-notify.sent_notice", i18n.Args{"count": 1}); !slices.Contains(want, got) {
		t.Fatalf("with an app notify_user said %q, want one of %q", got, want)
	}
	app.wait(t, "the push", func(m map[string]any) bool {
		return m["type"] == "notify" && m["title"] == "The app gets this"
	})
	if got = notify("Unverified P0", ""); !slices.Contains(inAnyLanguage("assistant-notify.decision_gate_notice"), got) {
		t.Fatalf("with an app a P0 the model set alone said %q, want the decision gate's held notice", got)
	}

	// The north star counts only the one a device took; the other is listed apart, as no device.
	var after reading
	eventually(t, 10*time.Second, "the north star reading both", func() bool {
		after = northStar()
		return after.notify-before.notify >= 1 && after.missed["no_device"]-before.missed["no_device"] >= 1
	})
	if d := after.notify - before.notify; d != 1 {
		t.Fatalf("interruptions from notify_user grew by %d, want 1 (only the delivered one)", d)
	}
	if d := after.missed["no_device"] - before.missed["no_device"]; d != 1 {
		t.Fatalf("notify_missed no_device grew by %d, want 1 (%v → %v)", d, before.missed, after.missed)
	}
}
