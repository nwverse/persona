package hub

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/pushcrypto"
	"github.com/nwverse/persona/server/internal/relay"
	"github.com/nwverse/persona/server/internal/relayproto"
)

// relayAPNs is APNs behind a real relay.Server.
type relayAPNs struct {
	mu   sync.Mutex
	got  []apns.Request
	gone bool
	resp apns.Result // any other answer (zero: 200)
}

func (f *relayAPNs) Send(_ context.Context, r apns.Request) (apns.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r)
	if f.gone {
		return apns.Result{Status: 410, Reason: "Unregistered"}, nil
	}
	if f.resp.Status != 0 {
		return f.resp, nil
	}
	return apns.Result{Status: 200}, nil
}

func (f *relayAPNs) wait(t *testing.T, n int) []apns.Request {
	t.Helper()
	var out []apns.Request
	waitUntil(t, fmt.Sprintf("want %d pushes at the relay's APNs", n), func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.got) >= n {
			out = append([]apns.Request(nil), f.got...)
			return true
		}
		return false
	})
	return out
}

func openSealed(t *testing.T, priv *ecdh.PrivateKey, sealed []byte) map[string]any {
	t.Helper()
	plain, err := pushcrypto.Open(priv, sealed)
	requireNoError(t, err)
	var p map[string]any
	_ = json.Unmarshal(plain, &p)
	return p
}

// relayHub: a hub without apns.json and a phone registered with a relay (as the app does: its grant, its key).
func relayHub(t *testing.T) (*Hub, *relayAPNs, *ecdh.PrivateKey) {
	t.Helper()
	return relayHubVia(t, nil)
}

// relayHubVia is relayHub with the relay's handler behind front (nil: none).
func relayHubVia(t *testing.T, front func(http.Handler) http.Handler, wiring ...func(*push.Config)) (*Hub, *relayAPNs, *ecdh.PrivateKey) {
	t.Helper()
	h := newTestHub(t)
	f := &relayAPNs{}
	rs, err := relay.New(relay.Config{Topics: []string{"app.example"}}, f, bytes.Repeat([]byte{3}, 32), t.Logf)
	requireNoError(t, err)
	var handler http.Handler = rs.Handler()
	if front != nil {
		handler = front(handler)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	resp, err := srv.Client().Post(srv.URL+"/relay/v1/register", "application/json",
		strings.NewReader(`{"apns_token":"a1b2c3d4e5f60718a1b2c3d4e5f60718","env":"sandbox","topic":"app.example"}`))
	requireNoError(t, err)
	var reg struct{ Grant string }
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	register(h.push, push.Device{DeviceID: "phone", Name: "phone", Kind: "iphone", APNSToken: "a1b2c3d4e5f60718a1b2c3d4e5f60718", APNSEnv: "sandbox",
		Topic: "app.example", PushKey: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), RelayURL: srv.URL + "/relay/", RelayGrant: reg.Grant})
	return h, f, priv
}

// opened is what the phone's notification service extension sees after decrypting.
func opened(t *testing.T, priv *ecdh.PrivateKey, r apns.Request) map[string]any {
	t.Helper()
	var env map[string]any
	requireNoError(t, json.Unmarshal(r.Body, &env))
	sealed, _ := base64.StdEncoding.DecodeString(env["e"].(string))
	return openSealed(t, priv, sealed)
}

func TestRelayLiveActivity(t *testing.T) {
	h, f, _ := relayHub(t)
	h.store = newFleetStartStore() // transport fixture still needs a committed start budget
	h.live.update("phone", func(v *db.LiveActivity) { v.PushToStartToken = "abcdef0123456789abcdef0123456789" })
	h.live.flush(FleetState{Phase: "working", Working: 1, Items: []FleetItem{{ID: "m/a", Title: "api", Kind: "working"}}}, false, false)
	r := f.wait(t, 1)[0]
	requireEqual(t, r.PushType == "liveactivity" && r.Token == "abcdef0123456789abcdef0123456789" && bytes.Contains(r.Body, []byte(`"event":"start"`)), true, "live activity")
}

// deviceRows records the device rows the pusher writes (the rest of Store is unused).
type deviceRows struct {
	sharedStore
	mu      sync.Mutex
	rows    map[string]db.Device
	deletes int
}

func (s *deviceRows) UpsertDevice(_ context.Context, d db.Device) error {
	s.mu.Lock()
	s.rows[d.DeviceID] = d
	s.mu.Unlock()
	return nil
}

func (s *deviceRows) SetDevicePrefs(_ context.Context, id, _ string, prefs json.RawMessage) error {
	s.mu.Lock()
	d := s.rows[id]
	d.DeviceID, d.Prefs = id, prefs
	s.rows[id] = d
	s.mu.Unlock()
	return nil
}

func (s *deviceRows) DeleteDevice(_ context.Context, id string) error {
	s.mu.Lock()
	delete(s.rows, id)
	s.deletes++
	s.mu.Unlock()
	return nil
}

func (s *deviceRows) row(id string) (db.Device, bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.rows[id]
	return d, ok, s.deletes
}

// flakyRelay stands in front of the relay and fails the first pushes as told: 0 drops the connection unanswered (what a
// TLS handshake or connection that timed out comes to), any other value answers with that status. Later pushes go
// through to the relay.
type flakyRelay struct {
	fail []int

	mu    sync.Mutex
	tries int
	logs  []string
}

func (f *flakyRelay) front(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/push") {
			next.ServeHTTP(w, r)
			return
		}
		f.mu.Lock()
		f.tries++
		n := f.tries
		f.mu.Unlock()
		if n > len(f.fail) {
			next.ServeHTTP(w, r)
			return
		}
		if code := f.fail[n-1]; code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"failed on purpose"}`))
			return
		}
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	})
}

// hub makes the relay hub behind f, with short waits between tries.
func (f *flakyRelay) hub(t *testing.T) (*Hub, *relayAPNs, *ecdh.PrivateKey) {
	t.Helper()
	return relayHubVia(t, f.front, quickRetries)
}

func (f *flakyRelay) seen() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tries, append([]string(nil), f.logs...)
}

// waitLog waits for a pusher log line that contains want and returns the log so far.
func (f *flakyRelay) waitLog(t *testing.T, want string) []string {
	t.Helper()
	var got []string
	waitUntil(t, fmt.Sprintf("no log line with %q", want), func() bool {
		_, logs := f.seen()
		got = logs
		return strings.Contains(strings.Join(logs, "\n"), want)
	})
	return got
}

func TestRelayTriesALiveActivityAgainWhenTheRelayIsBusy(t *testing.T) {
	fr := &flakyRelay{fail: []int{http.StatusServiceUnavailable}}
	h, f, _ := fr.hub(t)
	h.store = newFleetStartStore() // push-to-start requires durable authorization, even in a transport test
	h.live.update("phone", func(v *db.LiveActivity) { v.PushToStartToken = "abcdef0123456789abcdef0123456789" })
	h.live.flush(FleetState{Phase: "working", Working: 1, Items: []FleetItem{{ID: "m/a", Title: "api", Kind: "working"}}}, false, false)
	requireEqual(t, f.wait(t, 1)[0].PushType, "liveactivity", "push type")
	tries, _ := fr.seen()
	requireEqual(t, tries, 2, "tries")
}

type relayFCM struct {
	mu   sync.Mutex
	got  []relay.FCMRequest
	gone bool
}

func (f *relayFCM) Send(_ context.Context, r relay.FCMRequest) (relay.FCMResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r)
	if f.gone {
		return relay.FCMResult{Status: http.StatusNotFound, ErrorCode: "UNREGISTERED"}, nil
	}
	return relay.FCMResult{Status: http.StatusOK}, nil
}

func TestAndroidFCMAndUnifiedPushLifecycle(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	requireNoError(t, err)
	pubB64 := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
	h := newTestHub(t)
	testPush(h, quickRetries)
	disablePushGradingForTest(t, h.push)
	mux := h.routes()

	t.Run("fcm_relay_renewal_kind_and_410", func(t *testing.T) {
		fcm := &relayFCM{}
		rs, err := relay.New(relay.Config{Topics: []string{"com.example.persona"}}, &relayAPNs{}, bytes.Repeat([]byte{4}, 32), t.Logf)
		requireNoError(t, err)
		rs.SetFCM(fcm)
		srv := httptest.NewServer(rs.Handler())
		t.Cleanup(srv.Close)
		tok := "fcm_android_token_0123456789abcdef_XYZ"
		body, _ := json.Marshal(map[string]any{"device_id": "android-fcm", "name": "Pixel", "kind": "android", "push_service": relayproto.ServiceFCM, "push_token": tok, "topic": "com.example.persona", "relay_url": srv.URL + "/relay", "relay_grant": "c3RhbGU", "push_key": pubB64, "features": []string{"withdraw"}})
		code, out := call(t, mux, "POST", "/api/v1/devices", h.cfg.Token, string(body))
		requireEqual(t, code == http.StatusOK && out["push"].(map[string]any)["route"] == "relay" && h.push.PushReady(), true, "register fcm")
		// Stale grant -> 401 -> hub renews FCM grant via /v1/register and delivers sealed payloads with explicit kind.
		h.notifyDone("", "done", "m1", "box", "s1", "Done", "finished", push.Wants{Took: time.Hour, Long: time.Minute})
		waitPushes(t, h)
		h.notifyDone("", "assistant", "m1", "box", "s2", "Asst", "alert", push.Wants{})
		h.notifyReplyKeyed("", "m1", "box", "s3", "Reply", "replied", "k-reply")
		waitPushes(t, h)
		d, ok := h.push.DeviceByID("android-fcm")
		requireEqual(t, ok && d.RelayGrant != "c3RhbGU" && d.RelayGrant != "", true, "fcm grant renewed")
		fcm.mu.Lock()
		got := append([]relay.FCMRequest(nil), fcm.got...)
		fcm.mu.Unlock()
		requireEqual(t, len(got), 3, "fcm deliveries")
		kinds := map[string]bool{}
		for _, r := range got {
			requireEqual(t, r.Token, tok, "fcm token")
			sealed, err := base64.StdEncoding.DecodeString(r.Data["e"])
			requireNoError(t, err)
			p := openSealed(t, priv, sealed)
			requireEqual(t, p["aps"].(map[string]any)["category"] == "SESSION_DONE" && p["iat"] != nil, true, "sealed payload")
			kinds[fmt.Sprint(p["kind"])] = true
		}
		requireEqual(t, kinds["done"] && kinds["assistant"] && kinds["reply"], true, "explicit kinds")
		fcm.mu.Lock()
		fcm.gone = true
		fcm.mu.Unlock()
		h.push.Send(map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "Gone", "body": "x"}}}, "", nil)
		waitPushes(t, h)
		eventually(t, time.Second, "410 to remove the fcm device", func() bool { _, kept := h.push.DeviceByID("android-fcm"); return !kept })
	})
	t.Run("unifiedpush_registers", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{"device_id": "android-up", "name": "Graphene", "kind": "android", "push_service": relayproto.ServiceUnifiedPush, "push_endpoint": "https://push.example.com/up_1", "push_key": pubB64})
		code, out := call(t, mux, "POST", "/api/v1/devices", h.cfg.Token, string(body))
		requireEqual(t, code == http.StatusOK && out["push"].(map[string]any)["route"] == "direct", true, "register up")
	})
}
