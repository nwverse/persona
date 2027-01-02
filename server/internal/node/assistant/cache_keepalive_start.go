package assistant

import (
	"cmp"
	"context"
	"maps"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cachewarm"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClaudeWarmScope carries the pure values ClaudeWarmResources checks to decide whether a Claude start mounts a
// cache-warm reverse proxy.
type ClaudeWarmScope struct {
	launcher      string
	endpoint      string
	endpointKnown bool
	excluded      bool
	strict        bool
	policy        *assistantwire.CacheKeepalive
	managed       bool
	managedAgent  string
	managedLocal  bool
	launcherStamp string
}

// NewClaudeWarmScope constructs a ClaudeWarmScope.
func NewClaudeWarmScope(
	launcher, endpoint string,
	endpointKnown, excluded, strict bool,
	policy *assistantwire.CacheKeepalive,
	managed bool, managedAgent string, managedLocal bool,
	launcherStamp string,
) ClaudeWarmScope {
	return ClaudeWarmScope{
		launcher:      launcher,
		endpoint:      endpoint,
		endpointKnown: endpointKnown,
		excluded:      excluded,
		strict:        strict,
		policy:        policy,
		managed:       managed,
		managedAgent:  managedAgent,
		managedLocal:  managedLocal,
		launcherStamp: launcherStamp,
	}
}

// AgyWarmScope carries the pure values AgyWarmResources checks for an Antigravity runtime start.
type AgyWarmScope struct {
	launcher      string
	localRuntime  bool
	assistantEnv  bool
	endpointKnown bool
	excluded      bool
	strict        bool
	policy        *assistantwire.CacheKeepalive
	launcherStamp string
}

// NewAgyWarmScope constructs an AgyWarmScope.
func NewAgyWarmScope(
	launcher string,
	localRuntime, assistantEnv, endpointKnown, excluded, strict bool,
	policy *assistantwire.CacheKeepalive,
	launcherStamp string,
) AgyWarmScope {
	return AgyWarmScope{
		launcher:      launcher,
		localRuntime:  localRuntime,
		assistantEnv:  assistantEnv,
		endpointKnown: endpointKnown,
		excluded:      excluded,
		strict:        strict,
		policy:        policy,
		launcherStamp: launcherStamp,
	}
}

// ClaudeWarmResources decides cache-warm eligibility, breaker bypass, and proxy configuration for a Claude start.
func (b *WarmPool) ClaudeWarmResources(
	scope ClaudeWarmScope,
	resolveAgent func() (string, error),
	resolveProxyEnv func() map[string]string,
	logf func(string, ...any),
) (runnerproto.Resources, WarmRoute, string, bool) {
	var none WarmRoute
	if scope.policy == nil || !scope.policy.Valid() {
		return runnerproto.Resources{}, none, "", false
	}
	b.SetEnabled(scope.policy.Enabled)
	if !scope.policy.Enabled || scope.excluded || scope.strict || proto.IsExternalLauncher(scope.launcher) || !scope.endpointKnown {
		return runnerproto.Resources{}, none, "", false
	}
	// A disconnected managed runtime can fall back to an unknown shell probe in assistantAgent. Its catalog identity
	// still rules it out for Claude replay. A local launcher's program keeps its own cache.
	if scope.managed && (scope.managedAgent != "claude" || scope.managedLocal) {
		return runnerproto.Resources{}, none, "", false
	}
	route := NewWarmRoute(scope.launcher, cmp.Or(scope.endpoint, "https://"+proto.AnthropicAPIHost))
	if b.Breaker().Bypassed(route, scope.launcherStamp) {
		if logf != nil {
			logf("cache_proxy launcher=%s circuit=bypassed (starting without cache warming)", scope.launcher)
		}
		return runnerproto.Resources{}, none, "", false
	}
	agent, err := resolveAgent()
	if err != nil || agent != "claude" {
		return runnerproto.Resources{}, none, "", false
	}
	return runnerproto.Resources{
		CachePolicy:   scope.policy,
		CacheUpstream: route.Upstream(),
		ProxyEnv:      resolveProxyEnv(),
	}, route, scope.launcherStamp, true
}

// AgyWarmResources resolves the Cloud Code upstream and proxy environment for an Antigravity runtime start.
func (b *WarmPool) AgyWarmResources(
	scope AgyWarmScope,
	resolveChannel func() (authMode string, chEnv map[string]string, hasChannel bool, err error),
) (runnerproto.Resources, WarmRoute, string, bool) {
	var none WarmRoute
	if !scope.localRuntime || !scope.assistantEnv || scope.excluded || scope.strict ||
		scope.policy == nil || !scope.policy.Enabled || !scope.policy.Valid() || !scope.policy.CloudCode.Enabled || !scope.endpointKnown {
		return runnerproto.Resources{}, none, "", false
	}
	b.SetEnabled(true)
	authMode, chEnv, hasChannel, err := resolveChannel()
	if err != nil {
		return runnerproto.Resources{}, none, "", false
	}
	env := EnvListToMap(os.Environ())
	if !hasChannel {
		authMode = "oauth"
	} else {
		maps.Copy(env, chEnv)
	}
	upstream, ok := AgyWarmUpstream(authMode, env)
	if !ok {
		return runnerproto.Resources{}, none, "", false
	}
	route := NewWarmRoute(scope.launcher, upstream)
	if b.Breaker().Bypassed(route, scope.launcherStamp) {
		return runnerproto.Resources{}, route, scope.launcherStamp, false
	}
	return runnerproto.Resources{
		CachePolicy:   scope.policy,
		CacheUpstream: upstream,
		ProxyEnv:      ResolveProxyEnvFromLayers(nil, env, ProxyEnvKeys()),
	}, route, scope.launcherStamp, true
}

// StartProxy launches a local cachewarm.Proxy for resources, wires circuit-breaker tripping, and returns the loopback
// NO_PROXY/no_proxy spellings to merge into the child environment.
func (b *WarmPool) StartProxy(
	id, launcher string,
	resources runnerproto.Resources,
	route WarmRoute,
	stamp string,
	isAgy bool,
	logf func(string, ...any),
) (*cachewarm.Proxy, string, string) {
	breaker := b.Breaker()
	var adapter cachewarm.ProviderAdapter = cachewarm.AnthropicAdapter{}
	if isAgy {
		adapter = cachewarm.CloudCodeAdapter{}
	}
	p, err := cachewarm.NewWithProxy(id, resources.CacheUpstream, CacheWarmProxyFunc(resources.ProxyEnv), logf, adapter)
	if err != nil {
		return nil, "", ""
	}
	p.SetTripHandler(func() {
		if breaker.Trip(route, stamp) && logf != nil {
			logf("cache_proxy launcher=%s circuit=tripped cooldown=%s", launcher, CacheWarmCooldown)
		}
	})
	upper, lower := modelswitch.AddNoProxy(CacheProxyLoopbackNoProxy, func(k string) string { return resources.ProxyEnv[k] })
	return p, upper, lower
}

// PrepareAgyEnv builds the worker environment for an Antigravity session, managing proxy reuse, fresh lease binding,
// tripped-proxy bypass/retirement, NO_PROXY injection, and channel env synchronization.
func (b *WarmPool) PrepareAgyEnv(
	id, launcher, execFingerprint string,
	exec modelswitch.Execution,
	env map[string]string,
	resources runnerproto.Resources,
	route WarmRoute,
	stamp string,
	ok bool,
	logf func(string, ...any),
	syncChannel func(baseURL, upperNoProxy, lowerNoProxy string),
) (map[string]string, func(), func(string), bool) {
	keep, bindNone := func() {}, func(string) {}
	if !ok {
		if id != "" {
			b.Forget(id)
		}
		if proxy := b.Proxy(id); proxy != nil && proxy.Tripped() {
			return env, keep, func(string) { b.Retire(id, proxy) }, true
		}
		return env, keep, bindNone, false
	}
	p := b.Serving(id, launcher, execFingerprint, exec)
	fresh := p == nil
	if fresh {
		started, _, _ := b.StartProxy(id, launcher, resources, route, stamp, true, logf)
		if started == nil {
			return env, keep, bindNone, false
		}
		p = started
	}
	result := maps.Clone(env)
	if result == nil {
		result = map[string]string{}
	}
	result["CLOUD_CODE_URL"] = p.BaseURL()
	upper, lower := modelswitch.AddNoProxy(CacheProxyLoopbackNoProxy, func(k string) string {
		if v := result[k]; v != "" {
			return v
		}
		return resources.ProxyEnv[k]
	})
	result["NO_PROXY"], result["no_proxy"] = upper, lower
	if syncChannel != nil {
		syncChannel(p.BaseURL(), upper, lower)
	}
	if !fresh {
		return result, keep, bindNone, false
	}
	bound := false
	release := func() {
		if !bound {
			p.Close()
		}
	}
	bind := func(session string) {
		if session != "" && !bound {
			bound = true
			b.Put(session, p, launcher, exec, execFingerprint)
		}
	}
	if id != "" {
		bind(id)
	}
	return result, release, bind, id != ""
}

// Sweep runs check concurrently for every non-busy entry in the warm pool.
func (b *WarmPool) Sweep(ctx context.Context, now time.Time, check func(context.Context, WarmCheck, time.Time)) {
	for _, c := range b.Checks() {
		go func() {
			defer c.Done()
			check(ctx, c, now)
		}()
	}
}

// WarmActivity holds the runtime and local process facts EvaluateWarmCheck uses to decide idleness.
type WarmActivity struct {
	runtimeSessionID  bool
	hasRuntime        bool
	runtimeStatus     string
	runtimeCompacting bool
	hasLocalProc      bool
	procWorking       bool
	procAliveSubagent bool
}

// NewWarmActivity builds a WarmActivity fact snapshot for EvaluateWarmCheck.
func NewWarmActivity(runtimeSessionID, hasRuntime bool, runtimeStatus string, runtimeCompacting, hasLocalProc, procWorking, procAliveSubagent bool) WarmActivity {
	return WarmActivity{
		runtimeSessionID:  runtimeSessionID,
		hasRuntime:        hasRuntime,
		runtimeStatus:     runtimeStatus,
		runtimeCompacting: runtimeCompacting,
		hasLocalProc:      hasLocalProc,
		procWorking:       procWorking,
		procAliveSubagent: procAliveSubagent,
	}
}

// Idle reports whether the conversation is idle for cache-keepalive renewal.
func (a WarmActivity) Idle() bool {
	idle := !a.runtimeSessionID
	if a.hasRuntime {
		idle = (a.runtimeStatus == proto.StatusIdle || a.runtimeStatus == proto.StatusDone) && !a.runtimeCompacting
	}
	if a.hasLocalProc {
		idle = !a.procWorking && !a.procAliveSubagent
	}
	return idle
}

// EvaluateWarmCheck applies policy, opening, exclusion, and idle rules to one WarmCheck entry.
func EvaluateWarmCheck(
	ctx context.Context,
	c WarmCheck,
	now time.Time,
	known, visitor, router bool,
	launcher, execFingerprint string,
	current modelswitch.Execution,
	st record.View,
	isRuntime, runtimeSupervisionPolicy bool,
	openingRefs func(string) (bool, string, string),
	policy *assistantwire.CacheKeepalive,
	activity WarmActivity,
) {
	if !known || visitor || router ||
		!ResolveWarmOpening(&current, st, isRuntime, runtimeSupervisionPolicy, openingRefs) ||
		!c.Serves(launcher, execFingerprint, current) {
		c.Forget()
		return
	}
	c.Tick(ctx, now, policy, activity.Idle())
}

// CacheWarmBusy builds the refusal returned when a tripped cache-warm process cannot yet be recycled.
func CacheWarmBusy(ctx context.Context) error {
	return Refusal("busy", i18n.T(i18n.From(ctx), "assistant-conversation_segments.busy"), "")
}
