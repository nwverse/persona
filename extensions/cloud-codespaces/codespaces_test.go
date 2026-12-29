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

const (
	testToken  = "github_pat_TESTTOKEN0123456789"
	otherToken = "github_pat_OTHERTOKEN987654321"
)

// github is a mock of the Codespaces REST API: the endpoints the adapter uses, with switches for the vendor's failures.
type github struct {
	mu       sync.Mutex
	t        *testing.T
	spaces   map[string]map[string]any
	machines []map[string]any
	billable map[string]any
	calls    []string
	bodies   []map[string]any
	n        int

	startStatus  int               // the status start answers (0: works)
	startHeader  map[string]string // headers of that answer
	createCPUs   int               // the cores of what create makes (0: the machine asked for)
	createStall  time.Duration     // create makes the codespace, then waits this long before answering
	deleteStatus int               // delete removes the codespace, then answers this (0: 202)
	listStatus   int
	listLags     bool           // the list does not show what was made yet
	createStatus int            // create makes the codespace, then answers this status instead of it
	createOwner  map[string]any // who pays for what create makes (nil: the billable owner of the repository)
	failToken    string         // every request with this token answers 500
	pages        []string       // the page of every list request
}

func newGitHub(t *testing.T) (*github, *httptest.Server) {
	g := &github{t: t, spaces: map[string]map[string]any{}, billable: map[string]any{"login": "me", "type": "User"},
		machines: []map[string]any{
			{"name": "basicLinux32gb", "display_name": "2 cores, 8 GB RAM, 32 GB storage", "cpus": 4, "memory_in_bytes": 16 << 30, "storage_in_bytes": 32 << 30, "operating_system": "linux"},
			{"name": "premiumLinux", "display_name": "16 cores", "cpus": 2, "memory_in_bytes": 8 << 30, "storage_in_bytes": 32 << 30, "operating_system": "linux"},
		}}
	srv := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(srv.Close)
	return g, srv
}

func (g *github) space(name, state string, cpus int, extra map[string]any) map[string]any {
	c := map[string]any{"name": name, "display_name": name, "state": state, "owner": map[string]any{"login": "me", "type": "User"},
		"billable_owner": map[string]any{"login": "me", "type": "User"}, "repository": map[string]any{"full_name": "me/sandbox"},
		"machine": map[string]any{"name": "m", "cpus": cpus, "memory_in_bytes": 8 << 30, "storage_in_bytes": 32 << 30},
		"web_url": "https://" + name + ".github.dev", "location": "WestUs2"}
	for k, v := range extra {
		c[k] = v
	}
	g.spaces[name] = c
	return c
}

func (g *github) count(prefix string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (g *github) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	fail := func(status int, msg string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": msg})
	}
	if auth := r.Header.Get("Authorization"); auth != "Bearer "+testToken && auth != "Bearer "+otherToken {
		g.mu.Unlock()
		fail(401, "Bad credentials")
		return
	} else if g.failToken != "" && auth == "Bearer "+g.failToken {
		g.mu.Unlock()
		fail(500, "this account is broken")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/user/codespaces/")
	name, verb, _ := strings.Cut(name, "/")
	var stall time.Duration
	switch {
	case r.Method == "GET" && r.URL.Path == "/user/codespaces":
		if g.listStatus != 0 {
			fail(g.listStatus, "list failed for "+testToken)
			break
		}
		list := []any{}
		for _, name := range slices.Sorted(maps.Keys(g.spaces)) {
			if !g.listLags {
				list = append(list, g.spaces[name])
			}
		}
		// Paged as GitHub pages: per_page at a time.
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		g.pages = append(g.pages, r.URL.Query().Get("page"))
		total := len(list)
		list = list[min((page-1)*per, total):min(page*per, total)]
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": total, "codespaces": list})
	case r.Method == "GET" && r.URL.Path == "/repos/me/sandbox/codespaces/machines":
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(g.machines), "machines": g.machines})
	case r.Method == "GET" && r.URL.Path == "/repos/me/sandbox/codespaces/new":
		_ = json.NewEncoder(w).Encode(map[string]any{"billable_owner": g.billable})
	case r.Method == "POST" && r.URL.Path == "/repos/me/sandbox/codespaces":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.bodies = append(g.bodies, body)
		g.n++
		cpus := g.createCPUs
		if cpus == 0 {
			for _, m := range g.machines {
				if m["name"] == body["machine"] {
					cpus = m["cpus"].(int)
				}
			}
		}
		owner := g.billable
		if g.createOwner != nil {
			owner = g.createOwner
		}
		c := g.space(fmt.Sprintf("space-%d", g.n), "Provisioning", cpus, map[string]any{"display_name": body["display_name"], "billable_owner": owner,
			"retention_period_minutes": body["retention_period_minutes"]})
		stall = g.createStall
		if g.createStatus != 0 {
			fail(g.createStatus, "Service unavailable")
		} else if stall == 0 {
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(c)
		}
	case g.spaces[name] == nil:
		fail(404, "Not Found")
	case r.Method == "GET" && verb == "":
		_ = json.NewEncoder(w).Encode(g.spaces[name])
	case r.Method == "POST" && verb == "start" && g.startStatus != 0:
		for k, v := range g.startHeader {
			w.Header().Set(k, v)
		}
		fail(g.startStatus, "start refused for token "+testToken)
	case r.Method == "POST" && (verb == "start" || verb == "stop"):
		g.spaces[name]["state"] = map[string]string{"start": "Starting", "stop": "ShuttingDown"}[verb]
		_ = json.NewEncoder(w).Encode(g.spaces[name])
	case r.Method == "DELETE" && verb == "":
		delete(g.spaces, name)
		if g.deleteStatus != 0 {
			fail(g.deleteStatus, "delete failed")
			break
		}
		w.WriteHeader(202)
	default:
		fail(404, "Not Found")
	}
	g.mu.Unlock()
	if stall > 0 {
		time.Sleep(stall)
	}
}

// provider is the adapter as the program runs it (a new one is the program after a restart).
func provider(t *testing.T, srv *httptest.Server, change func(*config)) *cloudkit.Provider {
	t.Helper()
	c := config{Tokens: testToken, Repository: "me/sandbox", NoPaymentMethod: []string{"default"}, BaseURL: srv.URL}
	if change != nil {
		change(&c)
	}
	a, err := newAdapter(c)
	if err != nil {
		t.Fatal(err)
	}
	return cloudkittest.Provider(a, nil, testToken)
}

func createOf(id string) wire.CloudCreateParams {
	return wire.CloudCreateParams{Contribution: "test", Locale: "en", Account: "default", Offer: offerID, Cost: wire.CloudCostFree, RequestID: wire.CloudRequestID(id)}
}

var ctx = context.Background()

// Listing: GitHub's states in the hub's words, a state the adapter does not know as unknown with GitHub's own word, a
// codespace an organization pays for visible as such and not started by default, and the answer within the schema.
func TestListAndStates(t *testing.T) {
	g, srv := newGitHub(t)
	g.space("run", "Available", 2, nil)
	g.space("off", "Shutdown", 2, map[string]any{"retention_expires_at": "2027-01-03T00:00:00Z"})
	g.space("odd", "Hibernating", 2, nil)
	g.space("org", "Shutdown", 4, map[string]any{"billable_owner": map[string]any{"login": "acme", "type": "Organization"}})
	p := provider(t, srv, nil)
	list, err := p.Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	if err != nil || len(list.Instances) != 4 {
		t.Fatalf("list %+v %v", list, err)
	}
	cloudkittest.NoLeak(t, string(cloudkittest.Valid(t, "cloud.instances", list)), testToken)
	by := map[wire.CloudInstanceID]wire.CloudInstance{}
	for _, in := range list.Instances {
		by[in.ID] = in
	}
	if by["run"].State != wire.CloudInstanceStateRunning || !cloudkit.Offers(by["run"].Actions, wire.CloudActionKindStop) || by["run"].Spec.Cpu != 2 ||
		by["run"].Spec.MemoryMb != 8192 || by["run"].ConsoleURL != "https://run.github.dev" {
		t.Errorf("a running codespace %+v", by["run"])
	}
	if by["off"].State != wire.CloudInstanceStateStopped || !cloudkit.Offers(by["off"].Actions, wire.CloudActionKindStart) || by["off"].Lifecycle == nil {
		t.Errorf("a stopped codespace %+v", by["off"])
	}
	if by["odd"].State != wire.CloudInstanceStateUnknown || !strings.Contains(by["odd"].StateDetail, "Hibernating") ||
		cloudkit.Offers(by["odd"].Actions, wire.CloudActionKindStart) {
		t.Errorf("an unknown state %+v", by["odd"])
	}
	if !strings.Contains(by["org"].StateDetail, "organization acme") || cloudkit.Offers(by["org"].Actions, wire.CloudActionKindStart) {
		t.Errorf("an organization-paid codespace %+v", by["org"])
	}
	ref := wire.CloudInstanceRef{Account: "default", ID: "org"}
	res, err := p.Action(ctx, wire.CloudActionParams{Locale: "en", Instance: ref, Action: wire.CloudActionKindStart, RequestID: "a1"})
	if err != nil || res.Status != wire.CloudActionStatusRefused || g.count("POST /user/codespaces/org/start") != 0 {
		t.Fatalf("starting an organization-paid codespace %+v %v", res, err)
	}
	if on := provider(t, srv, func(c *config) { c.OrgBilled = true }); true {
		if res, err := on.Action(ctx, wire.CloudActionParams{Locale: "en", Instance: ref, Action: wire.CloudActionKindStart, RequestID: "a2"}); err != nil || res.Status != wire.CloudActionStatusAccepted {
			t.Fatalf("with organization-paid codespaces on %+v %v", res, err)
		}
	}
	res, err = p.Action(ctx, wire.CloudActionParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: "run"}, Action: wire.CloudActionKindStop, RequestID: "a3"})
	if err != nil || res.Status != wire.CloudActionStatusAccepted || res.Instance.State != wire.CloudInstanceStateStopping {
		t.Fatalf("stop %+v %v", res, err)
	}
	if res, err := p.Action(ctx, wire.CloudActionParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: "off"}, Action: wire.CloudActionKindConsole, RequestID: "a4"}); err != nil || res.URL != "https://off.github.dev" {
		t.Fatalf("console %+v %v", res, err)
	}
}

// GitHub's failures in the hub's codes: the included usage used up, a token without the permission, a rate limit (as
// 429 and as GitHub's 403 with its headers), a codespace that is gone; and the token never leaves in an error.
func TestVendorErrors(t *testing.T) {
	g, srv := newGitHub(t)
	g.space("off", "Shutdown", 2, nil)
	start := func(id string) error {
		_, err := provider(t, srv, nil).Action(ctx, wire.CloudActionParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: "off"},
			Action: wire.CloudActionKindStart, RequestID: wire.CloudRequestID(id)})
		return err
	}
	for _, tc := range []struct {
		status int
		header map[string]string
		want   wire.CloudErrorCode
	}{
		{402, nil, wire.CloudErrorCodeCapacity},
		{403, nil, wire.CloudErrorCodeNotSignedIn},
		{403, map[string]string{"X-RateLimit-Remaining": "0"}, wire.CloudErrorCodeRateLimited},
		{403, map[string]string{"Retry-After": "60"}, wire.CloudErrorCodeRateLimited},
		{429, nil, wire.CloudErrorCodeRateLimited},
		{409, nil, wire.CloudErrorCodeInvalidState},
	} {
		g.mu.Lock()
		g.startStatus, g.startHeader = tc.status, tc.header
		g.mu.Unlock()
		err := start(fmt.Sprint("s", tc.status, len(tc.header)))
		if cloudkittest.Code(err) != tc.want {
			t.Errorf("%d %v: %v, want %s", tc.status, tc.header, err, tc.want)
		}
		cloudkittest.NoLeak(t, err.Error(), testToken)
		if !strings.Contains(err.Error(), "[redacted]") {
			t.Errorf("%d: the vendor's words were dropped rather than redacted: %v", tc.status, err)
		}
	}
	if _, err := provider(t, srv, nil).Instance(ctx, wire.CloudInstanceParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: "gone"}}); cloudkittest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Errorf("a codespace that is gone: %v", err)
	}
	bad, _ := newAdapter(config{Tokens: "wrong-token-000000", BaseURL: srv.URL})
	if _, err := cloudkittest.Provider(bad, nil).Instances(ctx, wire.CloudInstancesParams{Locale: "en"}); cloudkittest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Errorf("a refused token: %v", err)
	}
}

// The offer: the machine with two cores by GitHub's own number, whatever it is called; free only on the user's word
// about the payment method; blocked, never upgraded, when there is no 2-core machine or an organization would pay.
func TestOffers(t *testing.T) {
	g, srv := newGitHub(t)
	offer := func(change func(*config)) wire.CloudOffer {
		t.Helper()
		list, err := provider(t, srv, change).Offers(ctx, wire.CloudOffersParams{Locale: "en"})
		if err != nil || len(list.Offers) != 1 {
			t.Fatalf("offers %+v %v", list, err)
		}
		cloudkittest.Valid(t, "cloud.offers", list)
		return list.Offers[0]
	}
	o := offer(nil)
	if o.Cost != wire.CloudCostFree || o.Blocked != "" || o.Spec.Size != "premiumLinux" || o.Spec.Cpu != 2 || o.IdleStopMinutes != 30 ||
		o.ExpiresAfterMinutes != 7*24*60 || len(o.Notes) != 3 || !strings.Contains(o.CostDetail, "unknown") {
		t.Fatalf("the free offer %+v", o)
	}
	if o := offer(func(c *config) { c.NoPaymentMethod = nil }); o.Cost != wire.CloudCostUnknown || !strings.Contains(o.CostDetail, "Unknown") {
		t.Fatalf("without the user's word on the payment method %+v", o)
	}
	if o := offer(func(c *config) { c.IdleMinutes, c.RetentionDays = 999, 99 }); o.IdleStopMinutes != 240 || o.ExpiresAfterMinutes != 30*24*60 {
		t.Fatalf("settings outside GitHub's ranges %+v", o)
	}
	g.mu.Lock()
	g.billable = map[string]any{"login": "acme", "type": "Organization"}
	g.mu.Unlock()
	if o := offer(nil); o.Blocked == "" || o.Cost != wire.CloudCostPaid {
		t.Fatalf("an organization-paid repository %+v", o)
	}
	if o := offer(func(c *config) { c.OrgBilled = true }); o.Blocked != "" || o.Cost != wire.CloudCostPaid {
		t.Fatalf("with organization-paid codespaces on %+v", o)
	}
	g.mu.Lock()
	g.billable, g.machines = map[string]any{"login": "me", "type": "User"}, g.machines[:1]
	g.mu.Unlock()
	p := provider(t, srv, nil)
	if o := offer(nil); o.Blocked == "" || o.Spec != nil {
		t.Fatalf("no 2-core machine %+v", o)
	}
	if res, err := p.Create(ctx, createOf("c1")); err != nil || res.Status != wire.CloudActionStatusRefused || g.count("POST /repos/") != 0 {
		t.Fatalf("a create without a 2-core machine %+v %v", res, err)
	}
	if list, err := provider(t, srv, func(c *config) { c.Repository = "" }).Offers(ctx, wire.CloudOffersParams{}); err != nil || len(list.Offers) != 0 {
		t.Fatalf("without a repository %+v %v", list, err)
	}
}

// Create: what is asked of GitHub, the answer within the schema, the same request and a second request, a lost answer
// found again after a restart, and an account that cannot be read.
func TestCreate(t *testing.T) {
	g, srv := newGitHub(t)
	p := provider(t, srv, nil)
	params := createOf("c1")
	params.Name = "worker"
	res, err := p.Create(ctx, params)
	if err != nil || res.Status != wire.CloudActionStatusAccepted || res.Instance == nil || res.Instance.ID != "space-1" {
		t.Fatalf("create %+v %v", res, err)
	}
	cloudkittest.Valid(t, "cloud.create", res)
	body := g.bodies[0]
	if body["machine"] != "premiumLinux" || body["idle_timeout_minutes"] != 30.0 || body["retention_period_minutes"] != 10080.0 ||
		body["multi_repo_permissions_opt_out"] != true || body["display_name"] != cloudkit.Marker("c1")+" worker" {
		t.Fatalf("the request to GitHub %v", body)
	}
	if again, err := provider(t, srv, nil).Create(ctx, params); err != nil || again.Instance.ID != "space-1" {
		t.Fatalf("the same request after a restart %+v %v", again, err)
	}
	if other, err := provider(t, srv, nil).Create(ctx, createOf("c2")); err != nil || other.Status != wire.CloudActionStatusRefused {
		t.Fatalf("a second sandbox %+v %v", other, err)
	}
	if n := g.count("POST /repos/"); n != 1 {
		t.Fatalf("%d creates at GitHub", n)
	}

	// The account cannot be read: nothing is created, and the token does not leave with the error.
	g.mu.Lock()
	g.spaces, g.listStatus = map[string]map[string]any{}, 500
	g.mu.Unlock()
	_, err = provider(t, srv, nil).Create(ctx, createOf("c3"))
	if err == nil || g.count("POST /repos/") != 1 || !strings.Contains(err.Error(), "nothing was created") {
		t.Fatalf("a create without knowing what exists: %v", err)
	}
	cloudkittest.NoLeak(t, err.Error(), testToken)

	// GitHub makes the codespace but its answer does not arrive: nothing is deleted, and the request again finds it.
	g.mu.Lock()
	g.listStatus, g.createStall = 0, 400*time.Millisecond
	g.mu.Unlock()
	short := func(c *config) {
		c.HTTP = cloudkit.NewHTTPClient(cloudkit.HTTPOptions{Timeout: 100 * time.Millisecond})
	}
	if _, err := provider(t, srv, short).Create(ctx, createOf("c4")); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a create whose answer was lost: %v", err)
	}
	time.Sleep(450 * time.Millisecond)
	g.mu.Lock()
	g.createStall = 0
	g.mu.Unlock()
	found, err := provider(t, srv, nil).Create(ctx, createOf("c4"))
	if err != nil || found.Instance == nil || found.Instance.ID != "space-2" || g.count("POST /repos/") != 2 || g.count("DELETE") != 0 {
		t.Fatalf("after the lost answer %+v %v (%d creates, %d deletes)", found, err, g.count("POST /repos/"), g.count("DELETE"))
	}
}

// GitHub made something other than what was asked: the codespace its answer named is removed, and only that one.
func TestCreateNotWhatWasAsked(t *testing.T) {
	g, srv := newGitHub(t)
	g.space("mine", "Shutdown", 2, nil)
	g.createCPUs = 4
	_, err := provider(t, srv, nil).Create(ctx, createOf("c1"))
	if cloudkittest.Code(err) != wire.CloudErrorCodeFailed || !strings.Contains(err.Error(), "removed again") {
		t.Fatalf("a 4-core codespace %v", err)
	}
	if g.count("DELETE /user/codespaces/space-1") != 1 || g.count("DELETE") != 1 || g.spaces["mine"] == nil {
		t.Fatalf("the rollback: %v", g.calls)
	}
	g.createCPUs, g.billable = 0, map[string]any{"login": "acme", "type": "Organization"}
	// The offer is blocked first when an organization pays, so GitHub hears nothing.
	if res, err := provider(t, srv, nil).Create(ctx, createOf("c2")); err != nil || res.Status != wire.CloudActionStatusRefused || g.count("POST /repos/") != 1 {
		t.Fatalf("an organization-paid create %+v %v", res, err)
	}
}

// Delete: what would be lost from GitHub's git status, the delete itself, and one that was cut off.
func TestDelete(t *testing.T) {
	g, srv := newGitHub(t)
	g.space("dirty", "Shutdown", 2, map[string]any{"git_status": map[string]any{"ahead": 2, "has_unpushed_changes": true, "has_uncommitted_changes": true}})
	g.space("clean", "Shutdown", 2, map[string]any{"git_status": map[string]any{"ahead": 0}})
	g.space("blank", "Shutdown", 2, nil)
	p := provider(t, srv, nil)
	for name, want := range map[string]wire.CloudUnsaved{"dirty": wire.CloudUnsavedYes, "clean": wire.CloudUnsavedNo, "blank": wire.CloudUnsavedUnknown} {
		d, err := p.Deletion(ctx, wire.CloudDeletionParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: wire.CloudInstanceID(name)}})
		if err != nil || d.Unsaved != want || len(d.Warnings) != 1 {
			t.Errorf("%s: %+v %v, want %s", name, d, err, want)
		}
		cloudkittest.Valid(t, "cloud.deletion", d)
	}
	del := func(p *cloudkit.Provider, name, id string) (wire.CloudActionResult, error) {
		return p.Delete(ctx, wire.CloudDeleteParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: wire.CloudInstanceID(name)}, RequestID: wire.CloudRequestID(id)})
	}
	if res, err := del(p, "clean", "d1"); err != nil || res.Status != wire.CloudActionStatusAccepted || g.spaces["clean"] != nil {
		t.Fatalf("delete %+v %v", res, err)
	}
	g.mu.Lock()
	g.deleteStatus = 500
	g.mu.Unlock()
	if _, err := del(p, "blank", "d2"); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a delete that was cut off: %v", err)
	}
	if res, err := del(provider(t, srv, nil), "blank", "d2"); err != nil || res.Status != wire.CloudActionStatusDone {
		t.Fatalf("the same delete after a restart %+v %v", res, err)
	}
}

// GitHub has no idempotency key for a create. When the answer was lost and GitHub's list does not show the codespace
// yet, the same request only looks: it says the outcome is still unknown and sends no second create, also after the
// program restarted, since the attempt is kept in the extension's data directory. Once the list shows the codespace
// the request is answered with it.
func TestCreateWithoutAnAnswerOnlyLooks(t *testing.T) {
	g, srv := newGitHub(t)
	g.listLags, g.createStall = true, 400*time.Millisecond
	dir := t.TempDir()
	run := func(timeout time.Duration) *cloudkit.Provider {
		a, err := newAdapter(config{Tokens: testToken, Repository: "me/sandbox", NoPaymentMethod: []string{"default"}, BaseURL: srv.URL,
			HTTP: cloudkit.NewHTTPClient(cloudkit.HTTPOptions{Timeout: timeout})})
		if err != nil {
			t.Fatal(err)
		}
		return cloudkit.NewProvider(a, cloudkit.Options{ID: contribution, StateDir: dir})
	}
	first := run(100 * time.Millisecond)
	if _, err := first.Create(ctx, createOf("c1")); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a create whose answer was lost: %v", err)
	}
	time.Sleep(450 * time.Millisecond)
	g.mu.Lock()
	g.createStall = 0
	g.mu.Unlock()
	for _, again := range []*cloudkit.Provider{first, run(5 * time.Second)} {
		if _, err := again.Create(ctx, createOf("c1")); err == nil || !strings.Contains(err.Error(), "still unknown") {
			t.Fatalf("the same request while the list lags: %v", err)
		}
		if other, err := again.Create(ctx, createOf("c2")); err != nil || other.Status != wire.CloudActionStatusRefused {
			t.Fatalf("another request meanwhile %+v %v", other, err)
		}
	}
	if n := g.count("POST /repos/"); n != 1 {
		t.Fatalf("%d creates at GitHub", n)
	}
	g.mu.Lock()
	g.listLags = false
	g.mu.Unlock()
	if got, err := run(5*time.Second).Create(ctx, createOf("c1")); err != nil || got.Instance == nil || got.Instance.ID != "space-1" || g.count("POST /repos/") != 1 {
		t.Fatalf("once the list shows it %+v %v", got, err)
	}
}

// Two GitHub accounts, and the user said of one only that it has no payment method: the other's offer is of unknown
// cost, and a create that was agreed to as free creates nothing in it. A setting that names an account without a
// token, and the same token under two names, are refused when the provider is set up.
func TestPaymentMethodIsSaidPerAccount(t *testing.T) {
	g, srv := newGitHub(t)
	two := func(c *config) { c.Tokens, c.NoPaymentMethod = "a="+testToken+"\nb="+otherToken, []string{"a"} }
	p := provider(t, srv, two)
	list, err := p.Offers(ctx, wire.CloudOffersParams{Locale: "en"})
	if err != nil || len(list.Offers) != 2 {
		t.Fatalf("offers %+v %v", list, err)
	}
	cost := map[wire.CloudAccountID]wire.CloudCost{}
	for _, o := range list.Offers {
		cost[o.Account] = o.Cost
	}
	if cost["a"] != wire.CloudCostFree || cost["b"] != wire.CloudCostUnknown {
		t.Fatalf("the offers' costs %v", cost)
	}
	params := createOf("c1")
	params.Account = "b"
	if res, err := p.Create(ctx, params); err != nil || res.Status != wire.CloudActionStatusRefused || g.count("POST /repos/") != 0 {
		t.Fatalf("a free create in the account that was not named %+v %v", res, err)
	}
	params.Account = "a"
	if res, err := p.Create(ctx, params); err != nil || res.Instance == nil {
		t.Fatalf("a free create in the account that was named %+v %v", res, err)
	}
	if _, err := newAdapter(config{Tokens: testToken, NoPaymentMethod: []string{"work"}}); err == nil {
		t.Fatal("a setting that names an account without a token was taken")
	}
	if _, err := newAdapter(config{Tokens: "a=" + testToken + "\nb=" + testToken}); err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("the same token under two names: %v", err)
	}
	// An account that cannot be read stays in the list, with why, beside the one that can.
	g.mu.Lock()
	g.failToken = otherToken
	g.mu.Unlock()
	list, err = provider(t, srv, two).Offers(ctx, wire.CloudOffersParams{Locale: "en"})
	if err != nil || len(list.Offers) != 2 {
		t.Fatalf("offers with one account broken %+v %v", list, err)
	}
	for _, o := range list.Offers {
		if (o.Account == "b") != (o.Blocked != "") || (o.Account == "b" && !strings.Contains(o.Blocked, "could not be read")) {
			t.Fatalf("the offer of %s: %+v", o.Account, o)
		}
	}
}

// Who pays must be the person, as GitHub names them. A payer GitHub leaves out, or does not type, makes the offer of
// unknown cost and blocked. With organization-paid codespaces on, an offer that read as the person's own and free is
// not kept when GitHub made it at an organization's expense: that one codespace is removed again.
func TestPayerMustBeThePerson(t *testing.T) {
	g, srv := newGitHub(t)
	for what, owner := range map[string]map[string]any{"left out": {}, "without a type": {"login": "me"}, "without a name": {"type": "User"}} {
		g.mu.Lock()
		g.billable = owner
		g.mu.Unlock()
		p := provider(t, srv, nil)
		list, err := p.Offers(ctx, wire.CloudOffersParams{Locale: "en"})
		if err != nil || len(list.Offers) != 1 || list.Offers[0].Cost != wire.CloudCostUnknown || list.Offers[0].Blocked == "" {
			t.Fatalf("a payer %s: %+v %v", what, list, err)
		}
		if res, err := p.Create(ctx, createOf("c-"+what)); err != nil || res.Status != wire.CloudActionStatusRefused || g.count("POST /repos/") != 0 {
			t.Fatalf("a create with a payer %s: %+v %v", what, res, err)
		}
	}
	g.mu.Lock()
	g.billable, g.createOwner = map[string]any{"login": "me", "type": "User"}, map[string]any{"login": "acme", "type": "Organization"}
	g.mu.Unlock()
	_, err := provider(t, srv, func(c *config) { c.OrgBilled = true }).Create(ctx, createOf("c1"))
	if err == nil || !strings.Contains(err.Error(), "not the one paying") || !strings.Contains(err.Error(), "remov") || g.count("DELETE /user/codespaces/space-1") != 1 {
		t.Fatalf("a free offer that GitHub made at an organization's expense: %v (%v)", err, g.calls)
	}
	g.mu.Lock()
	g.createOwner = map[string]any{}
	g.mu.Unlock()
	if _, err := provider(t, srv, nil).Create(ctx, createOf("c2")); err == nil || g.count("DELETE /user/codespaces/space-2") != 1 {
		t.Fatalf("a codespace whose payer GitHub left out: %v", err)
	}
}

// A codespace whose retention period is 0 is deleted by GitHub the moment it stops. It offers no stop and says why;
// a stop that was agreed to before the period became 0 is refused; one with a period, or without GitHub saying, stops.
func TestStopThatWouldDelete(t *testing.T) {
	g, srv := newGitHub(t)
	g.space("zero", "Available", 2, map[string]any{"retention_period_minutes": 0})
	g.space("kept", "Available", 2, map[string]any{"retention_period_minutes": 43200})
	g.space("unsaid", "Available", 2, map[string]any{"retention_period_minutes": nil})
	p := provider(t, srv, nil)
	list, _ := p.Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	for _, in := range list.Instances {
		stops := cloudkit.Offers(in.Actions, wire.CloudActionKindStop)
		if stops != (in.ID != "zero") || (in.ID == "zero") != strings.Contains(in.StateDetail, "deletes it at once") {
			t.Errorf("%s: stop offered %v, %q", in.ID, stops, in.StateDetail)
		}
	}
	stop := func(id, rid string) (wire.CloudActionResult, error) {
		return p.Action(ctx, wire.CloudActionParams{Locale: "en", Instance: wire.CloudInstanceRef{Account: "default", ID: wire.CloudInstanceID(id)},
			Action: wire.CloudActionKindStop, RequestID: wire.CloudRequestID(rid)})
	}
	// The person agreed to stop "kept"; GitHub's retention period for it is 0 by the time the stop runs.
	g.mu.Lock()
	g.spaces["kept"]["retention_period_minutes"] = 0
	g.mu.Unlock()
	for _, id := range []string{"zero", "kept"} {
		if res, err := stop(id, "s-"+id); err != nil || res.Status != wire.CloudActionStatusRefused || !strings.Contains(res.Message, "deletes it the moment it stops") {
			t.Fatalf("a stop of %s %+v %v", id, res, err)
		}
	}
	if n := g.count("POST /user/codespaces/"); n != 0 {
		t.Fatalf("GitHub heard %d stops", n)
	}
	if res, err := stop("unsaid", "s3"); err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("a stop where GitHub does not say %+v %v", res, err)
	}
	// A new codespace is never asked for with 0: the setting left empty, or put to 0, is the default of 7 days.
	if _, err := provider(t, srv, func(c *config) { c.RetentionDays = 0 }).Create(ctx, createOf("c1")); err != nil || g.bodies[0]["retention_period_minutes"] != 10080.0 {
		t.Fatalf("the retention period asked for: %v %v", g.bodies, err)
	}
	var m struct {
		Configuration struct {
			Properties map[string]struct{ Minimum *int } `json:"properties"`
		} `json:"configuration"`
	}
	if json.Unmarshal(manifest, &m) != nil || m.Configuration.Properties["retention_days"].Minimum == nil || *m.Configuration.Properties["retention_days"].Minimum != 1 {
		t.Fatal("the retention setting must not take 0")
	}
}

// More codespaces than are read: whether one of them is the account's sandbox is then not known, so nothing is
// created. (The marked one is on the page after the last one read.)
func TestCreateStopsWhenTheListIsNotReadWhole(t *testing.T) {
	g, srv := newGitHub(t)
	for i := range perPage * maxPages {
		g.space(fmt.Sprintf("a-%04d", i), "Shutdown", 2, nil)
	}
	g.space("z-marked", "Shutdown", 2, map[string]any{"display_name": cloudkit.Marker("earlier") + " sandbox"})
	_, err := provider(t, srv, nil).Create(ctx, createOf("c1"))
	if err == nil || !strings.Contains(err.Error(), "nothing was created") || !strings.Contains(err.Error(), "more than 500") || g.count("POST /repos/") != 0 {
		t.Fatalf("a create over a list that was not read whole: %v", err)
	}
	if !slices.Contains(g.pages, "5") || slices.Contains(g.pages, "6") {
		t.Fatalf("pages read %v", g.pages)
	}
}

// GitHub answers 503 to a create. It does not say that nothing was made, so the outcome is unknown: the same request
// only looks, and does not create again while the list does not show the codespace.
func TestCreate503IsAnUnknownOutcome(t *testing.T) {
	g, srv := newGitHub(t)
	g.createStatus, g.listLags = 503, true
	dir := t.TempDir()
	run := func() *cloudkit.Provider {
		a, _ := newAdapter(config{Tokens: testToken, Repository: "me/sandbox", NoPaymentMethod: []string{"default"}, BaseURL: srv.URL})
		return cloudkit.NewProvider(a, cloudkit.Options{ID: contribution, StateDir: dir})
	}
	if _, err := run().Create(ctx, createOf("c1")); cloudkittest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("a create answered 503: %v", err)
	}
	g.mu.Lock()
	g.createStatus = 0
	g.mu.Unlock()
	if _, err := run().Create(ctx, createOf("c1")); err == nil || !strings.Contains(err.Error(), "still unknown") || g.count("POST /repos/") != 1 {
		t.Fatalf("the same request after the 503: %v (%d creates)", err, g.count("POST /repos/"))
	}
}

// What running a codespace costs, for a hub that takes the line: the organization that pays, the user's own word on
// the payment method, and nothing where GitHub does not say who pays.
func TestBilling(t *testing.T) {
	g, srv := newGitHub(t)
	g.space("mine", "Shutdown", 2, nil)
	g.space("org", "Shutdown", 2, map[string]any{"billable_owner": map[string]any{"login": "acme", "type": "Organization"}})
	g.space("unsaid", "Shutdown", 2, map[string]any{"billable_owner": map[string]any{}})
	a, _ := newAdapter(config{Tokens: testToken, NoPaymentMethod: []string{"default"}, BaseURL: srv.URL})
	list, err := cloudkit.NewProvider(a, cloudkit.Options{ID: contribution, Billing: true}).Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	cloudkittest.Valid(t, "cloud.instances", list)
	for _, in := range list.Instances {
		want := map[wire.CloudInstanceID]string{"mine": "no payment method", "org": "organization acme", "unsaid": ""}[in.ID]
		if (want == "") != (in.Billing == "") || !strings.Contains(in.Billing, want) {
			t.Errorf("%s: billing %q", in.ID, in.Billing)
		}
	}
}
