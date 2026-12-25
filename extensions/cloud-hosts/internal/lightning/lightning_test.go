package lightning

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/coretest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testKey = "lit_sa_test-key-000001"

// fake is Lightning's API as the SDK's source shows it. Every answer it gives passes hook first, when one is set.
type fake struct {
	*httptest.Server
	t *testing.T

	mu     sync.Mutex
	tokens int    // access tokens issued
	valid  string // the one accepted now
	life   int    // expires_in
	counts map[string]int
	bodies map[string]string
	hook   func(w http.ResponseWriter, r *http.Request) bool // true: it answered
	answer map[string]string                                 // GET path?page_token → body
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, life: 3600, counts: map[string]int{}, bodies: map[string]string{}, answer: map[string]string{
		"/v1/memberships": `{"memberships":[{"projectId":"ts1","balance":11.5,"freeCreditsEnabled":true,
			"nextFreeCreditsGrant":"2027-01-01T00:00:00Z","currentStorageBytes":"6200000000","freeStorageBytes":"10000000000"}]}`,
		"/v1/projects/ts1":                  `{"id":"ts1","projectSettings":{"startStudioOnSpotInstance":true}}`,
		"/v1/projects/ts1/cloudspaces":      `{"cloudspaces":[` + stopped + `]}`,
		"/v1/projects/ts1/cloudspaces/st-1": stopped,
	}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

const stopped = `{"id":"st-1","name":"dev","displayName":"Dev box","stopReason":"USER_STOP_WORKLOAD_REASON_AUTO_SLEEP",
	"codeConfig":{"computeConfig":{"name":"cpu-4"}},"codeStatus":{}}`

func inPhase(phase, more string) string {
	return `{"id":"st-1","name":"dev","codeConfig":{"computeConfig":{"name":"cpu-4"}},"codeStatus":{"inUse":{"phase":"` + phase + `"` + more + `}}}`
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	what := r.Method + " " + r.URL.Path
	f.counts[what]++
	f.bodies[what] = string(raw)
	if f.hook != nil && f.hook(w, r) {
		return
	}
	if what == "POST /oidc/token" {
		if string(raw) != "client_secret="+testKey+"&grant_type=client_credentials" {
			f.t.Errorf("token request %q", raw)
		}
		f.tokens++
		f.valid = fmt.Sprintf("access-token-%04d", f.tokens)
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":%d}`, f.valid, f.life)
		return
	}
	if strings.Contains(r.Header.Get("Authorization")+r.URL.String()+string(raw), testKey) {
		f.t.Errorf("the key itself went to %s", what)
	}
	if r.Header.Get("Authorization") != "Bearer "+f.valid {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"message":"bad %s"}`, r.Header.Get("Authorization"))
		return
	}
	key := r.URL.Path
	if p := r.URL.Query().Get("page_token"); p != "" {
		key += "?" + p
	}
	body, ok := f.answer[key]
	switch {
	case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/start") || strings.HasSuffix(r.URL.Path, "/stop")):
		fmt.Fprint(w, `{}`)
	case r.Method == http.MethodGet && ok:
		fmt.Fprint(w, body)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"not found"}`)
	}
}

func (f *fake) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fake) count(what string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[what]
}

func (f *fake) provider(secret string) *core.Provider {
	f.t.Helper()
	a, err := New(Config{Tokens: secret, BaseURL: f.URL, HTTP: f.Client()})
	if err != nil {
		f.t.Fatal(err)
	}
	a.(*adapter).look = time.Millisecond
	return coretest.Provider(a, nil)
}

var ref = wire.CloudInstanceRef{Account: "default", ID: "ts1/st-1"}

func read(t *testing.T, p *core.Provider, locale string) wire.CloudInstance {
	t.Helper()
	in, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: ref, Locale: locale})
	if err != nil {
		t.Fatal(err)
	}
	coretest.Valid(t, "cloud.instance", in)
	return in
}

func act(p *core.Provider, kind wire.CloudActionKind, id string) (wire.CloudActionResult, error) {
	return p.Action(context.Background(), wire.CloudActionParams{Instance: ref, Action: kind, RequestID: wire.CloudRequestID(id), Locale: "en"})
}

func TestKeys(t *testing.T) {
	for _, bad := range []string{"", "personal-api-key", "lit_sa_", "lit_sa_a b", "ok=lit_sa_good1\nold=abcdef"} {
		if _, err := New(Config{Tokens: bad}); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
			t.Errorf("%q: %v", bad, err)
		} else {
			coretest.NoLeak(t, err.Error(), "personal-api-key", "abcdef")
		}
	}
}

func TestStates(t *testing.T) {
	start, stop := wire.CloudActionKindStart, wire.CloudActionKindStop
	for _, c := range []struct {
		phase string
		state wire.CloudInstanceState
		offer wire.CloudActionKind
	}{
		{"", wire.CloudInstanceStateStopped, start},
		{phasePrefix + "STOPPED", wire.CloudInstanceStateStopped, start},
		{phasePrefix + "RUNNING", wire.CloudInstanceStateRunning, stop},
		{phasePrefix + "PENDING", wire.CloudInstanceStateStarting, stop},
		{phasePrefix + "IMAGE_BUILDING", wire.CloudInstanceStateStarting, stop},
		{phasePrefix + "STOPPING", wire.CloudInstanceStateStopping, ""},
		{phasePrefix + "DELETED", wire.CloudInstanceStateTerminated, ""},
		{phasePrefix + "FAILED", wire.CloudInstanceStateUnknown, ""},
		{phasePrefix + "UNSPECIFIED", wire.CloudInstanceStateUnknown, ""},
		{"SOMETHING_NEW", wire.CloudInstanceStateUnknown, ""},
	} {
		f := newFake(t)
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(c.phase, "")
		in := read(t, f.provider(testKey), "en")
		if in.State != c.state {
			t.Errorf("%q: state %s, want %s", c.phase, in.State, c.state)
		}
		for _, kind := range []wire.CloudActionKind{start, stop} {
			if core.Offers(in.Actions, kind) != (kind == c.offer) {
				t.Errorf("%q: offers %v, want only %q", c.phase, in.Actions, c.offer)
			}
		}
		if c.state == wire.CloudInstanceStateUnknown && !strings.Contains(in.StateDetail, strings.TrimPrefix(c.phase, phasePrefix)) {
			t.Errorf("%q: the detail does not say it: %q", c.phase, in.StateDetail)
		}
	}
}

func TestEvictedIsPreempted(t *testing.T) {
	f := newFake(t)
	f.answer["/v1/projects/ts1/cloudspaces/st-1"] = strings.Replace(stopped, "AUTO_SLEEP", "EVICTED_SPOT", 1)
	if in := read(t, f.provider(testKey), "en"); in.State != wire.CloudInstanceStatePreempted || !core.Offers(in.Actions, wire.CloudActionKindStart) {
		t.Fatalf("%+v", in)
	}
}

func TestOutOfCredits(t *testing.T) {
	for reason, want := range map[string]string{"ORGANIZATION_OUT_OF_FUNDS": "已停止：组织额度用完", "TEAMSPACE_OUT_OF_FUNDS": "已停止：额度用完", "OUT_OF_FUNDS": "已停止：额度用完"} {
		f := newFake(t)
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = strings.Replace(stopped, "AUTO_SLEEP", reason, 1)
		if d := read(t, f.provider(testKey), "zh-Hans").StateDetail; !strings.HasPrefix(d, want+" · ") {
			t.Errorf("%s: %q", reason, d)
		}
	}
}

func TestDetail(t *testing.T) {
	f := newFake(t)
	p := f.provider(testKey)
	in := read(t, p, "en")
	if want := "Went to sleep after being idle · Without Persona Link in ~/.lightning_studio/on_start.sh, it may use credits and stay offline · " +
		"Saved machine cpu-4, may start on the default one (price not reported) · Balance reported: 11.5 · " +
		"next free credits 2027-01-01 · storage used 6.2 GB (10.0 GB free)"; in.StateDetail != want {
		t.Errorf("stopped:\n got %q\nwant %q", in.StateDetail, want)
	}
	if in.DisplayName != "Dev box" || in.Spec != nil || in.ConsoleURL != consoleURL {
		t.Errorf("%+v", in)
	}
	if zh := read(t, p, "zh-Hans").StateDetail; zh != "闲置后自动休眠 · 没把 Persona Link 写进 ~/.lightning_studio/on_start.sh 时，开机可能花了额度却仍然离线 · "+
		"保存的机型 cpu-4，实际可能用默认机型（价格未报告） · 报告的余额：11.5 · 下次赠送额度 2027-01-01 · 已用存储 6.2 GB（免费 10.0 GB）" {
		t.Errorf("zh: %q", zh)
	}

	// Running: the machine in use and its price, the addresses, and that Persona Link needs the start script.
	f.set(func() {
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(phasePrefix+"RUNNING",
			`,"computeConfig":{"name":"lit-t4-1","spot":true},"price":0.55,"instanceRegion":"us-east-1","publicIpAddress":"192.0.2.7","privateIpAddress":"10.0.0.7"`)
	})
	in = read(t, p, "en")
	for _, want := range []string{"on_start.sh", "Machine lit-t4-1 (price reported: 0.55)", "Balance reported: 11.5"} {
		if !strings.Contains(in.StateDetail, want) {
			t.Errorf("running: %q lacks %q", in.StateDetail, want)
		}
	}
	if in.Region != "us-east-1" || !slices.Equal(in.PublicIps, []string{"192.0.2.7"}) || in.Lifecycle == nil || !in.Lifecycle.Spot || in.Spec.Size != "lit-t4-1" {
		t.Errorf("running: %+v", in)
	}
	f.set(func() {
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(phasePrefix+"RUNNING", `,"free":true`)
	})
	if d := read(t, p, "en").StateDetail; !strings.Contains(d, "Machine cpu-4 (marked free by Lightning)") {
		t.Errorf("free: %q", d)
	}

	// What Lightning leaves out, or writes in a way this version does not read, is left out and never made up.
	f.set(func() {
		f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1","balance":{"units":"1"},"nextFreeCreditsGrant":"soon"}]}`
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = `{"id":"st-1","stopDetail":"The disk was full."}`
	})
	if d := read(t, p, "en").StateDetail; d != "The disk was full. · Without Persona Link in ~/.lightning_studio/on_start.sh, it may use credits and stay offline · Machine type and price not reported" {
		t.Errorf("sparse: %q", d)
	}

	// The credits come from a second request: the Studio is answered without them.
	f.set(func() { delete(f.answer, "/v1/memberships") })
	if in := read(t, p, "en"); in.State != wire.CloudInstanceStateStopped || strings.Contains(in.StateDetail, "Balance") {
		t.Errorf("without credits: %+v", in)
	}
}

func TestJoinDropsWholeNotes(t *testing.T) {
	long := strings.Repeat("字", 200)
	if got := join([]string{long, "", strings.Repeat("a", 120), "short"}); got != long+" · short" {
		t.Fatalf("%q", got)
	}
}

func list(t *testing.T, p *core.Provider) wire.CloudInstanceList {
	t.Helper()
	l, err := p.Instances(context.Background(), wire.CloudInstancesParams{Refresh: true, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	coretest.Valid(t, "cloud.instances", l)
	return l
}

func TestListReadsEveryPageAndTeamspace(t *testing.T) {
	f := newFake(t)
	f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1"},{"projectId":"ts2"}]}`
	f.answer["/v1/projects/ts1/cloudspaces"] = `{"cloudspaces":[{"id":"a"},{"id":"../b"}],"nextPageToken":"p2"}`
	f.answer["/v1/projects/ts1/cloudspaces?p2"] = `{"cloudspaces":[{"id":"c"}],"nextPageToken":""}`
	f.answer["/v1/projects/ts2/cloudspaces"] = `{"cloudspaces":[{"id":"d"}]}`
	l := list(t, f.provider(testKey))
	var ids []string
	for _, in := range l.Instances {
		ids = append(ids, string(in.ID))
	}
	if !slices.Equal(ids, []string{"ts1/a", "ts1/c", "ts2/d"}) || l.Partial {
		t.Fatalf("%v partial %v", ids, l.Partial)
	}
	if f.tokens != 1 {
		t.Fatalf("%d sign-ins for one list", f.tokens)
	}
}

func TestListIsPartial(t *testing.T) {
	f := newFake(t)
	f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1"},{"projectId":"gone"}]}`
	p := f.provider(testKey)
	if l := list(t, p); len(l.Instances) != 1 || !l.Partial || !strings.Contains(l.Detail, "default") {
		t.Fatalf("one teamspace failed: %+v", l)
	}
	// A page that names itself as the next one ends the reading, and the list says it is not whole.
	f.set(func() {
		f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1"}]}`
		f.answer["/v1/projects/ts1/cloudspaces"] = `{"cloudspaces":[{"id":"a"}],"nextPageToken":"p"}`
		f.answer["/v1/projects/ts1/cloudspaces?p"] = `{"cloudspaces":[{"id":"b"}],"nextPageToken":"p"}`
	})
	if l := list(t, p); len(l.Instances) != 2 || !l.Partial {
		t.Fatalf("a looping page: %+v", l)
	}
	f.set(func() { f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"gone"}]}` })
	if _, err := p.Instances(context.Background(), wire.CloudInstancesParams{Refresh: true}); coretest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Fatalf("nothing could be read: %v", err)
	}
	f.set(func() { f.answer["/v1/memberships"] = `{}` })
	if l := list(t, p); len(l.Instances) != 0 || l.Partial {
		t.Fatalf("no teamspace: %+v", l)
	}
}

func TestKeyRefused(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		code   wire.CloudErrorCode
	}{
		{401, `{"error":"invalid_client","error_description":"` + testKey + ` expired"}`, wire.CloudErrorCodeNotSignedIn},
		{400, `{"error":"unsupported_grant_type"}`, wire.CloudErrorCodeNotSignedIn},
		{429, ``, wire.CloudErrorCodeRateLimited},
		{503, `upstream ` + testKey, wire.CloudErrorCodeFailed}, // says nothing about the key
		{200, `{"access_token":"","expires_in":3600}`, wire.CloudErrorCodeFailed},
		{200, `{"access_token":"access-token-0001","expires_in":0}`, wire.CloudErrorCodeFailed},
		{200, `<html>`, wire.CloudErrorCodeFailed},
	} {
		f := newFake(t)
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(c.status)
			fmt.Fprint(w, c.body)
			return true
		}
		_, err := f.provider(testKey).Instance(context.Background(), wire.CloudInstanceParams{Instance: ref, Locale: "en"})
		if coretest.Code(err) != c.code {
			t.Errorf("%d %s: %v", c.status, c.body, err)
		}
		coretest.NoLeak(t, fmt.Sprint(err), testKey, "access-token")
	}
}

func TestTokenIsRenewed(t *testing.T) {
	f := newFake(t)
	p := f.provider(testKey)
	read(t, p, "en")
	read(t, p, "en")
	if f.tokens != 1 {
		t.Fatalf("%d sign-ins for two reads", f.tokens)
	}
	// Lightning ends the token early: one renewal, and the read still answers.
	f.set(func() { f.valid = "another" })
	read(t, p, "en")
	if f.tokens != 2 {
		t.Fatalf("%d sign-ins after a 401", f.tokens)
	}
	// A 401 that a new token does not cure is asked twice, not forever.
	f.set(func() {
		f.counts = map[string]int{}
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/oidc/token" {
				return false
			}
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
	})
	if _, err := act(p, wire.CloudActionKindStart, "r1"); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("still 401: %v", err)
	}
	if n := f.count("GET /v1/projects/ts1/cloudspaces/st-1"); n != 2 {
		t.Fatalf("asked %d times", n)
	}
}

func TestTokenNearItsEnd(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	a, err := New(Config{Tokens: testKey, BaseURL: f.URL, HTTP: f.Client(), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(a, nil)
	read(t, p, "en")
	now = now.Add(time.Hour - refreshMargin + time.Second)
	read(t, p, "en")
	if f.tokens != 2 {
		t.Fatalf("%d sign-ins near the end", f.tokens)
	}
	// An early renewal that Lightning cannot serve does not stop a token that still works; an ended one does.
	f.set(func() {
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/oidc/token" {
				w.WriteHeader(http.StatusBadGateway)
				return true
			}
			return false
		}
	})
	now = now.Add(time.Hour - refreshMargin + time.Second)
	read(t, p, "en")
	now = now.Add(refreshMargin)
	if _, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: ref}); coretest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("an ended token: %v", err)
	}
}

func TestStart(t *testing.T) {
	f := newFake(t)
	p := f.provider(testKey)
	for range 2 { // the hub's second try with the same id must not start it twice
		res, err := act(p, wire.CloudActionKindStart, "r1")
		if err != nil || res.Status != wire.CloudActionStatusAccepted || !strings.Contains(res.Message, "Saved machine cpu-4, may start on the default one (price not reported)") {
			t.Fatalf("%+v %v", res, err)
		}
		coretest.Valid(t, "cloud.action", res)
	}
	const path = "POST /v1/projects/ts1/cloudspaces/st-1/start"
	if n := f.count(path); n != 1 {
		t.Fatalf("started %d times", n)
	}
	// No machine is chosen: only the teamspace's interruptible setting goes along.
	if body := f.bodies[path]; body != `{"compute_config":{"spot":true}}` {
		t.Fatalf("body %s", body)
	}
}

func TestStartAndStopByState(t *testing.T) {
	const post = "POST /v1/projects/ts1/cloudspaces/st-1/"
	for _, c := range []struct {
		phase       string
		start, stop string // "done", "accepted" or an error code
	}{
		{"", "accepted", "done"},
		{phasePrefix + "RUNNING", "done", "accepted"},
		{phasePrefix + "PENDING", "invalid_state", "accepted"},
		{phasePrefix + "STOPPING", "invalid_state", "invalid_state"},
		{phasePrefix + "FAILED", "invalid_state", "invalid_state"},
	} {
		f := newFake(t)
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(c.phase, "")
		p := f.provider(testKey)
		for kind, want := range map[wire.CloudActionKind]string{wire.CloudActionKindStart: c.start, wire.CloudActionKindStop: c.stop} {
			res, err := act(p, kind, string(kind))
			got := string(res.Status)
			if err != nil {
				got = string(coretest.Code(err))
			}
			if got != want {
				t.Errorf("%q %s: %s, want %s", c.phase, kind, got, want)
			}
			if sent := f.count(post+string(kind)) == 1; sent != (want == "accepted") {
				t.Errorf("%q %s: sent %v", c.phase, kind, sent)
			}
		}
		if body := f.bodies[post+"stop"]; body != "" {
			t.Errorf("stop has a body: %s", body)
		}
	}
	if _, err := act(newFake(t).provider(testKey), wire.CloudActionKindReboot, "r"); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Errorf("reboot: %v", err)
	}
}

func TestStartRefused(t *testing.T) {
	for _, c := range []struct {
		status int
		words  string
		code   wire.CloudErrorCode
		again  bool // the same request id is sent again
	}{
		{429, "slow down", wire.CloudErrorCodeRateLimited, true},
		{429, "no capacity for lit-t4-1", wire.CloudErrorCodeCapacity, false},
		{503, "no machines of this type are free", wire.CloudErrorCodeCapacity, false},
		{400, "insufficient credits", wire.CloudErrorCodeRefused, false},
		{402, "", wire.CloudErrorCodeRefused, false},
		{403, "role may not start Studios", wire.CloudErrorCodeRefused, false},
		{412, "the Studio is being deleted", wire.CloudErrorCodeInvalidState, false},
		{409, "busy", wire.CloudErrorCodeInvalidState, false},
		{500, "oops", wire.CloudErrorCodeFailed, false},
	} {
		f := newFake(t)
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/start") {
				return false
			}
			w.WriteHeader(c.status)
			fmt.Fprintf(w, `{"message":%q}`, c.words)
			return true
		}
		p := f.provider(testKey)
		for range 2 {
			if _, err := act(p, wire.CloudActionKindStart, "r1"); coretest.Code(err) != c.code || !strings.Contains(err.Error(), c.words) {
				t.Errorf("%d %q: %v", c.status, c.words, err)
			}
		}
		if n := f.count("POST /v1/projects/ts1/cloudspaces/st-1/start"); (n == 2) != c.again {
			t.Errorf("%d %q: sent %d times", c.status, c.words, n)
		}
	}
}

// Lightning accepts a start and only then says that it cannot be: the reason is the action's answer, and shows in the
// Studio's notes when it comes too late for that.
func TestStartFailsAfterItWasAccepted(t *testing.T) {
	const status = "/v1/projects/ts1/cloudspaces/st-1/codestatus"
	for _, c := range []struct {
		alert string
		code  wire.CloudErrorCode
		says  string
	}{
		{`{"severity":"SERVER_ALERT_SEVERITY_ERROR","message":"No machines of this type are free"}`, wire.CloudErrorCodeCapacity, "No machines of this type are free"},
		{`{"message":"Insufficient credits"}`, wire.CloudErrorCodeRefused, "Insufficient credits"},
		{`{"type":"IMAGE_PULL"}`, wire.CloudErrorCodeRefused, "IMAGE_PULL"},
	} {
		f := newFake(t)
		looks := 0
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != status {
				return false
			}
			switch looks++; looks {
			case 1:
				w.WriteHeader(http.StatusBadGateway) // one look that fails says nothing
			case 2:
				fmt.Fprint(w, `{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_PENDING"}}`)
			default:
				fmt.Fprint(w, `{"requested":{"alerts":[`+c.alert+`]}}`)
			}
			return true
		}
		if _, err := act(f.provider(testKey), wire.CloudActionKindStart, "r1"); coretest.Code(err) != c.code || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", c.alert, err)
		}
		if looks != 3 {
			t.Errorf("%s: looked %d times", c.alert, looks)
		}
	}

	// a phase that Lightning's own client takes for a failed start is one, with or without words for it
	for _, c := range []struct {
		body string
		code wire.CloudErrorCode
		says string
	}{
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_FAILED"}}`, wire.CloudErrorCodeFailed, "FAILED"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_FAILED","statusMessage":"The image is broken"}}`, wire.CloudErrorCodeFailed, "The image is broken"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_FAILED"},"requested":{"alerts":[{"message":"No machines of this type are free"}]}}`, wire.CloudErrorCodeCapacity, "No machines of this type are free"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_STOPPING"}}`, wire.CloudErrorCodeFailed, "STOPPING"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_STOPPED"}}`, wire.CloudErrorCodeFailed, "STOPPED"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_DELETED"}}`, wire.CloudErrorCodeFailed, "DELETED"},
	} {
		f := newFake(t)
		f.answer[status] = c.body
		if _, err := act(f.provider(testKey), wire.CloudActionKindStart, "r1"); coretest.Code(err) != c.code || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", c.body, err)
		}
	}

	// what the machine before this start left behind says nothing about it
	old := newFake(t)
	old.answer[status] = `{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_STOPPED","cloudSpaceInstanceId":"before"}}`
	old.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/start") {
			return false
		}
		fmt.Fprint(w, `{"cloudSpaceInstanceId":"this"}`)
		return true
	}
	if res, err := act(old.provider(testKey), wire.CloudActionKindStart, "r1"); err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Errorf("an old machine's phase: %+v %v", res, err)
	}

	// a start that nothing is said about, or that runs, is accepted
	f := newFake(t)
	f.answer[status] = `{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_RUNNING"}}`
	if res, err := act(f.provider(testKey), wire.CloudActionKindStart, "r1"); err != nil || res.Status != wire.CloudActionStatusAccepted || f.count("GET "+status) != 1 {
		t.Errorf("%+v %v after %d looks", res, err, f.count("GET "+status))
	}

	for phase, state := range map[string]wire.CloudInstanceState{"": wire.CloudInstanceStateStopped, "PENDING": wire.CloudInstanceStateStarting,
		phasePrefix + "FAILED": wire.CloudInstanceStateUnknown, phasePrefix + "STOPPING": wire.CloudInstanceStateStopping} {
		f.set(func() {
			f.answer["/v1/projects/ts1/cloudspaces/st-1"] = `{"id":"st-1","codeStatus":{"inUse":{"phase":"` + phase + `"},"requested":{"alerts":[{"message":"No machines of this type are free"}]}}}`
		})
		if in := read(t, f.provider(testKey), "en"); in.State != state || !strings.HasPrefix(in.StateDetail, "Lightning reports: No machines of this type are free · ") {
			t.Errorf("%q: %+v", phase, in)
		}
	}
}

// A failure before the start was sent leaves the request open: the same id starts it once Lightning answers again.
func TestStartAfterAFailedLook(t *testing.T) {
	f := newFake(t)
	broken := "/v1/projects/ts1"
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != broken {
			return false
		}
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	p := f.provider(testKey)
	if _, err := act(p, wire.CloudActionKindStart, "r1"); err == nil {
		t.Fatal("started without knowing the teamspace's setting")
	}
	f.set(func() { broken = "" })
	if res, err := act(p, wire.CloudActionKindStart, "r1"); err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("%+v %v", res, err)
	}
}

// Lightning echoing the key or the access token, in a name, an id or an error, does not get it out of the program.
func TestNothingLeaks(t *testing.T) {
	f := newFake(t)
	const token = "access-token-0001"
	echo := token + " " + testKey
	f.answer["/v1/projects/ts1/cloudspaces"] = `{"cloudspaces":[{"id":"st-1","displayName":"` + echo + `","stopDetail":"` + echo + `"},{"id":"` + token + `"}]}`
	f.answer["/v1/projects/ts1/cloudspaces/st-1"] = `{"id":"st-1","name":"` + echo + `","codeConfig":{"computeConfig":{"name":"` + echo + `"}}}`
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/start") {
			return false
		}
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"message":"%s and Bearer other-token-9999"}`, echo)
		return true
	}
	p := f.provider(testKey)
	l := list(t, p)
	if len(l.Instances) != 1 {
		t.Errorf("a Studio whose id is a credential was listed: %+v", l)
	}
	_, err := act(p, wire.CloudActionKindStart, "r1")
	if err == nil {
		t.Fatal("the start did not fail")
	}
	for _, v := range []any{l, read(t, p, "en"), err.Error()} {
		raw, _ := json.Marshal(v)
		coretest.NoLeak(t, string(raw), testKey, token, "other-token-9999")
	}
}

func TestAccountsAndRefs(t *testing.T) {
	f := newFake(t)
	p := f.provider("work=" + testKey)
	for _, r := range []wire.CloudInstanceRef{
		{Account: "default", ID: "ts1/st-1"}, {Account: "work", ID: "ts1"}, {Account: "work", ID: "ts1/../st-1"},
		{Account: "work", ID: "ts1/st-1/start"}, {Account: "work", ID: "/st-1"}, {Account: "work", ID: "ts1/other"},
	} {
		if _, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: r}); coretest.Code(err) != wire.CloudErrorCodeNotFound {
			t.Errorf("%v: %v", r, err)
		}
	}
	if in, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: wire.CloudInstanceRef{Account: "work", ID: "ts1/st-1"}}); err != nil || in.Account != "work" {
		t.Errorf("%+v %v", in, err)
	}
	if _, err := p.Snapshots(context.Background(), wire.CloudSnapshotsParams{Instance: ref}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Errorf("snapshots: %v", err)
	}
}
