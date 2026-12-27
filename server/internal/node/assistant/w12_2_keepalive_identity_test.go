package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

func sweepDecision(base modelswitch.Execution, mutate func(*modelswitch.Execution)) modelswitch.Execution {
	current := base
	if mutate != nil {
		mutate(&current)
	}
	return current
}

func TestSweepCacheWarmIdentityUsesEffectiveExecution(t *testing.T) {
	base := modelswitch.Execution{
		Model:                   "example-model",
		Effort:                  "high",
		Fingerprint:             "fp-1",
		IsMain:                  true,
		Interactive:             true,
		SupervisionInstructions: "policy",
		StyleInstructions:       "card",
		StyleResolved:           true,
		SystemPrompt:            "prompt",
		SystemPromptResolved:    true,
		Origin:                  "user",
		CacheKeepalive:          &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24},
	}

	for _, tc := range []struct {
		name       string
		known      bool
		launcher   string
		stamp      string
		visitor    bool
		router     bool
		decision   modelswitch.Execution
		wantForget bool
		wantTicks  int
	}{
		{name: "effective decision reuses entry", known: true, launcher: "agy", stamp: "stamp-1", decision: base, wantTicks: 1},
		{name: "deferred wording already effective", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.SupervisionInstructions = "policy" }), wantTicks: 1},
		{name: "new supervision policy invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.SupervisionInstructions = "policy revised" }), wantForget: true},
		{name: "new model fingerprint invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Fingerprint = "fp-2" }), wantForget: true},
		{name: "attested style card change invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.StyleInstructions = "new card" }), wantForget: true},
		{name: "unattested style change is ignored", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) {
				e.StyleResolved = false
				e.StyleInstructions = ""
			}), wantTicks: 1},
		{name: "attested system prompt change invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.SystemPrompt = "new prompt" }), wantForget: true},
		{name: "inbox origin class invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Origin = modelswitch.OriginInbox }), wantForget: true},
		{name: "ordinary origin alias does not invalidate", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Origin = "" }), wantTicks: 1},
		{name: "visitor decision invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Visitor = true }), wantForget: true},
		{name: "visitor session gate invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: base, visitor: true, wantForget: true},
		{name: "router session gate invalidates", known: true, launcher: "agy", stamp: "stamp-1",
			decision: base, router: true, wantForget: true},
		{name: "unknown decision invalidates", known: false, launcher: "agy", stamp: "stamp-1", decision: base, wantForget: true},
		{name: "launcher change invalidates", known: true, launcher: "other", stamp: "stamp-1", decision: base, wantForget: true},
		{name: "catalog stamp change invalidates", known: true, launcher: "agy", stamp: "stamp-2", decision: base, wantForget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := &fakeCacheWarmDeps{
				stamp:            "stamp-1",
				decisionLauncher: tc.launcher,
				decision:         tc.decision,
				decisionKnown:    tc.known,
				visitorSession:   tc.visitor,
				routerSession:    tc.router,
			}
			proxy := &fakeWarmProxy{baseURL: "http://127.0.0.1:1/cache"}
			entry := deps.store.seed("s1", "agy", tc.stamp, base, proxy)

			SweepCacheWarm(deps, context.Background(), time.Now())
			waitFakeCheck(t, entry)

			forgets, ticks := proxy.snapshot()
			if tc.wantForget && forgets != 1 {
				t.Fatalf("Forget calls=%d, want 1", forgets)
			}
			if !tc.wantForget && forgets != 0 {
				t.Fatalf("identity matched but proxy was forgotten %d times", forgets)
			}
			if len(ticks) != tc.wantTicks {
				t.Fatalf("Tick calls=%d, want %d", len(ticks), tc.wantTicks)
			}
			if tc.wantTicks == 1 {
				if !ticks[0].idle {
					t.Fatal("entry was not observed idle")
				}
				if ticks[0].policy == nil || ticks[0].policy.IntervalMinutes != base.CacheKeepalive.IntervalMinutes {
					t.Fatalf("tick policy=%+v, want the decision's policy", ticks[0].policy)
				}
			}
		})
	}
}

func agyWarmTestDeps(t *testing.T) (*fakeCacheWarmDeps, fakeWarmRuntime, modelswitch.Execution) {
	t.Helper()
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("PERSONA_AGY_MODEL_PROVIDER", "")
	t.Setenv("CLOUD_CODE_URL", "https://cloudcode.example")
	policy := &assistantwire.CacheKeepalive{
		Enabled: true, IntervalMinutes: 55, MaxRequests: 24,
		CloudCode: assistantwire.CloudCodeKeepalive{Enabled: true},
	}
	rt := fakeWarmRuntime{agent: "agy", localCompaction: true, assistantEnv: true}
	deps := &fakeCacheWarmDeps{
		home:     t.TempDir(),
		stamp:    "stamp-1",
		runtimes: map[string]WarmRuntime{"agy": rt},
	}
	exec := modelswitch.Execution{
		CacheKeepalive:          policy,
		IsMain:                  true,
		SupervisionInstructions: "policy",
		StyleInstructions:       "card",
		StyleResolved:           true,
		SystemPrompt:            "prompt",
		SystemPromptResolved:    true,
		SessionProfile:          assistantwire.SessionProfileRouter,
		Origin:                  "user",
		Fingerprint:             "fp-1",
	}
	return deps, rt, exec
}

func TestAgyCacheWarmEnvironmentReusesMatchingIdentity(t *testing.T) {
	deps, rt, exec := agyWarmTestDeps(t)
	proxy := &fakeWarmProxy{baseURL: "http://127.0.0.1:1000/proxy"}
	deps.store.seed("s1", "agy", "stamp-1", exec, proxy)

	env, _, bind, restart := AgyCacheWarmEnvironment(deps, rt, "s1", "agy", nil, map[string]string{}, exec, false)
	if restart {
		t.Fatal("matching identity restarted the worker")
	}
	if env["CLOUD_CODE_URL"] != proxy.baseURL {
		t.Fatalf("CLOUD_CODE_URL=%q, want reused %q", env["CLOUD_CODE_URL"], proxy.baseURL)
	}
	bind("s1")
	if len(deps.starts) != 0 || len(deps.binds) != 0 {
		t.Fatalf("reuse started/bound a new proxy: starts=%d binds=%d", len(deps.starts), len(deps.binds))
	}
}

func TestAgyCacheWarmEnvironmentRebuildsOnEffectivePolicyChange(t *testing.T) {
	deps, rt, exec := agyWarmTestDeps(t)
	proxy := &fakeWarmProxy{baseURL: "http://127.0.0.1:1000/proxy"}
	deps.store.seed("s1", "agy", "stamp-1", exec, proxy)

	revised := exec
	revised.SupervisionInstructions = "policy revised"
	env, _, _, restart := AgyCacheWarmEnvironment(deps, rt, "s1", "agy", nil, map[string]string{}, revised, false)
	if !restart {
		t.Fatal("policy change did not request restart_worker")
	}
	if len(deps.starts) != 1 || deps.starts[0].execution.SupervisionInstructions != "policy revised" {
		t.Fatalf("starts=%+v, want one start with the effective revised policy", deps.starts)
	}
	if len(deps.binds) != 1 {
		t.Fatalf("new proxy was not bound: binds=%d", len(deps.binds))
	}
	bound := deps.store.Entry("s1")
	if bound == nil || bound.Proxy() == proxy {
		t.Fatal("entry was not replaced with the new proxy")
	}
	if env["CLOUD_CODE_URL"] == proxy.baseURL {
		t.Fatal("environment still pointed at the old proxy")
	}
}

func TestAgyCacheWarmEnvironmentRebuildsOnStampAndTrip(t *testing.T) {
	deps, rt, exec := agyWarmTestDeps(t)

	t.Run("catalog stamp change", func(t *testing.T) {
		proxy := &fakeWarmProxy{baseURL: "http://127.0.0.1:1000/proxy"}
		deps.store.seed("s1", "agy", "stamp-old", exec, proxy)
		_, _, _, restart := AgyCacheWarmEnvironment(deps, rt, "s1", "agy", nil, map[string]string{}, exec, false)
		if !restart || len(deps.starts) != 1 {
			t.Fatalf("stamp change: restart=%v starts=%d", restart, len(deps.starts))
		}
	})

	t.Run("tripped proxy", func(t *testing.T) {
		proxy := &fakeWarmProxy{baseURL: "http://127.0.0.1:1001/proxy", tripped: true}
		deps.store.seed("s2", "agy", "stamp-1", exec, proxy)
		_, _, _, restart := AgyCacheWarmEnvironment(deps, rt, "s2", "agy", nil, map[string]string{}, exec, false)
		if !restart || len(deps.starts) != 2 {
			t.Fatalf("tripped proxy: restart=%v starts=%d", restart, len(deps.starts))
		}
	})
}

func TestAgyCacheWarmEnvironmentExcludedForgetsWithoutRestart(t *testing.T) {
	deps, rt, exec := agyWarmTestDeps(t)
	proxy := &fakeWarmProxy{baseURL: "http://127.0.0.1:1000/proxy"}
	deps.store.seed("s1", "agy", "stamp-1", exec, proxy)

	_, _, _, restart := AgyCacheWarmEnvironment(deps, rt, "s1", "agy", nil, map[string]string{}, exec, true)
	if restart {
		t.Fatal("excluded runtime must not restart the worker")
	}
	if len(deps.forgotten) != 1 || deps.forgotten[0] != "s1" || len(deps.starts) != 0 {
		t.Fatalf("forgotten=%v starts=%d", deps.forgotten, len(deps.starts))
	}
	if n, _ := proxy.snapshot(); n != 1 {
		t.Fatalf("Forget calls=%d, want 1", n)
	}
}

func TestAgyCacheWarmEnvironmentTrippedRetiresAfterBypass(t *testing.T) {
	deps, rt, exec := agyWarmTestDeps(t)
	// Disabling Cloud Code makes resource resolution fail, matching the real
	// breaker bypass path; a tripped entry is retired with restart=true.
	exec.CacheKeepalive = &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	proxy := &fakeWarmProxy{baseURL: "http://127.0.0.1:1000/proxy", tripped: true}
	deps.store.seed("s1", "agy", "stamp-1", exec, proxy)

	env, _, retire, restart := AgyCacheWarmEnvironment(deps, rt, "s1", "agy", nil, map[string]string{}, exec, false)
	if !restart || env["CLOUD_CODE_URL"] != "" {
		t.Fatalf("tripped bypass: restart=%v url=%q", restart, env["CLOUD_CODE_URL"])
	}
	retire("s1")
	if deps.store.Entry("s1") != nil {
		t.Fatal("tripped entry was not retired")
	}
}

func TestEffectiveCacheWarmExecutionFoldsTurnValues(t *testing.T) {
	base := modelswitch.Execution{
		Model:                   "model",
		Fingerprint:             "fp",
		SupervisionInstructions: "request policy",
		StyleInstructions:       "request card",
		SystemPrompt:            "request prompt",
		StyleResolved:           true,
		SystemPromptResolved:    true,
		CacheKeepalive:          &assistantwire.CacheKeepalive{Enabled: true},
	}
	got := EffectiveCacheWarmExecution(base, "stored policy", "stored card", "resolved prompt")
	if got.SupervisionInstructions != "stored policy" ||
		got.StyleInstructions != "stored card" ||
		got.SystemPrompt != "resolved prompt" {
		t.Fatalf("effective layers not folded: %+v", got)
	}
	// Identity and dynamic fields survive; attestation stays as the request made it.
	if got.Model != base.Model || got.Fingerprint != base.Fingerprint ||
		got.CacheKeepalive != base.CacheKeepalive ||
		!got.StyleResolved || !got.SystemPromptResolved {
		t.Fatalf("unrelated execution fields changed: %+v", got)
	}
	// The folded execution compares equal to an entry bound with the same effective values.
	if !modelswitch.SameCacheWarmExecution(got, got) {
		t.Fatal("effective execution must match its own bound entry")
	}
}
