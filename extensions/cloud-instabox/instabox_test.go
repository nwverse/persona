package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona-extensions/pluginkit/cloudkit/cloudkittest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testKey = "ibk_TESTKEY0123456789TESTKEY0123456789"

// instabox is a mock of the InstaBox API: the endpoints the adapter uses, with switches for its failures.
type instabox struct {
	mu       sync.Mutex
	machines map[string]map[string]any
	org      map[string]any
	calls    []string
	headers  []http.Header
	bodies   []map[string]any
	keys     map[string]string // Idempotency-Key → machine id
	n        int

	fail        map[string][2]any // "METHOD verb" → status, code
	createSpec  map[string]any    // the spec of what create makes (nil: what was asked)
	createPaid  bool
	createStall time.Duration
	deleteDrop  bool // delete removes the sandbox and then answers 500
	listLags    bool // the list does not show what was made yet
	extraUsed   int  // sandboxes the workspace counts beyond the ones here
	perPage     int  // how many sandboxes a list page holds (0: all)
	cursors     []string
}

func newInstaBox(t *testing.T) (*instabox, *httptest.Server) {
	b := &instabox{machines: map[string]map[string]any{}, keys: map[string]string{}, fail: map[string][2]any{},
		org: map[string]any{"id": "org_me", "name": "Me", "tier": "free", "personal": true, "kind": "personal",
			"allowedSpecs": []any{map[string]any{"vcpus": 4, "memMiB": 8192, "persistentDiskGiB": 20}, map[string]any{"vcpus": 8, "memMiB": 16384, "persistentDiskGiB": 20}},
			"limits":       map[string]any{"maxMachines": 1, "freeSandboxHours": 0}, "usage": map[string]any{"machines": 0, "freeSandboxHours": 12}}}
	srv := httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(srv.Close)
	return b, srv
}

func (b *instabox) machine(id, state string, extra map[string]any) map[string]any {
	m := map[string]any{"id": id, "name": id, "state": state, "free": true, "orgId": "org_me",
		"spec": map[string]any{"vcpus": 4, "memMiB": 8192, "persistentDiskGiB": 20}, "metadata": map[string]any{}}
	for k, v := range extra {
		m[k] = v
	}
	b.machines[id] = m
	return m
}

func (b *instabox) count(prefix string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, c := range b.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (b *instabox) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

func (b *instabox) serve(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.calls = append(b.calls, r.Method+" "+r.URL.Path)
	b.headers = append(b.headers, r.Header.Clone())
	fail := func(status int, code string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": "refused for key " + testKey}})
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/machines/")
	id, verb, _ := strings.Cut(id, "/")
	var stall time.Duration
	f, failing := b.fail[r.Method+" "+verb]
	switch {
	case r.Header.Get("X-API-Key") != testKey:
		fail(401, "invalid_key")
	case r.Method == "GET" && r.URL.Path == "/v1/orgs":
		_ = json.NewEncoder(w).Encode(map[string]any{"orgs": []any{map[string]any{"id": "org_team", "name": "Team", "tier": "pro"}, b.org}})
	case r.Method == "GET" && r.URL.Path == "/v1/orgs/org_me":
		// The workspace counts what it holds, as InstaBox does: its one free sandbox uses the plan up.
		b.org["usage"].(map[string]any)["machines"] = len(b.machines) + b.extraUsed
		_ = json.NewEncoder(w).Encode(b.org)
	case r.Method == "GET" && r.URL.Path == "/v1/machines":
		if f, ok := b.fail["GET list"]; ok {
			fail(f[0].(int), f[1].(string))
			break
		}
		list := []any{}
		for _, id := range slices.Sorted(maps.Keys(b.machines)) {
			if !b.listLags {
				list = append(list, b.machines[id])
			}
		}
		// Paged as InstaBox pages: a cursor names where the next page starts.
		from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		b.cursors = append(b.cursors, r.URL.Query().Get("cursor"))
		var next any
		if b.perPage > 0 && from+b.perPage < len(list) {
			list, next = list[from:from+b.perPage], strconv.Itoa(from+b.perPage)
		} else {
			list = list[min(from, len(list)):]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"machines": list, "nextCursor": next})
	case r.Method == "POST" && r.URL.Path == "/v1/machines":
		if f, ok := b.fail["POST create"]; ok {
			fail(f[0].(int), f[1].(string))
			break
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.bodies = append(b.bodies, body)
		key := r.Header.Get("Idempotency-Key")
		mid, seen := b.keys[key]
		if !seen {
			b.n++
			mid = fmt.Sprintf("mach_%d", b.n)
			b.keys[key] = mid
			spec := b.createSpec
			if spec == nil {
				spec = map[string]any{"vcpus": body["vcpus"], "memMiB": body["memMiB"], "persistentDiskGiB": 20}
			}
			b.machine(mid, "creating", map[string]any{"name": body["name"], "metadata": body["metadata"], "spec": spec, "free": !b.createPaid})
		}
		stall = b.createStall
		if stall == 0 {
			w.WriteHeader(202)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "op_1", "machineId": mid, "state": "queued", "type": "create"})
		}
	case b.machines[id] == nil:
		fail(404, "not_found")
	case failing:
		fail(f[0].(int), f[1].(string))
	case r.Method == "GET" && verb == "":
		_ = json.NewEncoder(w).Encode(b.machines[id])
	case r.Method == "POST" && (verb == "start" || verb == "stop"):
		b.machines[id]["state"] = map[string]string{"start": "starting", "stop": "stopping"}[verb]
		w.WriteHeader(202)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "op_2", "machineId": id, "state": "queued"})
	case r.Method == "DELETE" && verb == "":
		if r.Header.Get("X-Confirm-Delete") != id {
			fail(409, "delete_confirmation_required")
			break
		}
		delete(b.machines, id)
		if b.deleteDrop {
			fail(500, "internal")
			break
		}
		w.WriteHeader(202)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "op_3", "machineId": id, "state": "queued"})
	default:
		fail(404, "not_found")
	}
	b.mu.Unlock()
	if stall > 0 {
		time.Sleep(stall)
	}
}

func provider(t *testing.T, srv *httptest.Server, change func(*config)) *cloudkit.Provider {
	t.Helper()
	c := config{Keys: testKey, BaseURL: srv.URL}
	if change != nil {
		change(&c)
	}
	a, err := newAdapter(c)
	if err != nil {
		t.Fatal(err)
	}
	return cloudkittest.Provider(a, nil, testKey)
}

func createOf(id string) wire.CloudCreateParams {
	return wire.CloudCreateParams{Contribution: "test", Locale: "en", Account: "default", Offer: "4x8192", Cost: wire.CloudCostFree, RequestID: wire.CloudRequestID(id)}
}

func refOf(id string) wire.CloudInstanceRef {
	return wire.CloudInstanceRef{Account: "default", ID: wire.CloudInstanceID(id)}
}

var ctx = context.Background()

// Listing: InstaBox's states in the hub's words, error and an unknown state as unknown with InstaBox's own word, a paid
// sandbox visible as billed, a CI job's sandbox and one InstaBox holds without a start, and start and stop with the
// hub's request id as the idempotency key.
func TestListAndActions(t *testing.T) {
	b, srv := newInstaBox(t)
	b.machine("run", "running", nil)
	b.machine("paused", "suspended", map[string]any{"deleteAt": "2027-01-03T00:00:00Z"})
	b.machine("broken", "error", map[string]any{"lastError": map[string]any{"message": "boot failed"}})
	b.machine("odd", "hibernating", nil)
	b.machine("paid", "stopped", map[string]any{"free": false})
	b.machine("job", "running", map[string]any{"ciJob": map[string]any{"id": 1}})
	b.machine("held", "stopped", map[string]any{"cooldownUntil": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	p := provider(t, srv, nil)
	list, err := p.Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	if err != nil || len(list.Instances) != 7 {
		t.Fatalf("list %+v %v", list, err)
	}
	cloudkittest.NoLeak(t, string(cloudkittest.Valid(t, "cloud.instances", list)), testKey)
	by := map[wire.CloudInstanceID]wire.CloudInstance{}
	for _, in := range list.Instances {
		by[in.ID] = in
	}
	has := func(id string, k wire.CloudActionKind) bool {
		return cloudkit.Offers(by[wire.CloudInstanceID(id)].Actions, k)
	}
	if by["run"].State != wire.CloudInstanceStateRunning || !has("run", wire.CloudActionKindStop) || by["run"].Spec.Cpu != 4 || by["run"].Spec.MemoryMb != 8192 {
		t.Errorf("a running sandbox %+v", by["run"])
	}
	if by["paused"].State != wire.CloudInstanceStateStopped || !has("paused", wire.CloudActionKindStart) || by["paused"].Lifecycle == nil {
		t.Errorf("a paused sandbox %+v", by["paused"])
	}
	for id, word := range map[wire.CloudInstanceID]string{"broken": "boot failed", "odd": "hibernating"} {
		if by[id].State != wire.CloudInstanceStateUnknown || !strings.Contains(by[id].StateDetail, word) || has(string(id), wire.CloudActionKindStart) {
			t.Errorf("%s: %+v", id, by[id])
		}
	}
	if !strings.Contains(by["paid"].StateDetail, "Billed") || has("job", wire.CloudActionKindStop) || has("held", wire.CloudActionKindStart) {
		t.Errorf("paid %+v job %+v held %+v", by["paid"], by["job"], by["held"])
	}
	res, err := p.Action(ctx, wire.CloudActionParams{Locale: "en", Instance: refOf("paused"), Action: wire.CloudActionKindStart, RequestID: "a1"})
	if err != nil || res.Status != wire.CloudActionStatusAccepted || b.headers[len(b.headers)-1].Get("Idempotency-Key") != "a1" {
		t.Fatalf("start %+v %v", res, err)
	}
	if res, err := p.Action(ctx, wire.CloudActionParams{Locale: "en", Instance: refOf("run"), Action: wire.CloudActionKindStop, RequestID: "a2"}); err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("stop %+v %v", res, err)
	}
}

// InstaBox's failures, classified by its code: the free hours used up or a card wanted is refused in its own words
// (and nothing is upgraded), a missing scope and a bad key not_signed_in, a rate limit, no room, a conflict; the key
// never leaves in an error.
func TestVendorErrors(t *testing.T) {
	b, srv := newInstaBox(t)
	b.machine("off", "stopped", nil)
	for i, tc := range []struct {
		status int
		code   string
		want   wire.CloudErrorCode
	}{
		{402, "early_allowance_ended", wire.CloudErrorCodeRefused},
		{402, "payment_method_required", wire.CloudErrorCodeRefused},
		{403, "card_required", wire.CloudErrorCodeRefused},
		{403, "missing_scope", wire.CloudErrorCodeNotSignedIn},
		{403, "permission_denied", wire.CloudErrorCodeNotSignedIn},
		{429, "rate_limited", wire.CloudErrorCodeRateLimited},
		{429, "quota_exceeded", wire.CloudErrorCodeCapacity},
		{503, "no_capacity", wire.CloudErrorCodeCapacity},
		{409, "operation_conflict", wire.CloudErrorCodeInvalidState},
		{500, "internal", wire.CloudErrorCodeFailed},
	} {
		b.set(func() { b.fail["POST start"] = [2]any{tc.status, tc.code} })
		_, err := provider(t, srv, nil).Action(ctx, wire.CloudActionParams{Locale: "en", Instance: refOf("off"), Action: wire.CloudActionKindStart,
			RequestID: wire.CloudRequestID(fmt.Sprint("s", i))})
		if cloudkittest.Code(err) != tc.want {
			t.Errorf("%d %s: %v, want %s", tc.status, tc.code, err, tc.want)
		}
		cloudkittest.NoLeak(t, err.Error(), testKey)
		if !strings.Contains(err.Error(), "[redacted]") && tc.status != 401 {
			t.Errorf("%s: the vendor's words were dropped rather than redacted: %v", tc.code, err)
		}
	}
	bad, _ := newAdapter(config{Keys: "ibk_wrong_key_000000", BaseURL: srv.URL})
	if _, err := cloudkittest.Provider(bad, nil).Instances(ctx, wire.CloudInstancesParams{Locale: "en"}); cloudkittest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Errorf("a refused key: %v", err)
	}
	if _, err := provider(t, srv, nil).Instance(ctx, wire.CloudInstanceParams{Locale: "en", Instance: refOf("gone")}); cloudkittest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Errorf("a sandbox that is gone: %v", err)
	}
}

// The offer: the first size of the workspace's own allowedSpecs, free in a free workspace and paid in a paid one, and
// blocked when InstaBox wants a card, the workspace is full or its plan ended.
func TestOffers(t *testing.T) {
	b, srv := newInstaBox(t)
	offer := func() wire.CloudOffer {
		t.Helper()
		list, err := provider(t, srv, func(c *config) { c.AllowDomains = []string{"hub.example.com"} }).Offers(ctx, wire.CloudOffersParams{Locale: "en"})
		if err != nil || len(list.Offers) != 1 {
			t.Fatalf("offers %+v %v", list, err)
		}
		cloudkittest.Valid(t, "cloud.offers", list)
		return list.Offers[0]
	}
	o := offer()
	if o.ID != "4x8192" || o.Cost != wire.CloudCostFree || o.Blocked != "" || o.Spec.Cpu != 4 || o.Spec.DiskGb != 20 || o.IdleStopMinutes != 30 ||
		o.ExpiresAfterMinutes != 0 || !strings.Contains(strings.Join(o.Notes, " "), "hub.example.com") {
		t.Fatalf("the free offer %+v", o)
	}
	b.set(func() { b.org["limits"].(map[string]any)["freeSandboxHours"] = 100 })
	if o := offer(); !strings.Contains(o.CostDetail, "12 of 100 free hours") {
		t.Fatalf("the hours %+v", o)
	}
	steps := []struct {
		what    string
		change  func()
		blocked bool
		cost    wire.CloudCost
	}{
		{"a card wanted", func() { b.org["cardRequired"] = true }, true, wire.CloudCostFree},
		{"a card missing", func() { b.org["cardRequired"], b.org["cardMissingAt"] = false, "2026-12-01T00:00:00Z" }, true, wire.CloudCostFree},
		{"a full plan", func() { b.org["cardMissingAt"] = ""; b.extraUsed = 1 }, true, wire.CloudCostFree},
		{"an ended plan", func() { b.extraUsed = 0; b.org["disabledAt"] = "2026-12-01T00:00:00Z" }, true, wire.CloudCostFree},
		{"a paid plan", func() { b.org["disabledAt"], b.org["tier"] = "", "pro" }, false, wire.CloudCostPaid},
	}
	for _, s := range steps {
		b.set(s.change)
		if o := offer(); (o.Blocked != "") != s.blocked || o.Cost != s.cost {
			t.Errorf("%s: %+v", s.what, o)
		}
	}
	b.set(func() { b.org["tier"], b.org["cardRequired"] = "free", true })
	if res, err := provider(t, srv, nil).Create(ctx, createOf("c0")); err != nil || res.Status != wire.CloudActionStatusRefused || b.count("POST /v1/machines") != 0 {
		t.Fatalf("a create while a card is wanted %+v %v", res, err)
	}
}

// Create: what is asked of InstaBox, the same request and a second one, an account that cannot be read, a lost answer
// found again after a restart, and what InstaBox refuses.
func TestCreate(t *testing.T) {
	b, srv := newInstaBox(t)
	p := provider(t, srv, func(c *config) { c.AllowDomains = []string{"hub.example.com"} })
	params := createOf("c1")
	params.Name = "worker"
	res, err := p.Create(ctx, params)
	if err != nil || res.Status != wire.CloudActionStatusAccepted || res.Instance == nil || res.Instance.ID != "mach_1" {
		t.Fatalf("create %+v %v", res, err)
	}
	cloudkittest.Valid(t, "cloud.create", res)
	body, marker := b.bodies[0], cloudkit.Marker("c1")
	if body["orgId"] != "org_me" || body["templateId"] != "agent-browser" || body["vcpus"] != 4.0 || body["memMiB"] != 8192.0 || body["failFast"] != true ||
		body["name"] != marker || body["metadata"].(map[string]any)["persona"] != marker ||
		fmt.Sprint(body["networkPolicy"]) != "map[allowDomains:[hub.example.com] outbound:restricted]" {
		t.Fatalf("the request to InstaBox %v", body)
	}
	if again, err := provider(t, srv, nil).Create(ctx, params); err != nil || again.Instance.ID != "mach_1" {
		t.Fatalf("the same request after a restart %+v %v", again, err)
	}
	if other, err := provider(t, srv, nil).Create(ctx, createOf("c2")); err != nil || other.Status != wire.CloudActionStatusRefused {
		t.Fatalf("a second sandbox %+v %v", other, err)
	}
	if n := b.count("POST /v1/machines"); n != 1 {
		t.Fatalf("%d creates at InstaBox", n)
	}

	b.set(func() { b.machines = map[string]map[string]any{}; b.fail["GET list"] = [2]any{429, "rate_limited"} })
	_, err = provider(t, srv, nil).Create(ctx, createOf("c3"))
	if cloudkittest.Code(err) != wire.CloudErrorCodeRateLimited || b.count("POST /v1/machines") != 1 || !strings.Contains(err.Error(), "nothing was created") {
		t.Fatalf("a create without knowing what exists: %v", err)
	}
	cloudkittest.NoLeak(t, err.Error(), testKey)

	b.set(func() { delete(b.fail, "GET list"); b.fail["POST create"] = [2]any{403, "card_required"} })
	if _, err := provider(t, srv, nil).Create(ctx, createOf("c4")); cloudkittest.Code(err) != wire.CloudErrorCodeRefused || len(b.machines) != 0 {
		t.Fatalf("a create InstaBox wants a card for: %v", err)
	}

	// InstaBox makes the sandbox but its answer does not arrive: nothing is deleted, and the request again finds it.
	b.set(func() { delete(b.fail, "POST create"); b.createStall = 400 * time.Millisecond })
	short := func(c *config) {
		c.HTTP = cloudkit.NewHTTPClient(cloudkit.HTTPOptions{Timeout: 100 * time.Millisecond})
	}
	if _, err := provider(t, srv, short).Create(ctx, createOf("c5")); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a create whose answer was lost: %v", err)
	}
	time.Sleep(450 * time.Millisecond)
	b.set(func() { b.createStall = 0 })
	found, err := provider(t, srv, nil).Create(ctx, createOf("c5"))
	if err != nil || found.Instance == nil || len(b.machines) != 1 || b.count("DELETE") != 0 {
		t.Fatalf("after the lost answer %+v %v (%d sandboxes, %d deletes)", found, err, len(b.machines), b.count("DELETE"))
	}
}

// InstaBox made something other than what was asked: the sandbox its answer named is removed, and only that one.
func TestCreateNotWhatWasAsked(t *testing.T) {
	b, srv := newInstaBox(t)
	b.machine("mine", "stopped", nil)
	b.org["limits"].(map[string]any)["maxMachines"] = 5
	b.createSpec = map[string]any{"vcpus": 8, "memMiB": 16384, "persistentDiskGiB": 20}
	_, err := provider(t, srv, nil).Create(ctx, createOf("c1"))
	if cloudkittest.Code(err) != wire.CloudErrorCodeFailed || !strings.Contains(err.Error(), "removed again") {
		t.Fatalf("a larger sandbox %v", err)
	}
	if b.count("DELETE /v1/machines/mach_1") != 1 || b.count("DELETE") != 1 || b.machines["mine"] == nil {
		t.Fatalf("the rollback: %v", b.calls)
	}
	b.set(func() { b.createSpec, b.createPaid = nil, true })
	if _, err := provider(t, srv, nil).Create(ctx, createOf("c2")); err == nil || !strings.Contains(err.Error(), "billed") || b.count("DELETE /v1/machines/mach_2") != 1 {
		t.Fatalf("a billed sandbox where a free one was offered: %v", err)
	}
}

// Delete: unsaved work is unknown, the delete carries InstaBox's confirmation header, and one that was cut off is done
// after a restart.
func TestDelete(t *testing.T) {
	b, srv := newInstaBox(t)
	b.machine("a", "stopped", nil)
	b.machine("b", "stopped", nil)
	p := provider(t, srv, nil)
	d, err := p.Deletion(ctx, wire.CloudDeletionParams{Locale: "en", Instance: refOf("a")})
	if err != nil || d.Unsaved != wire.CloudUnsavedUnknown || len(d.Warnings) != 1 {
		t.Fatalf("deletion %+v %v", d, err)
	}
	cloudkittest.Valid(t, "cloud.deletion", d)
	res, err := p.Delete(ctx, wire.CloudDeleteParams{Locale: "en", Instance: refOf("a"), RequestID: "d1"})
	h := b.headers[len(b.headers)-1]
	if err != nil || res.Status != wire.CloudActionStatusAccepted || b.machines["a"] != nil || h.Get("X-Confirm-Delete") != "a" || h.Get("Idempotency-Key") != "delete-d1" {
		t.Fatalf("delete %+v %v %v", res, err, h)
	}
	b.set(func() { b.deleteDrop = true })
	if _, err := p.Delete(ctx, wire.CloudDeleteParams{Locale: "en", Instance: refOf("b"), RequestID: "d2"}); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a delete that was cut off: %v", err)
	}
	if res, err := provider(t, srv, nil).Delete(ctx, wire.CloudDeleteParams{Locale: "en", Instance: refOf("b"), RequestID: "d2"}); err != nil || res.Status != wire.CloudActionStatusDone {
		t.Fatalf("the same delete after a restart %+v %v", res, err)
	}
}

// The answer to a create was lost and InstaBox's list does not show the sandbox yet: the same request is sent again
// with the same Idempotency-Key, which InstaBox answers with the first create's sandbox, so there is still one.
func TestCreateSentAgainWithTheSameKey(t *testing.T) {
	b, srv := newInstaBox(t)
	b.listLags, b.createStall = true, 400*time.Millisecond
	dir := t.TempDir()
	a, _ := newAdapter(config{Keys: testKey, BaseURL: srv.URL, HTTP: cloudkit.NewHTTPClient(cloudkit.HTTPOptions{Timeout: 100 * time.Millisecond})})
	p := cloudkit.NewProvider(a, cloudkit.Options{ID: "instabox", StateDir: dir})
	if _, err := p.Create(ctx, createOf("c1")); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a create whose answer was lost: %v", err)
	}
	time.Sleep(450 * time.Millisecond)
	b.set(func() { b.createStall = 0 })
	again, _ := newAdapter(config{Keys: testKey, BaseURL: srv.URL})
	got, err := cloudkit.NewProvider(again, cloudkit.Options{ID: "instabox", StateDir: dir}).Create(ctx, createOf("c1"))
	if err != nil || got.Instance == nil || got.Instance.ID != "mach_1" || len(b.machines) != 1 || b.count("POST /v1/machines") != 2 {
		t.Fatalf("the create sent again %+v %v (%d sandboxes, %d creates sent)", got, err, len(b.machines), b.count("POST /v1/machines"))
	}
	for i, c := range b.calls {
		if c == "POST /v1/machines" && b.headers[i].Get("Idempotency-Key") != "c1" {
			t.Fatalf("create %d carried the key %q", i, b.headers[i].Get("Idempotency-Key"))
		}
	}
}

// The free plan holds one sandbox. A create made it and its answer was lost, so by now the workspace reads as full.
// The same request again is not answered with "the plan is full": while InstaBox's list does not show the sandbox
// yet, the create is sent again with the same key, which InstaBox answers with the sandbox the first one made; once
// it is listed it is found without asking. Another request is refused as full. There is one sandbox throughout.
func TestRetryWhenThePlanIsFull(t *testing.T) {
	b, srv := newInstaBox(t)
	b.createStall = 400 * time.Millisecond
	dir := t.TempDir()
	run := func(timeout time.Duration) *cloudkit.Provider {
		a, _ := newAdapter(config{Keys: testKey, BaseURL: srv.URL, HTTP: cloudkit.NewHTTPClient(cloudkit.HTTPOptions{Timeout: timeout})})
		return cloudkit.NewProvider(a, cloudkit.Options{ID: contribution, StateDir: dir})
	}
	if _, err := run(100*time.Millisecond).Create(ctx, createOf("c1")); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a create whose answer was lost: %v", err)
	}
	time.Sleep(450 * time.Millisecond)
	b.set(func() { b.createStall, b.listLags = 0, true })
	got, err := run(5*time.Second).Create(ctx, createOf("c1"))
	if err != nil || got.Instance == nil || got.Instance.ID != "mach_1" || b.count("POST /v1/machines") != 2 {
		t.Fatalf("the same request while the list lags and the plan reads as full: %+v %v", got, err)
	}
	b.set(func() { b.listLags = false })
	if got, err := run(5*time.Second).Create(ctx, createOf("c1")); err != nil || got.Instance == nil || got.Instance.ID != "mach_1" || b.count("POST /v1/machines") != 2 {
		t.Fatalf("the same request once it is listed, the plan full: %+v %v", got, err)
	}
	if other, err := run(5*time.Second).Create(ctx, createOf("c2")); err != nil || other.Status != wire.CloudActionStatusRefused {
		t.Fatalf("another request with the plan full: %+v %v", other, err)
	}
	if len(b.machines) != 1 {
		t.Fatalf("%d sandboxes", len(b.machines))
	}
}

// More sandboxes than are read: whether one of them is the account's own is then not known, so nothing is created.
// A list that ends within the pages read is read whole, across pages.
func TestCreateStopsWhenTheListIsNotReadWhole(t *testing.T) {
	b, srv := newInstaBox(t)
	b.perPage, b.extraUsed = 1, -100
	for i := range maxPages {
		b.machine(fmt.Sprintf("a-%d", i), "stopped", nil)
	}
	b.machine("z-marked", "stopped", map[string]any{"metadata": map[string]any{"persona": cloudkit.Marker("earlier")}})
	p := provider(t, srv, nil)
	_, err := p.Create(ctx, createOf("c1"))
	if err == nil || !strings.Contains(err.Error(), "nothing was created") || !strings.Contains(err.Error(), "more than 500") || b.count("POST /v1/machines") != 0 {
		t.Fatalf("a create over a list that was not read whole: %v", err)
	}
	b.set(func() { delete(b.machines, "a-0") })
	if res, err := p.Create(ctx, createOf("c1")); err != nil || res.Status != wire.CloudActionStatusRefused || !strings.Contains(res.Message, "already holds") {
		t.Fatalf("the marked sandbox on the last page read: %+v %v", res, err)
	}
}

// The same key under two names is refused; an account that cannot be read stays in the offers with why; and what
// running a sandbox costs is said for a hub that takes the line.
func TestAccountsAndBilling(t *testing.T) {
	b, srv := newInstaBox(t)
	if _, err := newAdapter(config{Keys: "a=" + testKey + "\nb=" + testKey}); err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("the same key under two names: %v", err)
	}
	b.machine("free", "stopped", nil)
	b.machine("paid", "stopped", map[string]any{"free": false})
	a, _ := newAdapter(config{Keys: "ok=" + testKey + "\nbroken=ibk_another_key_000000", BaseURL: srv.URL})
	r := &cloudkit.Redactor{}
	r.Add(testKey)
	p := cloudkit.NewProvider(a, cloudkit.Options{ID: contribution, Redactor: r, Billing: true})
	list, err := p.Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	if err != nil || len(list.Instances) != 2 || !list.Partial {
		t.Fatalf("list %+v %v", list, err)
	}
	cloudkittest.Valid(t, "cloud.instances", list)
	for _, in := range list.Instances {
		if want := map[wire.CloudInstanceID]string{"free": "never billed", "paid": "Billed to its workspace"}[in.ID]; !strings.Contains(in.Billing, want) {
			t.Errorf("%s: billing %q", in.ID, in.Billing)
		}
	}
	offers, err := p.Offers(ctx, wire.CloudOffersParams{Locale: "en"})
	if err != nil || len(offers.Offers) != 2 {
		t.Fatalf("offers %+v %v", offers, err)
	}
	for _, o := range offers.Offers {
		if (o.Account == "broken") != strings.Contains(o.Blocked, "could not be read") {
			t.Fatalf("the offer of %s: %+v", o.Account, o)
		}
	}
}
