//go:build !hub_shard || hub_push

package hub

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/relay"
	"github.com/nwverse/persona/server/internal/webpush"
)

type pushSentOutcomeRow struct {
	PushID        string
	RelatedKey    string
	Manager       string
	Outcome       string
	AcceptedCount int
	RefusedCount  int
	UnknownCount  int
	LastError     string
}

// outcomeTestEnv builds an isolated Hub backed by its own Postgres database, a fake APNs handler, and a connected
// manager over the bus capturing push.delivery_failed events.
type outcomeTestEnv struct {
	h        *Hub
	dsn      string
	store    *db.DB
	manager  *guardManager
	failures chan assistantwire.PushDeliveryFailed
}

func newOutcomeTestEnv(t *testing.T, apnsHandler http.Handler, deadAPNs bool) *outcomeTestEnv {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, done, err := dbtest.Own(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	store, err := db.Open(context.Background(), dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)

	h := newTestHub(t)
	h.store = store
	wiring := []func(*push.Config){withStore(store), quickRetries}
	if apnsHandler != nil || deadAPNs {
		handler := apnsHandler
		if handler == nil {
			handler = http.NewServeMux()
		}
		key := apnsKeyFor(t, handler)
		if deadAPNs {
			dead := httptest.NewServer(handler)
			dead.Close()
			key.Base = dead.URL
		}
		wiring = append(wiring, withAPNs(key))
	}
	testPush(h, wiring...)

	h.bus.idents = &memIdents{}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	busSrv := httptest.NewServer(mux)
	t.Cleanup(busSrv.Close)
	t.Cleanup(func() {
		waitPushes(t, h)
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})

	token, err := h.createBusToken(context.Background(), assistantwire.AssistantID, "Test assistant")
	if err != nil {
		t.Fatal(err)
	}
	g := connectGuardManagerWith(t, busSrv.URL, assistantwire.AssistantID, token, func(string, json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})
	failures := make(chan assistantwire.PushDeliveryFailed, 8)
	g.mu.Lock()
	g.onEvent = func(method string, params json.RawMessage) {
		if method == assistantwire.EventPushDeliveryFailed {
			var n assistantwire.PushDeliveryFailed
			if err := json.Unmarshal(params, &n); err == nil {
				failures <- n
			}
		}
	}
	g.mu.Unlock()

	return &outcomeTestEnv{
		h:        h,
		dsn:      dsn,
		store:    store,
		manager:  g,
		failures: failures,
	}
}

func (e *outcomeTestEnv) registerAPNsDevice(t *testing.T, id, token string) {
	t.Helper()
	if err := register(e.h.push, push.Device{DeviceID: id, Name: id, APNSToken: token, Topic: "app.example"}); err != nil {
		t.Fatal(err)
	}
	if err := setPrefs(e.h.push, id, push.NotifyPrefs{Input: true, Done: push.DoneAlways}); err != nil {
		t.Fatal(err)
	}
}

func (e *outcomeTestEnv) notify(t *testing.T, n assistantwire.Notification) assistantwire.NotifyResult {
	t.Helper()
	var res assistantwire.NotifyResult
	if err := e.manager.call(t, assistantwire.MethodNotify, assistantwire.NotifyRequest{Notification: n}, &res); err != nil {
		t.Fatalf("notify.request: %v", err)
	}
	return res
}

func (e *outcomeTestEnv) waitFinished(t *testing.T, relatedKey string) {
	t.Helper()
	waitPushes(t, e.h)
	waitOutcomeSaved(t, e.store, relatedKey)
}

func (e *outcomeTestEnv) queryOutcomeRow(t *testing.T, relatedKey string) pushSentOutcomeRow {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, e.dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	defer conn.Close(ctx)
	var row pushSentOutcomeRow
	err = conn.QueryRow(ctx, `SELECT push_id, related_key, manager, outcome, accepted_count, refused_count, unknown_count, last_error
		FROM hub_push_sent WHERE related_key = $1 ORDER BY id DESC LIMIT 1`, relatedKey).
		Scan(&row.PushID, &row.RelatedKey, &row.Manager, &row.Outcome, &row.AcceptedCount, &row.RefusedCount, &row.UnknownCount, &row.LastError)
	if err != nil {
		t.Fatalf("query hub_push_sent outcome columns for %q: %v", relatedKey, err)
	}
	return row
}

func (e *outcomeTestEnv) expectNoFailure(t *testing.T) {
	t.Helper()
	select {
	case got := <-e.failures:
		t.Fatalf("unexpected push.delivery_failed event: %+v", got)
	default:
	}
}

func (e *outcomeTestEnv) waitFailure(t *testing.T) assistantwire.PushDeliveryFailed {
	t.Helper()
	select {
	case got := <-e.failures:
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for push.delivery_failed event")
		return assistantwire.PushDeliveryFailed{}
	}
}

func TestPushSentOutcomeWritebackPostgres(t *testing.T) {
	t.Run("all accepted", func(t *testing.T) {
		f := &fakeAPNs{gone: map[string]bool{}}
		env := newOutcomeTestEnv(t, f, false)
		env.registerAPNsDevice(t, "phone-1", "tok-accept-1")
		env.registerAPNsDevice(t, "phone-2", "tok-accept-2")

		res := env.notify(t, assistantwire.Notification{
			ID:         "ntf_all_ok",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Build green",
			Body:       "All checks passed.",
			RelatedKey: "rk:all-accepted",
		})
		if !res.OK || res.Devices == nil || *res.Devices != 2 {
			t.Fatalf("notify.request = %+v, want ok with 2 selected devices", res)
		}
		env.waitFinished(t, "rk:all-accepted")

		row := env.queryOutcomeRow(t, "rk:all-accepted")
		if row.Outcome != "accepted" || row.AcceptedCount != 2 || row.RefusedCount != 0 || row.UnknownCount != 0 || row.LastError != "" {
			t.Fatalf("hub_push_sent row = %+v, want accepted (2/0/0, empty last_error)", row)
		}
		env.expectNoFailure(t)
	})

	t.Run("partial refusal", func(t *testing.T) {
		f := &fakeAPNs{gone: map[string]bool{"tok-part-refused": true}}
		env := newOutcomeTestEnv(t, f, false)
		env.registerAPNsDevice(t, "phone-ok", "tok-part-ok")
		env.registerAPNsDevice(t, "phone-gone", "tok-part-refused")

		res := env.notify(t, assistantwire.Notification{
			ID:         "ntf_partial",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Build notice",
			Body:       "One device is unregistered.",
			RelatedKey: "rk:partial-refusal",
		})
		if !res.OK || res.Devices == nil || *res.Devices != 2 {
			t.Fatalf("notify.request = %+v, want ok with 2 selected devices", res)
		}
		env.waitFinished(t, "rk:partial-refusal")

		row := env.queryOutcomeRow(t, "rk:partial-refusal")
		if row.Outcome != "accepted" || row.AcceptedCount != 1 || row.RefusedCount != 1 || row.UnknownCount != 0 {
			t.Fatalf("hub_push_sent row = %+v, want accepted (1/1/0)", row)
		}
		if !strings.Contains(row.LastError, "410") || strings.Contains(row.LastError, "tok-part-refused") {
			t.Fatalf("last_error = %q, want sanitized APNs 410 summary without token", row.LastError)
		}
		env.expectNoFailure(t)
	})

	t.Run("all refused reports zero acceptance to manager", func(t *testing.T) {
		f := &fakeAPNs{gone: map[string]bool{"tok-dead-1": true, "tok-dead-2": true}}
		env := newOutcomeTestEnv(t, f, false)
		env.registerAPNsDevice(t, "phone-1", "tok-dead-1")
		env.registerAPNsDevice(t, "phone-2", "tok-dead-2")

		res := env.notify(t, assistantwire.Notification{
			ID:         "ntf_all_refused",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Urgent notice",
			Body:       "Every token is gone.",
			RelatedKey: "rk:all-refused",
		})
		if !res.OK || res.Devices == nil || *res.Devices != 2 {
			t.Fatalf("notify.request = %+v, want immediate ok with 2 selected devices", res)
		}
		env.waitFinished(t, "rk:all-refused")

		row := env.queryOutcomeRow(t, "rk:all-refused")
		if row.Outcome != "refused" || row.AcceptedCount != 0 || row.RefusedCount != 2 || row.UnknownCount != 0 {
			t.Fatalf("hub_push_sent row = %+v, want refused (0/2/0)", row)
		}
		if !strings.Contains(row.LastError, "410") {
			t.Fatalf("last_error = %q, want APNs 410 summary", row.LastError)
		}

		ev := env.waitFailure(t)
		if string(ev.PushID) != row.PushID || ev.NotificationID != "ntf_all_refused" || ev.RelatedKey != "rk:all-refused" || ev.Outcome != assistantwire.PushDeliveryOutcomeRefused {
			t.Fatalf("push.delivery_failed = %+v, want push_id=%s notification_id=ntf_all_refused related_key=rk:all-refused outcome=refused", ev, row.PushID)
		}
		if ev.RefusedCount != 2 || ev.UnknownCount != 0 || !strings.Contains(ev.Reason, "410") {
			t.Fatalf("push.delivery_failed detail = %+v, want 2 refused and APNs 410 reason", ev)
		}
	})

	t.Run("all network error unknown sanitizes token and reports to manager", func(t *testing.T) {
		const secretToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		env := newOutcomeTestEnv(t, nil, true)
		env.registerAPNsDevice(t, "phone-timeout", secretToken)

		res := env.notify(t, assistantwire.Notification{
			ID:         "ntf_timeout",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Timeout test",
			Body:       "APNs timed out.",
			RelatedKey: "rk:all-timeout",
		})
		if !res.OK || res.Devices == nil || *res.Devices != 1 {
			t.Fatalf("notify.request = %+v, want ok with 1 selected device", res)
		}
		env.waitFinished(t, "rk:all-timeout")

		row := env.queryOutcomeRow(t, "rk:all-timeout")
		if row.Outcome != "unknown" || row.AcceptedCount != 0 || row.RefusedCount != 0 || row.UnknownCount != 1 {
			t.Fatalf("hub_push_sent row = %+v, want unknown (0/0/1)", row)
		}
		if row.LastError == "" || strings.Contains(row.LastError, secretToken) || strings.Contains(row.LastError, "http://") || strings.Contains(row.LastError, "https://") {
			t.Fatalf("last_error = %q, want non-empty sanitized timeout without token or URL", row.LastError)
		}

		ev := env.waitFailure(t)
		if string(ev.PushID) != row.PushID || ev.NotificationID != "ntf_timeout" || ev.RelatedKey != "rk:all-timeout" || ev.Outcome != assistantwire.PushDeliveryOutcomeUnknown {
			t.Fatalf("push.delivery_failed = %+v, want push_id=%s outcome=unknown", ev, row.PushID)
		}
		if ev.UnknownCount != 1 || ev.Reason == "" || strings.Contains(ev.Reason, secretToken) || strings.Contains(ev.Reason, "http://") {
			t.Fatalf("push.delivery_failed reason = %+v, want sanitized timeout", ev)
		}
	})

	t.Run("relay all refused writes outcome and reports to manager", func(t *testing.T) {
		env := newOutcomeTestEnv(t, nil, false)
		f := &relayAPNs{gone: true}
		rs, err := relay.New(relay.Config{Topics: []string{"app.example"}}, f, bytes.Repeat([]byte{7}, 32), t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		var reqCount sync.Mutex
		nReqs := 0
		relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/relay/v1/push" {
				reqCount.Lock()
				nReqs++
				second := nReqs == 2
				reqCount.Unlock()
				if second {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"error":"forbidden","reason":"BadCertificate"}`)
					return
				}
			}
			rs.Handler().ServeHTTP(w, r)
		}))
		t.Cleanup(relaySrv.Close)

		registerRelayed := func(id, tok string) {
			resp, err := relaySrv.Client().Post(relaySrv.URL+"/relay/v1/register", "application/json",
				strings.NewReader(`{"apns_token":"`+tok+`","env":"production","topic":"app.example"}`))
			if err != nil {
				t.Fatal(err)
			}
			var reg struct{ Grant string }
			_ = json.NewDecoder(resp.Body).Decode(&reg)
			resp.Body.Close()
			priv, err := ecdh.P256().GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			pub := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
			if err := register(env.h.push, push.Device{
				DeviceID:   id,
				Name:       id,
				APNSToken:  tok,
				Topic:      "app.example",
				RelayURL:   relaySrv.URL + "/relay",
				RelayGrant: reg.Grant,
				PushKey:    pub,
			}); err != nil {
				t.Fatal(err)
			}
			if err := setPrefs(env.h.push, id, push.NotifyPrefs{Input: true, Done: push.DoneAlways}); err != nil {
				t.Fatal(err)
			}
		}
		registerRelayed("relay-1", "a1b2c3d4e5f60718a1b2c3d4e5f60718")
		registerRelayed("relay-2", "b1b2c3d4e5f60718b1b2c3d4e5f60718")

		res := env.notify(t, assistantwire.Notification{
			ID:         "ntf_relay_refused",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Relay alert",
			Body:       "Both relay devices refused.",
			RelatedKey: "rk:relay-refused",
		})
		if !res.OK || res.Devices == nil || *res.Devices != 2 {
			t.Fatalf("notify.request = %+v, want ok with 2 selected devices", res)
		}
		env.waitFinished(t, "rk:relay-refused")

		row := env.queryOutcomeRow(t, "rk:relay-refused")
		if row.Outcome != "refused" || row.AcceptedCount != 0 || row.RefusedCount != 2 || row.UnknownCount != 0 || row.LastError == "" {
			t.Fatalf("hub_push_sent row = %+v, want refused (0/2/0) with last_error", row)
		}
		ev := env.waitFailure(t)
		if string(ev.PushID) != row.PushID || ev.NotificationID != "ntf_relay_refused" || ev.RelatedKey != "rk:relay-refused" || ev.Outcome != assistantwire.PushDeliveryOutcomeRefused || ev.RefusedCount != 2 {
			t.Fatalf("push.delivery_failed = %+v, want refused (2)", ev)
		}
	})
}

func TestPushDeliveryFailedSuppressedByLiveWSOrWebPush(t *testing.T) {
	t.Run("live ws_notify suppresses failure event", func(t *testing.T) {
		f := &fakeAPNs{gone: map[string]bool{"tok-ws-gone": true}}
		env := newOutcomeTestEnv(t, f, false)
		env.registerAPNsDevice(t, "phone-gone", "tok-ws-gone")

		wsClient := &client{device: "android-live", out: make(chan []byte, 16)}
		env.h.mu.Lock()
		env.h.clients[wsClient] = struct{}{}
		env.h.mu.Unlock()
		env.h.onClientMessage(context.Background(), wsClient, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
		<-wsClient.out // client_hello_ack

		env.notify(t, assistantwire.Notification{
			ID:         "ntf_live_ws",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Live WS delivered",
			Body:       "APNs failed, WS took it.",
			RelatedKey: "rk:live-ws",
		})
		env.waitFinished(t, "rk:live-ws")

		row := env.queryOutcomeRow(t, "rk:live-ws")
		if row.Outcome != "refused" || row.RefusedCount != 1 {
			t.Fatalf("hub_push_sent row = %+v, want APNs outcome recorded as refused", row)
		}
		env.expectNoFailure(t)
	})

	t.Run("web push suppresses failure event", func(t *testing.T) {
		f := &fakeAPNs{gone: map[string]bool{"tok-web-gone": true}}
		env := newOutcomeTestEnv(t, f, false)
		env.registerAPNsDevice(t, "phone-gone", "tok-web-gone")

		wpSrv := newFakePushService(t)
		w := env.h.push.WebPusher()
		w.SetHTTPClient(wpSrv.srv.Client())
		host, _ := url.Parse(wpSrv.srv.URL)
		w.SetEndpointChecker(func(raw string) (string, error) {
			if u, err := url.Parse(raw); err == nil && u.Host == host.Host {
				return u.Hostname(), nil
			}
			return webpush.CheckEndpoint(raw)
		})
		w.SetRetryWaits(nil)
		b := wpSrv.browser(t, "/push/browser-1")
		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Subscribe(push.Subscription{
			Device:   "browser-1",
			Endpoint: b.Sub.Endpoint,
			P256DH:   b.Sub.P256DH,
			Auth:     b.Sub.Auth,
			Key:      keys.Public,
			Locale:   "en",
			Browser:  "Test Browser",
		}); err != nil {
			t.Fatal(err)
		}

		env.notify(t, assistantwire.Notification{
			ID:         "ntf_web_push",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Web Push delivered",
			Body:       "APNs failed, Web Push took it.",
			RelatedKey: "rk:web-push",
		})
		wpSrv.next(t)
		env.waitFinished(t, "rk:web-push")

		row := env.queryOutcomeRow(t, "rk:web-push")
		if row.Outcome != "refused" || row.RefusedCount != 1 {
			t.Fatalf("hub_push_sent row = %+v, want APNs outcome recorded as refused", row)
		}
		env.expectNoFailure(t)
	})

	t.Run("offline notify ring does not suppress failure event", func(t *testing.T) {
		f := &fakeAPNs{gone: map[string]bool{"tok-ring-gone": true}}
		env := newOutcomeTestEnv(t, f, false)
		env.registerAPNsDevice(t, "phone-gone", "tok-ring-gone")

		// Connect an Android/WS device once so ringNotify knows it, then disconnect it so it is offline (kept only).
		wsClient := &client{device: "android-offline", out: make(chan []byte, 16)}
		env.h.mu.Lock()
		env.h.clients[wsClient] = struct{}{}
		env.h.mu.Unlock()
		env.h.onClientMessage(context.Background(), wsClient, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
		<-wsClient.out
		env.h.mu.Lock()
		delete(env.h.clients, wsClient)
		env.h.mu.Unlock()

		res := env.notify(t, assistantwire.Notification{
			ID:         "ntf_ring_only",
			Kind:       assistantwire.NotifyPush,
			Level:      "P0", // push grading is on by default (#22529): an unleveled push is P1 and held
			Title:      "Offline ring only",
			Body:       "APNs refused, WS offline.",
			RelatedKey: "rk:ring-only",
		})
		if res.Kept != 1 {
			t.Fatalf("notify.request kept = %d, want 1 offline WS device in ring", res.Kept)
		}
		env.waitFinished(t, "rk:ring-only")

		ev := env.waitFailure(t)
		if ev.NotificationID != "ntf_ring_only" || ev.RelatedKey != "rk:ring-only" || ev.Outcome != assistantwire.PushDeliveryOutcomeRefused {
			t.Fatalf("push.delivery_failed = %+v, want refused event despite offline ring", ev)
		}
	})
}

// ownerAskedPushHub is the stack the notify_user delivery outcome tests run on: the hub over the bus with its Postgres,
// a pusher whose APNs refuses token as gone (410) for device, and the assistant's node with session as the main
// conversation, where the owner asked for the notice in their own words (ownerAskedNotice).
func ownerAskedPushHub(t *testing.T, device, token, session string) (*Hub, *httptest.Server, *db.DB, *assistantNode) {
	t.Helper()
	h, srv, hubDB := newBusHub(t)
	store := managerDB(t, h)
	ctx := context.Background()
	keys := []string{"assistant", "assistant.tasks", "assistant.routines", "assistant.followups", "assistant.runs", "assistant.notifications"}
	clear := func() {
		for _, k := range keys {
			_ = store.PutSetting(context.Background(), k, nil)
		}
	}
	clear()
	t.Cleanup(clear)

	f := &fakeAPNs{gone: map[string]bool{token: true}}
	testPush(h, withStore(hubDB), withAPNs(apnsKeyFor(t, f)), quickRetries)
	if err := register(h.push, push.Device{DeviceID: device, Name: device, APNSToken: token, Topic: "app.example"}); err != nil {
		t.Fatal(err)
	}
	if err := setPrefs(h.push, device, push.NotifyPrefs{Input: true, Done: push.DoneAlways}); err != nil {
		t.Fatal(err)
	}

	n := newAssistantNode(t, h)
	n.m.info.Home = "/home/me"
	n.items = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: ownerAskedNotice, TS: time.Now().UTC()}}
	editSessions(n.m, func([]proto.Session) []proto.Session {
		return []proto.Session{{SessionID: session, Cwd: convDir, Title: "Main", UpdatedAt: time.Now().UTC()}}
	})
	n.known[session] = true
	if err := store.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "server", Main: session, Zone: zoneNamed("UTC")}); err != nil {
		t.Fatal(err)
	}
	dialAssistant(t, h, srv.URL, false)
	return h, srv, hubDB, n
}

// End-to-end test over the real Hub + Bus + Assistant Manager + Postgres stack: notify_user returns immediately with
// unchanged copy, APNs refuses the only device, the hub writes outcome=refused on hub_push_sent and sends
// push.delivery_failed over the bus, and the manager marks the notification record delivery_failed=true.
func TestNotifyUserZeroAcceptanceEndToEndOverBus(t *testing.T) {
	h, srv, hubDB, n := ownerAskedPushHub(t, "phone-e2e", "tok-e2e-gone", "main-e2e")
	ctx := context.Background()

	relatedKey := "e2e:zero-accept:" + t.Name()
	rawArgs, _ := json.Marshal(map[string]string{"title": "E2E zero accept", "body": "Only device is gone.", "related_key": relatedKey, "owner_quote": ownerAskedNotice})
	params, _ := json.Marshal(map[string]any{"name": "notify_user", "args": json.RawMessage(rawArgs), "session_id": "main-e2e", "assistant": true})
	res, err := nodeAsks(ctx, n.m, "mcp.call", params)
	if err != nil {
		t.Fatal(err)
	}
	toolRes := res.(proto.ToolResult)
	if toolRes.IsError {
		t.Fatalf("notify_user error: %+v", toolRes)
	}
	gotText := textOf(toolRes)
	wantAnyLang := []string{
		i18n.T("en", "assistant-notify.sent_notice", i18n.Args{"count": 1}),
		i18n.T("zh-Hans", "assistant-notify.sent_notice", i18n.Args{"count": 1}),
		i18n.T("ja", "assistant-notify.sent_notice", i18n.Args{"count": 1}),
	}
	matchedCopy := false
	for _, w := range wantAnyLang {
		if gotText == w {
			matchedCopy = true
			break
		}
	}
	if !matchedCopy {
		t.Fatalf("notify_user text = %q, want unchanged sent copy in one of %q", gotText, wantAnyLang)
	}

	waitPushes(t, h)
	waitOutcomeSaved(t, hubDB, relatedKey)

	rows, err := hubDB.PushSentAfter(ctx, time.Now().Add(-time.Hour), 200)
	if err != nil {
		t.Fatal(err)
	}
	var pushRow *db.PushSent
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].RelatedKey == relatedKey {
			pushRow = &rows[i]
			break
		}
	}
	if pushRow == nil || pushRow.Outcome != db.PushOutcomeRefused || pushRow.AcceptedCount != 0 || pushRow.RefusedCount != 1 || pushRow.UnknownCount != 0 {
		t.Fatalf("hub_push_sent row for %q = %+v, want refused (0/1/0)", relatedKey, pushRow)
	}

	// Poll GET /api/v1/assistant/notifications until the manager processes push.delivery_failed.
	var found *assistantwire.NotificationRecord
	eventually(t, 10*time.Second, "manager notification marked delivery_failed", func() bool {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/assistant/notifications", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var list assistantwire.NotificationsResponse
		if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
			return false
		}
		for i := range list.Notifications {
			it := list.Notifications[i]
			if it.Title == "E2E zero accept" && it.DeliveryFailed && it.DeliveryFollowupSent {
				found = &it
				return true
			}
		}
		return false
	})
	if found == nil || string(found.PushID) != pushRow.ID || found.DeliveryOutcome != assistantwire.PushDeliveryOutcomeRefused || !strings.Contains(found.DeliveryReason, "410") || !found.DeliveryFollowupSent {
		t.Fatalf("notification record = %+v, want push_id=%s delivery_failed=true delivery_followup_sent=true outcome=refused reason containing 410", found, pushRow.ID)
	}

	// Verify the manager woke the originating conversation once via assistant.send.
	eventually(t, 5*time.Second, "originating conversation woken once on zero acceptance", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return len(n.sends) == 1
	})
	n.mu.Lock()
	wakeText, _ := n.sends[0]["text"].(string)
	wakeSession, _ := n.sends[0]["session_id"].(string)
	n.mu.Unlock()
	if wakeSession != "main-e2e" || !strings.Contains(wakeText, "E2E zero accept") || !strings.Contains(wakeText, "410") {
		t.Fatalf("follow-up wake = (session=%q, text=%q), want main-e2e mentioning title and 410", wakeSession, wakeText)
	}
}

// End-to-end check over Hub + Bus + Assistant: when APNs accepts OR a live WebSocket client receives the push,
// no push.delivery_failed event fires and the originating conversation is NOT woken.
func TestNotifyUserAcceptedOrLiveWSDoesNotFollowUpEndToEnd(t *testing.T) {
	h, srv, hubDB, n := ownerAskedPushHub(t, "phone-live", "tok-e2e-ws-gone", "main-ws")
	ctx := context.Background()

	// Connect a live WebSocket client taking ws_notify events so even though APNs returns 410,
	// a device still received the push over WebSocket and no follow-up wake should happen.
	app := dialTestApp(t, h, srv)
	app.wait(t, "client_hello_ack", func(m map[string]any) bool { return m["type"] == "client_hello_ack" })

	relatedKey := "e2e:live-ws:" + t.Name()
	rawArgs, _ := json.Marshal(map[string]string{"title": "Live WS delivered", "body": "Accepted over WS.", "related_key": relatedKey, "owner_quote": ownerAskedNotice})
	params, _ := json.Marshal(map[string]any{"name": "notify_user", "args": json.RawMessage(rawArgs), "session_id": "main-ws", "assistant": true})
	res, err := nodeAsks(ctx, n.m, "mcp.call", params)
	if err != nil {
		t.Fatal(err)
	}
	if r := res.(proto.ToolResult); r.IsError {
		t.Fatalf("notify_user error: %+v", r)
	}
	app.wait(t, "ws notify delivered", func(m map[string]any) bool {
		return m["type"] == "notify" && m["title"] == "Live WS delivered"
	})
	waitPushes(t, h)
	waitOutcomeSaved(t, hubDB, relatedKey)

	n.mu.Lock()
	sends := len(n.sends)
	n.mu.Unlock()
	if sends != 0 {
		t.Fatalf("live WS delivery triggered %d unexpected follow-up wakes, want 0", sends)
	}
}

// waitOutcomeSaved waits until the push about relatedKey has its transport outcome in hub_push_sent. Other tests of the
// package leave rows in the same database.
func waitOutcomeSaved(t *testing.T, store *db.DB, relatedKey string) {
	t.Helper()
	eventually(t, 5*time.Second, "hub_push_sent to hold the outcome of "+relatedKey, func() bool {
		rows, err := store.PushSentAfter(context.Background(), time.Now().Add(-time.Hour), 200)
		return err == nil && slices.ContainsFunc(rows, func(r db.PushSent) bool {
			return r.RelatedKey == relatedKey && r.Outcome != db.PushOutcomePending
		})
	})
}
