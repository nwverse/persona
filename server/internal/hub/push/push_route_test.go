package push

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/relayproto"
)

const refusedRelayURL = "https://relay.example/relay"

// A legacy registration without a topic or a relay still uses the hub's own APNs key.
func TestDirectHubRoutesDirect(t *testing.T) {
	h := newDesk(t)
	h.push.direct = &apns.Client{}
	h.push.register(Device{DeviceID: "mac"})
	if r, _ := h.push.RouteOfID("mac"); r.Route != "none" || r.Reason != "no_token" || h.push.PushReady() {
		t.Fatalf("no token %+v ready=%v", r, h.push.PushReady())
	}
	h.push.register(Device{DeviceID: "phone", APNSToken: "aa", RelayError: "403 topic not served"})
	if r, _ := h.push.RouteOfID("phone"); r.Route != "direct" || r.Reason != "" || !h.push.PushReady() {
		t.Fatalf("route %+v ready=%v", r, h.push.PushReady())
	}
}

func TestPushRoutesByTopic(t *testing.T) {
	direct := &apns.Client{Cfg: apns.Config{Topic: "custom.example"}}
	for _, tc := range []struct {
		name          string
		key           *apns.Client
		private, host bool
		topic, want   string
	}{
		{name: "direct only", key: direct, topic: "custom.example", want: RouteDirect},
		{name: "relay only", host: true, topic: "official.example", want: RouteRelay},
		{name: "direct preferred", key: direct, host: true, topic: "custom.example", want: RouteDirect},
		{name: "mixed topics", key: direct, host: true, topic: "official.example", want: RouteRelay},
		{name: "legacy direct", key: direct, want: RouteDirect},
		{name: "topicless relay", key: direct, host: true, want: RouteRelay},
		{name: "unmatched direct key", key: direct, topic: "official.example", want: RouteNone},
		{name: "private rejects relay", key: direct, private: true, host: true, topic: "official.example", want: RouteNone},
		{name: "private direct", key: direct, private: true, host: true, topic: "custom.example", want: RouteDirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Pusher{direct: tc.key, privateOnly: tc.private}
			d := Device{APNSToken: "aa", Topic: tc.topic}
			if tc.host {
				d.RelayURL, d.RelayGrant, d.PushKey = refusedRelayURL, "grant", "key"
			}
			requireEqual(t, p.routeOf(d).Route, tc.want, "device push route")
			requireEqual(t, p.Reachable(d), tc.want != RouteNone, "push reachability")
		})
	}
}

// The way is there but the relay would not take the last push: said, with its words, until a push goes again; a new
// registration (a new token) starts clean.
func TestRelayFailureIsShownUntilAPushGoes(t *testing.T) {
	h, f, _ := relayHub(t)
	h.push.retryWaits = nil
	f.resp = apns.Result{Status: 403, Reason: "InvalidProviderToken"}
	h.push.notifyDone("m1", "笔记本", "s1", "t", "x", nil)
	f.wait(t, 1)
	r := waitRoute(t, h.push, func(r Route) bool { return r.Reason == RouteFailed })
	if r.Route != "relay" || !strings.Contains(r.Detail, "InvalidProviderToken") || r.FailedAt == nil {
		t.Fatalf("after a refused push: %+v", r)
	}
	f.mu.Lock()
	f.resp = apns.Result{}
	f.mu.Unlock()
	h.push.notifyDone("m1", "笔记本", "s1", "t", "y", nil)
	f.wait(t, 2)
	waitRoute(t, h.push, func(r Route) bool { return r.Route == "relay" && r.Reason == "" })

	d, _ := h.push.DeviceByID("phone")
	h.push.pushed(d, errString("503 relay down"))
	if r, _ := h.push.RouteOfID("phone"); r.Reason != RouteFailed {
		t.Fatalf("expected recorded failure before re-register: %+v", r)
	}
	d.APNSToken = "b2c3d4e5f60718a9b2c3d4e5f60718a9"
	h.push.register(d)
	if r, _ := h.push.RouteOfID("phone"); r.Reason != "" {
		t.Fatalf("a new token kept the old failure: %+v", r)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func waitRoute(t *testing.T, p *Pusher, ok func(Route) bool) Route {
	t.Helper()
	var r Route
	eventually(t, 3*time.Second, "the phone's expected route", func() bool {
		r, _ = p.RouteOfID("phone")
		return ok(r)
	})
	return r
}

func TestPushedIgnoresStaleAndRemovedDeviceFailures(t *testing.T) {
	t.Run("stale failure after target change does not poison new registration", func(t *testing.T) {
		p := newPusher(nil, t.Logf)
		orig := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			APNSEnv:    "production",
			Topic:      "app.example",
			PushKey:    "key-1",
			RelayURL:   refusedRelayURL,
			RelayGrant: "grant-1",
		}
		if err := p.register(orig); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			name   string
			mutate func(*Device)
		}{
			{"token", func(d *Device) { d.APNSToken = "tok-2" }},
			{"relay_url", func(d *Device) { d.RelayURL = "https://relay-2.example/relay" }},
			{"push_key", func(d *Device) { d.PushKey = "key-2" }},
			{"topic", func(d *Device) { d.Topic = "app.example.v2" }},
			{"apns_env", func(d *Device) { d.APNSEnv = "sandbox" }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if err := p.register(orig); err != nil {
					t.Fatal(err)
				}
				p.pushed(orig, errString("stale failure"))
				if r, _ := p.RouteOfID(orig.DeviceID); r.Reason != RouteFailed {
					t.Fatalf("expected failure on original target: %+v", r)
				}
				updated := orig
				tc.mutate(&updated)
				if err := p.register(updated); err != nil {
					t.Fatal(err)
				}
				if r, _ := p.RouteOfID(orig.DeviceID); r.Reason != "" {
					t.Fatalf("changing %s kept prior failure: %+v", tc.name, r)
				}
				// A late in-flight failure for orig must not poison updated.
				p.pushed(orig, errString("late error for old target"))
				if r, _ := p.RouteOfID(orig.DeviceID); r.Reason != "" {
					t.Fatalf("late failure after %s change poisoned route: %+v", tc.name, r)
				}
				p.mu.Lock()
				_, leaked := p.failed[orig.DeviceID]
				p.mu.Unlock()
				if leaked {
					t.Fatalf("late failure after %s change recorded p.failed entry", tc.name)
				}
			})
		}
	})

	t.Run("late failure after sign-out does not leak p.failed entry", func(t *testing.T) {
		p := newPusher(nil, t.Logf)
		d := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			Credential: "cred-a",
			RelayURL:   refusedRelayURL,
			RelayGrant: "grant-1",
			PushKey:    "key-1",
		}
		if err := p.register(d); err != nil {
			t.Fatal(err)
		}
		p.SignedOut("cred-a")
		p.pushed(d, errString("late 503 after signout"))
		if left := bookkeepingOf(p, d.DeviceID); len(left) > 0 {
			t.Fatalf("late failure after sign-out left bookkeeping %v", left)
		}
	})

	t.Run("relay retry abort on registration change does not mark new route failed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"temporary outage"}`))
		}))
		defer srv.Close()

		p := newPusher(nil, t.Logf)
		orig := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			APNSEnv:    "production",
			Topic:      "app.example",
			PushKey:    "key-1",
			RelayURL:   srv.URL,
			RelayGrant: "grant-1",
		}
		if err := p.register(orig); err != nil {
			t.Fatal(err)
		}
		updated := orig
		updated.APNSToken = "tok-2"
		p.sleep = func(time.Duration) {
			if err := p.register(updated); err != nil {
				t.Errorf("re-register during retry sleep: %v", err)
			}
		}
		_, err := p.postRelayWithRetry(orig, relayproto.PushRequest{Type: "alert", Priority: "10"}, []time.Duration{time.Millisecond}, 0)
		if !errors.Is(err, errRegistrationChanged) {
			t.Fatalf("got err=%v, want errRegistrationChanged", err)
		}
		if r, _ := p.RouteOfID(orig.DeviceID); r.Route != RouteRelay || r.Reason != "" {
			t.Fatalf("relay retry abort poisoned new route: %+v", r)
		}
		p.mu.Lock()
		_, hasFailed := p.failed[orig.DeviceID]
		p.mu.Unlock()
		if hasFailed {
			t.Fatal("relay retry abort left p.failed entry for re-registered device")
		}
	})

	t.Run("grant renewal rejects topic change without poisoning new route", func(t *testing.T) {
		var p *Pusher
		orig := Device{
			DeviceID:   "phone",
			Name:       "iPhone",
			APNSToken:  "tok-1",
			APNSEnv:    "production",
			Topic:      "app.example",
			PushKey:    "key-1",
			RelayGrant: "grant-old",
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/push":
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"expired grant"}`))
			case "/v1/register":
				updated := orig
				updated.Topic = "app.example.v2"
				updated.RelayGrant = "grant-v2"
				if err := p.register(updated); err != nil {
					t.Errorf("re-register during grant renewal: %v", err)
				}
				_, _ = w.Write([]byte(`{"grant":"grant-renewed-for-old-topic"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		p = newPusher(nil, t.Logf)
		orig.RelayURL = srv.URL
		if err := p.register(orig); err != nil {
			t.Fatal(err)
		}
		_, err := p.postRelayWithRetry(orig, relayproto.PushRequest{Type: "alert", Priority: "10"}, nil, 0)
		if err == nil || !strings.Contains(err.Error(), "push registration changed during grant renewal") {
			t.Fatalf("got err=%v, want grant renewal registration-changed error", err)
		}
		cur, ok := p.DeviceByID(orig.DeviceID)
		if !ok || cur.Topic != "app.example.v2" || cur.RelayGrant != "grant-v2" {
			t.Fatalf("grant renewal clobbered updated registration: %+v", cur)
		}
		if r, _ := p.RouteOfID(orig.DeviceID); r.Route != RouteRelay || r.Reason != "" {
			t.Fatalf("stale grant renewal error poisoned new route: %+v", r)
		}
	})
}
