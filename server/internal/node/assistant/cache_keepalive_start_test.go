package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWarmPoolClaudeResourcesScopeAndExclusions(t *testing.T) {
	pool := NewWarmPool()
	on := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}

	res, route, stamp, ok := pool.ClaudeWarmResources(
		NewClaudeWarmScope("gateway", "https://api.example.com", true, false, false, on, true, "claude", false, "stamp-1"),
		func() (string, error) { return "claude", nil },
		func() map[string]string { return map[string]string{"NO_PROXY": "corp.example"} },
		nil,
	)
	if !ok || res.CacheUpstream != "https://api.example.com" || route.Upstream() != "https://api.example.com" || stamp != "stamp-1" {
		t.Fatalf("eligible gateway start refused: ok=%v res=%+v route=%+v", ok, res, route)
	}

	// Unsupported managed launchers (codex, agy, local claude), external launchers, strict, excluded, unknown endpoint, disabled policy.
	for _, tc := range []struct {
		name  string
		scope ClaudeWarmScope
	}{
		{"codex managed", NewClaudeWarmScope("codex-provider", "https://api.example.com", true, false, false, on, true, "codex", false, "s")},
		{"agy managed", NewClaudeWarmScope("other-provider", "https://api.example.com", true, false, false, on, true, "agy", false, "s")},
		{"local claude", NewClaudeWarmScope("local-claude", "https://api.example.com", true, false, false, on, true, "claude", true, "s")},
		{"external launcher", NewClaudeWarmScope(proto.ExternalLauncherPrefix+strings.Repeat("a", 32), "https://api.example.com", true, false, false, on, false, "", false, "s")},
		{"strict", NewClaudeWarmScope("gateway", "https://api.example.com", true, false, true, on, true, "claude", false, "s")},
		{"excluded", NewClaudeWarmScope("gateway", "https://api.example.com", true, true, false, on, true, "claude", false, "s")},
		{"unknown endpoint", NewClaudeWarmScope("gateway", "https://api.example.com", false, false, false, on, true, "claude", false, "s")},
		{"nil policy", NewClaudeWarmScope("gateway", "https://api.example.com", true, false, false, nil, true, "claude", false, "s")},
	} {
		if _, _, _, ok := pool.ClaudeWarmResources(tc.scope, func() (string, error) { return "claude", nil }, func() map[string]string { return nil }, nil); ok {
			t.Errorf("%s unexpectedly mounted a cache proxy", tc.name)
		}
	}

	// Active breaker cooldown bypasses without exposing upstream URL in logs.
	var logs strings.Builder
	pool.Breaker().Trip(route, "stamp-1")
	if _, _, _, ok := pool.ClaudeWarmResources(
		NewClaudeWarmScope("gateway", "https://api.example.com", true, false, false, on, true, "claude", false, "stamp-1"),
		func() (string, error) { return "claude", nil },
		func() map[string]string { return nil },
		func(format string, args ...any) { logs.WriteString(format) },
	); ok {
		t.Fatal("active cooldown did not bypass proxy setup")
	}
	if !strings.Contains(logs.String(), "circuit=bypassed") {
		t.Fatalf("missing bypass log: %q", logs.String())
	}
}

func TestWarmPoolAgyResourcesAndPrepareAgyEnvLifecycle(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	defer upstream.Close()
	t.Setenv("CLOUD_CODE_URL", upstream.URL)
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("PERSONA_AGY_MODEL_PROVIDER", "")
	t.Setenv("NO_PROXY", "example.com")
	t.Setenv("no_proxy", "example.org")

	pool := NewWarmPool()
	defer pool.Close()

	// Legacy Claude-only policy (CloudCode.Enabled=false) must not enable agy.
	legacy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	if _, _, _, ok := pool.AgyWarmResources(
		NewAgyWarmScope("agy", true, true, true, false, false, legacy, "stamp-1"),
		func() (string, map[string]string, bool, error) { return "", nil, false, nil },
	); ok {
		t.Fatal("legacy Claude policy enabled agy")
	}

	// Remote runtime or runtime without assistant_environment must not mount local proxy.
	policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24, CloudCode: assistantwire.CloudCodeKeepalive{Enabled: true}}
	if _, _, _, ok := pool.AgyWarmResources(
		NewAgyWarmScope("agy", false, true, true, false, false, policy, "stamp-1"),
		func() (string, map[string]string, bool, error) { return "", nil, false, nil },
	); ok {
		t.Fatal("remote runtime mounted local proxy")
	}
	if _, _, _, ok := pool.AgyWarmResources(
		NewAgyWarmScope("agy", true, false, true, false, false, policy, "stamp-1"),
		func() (string, map[string]string, bool, error) { return "", nil, false, nil },
	); ok {
		t.Fatal("runtime without assistant_environment mounted proxy")
	}

	res, route, stamp, ok := pool.AgyWarmResources(
		NewAgyWarmScope("agy", true, true, true, false, false, policy, "stamp-1"),
		func() (string, map[string]string, bool, error) { return "", nil, false, nil },
	)
	if !ok || res.CacheUpstream != upstream.URL {
		t.Fatalf("OAuth agy warm resources failed: ok=%v res=%+v", ok, res)
	}

	base := map[string]string{"EXAMPLE": "kept"}
	execMeta := modelswitch.Execution{CacheKeepalive: policy, IsMain: true}
	var syncedURL string
	actual, release, bind, restart := pool.PrepareAgyEnv("", "agy", "fp-1", execMeta, base, res, route, stamp, true, nil, func(u, _, _ string) {
		syncedURL = u
	})
	defer release()
	url := actual["CLOUD_CODE_URL"]
	if !strings.HasPrefix(url, "http://127.0.0.1:") || syncedURL != url || actual["EXAMPLE"] != "kept" || base["CLOUD_CODE_URL"] != "" || restart {
		t.Fatalf("unexpected PrepareAgyEnv result: url=%q synced=%q restart=%v", url, syncedURL, restart)
	}
	if !strings.Contains(actual["NO_PROXY"], "127.0.0.1") || !strings.Contains(actual["NO_PROXY"], "example.com") ||
		!strings.Contains(actual["no_proxy"], "localhost") || !strings.Contains(actual["no_proxy"], "example.org") {
		t.Fatalf("NO_PROXY=%q no_proxy=%q", actual["NO_PROXY"], actual["no_proxy"])
	}

	resp, err := http.Post(url+"/v1internal:loadCodeAssist", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	bind("agy-example")
	entry := pool.Proxy("agy-example")
	if entry == nil {
		t.Fatal("new runtime id was not bound")
	}

	// Reuses existing proxy for same execution.
	again, release2, _, restart := pool.PrepareAgyEnv("agy-example", "agy", "fp-1", execMeta, base, res, route, stamp, true, nil, nil)
	release2()
	if again["CLOUD_CODE_URL"] != url || restart {
		t.Fatal("existing session did not reuse proxy")
	}

	// Tripping upstream twice opens breaker; next PrepareAgyEnv bypasses and retires the tripped proxy.
	upstream.Close()
	for i := range 2 {
		r, err := http.Post(url+"/v1internal:streamGenerateContent", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		if entry.Tripped() != (i == 1) {
			t.Fatalf("trip state after failure %d = %v", i+1, entry.Tripped())
		}
	}
	direct, _, retire, restart := pool.PrepareAgyEnv("agy-example", "agy", "fp-1", execMeta, base, res, route, stamp, false, nil, nil)
	if !restart || direct["CLOUD_CODE_URL"] != "" {
		t.Fatal("tripped proxy did not trigger direct bypass restart")
	}
	retire("agy-example")
	_, _, _, restart = pool.PrepareAgyEnv("agy-example", "agy", "fp-1", execMeta, base, res, route, stamp, false, nil, nil)
	if restart {
		t.Fatal("restarted direct worker twice")
	}
}

type stubWarmProxy struct {
	WarmProxy
	tripped bool
	forgets atomic.Int32
	ticks   atomic.Int32
}

func (p *stubWarmProxy) BaseURL() string { return "http://127.0.0.1:1/cache" }
func (p *stubWarmProxy) Tripped() bool   { return p.tripped }
func (p *stubWarmProxy) Discarded() bool { return false }
func (p *stubWarmProxy) Forget()         { p.forgets.Add(1) }
func (p *stubWarmProxy) Close()          {}
func (p *stubWarmProxy) Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool) {
	p.ticks.Add(1)
}

func TestEvaluateWarmCheckForgetsExcludedAndTicksEligible(t *testing.T) {
	policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	for _, tc := range []struct {
		name                           string
		known, visitor, router, serves bool
		wantForget, wantTick           int32
	}{
		{"unknown", false, false, false, true, 1, 0},
		{"visitor", true, true, false, true, 1, 0},
		{"router", true, false, true, true, 1, 0},
		{"changed-stamp", true, false, false, false, 1, 0},
		{"eligible", true, false, false, true, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewWarmPool()
			proxy := &stubWarmProxy{}
			exec := modelswitch.Execution{CacheKeepalive: policy}
			pool.Put("s1", proxy, "gw", exec, "fp-1")
			checks := pool.Checks()
			if len(checks) != 1 {
				t.Fatalf("checks=%d", len(checks))
			}
			fp := "fp-1"
			if !tc.serves {
				fp = "fp-changed"
			}
			EvaluateWarmCheck(
				context.Background(), checks[0], time.Now(),
				tc.known, tc.visitor, tc.router,
				"gw", fp, exec, record.View{}, false, false, nil, policy,
				NewWarmActivity(false, false, "", false, false, false, false),
			)
			checks[0].Done()
			if proxy.forgets.Load() != tc.wantForget || proxy.ticks.Load() != tc.wantTick {
				t.Fatalf("forgets=%d ticks=%d, want %d/%d", proxy.forgets.Load(), proxy.ticks.Load(), tc.wantForget, tc.wantTick)
			}
		})
	}
}

func TestWarmActivityIdleDecisions(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  WarmActivity
		want bool
	}{
		{"plain-local-no-proc", NewWarmActivity(false, false, "", false, false, false, false), true},
		{"runtime-id-without-conn", NewWarmActivity(true, false, "", false, false, false, false), false},
		{"runtime-idle", NewWarmActivity(true, true, proto.StatusIdle, false, false, false, false), true},
		{"runtime-done", NewWarmActivity(true, true, proto.StatusDone, false, false, false, false), true},
		{"runtime-working", NewWarmActivity(true, true, proto.StatusWorking, false, false, false, false), false},
		{"runtime-compacting", NewWarmActivity(true, true, proto.StatusIdle, true, false, false, false), false},
		{"local-proc-idle", NewWarmActivity(false, false, "", false, true, false, false), true},
		{"local-proc-working", NewWarmActivity(false, false, "", false, true, true, false), false},
		{"local-proc-subagent", NewWarmActivity(false, false, "", false, true, false, true), false},
	} {
		if got := tc.act.Idle(); got != tc.want {
			t.Errorf("%s: Idle()=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCacheWarmBusyCarriesDeliveredNone(t *testing.T) {
	err := CacheWarmBusy(context.Background())
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("CacheWarmBusy error = %v, want *rpc.Error", err)
	}
	if re.Code != "busy" {
		t.Fatalf("code = %q, want busy", re.Code)
	}
	if !sessionexec.ConfirmedNotDelivered(err) {
		t.Fatalf("CacheWarmBusy must set delivered=none so retries are not cached as unknown: data=%s", string(re.Data))
	}
	var payload struct {
		Delivered string `json:"delivered"`
	}
	if err := json.Unmarshal(re.Data, &payload); err != nil || payload.Delivered != sessionexec.DeliveredNone {
		t.Fatalf("data = %s, want delivered=%q (err=%v)", string(re.Data), sessionexec.DeliveredNone, err)
	}
}
