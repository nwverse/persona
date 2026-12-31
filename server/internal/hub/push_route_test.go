//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/i18n"
)

const refusedRelayURL = "https://relay.example/relay"

// A phone whose relay registration failed says why when it registers, and the hub, which has no apns.json, answers
// that its pushes go nowhere and why (#5998): it used to send empty relay fields and nobody knew.
func TestDeviceRegistrationSaysWhichWay(t *testing.T) {
	h := newTestHub(t)
	mux := h.routes()
	register := func(body string) map[string]any {
		t.Helper()
		code, out := call(t, mux, "POST", "/api/v1/devices", h.cfg.Token, body)
		if code != 200 {
			t.Fatalf("register: %d %v", code, out)
		}
		push, _ := out["push"].(map[string]any)
		return push
	}
	got := register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","apns_env":"production","topic":"app.example",
		"relay_error":"403 topic not served"}`)
	if got["route"] != "none" || got["reason"] != "relay_failed" || got["detail"] != "403 topic not served" {
		t.Fatalf("relay refused: %v", got)
	}
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","topic":"app.example"}`)
	if got["route"] != "none" || got["reason"] != "no_token" {
		t.Fatalf("no token: %v", got)
	}
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","topic":"app.example"}`)
	if got["route"] != "none" || got["reason"] != "no_relay" {
		t.Fatalf("an app that names no relay: %v", got)
	}
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","topic":"app.example",
		"relay_url":"` + refusedRelayURL + `","relay_error":"403 topic not served"}`)
	detail, _ := got["detail"].(string)
	if got["route"] != "none" || got["reason"] != "relay_failed" ||
		!strings.Contains(detail, refusedRelayURL) || !strings.Contains(detail, "403 topic not served") {
		t.Fatalf("relay refused with its URL: %v", got)
	}
	if d, _ := h.push.DeviceByID("phone"); d.RelayURL != refusedRelayURL {
		t.Fatalf("kept relay URL %q, want %q", d.RelayURL, refusedRelayURL)
	}
	code, out := call(t, mux, "GET", "/api/v1/devices/push", h.cfg.Token, "")
	devices, _ := out["devices"].([]any)
	if code != 200 || len(devices) != 1 {
		t.Fatalf("push routes: %d %v", code, out)
	}
	device, _ := devices[0].(map[string]any)
	if _, ok := device["relay_url"]; ok {
		t.Fatalf("an additive public field beside push: %v", device)
	}
	listed, _ := device["push"].(map[string]any)
	if listed["route"] != "none" || listed["reason"] != "relay_failed" || listed["detail"] != detail {
		t.Fatalf("listed relay refusal: %v", listed)
	}
	// A grant wins over whatever error came with it, and the error is not kept.
	got = register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","topic":"app.example",
		"push_key":"pk","relay_url":"` + refusedRelayURL + `","relay_grant":"g","relay_error":"stale"}`)
	if got["route"] != "relay" || got["reason"] != nil {
		t.Fatalf("relayed: %v", got)
	}
	if d, _ := h.push.DeviceByID("phone"); d.RelayError != "" {
		t.Fatalf("kept %q beside a grant", d.RelayError)
	}
	// What a phone says is one bounded line.
	register(`{"device_id":"phone","name":"iPhone","kind":"iphone","apns_token":"aa","relay_error":"` + strings.Repeat("x\\n", 400) + `"}`)
	if d, _ := h.push.DeviceByID("phone"); len(d.RelayError) > push.RelayErrorMaxLen+len("…") || strings.Contains(d.RelayError, "\n") {
		t.Fatalf("relay error %d bytes: %q", len(d.RelayError), d.RelayError)
	}
}

// Settings › Devices: each credential's row shows the way of the device it registered last.
func TestRoutesByCredential(t *testing.T) {
	h := newTestHub(t)
	register(h.push, push.Device{DeviceID: "old", APNSToken: "aa", Credential: "dev_phone"})
	time.Sleep(2 * time.Millisecond)
	register(h.push, push.Device{DeviceID: "new", APNSToken: "bb", Credential: "dev_phone", RelayError: "301 https://relay.example/"})
	register(h.push, push.Device{DeviceID: "paired", APNSToken: "cc"}) // the pairing token: no row in Settings › Devices
	got := h.push.RoutesByCredential()
	if len(got) != 1 || got["dev_phone"].Reason != push.ReasonRelayFail || got["dev_phone"].Detail != "301 https://relay.example/" {
		t.Fatalf("routes %+v", got)
	}
	code, out := call(t, h.routes(), "GET", "/api/v1/auth/tokens", h.cfg.Token, "")
	if push, _ := out["push"].(map[string]any); code != 200 || push["dev_phone"] == nil {
		t.Fatalf("tokens list: %d %v", code, out)
	}
}

// `hub doctor` lists every device and its way; a watch cannot read the list.
func TestDoctorListsPushRoutes(t *testing.T) {
	h := newTestHub(t)
	register(h.push, push.Device{DeviceID: "a", Name: "我的 iPhone", Kind: "iphone", APNSToken: "aa", RelayError: "403 topic not served"})
	register(h.push, push.Device{DeviceID: "prefs-only"}) // a browser's settings row: not a push device
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	get := func(ctx context.Context, path string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		return http.DefaultClient.Do(req)
	}
	d := &doctorReport{l: i18n.ZhHans} // the wording the report had before it spoke other languages
	d.pushRoutes(context.Background(), get)
	text := reportText(d)
	for _, want := range []string{"有问题｜推送", "没有 apns.json", "1 台设备", "我的 iPhone（iphone）：收不到后台推送：向推送中继登记失败（403 topic not served）"} {
		if !strings.Contains(text, want) {
			t.Fatalf("doctor missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "prefs-only") {
		t.Fatalf("doctor listed a settings-only row:\n%s", text)
	}
	en := &doctorReport{l: i18n.En}
	en.pushRoutes(context.Background(), get)
	if text := reportText(en); !strings.Contains(text, "Problem | Push: The Persona server has no apns.json") || !strings.Contains(text, "; 1 device can’t get pushes") ||
		!strings.Contains(text, "  我的 iPhone (iphone): Can’t get background pushes: registering with the push relay failed (403 topic not served)") {
		t.Fatalf("en:\n%s", text)
	}
	if httpauth.Allowed(roleAnswer, http.MethodGet, "/api/v1/devices/push") {
		t.Fatal("a watch may read every device's push way")
	}
	var body struct {
		Devices []push.DeviceView `json:"devices"`
	}
	resp, err := get(context.Background(), "/api/v1/devices/push")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if len(body.Devices) != 1 || body.Devices[0].Push.Reason != push.ReasonRelayFail {
		t.Fatalf("devices %+v", body.Devices)
	}

	register(h.push, push.Device{DeviceID: "b", Name: "Work iPhone", Kind: "iphone", APNSToken: "bb",
		RelayURL: refusedRelayURL, RelayError: "403 app.example not served"})
	// A redirect and a network failure still name the relay in their route detail, but get no refusal advice.
	register(h.push, push.Device{DeviceID: "moved", Name: "Moved iPhone", Kind: "iphone", APNSToken: "cc",
		RelayURL: refusedRelayURL, RelayError: "301 https://relay.example/new"})
	register(h.push, push.Device{DeviceID: "offline", Name: "Offline iPhone", Kind: "iphone", APNSToken: "dd",
		RelayURL: refusedRelayURL, RelayError: "dial tcp: timeout"})
	for _, tc := range []struct {
		lang              i18n.Lang
		failure, guidance string
	}{
		{i18n.En, "Work iPhone (iphone): Can’t get background pushes: registering with the push relay failed",
			"Check the relay's health and the topics it serves"},
		{i18n.ZhHans, "Work iPhone（iphone）：收不到后台推送：向推送中继登记失败",
			"请检查该中继的健康状况及其提供服务的 topic"},
		{i18n.Ja, "Work iPhone（iphone）：バックグラウンドのプッシュ通知を受け取れません：プッシュリレーへの登録に失敗しました",
			"リレーの稼働状況と対応しているトピックを確認してください"},
	} {
		t.Run(string(tc.lang), func(t *testing.T) {
			d := &doctorReport{l: tc.lang}
			d.pushRoutes(context.Background(), get)
			text := reportText(d)
			for _, want := range []string{tc.failure, refusedRelayURL, "403 app.example not served", tc.guidance} {
				if !strings.Contains(text, want) {
					t.Errorf("doctor missing %q:\n%s", want, text)
				}
			}
			if got := strings.Count(text, tc.guidance); got != 1 {
				t.Errorf("refusal advice appeared %d times, want once (not for a redirect or network error):\n%s", got, text)
			}
		})
	}
	for _, tc := range []struct {
		route push.Route
		want  string
	}{
		{push.Route{Route: push.RouteNone, Reason: push.ReasonNoRelay}, "Can’t get background pushes: the Persona server has no apns.json and the device reported no relay (the build has no relay configured, or the app is too old)"},
		{push.Route{Route: push.RouteDirect}, "Straight to APNs"},
		{push.Route{Route: push.RouteRelay}, "Through the push relay"},
	} {
		if got := pushRouteLine(i18n.En, tc.route); got != tc.want {
			t.Errorf("existing route wording %q, want %q", got, tc.want)
		}
	}
}

// The hub-wide direct flag no longer decides the doctor summary once #28466 routes per device: with an apns.json
// topic, a device on another topic goes through its relay. The summary must follow the devices' routes (#28602).
func TestDoctorPushSummaryFollowsDeviceRoutes(t *testing.T) {
	body := func(direct bool, routes ...string) string {
		devs := ""
		for _, r := range routes {
			if devs != "" {
				devs += ","
			}
			devs += `{"device_id":"` + r + `","name":"` + r + `","push":{"route":"` + r + `"}}`
		}
		return `{"direct":` + strconv.FormatBool(direct) + `,"devices":[` + devs + `],"web":[]}`
	}
	get := func(payload string) func(context.Context, string) (*http.Response, error) {
		return func(ctx context.Context, _ string) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(payload)),
			}, nil
		}
	}
	cases := []struct {
		name    string
		lang    i18n.Lang
		direct  bool
		routes  []string
		want    string
		notWant string
	}{
		{name: "mixed en", lang: i18n.En, direct: true, routes: []string{push.RouteDirect, push.RouteRelay}, want: "Some devices go straight to APNs and others"},
		{name: "all relay despite key en", lang: i18n.En, direct: true, routes: []string{push.RouteRelay, push.RouteRelay}, want: "every device goes through the relay", notWant: "pushes straight to APNs"},
		{name: "all direct en", lang: i18n.En, direct: true, routes: []string{push.RouteDirect}, want: "pushes straight to APNs"},
		{name: "no routable falls back to hub flag en", lang: i18n.En, direct: false, routes: []string{push.RouteNone}, want: "has no apns.json"},
		{name: "mixed zh", lang: i18n.ZhHans, direct: true, routes: []string{push.RouteDirect, push.RouteRelay}, want: "部分设备直连 APNs，其余"},
		{name: "mixed ja", lang: i18n.Ja, direct: true, routes: []string{push.RouteDirect, push.RouteRelay}, want: "一部の端末は APNs に直接"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &doctorReport{l: tc.lang}
			d.pushRoutes(context.Background(), get(body(tc.direct, tc.routes...)))
			text := reportText(d)
			if !strings.Contains(text, tc.want) {
				t.Fatalf("summary missing %q:\n%s", tc.want, text)
			}
			if tc.notWant != "" && strings.Contains(text, tc.notWant) {
				t.Fatalf("summary still says %q:\n%s", tc.notWant, text)
			}
		})
	}
}

// An older hub has no such list: the doctor says to upgrade instead of reporting nothing.
func TestDoctorPushOnAnOlderHub(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	d := &doctorReport{l: i18n.ZhHans}
	d.pushRoutes(context.Background(), func(ctx context.Context, path string) (*http.Response, error) {
		return http.Get(srv.URL + path)
	})
	if out := reportText(d); !strings.Contains(out, "版本太旧") {
		t.Fatalf("doctor: %s", out)
	}
}

// An Android phone or a browser that only saved notification settings never registers for APNs (it is notified over
// the WebSocket): Settings › Devices shows no push line for its token (#1911), as `hub doctor` leaves it out. An iPhone
// that registered without a token still says why.
func TestRoutesByCredentialSkipsSettingsOnlyRows(t *testing.T) {
	h := newTestHub(t)
	// A settings row saved after a registration under the same token does not hide the registered device, even when
	// it is the newer row (the database stamps it now(), db.SetDevicePrefs).
	testPush(h, withStore(&deviceRows{rows: map[string]db.Device{"ipad-browser": {DeviceID: "ipad-browser", Credential: "cred-ipad", UpdatedAt: time.Now().Add(time.Hour)}}}))
	if err := setPrefsBy(h.push, "android-1", "cred-android", push.DecodePrefs(nil)); err != nil {
		t.Fatal(err)
	}
	if err := setPrefsBy(h.push, "web-1", "cred-web", push.DecodePrefs(nil)); err != nil {
		t.Fatal(err)
	}
	register(h.push, push.Device{DeviceID: "ios-1", Kind: "ios", Credential: "cred-ios", CredentialID: "cred-ios"})
	register(h.push, push.Device{DeviceID: "ipad-1", Kind: "ipad", APNSToken: "aa", Credential: "cred-ipad", RelayError: "403 topic not served"})

	got := h.push.RoutesByCredential()
	for _, cred := range []string{"cred-android", "cred-web"} {
		if r, ok := got[cred]; ok {
			t.Fatalf("%s: a settings-only row has a push way %+v", cred, r)
		}
	}
	if r := got["cred-ios"]; r.Route != push.RouteNone || r.Reason != push.ReasonNoToken {
		t.Fatalf("iPhone without a token: %+v", r)
	}
	if r := got["cred-ipad"]; r.Reason != push.ReasonRelayFail {
		t.Fatalf("registered iPad: %+v", r)
	}

	code, out := call(t, h.routes(), "GET", "/api/v1/auth/tokens", h.cfg.Token, "")
	ways, _ := out["push"].(map[string]any)
	if code != 200 || len(ways) != 2 || ways["cred-android"] != nil || ways["cred-web"] != nil || ways["cred-ios"] == nil {
		t.Fatalf("tokens list: %d %v", code, out)
	}
}
