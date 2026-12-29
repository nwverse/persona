package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona-extensions/pluginkit/cloudkit/cloudkittest"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testKey = "dv_sk_TESTKEY0123456789TESTKEY"

// devsky is a mock of Devsky's Agent API: list, read one and stop, with a switch for its failures.
type devsky struct {
	mu     sync.Mutex
	boxes  map[string]map[string]any
	calls  []string
	fail   [2]any // status, code of the next stop (zero: works)
	broken bool   // stop removes the machine and then answers 500
}

func newDevsky(t *testing.T) (*devsky, *httptest.Server) {
	d := &devsky{boxes: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(srv.Close)
	return d, srv
}

func (d *devsky) box(name, status string, free bool) {
	d.boxes[name] = map[string]any{"name": name, "status": status, "size": "small", "os": "debian", "free": free, "ip": "10.0.0.7",
		"vcpus": 4, "ram_mb": 8192, "disk_gb": 30}
}

func (d *devsky) count(prefix string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (d *devsky) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, r.Method+" "+r.URL.Path)
	fail := func(status int, code string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "refused for " + testKey, "code": code, "required_scopes": []string{"vm:write"}})
	}
	name, verb, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/agent/sandboxes/"), "/")
	switch {
	case r.Header.Get("Authorization") != "Bearer "+testKey:
		fail(401, "invalid_key")
	case r.Method == "GET" && r.URL.Path == "/api/agent/sandboxes":
		list := []any{}
		for _, b := range d.boxes {
			list = append(list, b)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sandboxes": list})
	case d.boxes[name] == nil:
		fail(404, "not_found")
	case r.Method == "GET" && verb == "":
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sandbox": d.boxes[name], "terminal": "https://devsky.cloud/t/x"})
	case r.Method == "POST" && verb == "stop":
		if d.fail[0] != nil {
			fail(d.fail[0].(int), d.fail[1].(string))
			return
		}
		delete(d.boxes, name)
		if d.broken {
			fail(500, "internal")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "balance_usd": 0})
	default:
		fail(404, "not_found")
	}
}

func provider(t *testing.T, srv *httptest.Server) *cloudkit.Provider {
	t.Helper()
	a, err := newAdapter(config{Keys: testKey, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, custom, err := cloudkit.Declared(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return cloudkittest.Provider(a, custom[contribution], testKey)
}

var ctx = context.Background()

func ref(name string) wire.CloudInstanceRef {
	return wire.CloudInstanceRef{Account: "default", ID: wire.CloudInstanceID(name)}
}

// Listing: no machine offers a stop, a start or a reboot, and the provider declares no action of its own, so nothing
// short of the hub's delete (which the owner answers in person) can lose a disk. A free machine says it is removed
// after 30 idle minutes, a paid one after 24 hours; a status the adapter does not know is unknown.
func TestListHasNoWriteButDelete(t *testing.T) {
	d, srv := newDevsky(t)
	d.box("free-1", "running", true)
	d.box("paid-1", "running", false)
	d.box("kept", "saved", false)
	d.box("odd", "hibernating", false)
	a, _ := newAdapter(config{Keys: testKey, BaseURL: srv.URL})
	p := cloudkit.NewProvider(a, cloudkit.Options{ID: contribution, Billing: true})
	list, err := p.Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	if err != nil || len(list.Instances) != 4 {
		t.Fatalf("list %+v %v", list, err)
	}
	cloudkittest.NoLeak(t, string(cloudkittest.Valid(t, "cloud.instances", list)), testKey)
	for _, in := range list.Instances {
		if len(in.Actions) != 1 || in.Actions[0] != wire.CloudActionKindConsole || len(in.CustomActions) != 0 {
			t.Errorf("%s offers %v %v", in.ID, in.Actions, in.CustomActions)
		}
		if len(in.PublicIps)+len(in.PrivateIps) != 0 {
			t.Errorf("%s carries an address", in.ID)
		}
		half, day := strings.Contains(in.StateDetail, "idle for 30 minutes"), strings.Contains(in.StateDetail, "24 hours")
		switch in.ID {
		case "free-1":
			if !half || day || !strings.Contains(in.StateDetail, "Priority pass") || !strings.Contains(in.Billing, "not charged") || in.Spec.Cpu != 4 {
				t.Errorf("the free machine %+v", in)
			}
		case "paid-1":
			if half || !day || !strings.Contains(in.Billing, "Charged by the half hour") {
				t.Errorf("a paid machine %+v", in)
			}
		case "kept":
			if in.State != wire.CloudInstanceStateStopped || half || day {
				t.Errorf("a saved machine %+v", in)
			}
		case "odd":
			if in.State != wire.CloudInstanceStateUnknown || !strings.Contains(in.StateDetail, "hibernating") {
				t.Errorf("an unknown status %+v", in)
			}
		}
	}
	// The manifest declares no custom action at all: one that loses the disk would be a way around the delete.
	var m wire.Manifest
	_ = json.Unmarshal(manifest, &m)
	if len(m.Contributes.CloudHosts) != 1 || len(m.Contributes.CloudHosts[0].CustomActions) != 0 {
		t.Fatalf("the manifest's actions %+v", m.Contributes.CloudHosts)
	}
	for _, act := range []wire.CloudActionParams{
		{Locale: "en", Instance: ref("free-1"), Action: wire.CloudActionKindStop, RequestID: "a1"},
		{Locale: "en", Instance: ref("free-1"), Action: wire.CloudActionKindCustom, Custom: "release", RequestID: "a2"},
	} {
		if _, err := p.Action(ctx, act); cloudkittest.Code(err) != wire.CloudErrorCodeUnsupported || d.count("POST") != 0 {
			t.Fatalf("%s %s: %v", act.Action, act.Custom, err)
		}
	}
}

// Nothing is started from here: the offer is always blocked, of unknown cost, with Devsky's page, and a create is
// not answered at all. Devsky hears of neither.
func TestNothingIsStarted(t *testing.T) {
	d, srv := newDevsky(t)
	p := provider(t, srv)
	list, err := p.Offers(ctx, wire.CloudOffersParams{Locale: "en"})
	if err != nil || len(list.Offers) != 1 {
		t.Fatalf("offers %+v %v", list, err)
	}
	cloudkittest.Valid(t, "cloud.offers", list)
	if o := list.Offers[0]; o.Blocked == "" || !strings.Contains(o.Blocked, "datacenter") || o.Cost != wire.CloudCostUnknown || o.URL != accountPage || len(o.Notes) != 3 ||
		!strings.Contains(o.Notes[1], "30 minutes") || !strings.Contains(o.Notes[2], "24 hours") {
		t.Fatalf("the offer %+v", o)
	}
	if _, err := p.Create(ctx, wire.CloudCreateParams{Locale: "en", Account: "default", Offer: "small", Cost: wire.CloudCostUnknown, RequestID: "c1"}); err == nil || !strings.Contains(err.Error(), "unknown method") {
		t.Fatalf("create %v", err)
	}
	if len(d.calls) != 0 {
		t.Fatalf("Devsky heard %v", d.calls)
	}
}

// Devsky's failures in the hub's codes, without the key; and a delete: unsaved work is unknown, the disk goes with
// the machine, a machine that is not the one last read under its name is not deleted, and a delete that was cut off
// is done after a restart.
func TestErrorsAndDelete(t *testing.T) {
	d, srv := newDevsky(t)
	d.box("a", "running", true)
	d.box("b", "running", false)
	d.box("c", "running", false)
	del := func(p *cloudkit.Provider, name, id string) (wire.CloudActionResult, error) {
		return p.Delete(ctx, wire.CloudDeleteParams{Locale: "en", Instance: ref(name), RequestID: wire.CloudRequestID(id)})
	}
	for i, tc := range []struct {
		status int
		code   string
		want   wire.CloudErrorCode
	}{
		{402, "insufficient_credit", wire.CloudErrorCodeRefused},
		{403, "insufficient_scope", wire.CloudErrorCodeNotSignedIn},
		{429, "rate_limited", wire.CloudErrorCodeRateLimited},
		{503, "no_capacity", wire.CloudErrorCodeCapacity},
		{409, "limit", wire.CloudErrorCodeInvalidState},
	} {
		d.mu.Lock()
		d.fail = [2]any{tc.status, tc.code}
		d.mu.Unlock()
		_, err := del(provider(t, srv), "a", fmt.Sprint("r", i))
		if cloudkittest.Code(err) != tc.want {
			t.Errorf("%d %s: %v, want %s", tc.status, tc.code, err, tc.want)
		}
		cloudkittest.NoLeak(t, err.Error(), testKey)
	}
	d.mu.Lock()
	d.fail = [2]any{}
	d.mu.Unlock()
	bad, _ := newAdapter(config{Keys: "dv_sk_wrong_key_0000", BaseURL: srv.URL})
	if _, err := cloudkittest.Provider(bad, nil).Instances(ctx, wire.CloudInstancesParams{Locale: "en"}); cloudkittest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Errorf("a refused key: %v", err)
	}
	if _, err := newAdapter(config{Keys: "a=" + testKey + "\nb=" + testKey}); err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("the same key under two names: %v", err)
	}
	p := provider(t, srv)
	gone, err := p.Deletion(ctx, wire.CloudDeletionParams{Locale: "en", Instance: ref("a")})
	if err != nil || gone.Unsaved != wire.CloudUnsavedUnknown || len(gone.Warnings) != 2 || !strings.Contains(gone.Warnings[0], "no backup") || !strings.Contains(gone.Warnings[1], "name is used again") {
		t.Fatalf("deletion %+v %v", gone, err)
	}
	cloudkittest.Valid(t, "cloud.deletion", gone)
	if res, err := del(p, "a", "d1"); err != nil || res.Status != wire.CloudActionStatusDone || d.boxes["a"] != nil {
		t.Fatalf("delete %+v %v", res, err)
	}
	// Under the name "c" there is another machine by the time the delete runs (a larger one): it is not deleted.
	if _, err := p.Deletion(ctx, wire.CloudDeletionParams{Locale: "en", Instance: ref("c")}); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.boxes["c"]["size"], d.boxes["c"]["vcpus"] = "big", 16
	d.mu.Unlock()
	if _, err := del(p, "c", "d3"); cloudkittest.Code(err) != wire.CloudErrorCodeInvalidState || d.boxes["c"] == nil || d.count("POST /api/agent/sandboxes/c/stop") != 0 {
		t.Fatalf("a delete of a machine that is not the one that was shown: %v", err)
	}
	d.mu.Lock()
	d.broken = true
	d.mu.Unlock()
	if _, err := del(p, "b", "d2"); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a delete that was cut off: %v", err)
	}
	if res, err := del(provider(t, srv), "b", "d2"); err != nil || res.Status != wire.CloudActionStatusDone {
		t.Fatalf("the same delete after a restart %+v %v", res, err)
	}
}

// The program speaks the protocol, and its profile agrees with its manifest and its adapter and names its limits.
func TestProtocolAndProfile(t *testing.T) {
	res := exttest.Check(t, manifest, exttest.Serve(t, program()))
	if got := string(res.Contributes["cloud_hosts"]); got != "[]" {
		t.Fatalf("contributes.cloud_hosts with no settings: %s", got)
	}
	a, err := newAdapter(config{Keys: "dv_sk_key_for_the_profile"})
	if err != nil {
		t.Fatal(err)
	}
	p := cloudkittest.CheckProfile(t, profile, manifest, a)
	if !slices.Contains(p.Limits, "stop_destroys_disk") || !slices.Contains(p.Limits, "no_datacenter_start") || p.Free.Card != "unknown" {
		t.Fatalf("the profile %+v", p)
	}
}
