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

const testKey = "kb_TESTKEY0123456789TESTKEY0123456789abcdef"

// kibo is a mock of the Kibotos API: the workspace endpoints the adapter uses, with a switch for its failures.
type kibo struct {
	mu      sync.Mutex
	spaces  map[string]map[string]any
	calls   []string
	headers []http.Header
	bodies  []map[string]any
	fail    [2]any // status, code of the next start or stop (zero: works)
}

func newKibo(t *testing.T) (*kibo, *httptest.Server) {
	k := &kibo{spaces: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(k.serve))
	t.Cleanup(srv.Close)
	return k, srv
}

func (k *kibo) space(id, status string, extra map[string]any) {
	w := map[string]any{"id": id, "name": id, "zone": "nrt-1", "status": status, "timeout": nil, "failure": nil,
		"resources": map[string]any{"vcpus": 2, "memory_mib": 4096, "disk_mib": 10240}}
	for key, v := range extra {
		w[key] = v
	}
	k.spaces[id] = w
}

func (k *kibo) serve(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls, k.headers = append(k.calls, r.Method+" "+r.URL.Path), append(k.headers, r.Header.Clone())
	fail := func(status int, code string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": "refused for " + testKey, "status": status}})
	}
	id, verb, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/workspaces/"), "/")
	switch {
	case r.Header.Get("Authorization") != "Bearer "+testKey:
		fail(401, "unauthenticated")
	case r.Method == "GET" && r.URL.Path == "/v1/workspaces":
		list := []any{}
		for _, s := range k.spaces {
			list = append(list, s)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "next_page_token": nil})
	case k.spaces[id] == nil:
		fail(404, "workspace_not_found")
	case r.Method == "GET" && verb == "":
		_ = json.NewEncoder(w).Encode(k.spaces[id])
	case r.Method == "POST" && (verb == "start" || verb == "stop"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		k.bodies = append(k.bodies, body)
		if k.fail[0] != nil {
			fail(k.fail[0].(int), k.fail[1].(string))
			return
		}
		k.spaces[id]["status"] = map[string]string{"start": "starting", "stop": "stopping"}[verb]
		w.WriteHeader(202)
		_ = json.NewEncoder(w).Encode(k.spaces[id])
	default:
		fail(404, "not_found")
	}
}

func provider(t *testing.T, srv *httptest.Server, run int) *cloudkit.Provider {
	t.Helper()
	a, err := newAdapter(config{Keys: testKey, RunSeconds: run, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return cloudkittest.Provider(a, nil, testKey)
}

var ctx = context.Background()

func act(id string, kind wire.CloudActionKind, rid string) wire.CloudActionParams {
	return wire.CloudActionParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: wire.CloudInstanceID(id)}, Action: kind, RequestID: wire.CloudRequestID(rid)}
}

// Listing, Kibotos's statuses in the hub's words, failed and an unknown status as unknown with Kibotos's own word,
// and start and stop with the hub's request id as the idempotency key and the run time of a start.
func TestListAndActions(t *testing.T) {
	k, srv := newKibo(t)
	k.space("run", "available", map[string]any{"timeout": map[string]any{"action": "stop", "expires_at": "2027-01-03T00:00:00Z"}})
	k.space("off", "stopped", map[string]any{"timeout": map[string]any{"action": "delete", "expires_at": "2027-01-03T00:00:00Z"}})
	k.space("bad", "failed", map[string]any{"failure": map[string]any{"message": "boot failed"}})
	k.space("odd", "hibernating", nil)
	p := provider(t, srv, 7200)
	list, err := p.Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	if err != nil || len(list.Instances) != 4 {
		t.Fatalf("list %+v %v", list, err)
	}
	cloudkittest.NoLeak(t, string(cloudkittest.Valid(t, "cloud.instances", list)), testKey)
	by := map[wire.CloudInstanceID]wire.CloudInstance{}
	for _, in := range list.Instances {
		by[in.ID] = in
	}
	if in := by["run"]; in.State != wire.CloudInstanceStateRunning || !slices.Contains(in.Actions, wire.CloudActionKindStop) || !slices.Contains(in.Actions, wire.CloudActionKindForceStop) ||
		in.Spec.Cpu != 2 || in.Spec.MemoryMb != 4096 || in.Spec.DiskGb != 10 || !strings.Contains(in.StateDetail, "stops it at 2027-01-03") || in.Lifecycle != nil {
		t.Errorf("a running workspace %+v", in)
	}
	if in := by["off"]; in.State != wire.CloudInstanceStateStopped || !slices.Contains(in.Actions, wire.CloudActionKindStart) || in.Lifecycle == nil {
		t.Errorf("a stopped workspace %+v", in)
	}
	if in := by["bad"]; in.State != wire.CloudInstanceStateUnknown || !strings.Contains(in.StateDetail, "boot failed") || !slices.Contains(in.Actions, wire.CloudActionKindStart) {
		t.Errorf("a failed workspace %+v", in)
	}
	if in := by["odd"]; in.State != wire.CloudInstanceStateUnknown || !strings.Contains(in.StateDetail, "hibernating") || slices.Contains(in.Actions, wire.CloudActionKindStart) {
		t.Errorf("an unknown status %+v", in)
	}
	res, err := p.Action(ctx, act("off", wire.CloudActionKindStart, "a1"))
	if err != nil || res.Status != wire.CloudActionStatusAccepted || k.headers[len(k.headers)-1].Get("Idempotency-Key") != "a1" ||
		fmt.Sprint(k.bodies[0]) != "map[timeout:map[seconds:7200]]" {
		t.Fatalf("start %+v %v %v", res, err, k.bodies)
	}
	if _, err := p.Action(ctx, act("run", wire.CloudActionKindStop, "a2")); err != nil || len(k.bodies[1]) != 0 {
		t.Fatalf("stop %v %v", err, k.bodies)
	}
	k.space("run2", "available", nil)
	if _, err := p.Action(ctx, act("run2", wire.CloudActionKindForceStop, "a3")); err != nil || k.bodies[2]["force"] != true {
		t.Fatalf("force stop %v %v", err, k.bodies)
	}
	if _, err := newAdapter(config{Keys: "a=" + testKey + "\nb=" + testKey}); err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("the same key under two names: %v", err)
	}
	// What running costs, for a hub that takes the line.
	a, _ := newAdapter(config{Keys: testKey, BaseURL: srv.URL})
	if in, err := cloudkit.NewProvider(a, cloudkit.Options{ID: contribution, Billing: true}).Instance(ctx, wire.CloudInstanceParams{Locale: "en",
		Instance: wire.CloudInstanceRef{Account: "default", ID: "run2"}}); err != nil || !strings.Contains(in.Billing, "Charged per second") {
		t.Fatalf("billing %+v %v", in, err)
	}
	if _, err := p.Action(ctx, act("run", wire.CloudActionKindReboot, "a4")); cloudkittest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("reboot %v", err)
	}
}

// Kibotos's failures by its code, and the key never leaves in an error.
func TestVendorErrors(t *testing.T) {
	k, srv := newKibo(t)
	k.space("off", "stopped", nil)
	for i, tc := range []struct {
		status int
		code   string
		want   wire.CloudErrorCode
	}{
		{403, "quota_exceeded", wire.CloudErrorCodeRefused},
		{403, "organization_suspended", wire.CloudErrorCodeRefused},
		{403, "permission_denied", wire.CloudErrorCodeNotSignedIn},
		{429, "rate_limited", wire.CloudErrorCodeRateLimited},
		{429, "resource_exhausted", wire.CloudErrorCodeCapacity},
		{503, "capacity_unavailable", wire.CloudErrorCodeCapacity},
		{409, "invalid_state", wire.CloudErrorCodeInvalidState},
		{503, "outcome_unknown", wire.CloudErrorCodeFailed},
	} {
		k.mu.Lock()
		k.fail = [2]any{tc.status, tc.code}
		k.mu.Unlock()
		_, err := provider(t, srv, 0).Action(ctx, act("off", wire.CloudActionKindStart, fmt.Sprint("s", i)))
		if cloudkittest.Code(err) != tc.want {
			t.Errorf("%d %s: %v, want %s", tc.status, tc.code, err, tc.want)
		}
		cloudkittest.NoLeak(t, err.Error(), testKey)
		if !strings.Contains(err.Error(), "[redacted]") {
			t.Errorf("%s: the vendor's words were dropped rather than redacted: %v", tc.code, err)
		}
	}
	bad, _ := newAdapter(config{Keys: "kb_wrong_key_0000000", BaseURL: srv.URL})
	if _, err := cloudkittest.Provider(bad, nil).Instances(ctx, wire.CloudInstancesParams{Locale: "en"}); cloudkittest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Errorf("a refused key: %v", err)
	}
	if _, err := provider(t, srv, 0).Instance(ctx, wire.CloudInstanceParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: "gone"}}); cloudkittest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Errorf("a workspace that is gone: %v", err)
	}
}

// Kibotos is paid: its one offer says so and is blocked, a create is refused without a word to Kibotos, and the
// program answers no create or delete of its own.
func TestPaidAndNotCreated(t *testing.T) {
	k, srv := newKibo(t)
	p := provider(t, srv, 0)
	list, err := p.Offers(ctx, wire.CloudOffersParams{Locale: "en"})
	if err != nil || len(list.Offers) != 1 || list.Offers[0].Cost != wire.CloudCostPaid || list.Offers[0].Blocked == "" || list.Offers[0].URL != dashboard {
		t.Fatalf("offers %+v %v", list, err)
	}
	cloudkittest.Valid(t, "cloud.offers", list)
	if _, err := p.Create(ctx, wire.CloudCreateParams{Locale: "en", Account: "default", Offer: "workspace", Cost: wire.CloudCostPaid, RequestID: "c1"}); err == nil || !strings.Contains(err.Error(), "unknown method") {
		t.Fatalf("create %v", err)
	}
	if _, err := p.Delete(ctx, wire.CloudDeleteParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: "x"}, RequestID: "d1"}); err == nil || !strings.Contains(err.Error(), "unknown method") {
		t.Fatalf("delete %v", err)
	}
	if len(k.calls) != 0 {
		t.Fatalf("Kibotos heard %v", k.calls)
	}
}

// The program speaks the protocol, and its profile agrees with its manifest and its adapter.
func TestProtocolAndProfile(t *testing.T) {
	res := exttest.Check(t, manifest, exttest.Serve(t, program()))
	if got := string(res.Contributes["cloud_hosts"]); got != "[]" {
		t.Fatalf("contributes.cloud_hosts with no settings: %s", got)
	}
	a, err := newAdapter(config{Keys: "kb_key_for_the_profile"})
	if err != nil {
		t.Fatal(err)
	}
	if p := cloudkittest.CheckProfile(t, profile, manifest, a); p.Tier != "paid" {
		t.Fatalf("the profile %+v", p)
	}
}
