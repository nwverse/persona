package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/push"
)

func TestNotifyConfigDefaults(t *testing.T) {
	var c NotifyConfig
	if c.doneDelay() != time.Minute || c.longTurn() != time.Minute || c.backgroundHold() != 2*time.Hour {
		t.Fatalf("defaults: %v %v %v", c.doneDelay(), c.longTurn(), c.backgroundHold())
	}
	c = NotifyConfig{DoneDelaySeconds: 5, LongTurnSeconds: 300, BackgroundHoldMinutes: 10}
	if c.doneDelay() != 5*time.Second || c.longTurn() != 5*time.Minute || c.backgroundHold() != 10*time.Minute {
		t.Fatalf("configured: %v %v %v", c.doneDelay(), c.longTurn(), c.backgroundHold())
	}
}

func TestDevicePrefsAPI(t *testing.T) {
	h := newTestHub(t)
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	do := func(method, body string) push.NotifyPrefs {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+"/api/v1/devices/phone-1/prefs", strings.NewReader(body))
		req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v %v", method, err, resp.Status)
		}
		defer resp.Body.Close()
		var p push.NotifyPrefs
		_ = json.NewDecoder(resp.Body).Decode(&p)
		return p
	}
	if p := do("GET", ""); !reflect.DeepEqual(p, push.DecodePrefs(nil)) {
		t.Fatalf("default %+v", p)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/devices/phone-1/prefs", nil)
	req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var timings struct {
		Long  int `json:"long_turn_seconds"`
		Delay int `json:"done_delay_seconds"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&timings)
	resp.Body.Close()
	if timings.Long != 60 || timings.Delay != 60 {
		t.Fatalf("timings %+v", timings)
	}
	// A partial update keeps the other field.
	if p := do("PUT", `{"done":"always"}`); !reflect.DeepEqual(p, push.NotifyPrefs{Input: true, Done: push.DoneAlways, LiveActivity: true, Island: push.IslandPrefs{Preset: "a"}, MutedManagers: []string{}}) {
		t.Fatalf("put %+v", p)
	}
	if p := do("PUT", `{"input":false}`); !reflect.DeepEqual(p, push.NotifyPrefs{Input: false, Done: push.DoneAlways, LiveActivity: true, Island: push.IslandPrefs{Preset: "a"}, MutedManagers: []string{}}) {
		t.Fatalf("put input %+v", p)
	}
	if p := do("GET", ""); !reflect.DeepEqual(p, push.NotifyPrefs{Input: false, Done: push.DoneAlways, LiveActivity: true, Island: push.IslandPrefs{Preset: "a"}, MutedManagers: []string{}}) {
		t.Fatalf("get after put %+v", p)
	}
	// The island is merged field by field like the rest.
	if p := do("PUT", `{"island":{"preset":"custom","left":"tpm"}}`); p.Island != (push.IslandPrefs{Preset: "custom", Left: "tpm"}) || p.Done != push.DoneAlways {
		t.Fatalf("put island %+v", p)
	}
	if p := do("PUT", `{"island":{"right":"load"}}`); p.Island != (push.IslandPrefs{Preset: "custom", Left: "tpm", Right: "load"}) {
		t.Fatalf("put island side %+v", p)
	}
}
