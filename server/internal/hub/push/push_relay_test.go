package push

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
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

func attachDirectAPNs(t *testing.T, h *desk, topic string, handler http.Handler) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireNoError(t, err)
	h.push.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: topic}, key)
	h.push.direct.Base = srv.URL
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
func relayHub(t *testing.T) (*desk, *relayAPNs, *ecdh.PrivateKey) {
	t.Helper()
	return relayHubVia(t, nil)
}

// relayHubVia is relayHub with the relay's handler behind front (nil: none).
func relayHubVia(t *testing.T, front func(http.Handler) http.Handler) (*desk, *relayAPNs, *ecdh.PrivateKey) {
	t.Helper()
	h := newDesk(t)
	requireEqual(t, h.push.direct == nil, true, "test hub has an APNs key")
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
	h.push.register(Device{DeviceID: "phone", Name: "phone", Kind: "iphone", APNSToken: "a1b2c3d4e5f60718a1b2c3d4e5f60718", APNSEnv: "sandbox",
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

func TestRelayInteractionIsSealed(t *testing.T) {
	h, f, priv := relayHub(t)
	requireEqual(t, h.push.Ready(), true, "not ready with a relayed phone")
	ix := proto.Interaction{ID: "ix_secret", Kind: proto.IxPermission, MachineID: "m1", SessionID: "sess_secret", SessionTitle: "重构支付", Summary: "Bash: rm -rf build"}
	h.push.notifyInteraction(ix, "笔记本")
	r := f.wait(t, 1)[0]
	requireEqual(t, r.PushType == "alert" && r.Token == "a1b2c3d4e5f60718a1b2c3d4e5f60718" && r.Env == "sandbox", true, "request")
	// Ids with "_", which base64 never has: "s1" turned up by chance in the ciphertext about one run in five.
	for _, leak := range []string{"重构支付", "rm -rf", "笔记本", "ix_secret", "授权", "INTERACTION", "sess_secret"} {
		requireEqual(t, bytes.Contains(r.Body, []byte(leak)) || strings.Contains(r.CollapseID, leak), false, "relay leak "+leak)
	}
	requireEqual(t, r.CollapseID != "" && r.CollapseID != "ix_secret", true, "collapse id")
	p := opened(t, priv, r)
	aps := p["aps"].(map[string]any)
	alert := aps["alert"].(map[string]any)
	requireEqual(t, alert["body"] == "Bash: rm -rf build" && aps["category"] == "INTERACTION_PERMISSION" && p["interaction_id"] == "ix_secret" && p["session_id"] == "sess_secret", true, "opened")
	iat, _ := p["iat"].(float64)
	requireEqual(t, time.Since(time.Unix(int64(iat), 0)) <= time.Minute, true, "iat")
	requireEqual(t, p["hub_id"] == h.hubID() && !bytes.Contains(r.Body, []byte(h.hubID())), true, "hub_id sealed")
}

func TestRelayDoneAndWake(t *testing.T) {
	h, f, priv := relayHub(t)
	h.push.notifyDone("m1", "笔记本", "s1", "重构支付", "改好了", nil)
	h.push.WakeDevices("tool_call", map[string]bool{"phone": true})
	byType := map[string]apns.Request{}
	for _, r := range f.wait(t, 2) {
		byType[r.PushType] = r
	}
	requireEqual(t, opened(t, priv, byType["alert"])["aps"].(map[string]any)["alert"].(map[string]any)["body"], "改好了", "done")
	bg := byType["background"]
	requireEqual(t, bg.Priority == "5" && !bytes.Contains(bg.Body, []byte("tool_call")), true, "wake")
	p := opened(t, priv, bg)
	requireEqual(t, p["jarvis_wake"] == nil && p["persona_wake"] == "tool_call" && p["aps"].(map[string]any)["content-available"] == float64(1), true, "wake payload")
}

func TestRelayGoneForgetsDevice(t *testing.T) {
	h, f, _ := relayHub(t)
	f.gone = true
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	f.wait(t, 1)
	waitUntil(t, "device kept after the relay said its token is gone", func() bool {
		_, ok := h.push.DeviceByID("phone")
		return !ok
	})
}

// delayedPush holds every push that reaches next until release is closed; arrived gets one value per push held.
type delayedPush struct {
	arrived chan struct{}
	release chan struct{}
}

func newHeldPush() *delayedPush {
	return &delayedPush{arrived: make(chan struct{}, 8), release: make(chan struct{})}
}

func (hp *delayedPush) front(match string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, match) {
				hp.arrived <- struct{}{}
				<-hp.release
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (hp *delayedPush) waitArrived(t *testing.T) {
	t.Helper()
	select {
	case <-hp.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the push never reached APNs")
	}
}

// deviceRows records the device rows the pusher writes (the rest of Store is unused).
type deviceRows struct {
	Store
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

func capturePushLogs(p *Pusher) (*sync.Mutex, *[]string) {
	var mu sync.Mutex
	var logs []string
	p.logf = func(format string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(format, a...)); mu.Unlock() }
	return &mu, &logs
}

// lockDetailsOn: the default settings with one changed, to see they survive.
func lockDetailsOn() NotifyPrefs { p := defaultPrefs(); p.LockDetails = true; return p }

// waitGoneHandled waits until the pusher has acted on a gone answer: it logged that it kept the device, or the
// device is no longer there.
func waitGoneHandled(t *testing.T, p *Pusher, mu *sync.Mutex, logs *[]string) {
	t.Helper()
	waitUntil(t, "the gone answer was never handled", func() bool {
		if _, ok := p.DeviceByID("phone"); !ok {
			return true
		}
		mu.Lock()
		defer mu.Unlock()
		return strings.Contains(strings.Join(*logs, "\n"), "its old token is gone; kept")
	})
}

// assertKeptNewToken: the late gone for the old token left the device that registered newTok, in memory and in the
// store, with its settings.
func assertKeptNewToken(t *testing.T, p *Pusher, rows *deviceRows, newTok string) {
	t.Helper()
	d, ok := p.DeviceByID("phone")
	requireEqual(t, ok && d.APNSToken == newTok, true, "device kept with new token")
	requireEqual(t, DecodePrefs(d.Prefs).LockDetails, true, "settings kept")
	row, ok, deletes := rows.row("phone")
	requireEqual(t, ok && row.APNSToken == newTok && deletes == 0, true, "store row kept")
}

// A relay that says the old token is gone after the app registered a new one does not delete the new registration.
func TestRelayLateGoneKeepsReregisteredDevice(t *testing.T) {
	hp := newHeldPush()
	h, f, _ := relayHubVia(t, hp.front("/v1/push"))
	f.gone = true
	rows := &deviceRows{rows: map[string]db.Device{}}
	logMu, logs := capturePushLogs(h.push)
	h.push.store = rows
	requireNoError(t, h.push.setPrefs("phone", lockDetailsOn()))
	old, _ := h.push.DeviceByID("phone")
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	hp.waitArrived(t)
	renewed := old
	renewed.APNSToken, renewed.Prefs = "b2c3d4e5f60718a9b2c3d4e5f60718a9", nil
	h.push.register(renewed)
	close(hp.release)
	f.wait(t, 1)
	waitGoneHandled(t, h.push, logMu, logs)
	assertKeptNewToken(t, h.push, rows, renewed.APNSToken)
}

// The same with the hub's own APNs key: a 410 for the old token keeps a device that registered a new one.
func TestDirectLateGoneKeepsReregisteredDevice(t *testing.T) {
	h := newDesk(t)
	hp := newHeldPush()
	direct := &fakeAPNs{gone: map[string]bool{"oldtok": true}}
	attachDirectAPNs(t, h, "app.example", hp.front("/3/device/")(direct))
	rows := &deviceRows{rows: map[string]db.Device{}}
	logMu, logs := capturePushLogs(h.push)
	h.push.store = rows
	h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "oldtok", Topic: "app.example"})
	requireNoError(t, h.push.setPrefs("phone", lockDetailsOn()))
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	hp.waitArrived(t)
	h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "newtok", Topic: "app.example"})
	close(hp.release)
	requireEqual(t, direct.calls(t, 1)[0].Token, "oldtok", "pushed token")
	waitGoneHandled(t, h.push, logMu, logs)
	assertKeptNewToken(t, h.push, rows, "newtok")
	// A 410 for the token the device still has drops it, from the store too.
	direct.mu.Lock()
	direct.gone["newtok"] = true
	direct.mu.Unlock()
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	hp.waitArrived(t)
	waitUntil(t, "device kept after APNs said its current token is gone", func() bool {
		_, ok := h.push.DeviceByID("phone")
		return !ok
	})
	_, kept, _ := rows.row("phone")
	requireEqual(t, kept, false, "store row kept after APNs said current token is gone")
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

// hub makes the relay hub behind f, with short waits between tries and the pusher's log kept.
func (f *flakyRelay) hub(t *testing.T) (*desk, *relayAPNs, *ecdh.PrivateKey) {
	t.Helper()
	h, apns, priv := relayHubVia(t, f.front)
	h.push.retryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	h.push.logf = func(format string, a ...any) {
		f.mu.Lock()
		f.logs = append(f.logs, fmt.Sprintf(format, a...))
		f.mu.Unlock()
	}
	return h, apns, priv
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

// A dropped connection to the relay used to lose the push (#2150): it is tried again and arrives.
func TestRelayTriesAPushAgainAfterTheNetworkDroppedIt(t *testing.T) {
	fr := &flakyRelay{fail: []int{0, 0}}
	h, f, priv := fr.hub(t)
	h.push.notifyDone("m1", "笔记本", "s1", "重构支付", "改好了", nil)
	requireEqual(t, opened(t, priv, f.wait(t, 1)[0])["aps"].(map[string]any)["alert"].(map[string]any)["body"], "改好了", "body")
	fr.waitLog(t, "alert push went through on try 3")
	tries, _ := fr.seen()
	requireEqual(t, tries, 3, "tries")
}

// Every try failing, the push is given up after the waits, and the log says how many tries it had.
func TestRelayGivesUpAfterItsTries(t *testing.T) {
	fr := &flakyRelay{fail: []int{0, 0, 0}}
	h, f, _ := fr.hub(t)
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	fr.waitLog(t, "(3 tries)")
	f.mu.Lock()
	pushes := len(f.got)
	f.mu.Unlock()
	tries, _ := fr.seen()
	requireEqual(t, tries, 3, "tries")
	requireEqual(t, pushes, 0, "pushes")
}

// A refusal is the relay's answer: tried once, not again.
func TestRelayDoesNotTryARefusalAgain(t *testing.T) {
	fr := &flakyRelay{fail: []int{http.StatusBadRequest}}
	h, _, _ := fr.hub(t)
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	logs := fr.waitLog(t, "relay phone: 400")
	h.push.sends.Wait() // with its retries
	tries, _ := fr.seen()
	requireEqual(t, tries, 1, "tries")
	requireEqual(t, strings.Contains(strings.Join(logs, "\n"), "tries"), false, "unexpected retry log")
}

// APNs' permanent rejection behind the relay is tried once and logged with APNs' reason; its trouble that may pass is
// tried again. The relay used to answer both with 502, so a rejected push went to APNs three times.
func TestRelayDoesNotTryAnAPNsRejectionAgain(t *testing.T) {
	for _, c := range []struct {
		apns  apns.Result
		tries int
		log   string
	}{
		{apns.Result{Status: 400, Reason: "BadCollapseId"}, 1, "relay phone: 422 apns 400 BadCollapseId"},
		{apns.Result{Status: 503, Reason: "ServiceUnavailable"}, 3, "(3 tries)"},
	} {
		fr := &flakyRelay{}
		h, f, _ := fr.hub(t)
		f.mu.Lock()
		f.resp = c.apns
		f.mu.Unlock()
		h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
		fr.waitLog(t, c.log)
		h.push.sends.Wait() // with its retries
		f.mu.Lock()
		sent := len(f.got)
		f.mu.Unlock()
		if tries, logs := fr.seen(); tries != c.tries || sent != c.tries {
			t.Errorf("APNs %d: relay saw %d pushes, APNs %d, want %d; log %q", c.apns.Status, tries, sent, c.tries, logs)
		}
	}
}

// Without the phone's key there is nothing to seal to: no push, never one in the clear.
func TestRelayNeedsAKey(t *testing.T) {
	h, f, _ := relayHub(t)
	d, _ := h.push.DeviceByID("phone")
	d.PushKey = ""
	h.push.register(d)
	requireEqual(t, h.push.Ready(), false, "ready without a key")
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	d.PushKey = "bm90IGEga2V5" // garbage
	h.push.register(d)
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	h.push.sends.Wait()
	requireEqual(t, len(f.got), 0, "no pushes with bad key")
	r, _ := h.push.RouteOfID("phone")
	requireEqual(t, r.Route == RouteRelay && r.Reason == RouteFailed && strings.HasPrefix(r.Detail, "seal: "), true, "bad key route")
}

// A hub with its own key keeps pushing straight to APNs for that key's topic, even if the phone registered with a relay.
func TestDirectKeyWinsOverRelay(t *testing.T) {
	h, relayed, _ := relayHub(t)
	direct := &fakeAPNs{gone: map[string]bool{}}
	attachDirectAPNs(t, h, "app.example", direct)
	h.push.notifyDone("m1", "笔记本", "s1", "t", "改好了", nil)
	c := direct.calls(t, 1)
	requireEqual(t, c[0].Token == "a1b2c3d4e5f60718a1b2c3d4e5f60718" && c[0].Type == "alert", true, "direct push")
	requireEqual(t, strings.Contains(string(c[0].Body), `"hub_id":"`+h.hubID()+`"`), true, "hub_id in direct push")
	h.push.sends.Wait()
	requireEqual(t, len(relayed.got), 0, "must not also relay")
}

func TestDirectAndRelayDeliverByTopic(t *testing.T) {
	h, relayAPNs, priv := relayHub(t)
	p := h.push
	direct := &fakeAPNs{gone: map[string]bool{}}
	attachDirectAPNs(t, h, "custom.example", direct)
	custom := Device{DeviceID: "custom", APNSToken: "custom-token", Topic: "custom.example"}
	p.register(custom)
	phone, _ := p.DeviceByID("phone")
	requireEqual(t, p.routeOf(phone).Route, RouteRelay, "official phone route")
	requireEqual(t, p.routeOf(custom).Route, RouteDirect, "custom app route")
	mismatch := Device{DeviceID: "mismatch", APNSToken: "mismatch-token", Topic: "other.example"}
	p.register(mismatch)
	requireEqual(t, p.Reachable(mismatch), false, "unmatched topic without relay")
	p.notifyDone("m1", "Computer", "s1", "Task", "Finished", nil)
	p.sends.Wait()
	directCalls, relayCalls := direct.calls(t, 1), relayAPNs.wait(t, 1)
	requireEqual(t, len(directCalls), 1, "direct sends")
	requireEqual(t, directCalls[0].Token, custom.APNSToken, "direct APNs token")
	requireEqual(t, len(relayCalls), 1, "relay sends")
	requireEqual(t, opened(t, priv, relayCalls[0])["session_id"], "s1", "relay payload")
	p.privateOnly = true
	requireEqual(t, p.Reachable(phone), false, "relay in private network mode")
	requireEqual(t, p.Reachable(custom), true, "direct in private network mode")
}

func TestRegisterDropsABadRelayURL(t *testing.T) {
	p := newPusher(nil, t.Logf)
	for _, u := range []string{"ftp://x/relay", "relay", "https://x/relay?y=1", "http://relay.example/relay"} {
		p.register(Device{DeviceID: "d", RelayURL: u, RelayGrant: "g", PushKey: "k"})
		if d, _ := p.DeviceByID("d"); d.RelayURL != "" || d.RelayGrant != "" {
			t.Errorf("%q kept: %+v", u, d)
		}
	}
	for _, u := range []string{"https://relay.example/relay", "http://127.0.0.1:1234/relay", "http://localhost/relay"} {
		p.register(Device{DeviceID: "d", RelayURL: u, RelayGrant: "g", PushKey: "k"})
		if d, _ := p.DeviceByID("d"); d.RelayURL != u {
			t.Errorf("%q dropped", u)
		}
	}
}

// The relay's secret was replaced: the old grant gets 401, the hub registers the token again and the push goes out.
func TestRelayRenewsAStaleGrant(t *testing.T) {
	h, f, priv := relayHub(t)
	d, _ := h.push.DeviceByID("phone")
	d.RelayGrant = "c3RhbGU" // not this relay's
	h.push.register(d)
	h.push.notifyDone("m1", "笔记本", "s1", "t", "改好了", nil)
	requireEqual(t, opened(t, priv, f.wait(t, 1)[0])["aps"].(map[string]any)["alert"].(map[string]any)["body"], "改好了", "body")
	d2, _ := h.push.DeviceByID("phone")
	requireEqual(t, d2.RelayGrant != "c3RhbGU" && d2.RelayGrant != "", true, "grant renewed")
	h.push.register(d)
	d3, _ := h.push.DeviceByID("phone")
	requireEqual(t, d3.RelayGrant, d2.RelayGrant, "stale grant must not undo renewal")
	d.RelayGrant = "bmV3"
	h.push.register(d)
	d4, _ := h.push.DeviceByID("phone")
	requireEqual(t, d4.RelayGrant, "bmV3", "new grant accepted")
}

// A long question or command would not fit the relay's limit: the texts are shortened, the push still goes out.
func TestRelayShortensWhatDoesNotFit(t *testing.T) {
	h, f, priv := relayHub(t)
	long := strings.Repeat("很长的问题", 1200)
	h.push.notifyInteraction(proto.Interaction{ID: "ix", Kind: proto.IxQuestion, MachineID: "m1", SessionID: "s1", SessionTitle: "t",
		Questions: []proto.Question{{Question: long}}}, "笔记本")
	r := f.wait(t, 1)[0]
	p := opened(t, priv, r)
	body, _ := p["aps"].(map[string]any)["alert"].(map[string]any)["body"].(string)
	if !strings.HasPrefix(body, "很长的问题") || len(body) >= len(long) || p["interaction_id"] != "ix" {
		t.Fatalf("body %d bytes, %v", len(body), p["interaction_id"])
	}
	if len(r.Body) > 4096 {
		t.Fatalf("APNs payload %d bytes", len(r.Body))
	}
}

// TestManualRelayPush pushes through a running relay the way a hub without apns.json does, for the simulator's
// end-to-end check (scripts/test/relay_sim_e2e.sh). Opt-in: PERSONA_RELAY_URL, PERSONA_RELAY_GRANT, PERSONA_PUSH_KEY
// (the phone's public key); PERSONA_RELAY_KIND is "interaction" (default) or "done".
func TestManualRelayPush(t *testing.T) {
	url, grant, key := os.Getenv("PERSONA_RELAY_URL"), os.Getenv("PERSONA_RELAY_GRANT"), os.Getenv("PERSONA_PUSH_KEY")
	if url == "" || grant == "" || key == "" {
		t.Skip("set PERSONA_RELAY_URL, PERSONA_RELAY_GRANT and PERSONA_PUSH_KEY")
	}
	accepted := make(chan string, 4)
	p := newPusher(nil, func(f string, a ...any) {
		line := fmt.Sprintf(f, a...)
		t.Log(line)
		if strings.HasPrefix(line, "relay simulator") {
			accepted <- line
		}
	})
	p.register(Device{DeviceID: "sim", Name: "simulator", Kind: "iphone", PushKey: key, RelayURL: url, RelayGrant: grant})
	switch os.Getenv("PERSONA_RELAY_KIND") {
	case "done":
		p.notifyDone("m1", "笔记本", "s1", "重构支付模块", "改好了，测试全过", nil)
	default:
		p.notifyInteraction(proto.Interaction{ID: "ix_e2e", Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1",
			SessionTitle: "重构支付模块", Summary: "Bash: swift test"}, "笔记本")
	}
	select {
	case line := <-accepted:
		if !strings.Contains(line, "accepted") {
			t.Fatal(line)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("relay did not answer")
	}
}

func TestAndroidUnifiedPushRetrySealedPrivateAndGone(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	requireNoError(t, err)
	pubB64 := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
	h := newDesk(t)
	h.push.retryWaits = []time.Duration{time.Millisecond}
	h.push.allowLoopbackUnifiedPush = true
	var calls atomic.Int32
	var gotBody []byte
	var gotCT, gotTTL, gotUrgency, gotTopic string
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			gotCT, gotTTL, gotUrgency, gotTopic = r.Header.Get("Content-Type"), r.Header.Get("TTL"), r.Header.Get("Urgency"), r.Header.Get("Topic")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upSrv.Close)
	h.push.unifiedPush = upSrv.Client()
	requireNoError(t, h.push.register(Device{DeviceID: "android-up", Name: "Graphene", Kind: "android", PushService: relayproto.ServiceUnifiedPush, PushEndpoint: upSrv.URL + "/up_1", PushKey: pubB64}))
	route, _ := h.push.RouteOfID("android-up")
	requireEqual(t, route.Route, RouteDirect, "register up")
	d, _ := h.push.DeviceByID("android-up")
	h.push.privateOnly = true
	requireEqual(t, h.push.Reachable(d), false, "privateOnly blocks up")
	h.push.privateOnly = false
	h.push.Send(map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "Hi", "body": "Sealed"}}}, "card-up", nil)
	h.push.sends.Wait()
	requireEqual(t, calls.Load() == 2 && gotCT == "application/octet-stream" && gotTTL == "86400" && gotUrgency == "high" && gotTopic != "", true, "up retry and headers")
	requireEqual(t, openSealed(t, priv, gotBody)["iat"] != nil, true, "up iat")
	h.push.Send(map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "Gone", "body": "x"}}}, "", nil)
	h.push.sends.Wait()
	_, kept := h.push.DeviceByID("android-up")
	requireEqual(t, kept, false, "404 removes up device")
}
