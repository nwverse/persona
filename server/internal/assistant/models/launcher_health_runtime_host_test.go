package models

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyRouteError is the root's (launcher_health_runtime_test, kept there for the root's own tests).
const agyRouteError = `API Error: 400 no account match for model example-model`

// launcherHealthRuntimeHub is launcherHealthHub whose machines also list agy and dsh, and whose main chat runs on agy.
func launcherHealthRuntimeHub(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f := launcherHealthHubL2(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "work"}, agyRuntimeLauncher, dshRuntimeLauncher}
	f.mu.Unlock()
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.agy"})
	return s, f
}

// The main chat's launcher is a runtime's (agy) and failed on the main chat's computer 45 minutes ago (#10369): the
// periodic round checks it again like any launcher, once per interval, through launchers.check; a failure says it still
// fails now, and a pass clears it. A runtime's launcher the main chat and Agents do not run on is still never checked,
// nor is agy where it never failed, and the record a pass leaves stays without being checked again.
func TestLauncherHealthRoundRechecksTheMainChatsRuntime(t *testing.T) {
	s, f := launcherHealthRuntimeHub(t)
	ctx := context.Background()
	long := time.Now().Add(-45 * time.Minute)
	s.RecordHealth(ctx, "server", "agy", HealthResult{Err: agyRouteError, Source: HealthSourceStart, At: long})
	s.RecordHealth(ctx, "server", "dsh", HealthResult{Err: agyRouteError, Source: HealthSourceStart, At: long})
	f.mu.Lock()
	f.checks["server/agy"] = proto.LauncherCheck{Agent: "agy", Error: agyRouteError}
	f.mu.Unlock()

	s.HealthRound(ctx, true)
	checked := checkedNow(f)
	if !slices.Contains(checked, "server/agy") || slices.Contains(checked, "server/dsh") ||
		slices.ContainsFunc(checked, func(c string) bool { return c == "l4/agy" || c == "box/agy" || c == "l4/dsh" || c == "box/dsh" }) {
		t.Fatalf("checked %v: want the failing main chat runtime launcher only, not other runtimes' nor agy where it never failed", checked)
	}
	r := healthState(s, "server", "agy")
	if r.Unusable() || r.UnusableForDispatch() || !r.Failing() || r.Kind != ErrKindModelRoute || r.RouteModel != "example-model" || r.Fails != 2 || r.Source != HealthSourceCheck || time.Since(r.CheckedAt) > time.Minute {
		t.Fatalf("a failing recheck should say it fails now, scoped to its model: %+v", r)
	}
	if _, bad := s.LauncherUnusableFor(ctx, "server", "agy", "example-model"); !bad {
		t.Fatalf("the failed model must stay blocked: %+v", r)
	}
	if _, bad := s.LauncherUnusableFor(ctx, "server", "agy", "other-model"); bad {
		t.Fatalf("a sibling model must not be blocked by the route failure: %+v", r)
	}

	n := len(checkedNow(f))
	s.HealthRound(ctx, true)
	if got := checkedNow(f)[n:]; slices.Contains(got, "server/agy") {
		t.Fatalf("rechecked within the interval: %v", got)
	}

	f.mu.Lock()
	delete(f.checks, "server/agy") // the account fixed
	f.mu.Unlock()
	editHealth(s, "server", "agy", func(r *LauncherHealth) {
		r.CheckedAt = time.Now().Add(-DefaultHealthInterval - time.Minute)
	})
	s.HealthRound(ctx, true)
	if r := healthState(s, "server", "agy"); r.State != HealthOK || r.Fails != 0 || r.Source != HealthSourceCheck {
		t.Fatalf("a passing recheck should clear the record: %+v", r)
	}

	editHealth(s, "server", "agy", func(r *LauncherHealth) {
		r.CheckedAt = time.Now().Add(-DefaultHealthInterval - time.Minute)
	})
	n = len(checkedNow(f))
	s.HealthRound(ctx, true)
	if got := checkedNow(f)[n:]; slices.Contains(got, "server/agy") {
		t.Fatalf("a runtime's launcher that works was checked again: %v", got)
	}
	if r, ok := s.LauncherHealth(ctx, "server", "agy"); !ok || r.State != HealthOK {
		t.Fatalf("the passing record should stay while the machine lists the launcher: %+v %v", r, ok)
	}
}

// A round keeps old runtime records for inspection. Only current failures of launchers the round covers can
// start repair or acquire a blocked reason, including when no repair agent is configured (#14600).
func TestLauncherHealthRoundRepairsOnlyCurrentEligibleFailures(t *testing.T) {
	s, f := launcherHealthRuntimeHub(t)
	ctx := context.Background()
	now := time.Now()
	records := []struct {
		machine, launcher string
		age               time.Duration
	}{
		{"server", "dsh", 7 * time.Hour}, // expired and outside periodic checks
		{"l4", "dsh", time.Minute},       // current, outside periodic checks
		{"box", "agy", 7 * time.Hour},    // eligible main chat runtime, expired
	}
	for _, tc := range records {
		s.RecordHealth(ctx, tc.machine, tc.launcher, HealthResult{Err: agyRouteError, Source: HealthSourceStart, At: now.Add(-tc.age)})
	}

	s.HealthRound(ctx, true)
	checked := checkedNow(f)
	for _, tc := range records {
		r := healthState(s, tc.machine, tc.launcher)
		if r.State != HealthFailing || !r.CheckedAt.Equal(now.Add(-tc.age)) || r.BlockedReason != "" || r.Repairs != 0 ||
			slices.Contains(checked, tc.machine+"/"+tc.launcher) {
			t.Errorf("%s/%s should keep its recorded failure: %+v, checked %v", tc.machine, tc.launcher, r, checked)
		}
	}
	if r := healthState(s, "l4", "work"); r.State != HealthBlocked || r.BlockedReason == "" {
		t.Errorf("current failure of a checked launcher should still enter repair: %+v", r)
	}
}

// Agents' default launcher is a runtime's too: its failure is rechecked the same way; the main chat's launcher, not
// failing anywhere, is not checked.
func TestLauncherHealthRoundRechecksAgentsDefaultRuntime(t *testing.T) {
	s, f := launcherHealthRuntimeHub(t)
	setModel(t, s, "agent.new", assistantwire.ModelBinding{Provider: "launcher.dsh"})
	ctx := context.Background()
	s.RecordHealth(ctx, "box", "dsh", HealthResult{Err: agyRouteError, Source: HealthSourceStart, At: time.Now().Add(-time.Hour)})

	s.HealthRound(ctx, true)
	checked := checkedNow(f)
	if !slices.Contains(checked, "box/dsh") || slices.ContainsFunc(checked, func(c string) bool { return c == "server/dsh" || c == "l4/dsh" || strings.HasSuffix(c, "/agy") }) {
		t.Fatalf("checked %v: want only dsh where it failed", checked)
	}
	if r := healthState(s, "box", "dsh"); r.State != HealthOK {
		t.Fatalf("a passing recheck should clear Agents' default: %+v", r)
	}
}

// "Check now" of the main chat's runtime launcher (POST /api/v1/launchers/health/check?launcher=agy) checks it while it
// fails, with the periodic checks off as by default, and answers its new record. Asked for by name, a runtime's launcher
// the machine lists is checked whatever its record says (#14534): agy once it works, dsh that nobody runs on.
func TestLauncherHealthCheckNowRechecksTheMainChatsRuntime(t *testing.T) {
	s, f := launcherHealthRuntimeHub(t)
	f.mu.Lock()
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.mu.Unlock()
	ctx := context.Background()
	s.RecordHealth(ctx, "server", "agy", HealthResult{Err: agyRouteError, Source: HealthSourceStart, At: time.Now().Add(-45 * time.Minute)})
	s.RecordHealth(ctx, "server", "dsh", HealthResult{Err: agyRouteError, Source: HealthSourceStart})

	var out struct {
		Records []LauncherHealth `json:"records"`
	}
	if err := json.Unmarshal(postJSON(t, s, "/api/v1/launchers/health/check?machine=server&launcher=agy"), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Records) != 1 || out.Records[0].Launcher != "agy" || out.Records[0].State != HealthOK {
		t.Fatalf("check now of agy: %+v", out.Records)
	}
	if r := healthState(s, "server", "agy"); r.State != HealthOK {
		t.Fatalf("record after check now: %+v", r)
	}

	n := len(checkedNow(f))
	for _, launcher := range []string{"agy", "dsh"} {
		if err := json.Unmarshal(postJSON(t, s, "/api/v1/launchers/health/check?machine=server&launcher="+launcher), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Records) != 1 || out.Records[0].Launcher != launcher || out.Records[0].State != HealthOK {
			t.Fatalf("check now of %s: %+v", launcher, out.Records)
		}
	}
	if got := checkedNow(f)[n:]; !slices.Equal(got, []string{"server/agy", "server/dsh"}) {
		t.Fatalf("checked %v: want the two launchers asked for, once each", got)
	}
	if r := healthState(s, "server", "dsh"); r.State != HealthOK {
		t.Fatalf("a passing check now should clear dsh's record: %+v", r)
	}
}

// The case #14534 met: agy is neither the main chat's nor the Agents' launcher, and a failed start left it failing.
// "Test again" checks it and answers its new record (still failing, then passing); a check of one launcher keeps the
// records of the others the machine lists, checked or not, and drops only those of a launcher it no longer lists.
func TestLauncherHealthCheckNowChecksAnyListedRuntimeLauncher(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "work"}, agyRuntimeLauncher, dshRuntimeLauncher}
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.checks["server/agy"] = proto.LauncherCheck{Agent: "agy", Error: "Method not found: session/set_mode"}
	f.mu.Unlock()
	ctx := context.Background()
	s.RecordHealth(ctx, "server", "agy", HealthResult{Err: "Method not found: session/set_mode", Source: HealthSourceStart, At: time.Now().Add(-30 * time.Minute)})
	s.RecordHealth(ctx, "server", "dsh", HealthResult{Err: agyRouteError, Source: HealthSourceStart})
	s.RecordHealth(ctx, "server", "gone", HealthResult{Err: agyRouteError, Source: HealthSourceStart})

	check := func() []LauncherHealth {
		t.Helper()
		var out struct {
			Records []LauncherHealth `json:"records"`
		}
		if err := json.Unmarshal(postJSON(t, s, "/api/v1/launchers/health/check?machine=server&launcher=agy"), &out); err != nil {
			t.Fatal(err)
		}
		return out.Records
	}
	got := check()
	if len(got) != 1 || got[0].Launcher != "agy" || got[0].State == HealthOK || got[0].Kind != ErrKindCLIOutdated || got[0].Source != HealthSourceCheck {
		t.Fatalf("test again of a failing agy: %+v", got)
	}
	if r, ok := s.LauncherHealth(ctx, "server", "dsh"); !ok || !r.Failing() || r.Kind != ErrKindModelRoute {
		t.Fatalf("checking agy dropped dsh's record, which the machine still lists: %+v %v", r, ok)
	}
	if r, ok := s.LauncherHealth(ctx, "server", "gone"); ok {
		t.Fatalf("the record of a launcher the machine no longer lists stayed: %+v", r)
	}

	f.mu.Lock()
	delete(f.checks, "server/agy") // agy updated
	f.mu.Unlock()
	if got := check(); len(got) != 1 || got[0].State != HealthOK {
		t.Fatalf("test again of a fixed agy: %+v", got)
	}
	if r := healthState(s, "server", "agy"); r.State != HealthOK || r.Unusable() {
		t.Fatalf("a passing test again should clear agy's record: %+v", r)
	}
	if checked := checkedNow(f); slices.ContainsFunc(checked, func(c string) bool { return c != "server/agy" }) {
		t.Fatalf("checked %v: test again of agy checks agy alone", checked)
	}
}

// referenceLaunchers marks names as actively referenced by an enabled model profile tier.
func referenceLaunchers(t *testing.T, s *Component, names ...string) {
	t.Helper()
	ctx := t.Context()
	st := s.host.Store()
	if st == nil {
		t.Fatal("referenceLaunchers needs a store")
	}
	var ps ModelProfiles
	if _, err := st.Setting(ctx, ModelProfilesKey, &ps); err != nil {
		t.Fatal(err)
	}
	if ps.Revision == 0 {
		ps.Revision = 1
	}
	idx := -1
	for i := range ps.Profiles {
		if ps.Profiles[i].ID == "test-health-refs" {
			idx = i
			break
		}
	}
	if idx < 0 {
		ps.Profiles = append(ps.Profiles, ModelProfile{ID: "test-health-refs", Name: "Test health refs"})
		idx = len(ps.Profiles) - 1
	}
	if ps.Profiles[idx].Tiers == nil {
		ps.Profiles[idx].Tiers = map[string]ModelTier{}
	}
	tier := ps.Profiles[idx].Tiers["dev"]
	existing := map[string]bool{}
	for _, c := range tier.List() {
		if c.Launcher != "" {
			existing[c.Launcher] = true
		}
	}
	for _, n := range names {
		if !existing[n] {
			tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: n})
			existing[n] = true
		}
	}
	ps.Profiles[idx].Tiers["dev"] = tier
	if err := st.PutSetting(ctx, ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
}

// authOnlyDevs is a device layer whose node announces the zero-inference
// auth-only launcher check capability when authOnly is true.
type authOnlyDevs struct {
	localDevs
	authOnly bool
}

func (d authOnlyDevs) NodeAnnounced(id, capability string) bool {
	return d.authOnly && capability == nodeproto.LauncherCheckAuthOnly
}

func TestNativeAccountProbeAdmissionDecisions(t *testing.T) {
	now := time.Now()
	signedOut := LauncherHealth{State: HealthNotLoggedIn, ChannelKind: proto.ChannelNative, Kind: ErrKindNotLoggedIn, CheckedAt: now.Add(-HealthNotLoggedInRecheck - time.Minute)}
	quota := LauncherHealth{State: HealthFailing, ChannelKind: proto.ChannelNative, Kind: ErrKindUsageLimit, CheckedAt: now.Add(-HealthQuotaRecheck - time.Minute)}
	transient := LauncherHealth{State: HealthFailing, Kind: ErrKindTimeout, CheckedAt: now.Add(-DefaultHealthInterval - time.Minute)}
	for _, tc := range []struct {
		name     string
		kind     string
		in       automaticRecoveryInput
		want     string
		onDemand onDemandRecheckInput
		wantOn   string
	}{
		{"unreferenced native sign-in never probed", "signin",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: true, Record: signedOut, NativeAccount: true, Admitted: false, AuthOnlySupported: true},
			healthProbeNone,
			onDemandRecheckInput{HealthEnabled: true, Record: signedOut, NativeAccount: true, Admitted: false, AuthOnlySupported: true},
			healthProbeNone},
		{"unreferenced native quota never probed", "quota",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: true, Record: quota, NativeAccount: true, Admitted: false},
			healthProbeNone,
			onDemandRecheckInput{HealthEnabled: true, Record: quota, NativeAccount: true, Admitted: false},
			healthProbeNone},
		{"admitted native sign-in with auth-only capability", "signin-admitted",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: false, Record: signedOut, NativeAccount: true, Admitted: true, AuthOnlySupported: true},
			healthProbeAuthOnly,
			onDemandRecheckInput{HealthEnabled: false, Record: signedOut, NativeAccount: true, Admitted: true, AuthOnlySupported: true},
			healthProbeAuthOnly},
		{"admitted native sign-in without capability", "signin-no-cap",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: true, Record: signedOut, NativeAccount: true, Admitted: true, AuthOnlySupported: false},
			healthProbeNone,
			onDemandRecheckInput{HealthEnabled: true, Record: signedOut, NativeAccount: true, Admitted: true, AuthOnlySupported: false},
			healthProbeActive},
		{"admitted native quota blocked when health off", "quota-off",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: false, Record: quota, NativeAccount: true, Admitted: true},
			healthProbeNone,
			onDemandRecheckInput{HealthEnabled: false, Record: quota, NativeAccount: true, Admitted: true},
			healthProbeNone},
		{"admitted native quota active when health on", "quota-on",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: true, Record: quota, NativeAccount: true, Admitted: true},
			healthProbeActive,
			onDemandRecheckInput{HealthEnabled: true, Record: quota, NativeAccount: true, Admitted: true},
			healthProbeActive},
		{"non-native transient blocked when health off", "transient-off",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: false, Record: transient},
			healthProbeNone,
			onDemandRecheckInput{HealthEnabled: false, Record: transient},
			healthProbeNone},
		{"non-native deterministic 4xx backs off when health on", "4xx-on",
			automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: true, Record: transient},
			healthProbeNone,
			onDemandRecheckInput{HealthEnabled: true, Record: transient, DeterministicNonQuota4xx: true},
			healthProbeActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, reason := decideAutomaticRecovery(tc.in); got != tc.want {
				t.Fatalf("decideAutomaticRecovery = %v (%s), want %v", got, reason, tc.want)
			}
			if got, reason := decideOnDemandRecheck(tc.onDemand); got != tc.wantOn {
				t.Fatalf("decideOnDemandRecheck = %v (%s), want %v", got, reason, tc.wantOn)
			}
		})
	}
}

func TestUnreferencedNativeAccountGetsZeroBackgroundProbes(t *testing.T) {
	for _, healthOn := range []bool{true, false} {
		t.Run(map[bool]string{true: "health-on", false: "health-off"}[healthOn], func(t *testing.T) {
			s, f := launcherHealthHub(t)
			f.hello.Agents.LauncherHealth.Enabled = new(healthOn)
			f.launcherList = []proto.Launcher{{Name: "work"}, {Name: "codex", Source: "zshrc", Agent: "codex"}}
			var codexProbes atomic.Int32
			f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
				var p struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(raw, &p)
				if p.Name == "codex" {
					codexProbes.Add(1)
				}
				return proto.LauncherCheck{OK: true, Agent: "claude", Model: "m"}, nil
			})
			ctx := t.Context()
			old := time.Now().Add(-HealthQuotaRecheck - time.Hour)
			s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", NotLoggedIn: true, Err: "not logged in", Source: HealthSourceCheck, At: old})
			s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", Kind: ErrKindUsageLimit, Err: "usage limit reached", Source: HealthSourceCheck, At: old})
			s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", Kind: ErrKindTimeout, Err: "timed out", Source: HealthSourceCheck, At: old})
			s.HealthRound(ctx, true)
			s.HealthMachineConnected(ctx, "l4")
			s.HealthRound(ctx, true)
			if n := codexProbes.Load(); n != 0 {
				t.Fatalf("unreferenced native account got %d background probes", n)
			}
			if r := healthState(s, "l4", "codex"); r.State == HealthOK {
				t.Fatalf("unreferenced native account record changed: %+v", r)
			}
		})
	}
}

func TestSignInRecheckUsesZeroInferenceAuthOnly(t *testing.T) {
	for _, tc := range []struct {
		name     string
		healthOn bool
		authOnly bool
		wantAuth int32
		wantNone int32
	}{
		{"health off auth-only capability", false, true, 1, 0},
		{"health on auth-only capability", true, true, 1, 0},
		{"health off no capability", false, false, 0, 1},
		{"health on no capability", true, false, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			f.hello.Agents.LauncherHealth.Enabled = new(tc.healthOn)
			f.launcherList = []proto.Launcher{{Name: "work"}, {Name: "claude", Source: "builtin", Agent: "claude"}, {Name: "codex", Source: "zshrc", Agent: "codex"}}
			f.mu.Lock()
			f.devices = []assistantwire.Device{{ID: "l4", Name: "l4", Online: true, Reachable: true}}
			f.mu.Unlock()
			referenceLaunchers(t, s, "claude")
			f.mu.Lock()
			f.devs = authOnlyDevs{authOnly: tc.authOnly}
			f.mu.Unlock()
			var authOnlyCalls atomic.Int32
			var modelCalls atomic.Int32
			f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				name, _ := p["name"].(string)
				if name == "work" {
					return proto.LauncherCheck{OK: true, Agent: "claude", Model: "m"}, nil
				}
				if name != "claude" {
					t.Errorf("unreferenced native account %q was probed", name)
					return proto.LauncherCheck{Agent: name}, nil
				}
				if p["auth_only"] == true {
					authOnlyCalls.Add(1)
					if _, ok := p["model"]; ok {
						t.Errorf("auth-only check sent a model: %v", p)
					}
					return proto.LauncherCheck{OK: true, Agent: "claude"}, nil
				}
				modelCalls.Add(1)
				return proto.LauncherCheck{Agent: "claude"}, nil
			})
			ctx := t.Context()
			old := time.Now().Add(-HealthNotLoggedInRecheck - time.Minute)
			s.RecordHealth(ctx, "l4", "claude", HealthResult{Agent: "claude", NotLoggedIn: true, Err: "not logged in", Source: HealthSourceCheck, At: old})
			s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", NotLoggedIn: true, Err: "not logged in", Source: HealthSourceCheck, At: old})
			s.HealthRound(ctx, true)
			if authOnlyCalls.Load() != tc.wantAuth || modelCalls.Load() != 0 {
				t.Fatalf("auth_only=%d model=%d, want auth_only=%d model=0", authOnlyCalls.Load(), modelCalls.Load(), tc.wantAuth)
			}
			if tc.authOnly {
				if r := healthState(s, "l4", "claude"); r.State != HealthOK || r.Kind != "" {
					t.Fatalf("auth-only sign-in check did not clear record: %+v", r)
				}
			} else if r := healthState(s, "l4", "claude"); r.State != HealthNotLoggedIn {
				t.Fatalf("sign-in record changed without capability: %+v", r)
			}
			if r := healthState(s, "l4", "codex"); r.State != HealthNotLoggedIn {
				t.Fatalf("unreferenced signed-out account changed: %+v", r)
			}
		})
	}
}

func TestOnDemandProbeBlockedWhenHealthDisabled(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.hello.Agents.LauncherHealth.Enabled = new(false)
	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
		probes.Add(1)
		return proto.LauncherCheck{OK: true, Agent: "codex"}, nil
	})
	ctx := t.Context()
	s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", Kind: ErrKindAuth, Err: "API Error: 401 invalid api key", Source: HealthSourceCheck})
	if _, bad := s.LauncherUnusableNow(ctx, "l4", "codex"); !bad {
		t.Fatal("deterministic 4xx must stay refused")
	}
	if res, got, _ := s.RecheckLauncherNow(ctx, "l4", "codex"); got {
		t.Fatalf("RecheckLauncherNow ran with health disabled: %+v", res)
	}
	if probes.Load() != 0 {
		t.Fatalf("health disabled fired %d probes", probes.Load())
	}

	// Even with health checks enabled, an unreferenced native account never
	// receives an active probe from any on-demand trigger.
	f.hello.Agents.LauncherHealth.Enabled = new(true)
	referenceLaunchers(t, s, "claude")
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"})
	s.RecordHealth(ctx, "l4", "codex", HealthResult{Agent: "codex", Kind: ErrKindAuth, Err: "API Error: 401 invalid api key", Source: HealthSourceCheck})
	if _, bad := s.LauncherUnusableNow(ctx, "l4", "codex"); !bad {
		t.Fatal("unreferenced native account must stay refused")
	}
	if _, got, _ := s.RecheckLauncherNow(ctx, "l4", "codex"); got {
		t.Fatal("RecheckLauncherNow ran on an unreferenced native account")
	}
	s.RecordStartFailure(ctx, "l4", "codex", errors.New("start failed"))
	if probes.Load() != 0 {
		t.Fatalf("unreferenced native account received %d on-demand probes", probes.Load())
	}
}

func TestNativeProbeAdmissionRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now()
		healthEnabled := rapid.Bool().Draw(rt, "healthEnabled")
		native := rapid.Bool().Draw(rt, "native")
		admitted := rapid.Bool().Draw(rt, "admitted")
		authOnly := rapid.Bool().Draw(rt, "authOnlySupported")
		stateKind := rapid.SampledFrom([]string{"signin", "quota", "transient"}).Draw(rt, "kind")
		var rec LauncherHealth
		switch stateKind {
		case "signin":
			rec = LauncherHealth{State: HealthNotLoggedIn, ChannelKind: proto.ChannelNative, Kind: ErrKindNotLoggedIn, CheckedAt: now.Add(-HealthNotLoggedInRecheck - time.Minute)}
		case "quota":
			rec = LauncherHealth{State: HealthFailing, Kind: ErrKindUsageLimit, CheckedAt: now.Add(-HealthQuotaRecheck - time.Minute)}
		default:
			rec = LauncherHealth{State: HealthFailing, Kind: ErrKindTimeout, CheckedAt: now.Add(-DefaultHealthInterval - time.Minute)}
		}
		auto, _ := decideAutomaticRecovery(automaticRecoveryInput{Now: now, Interval: DefaultHealthInterval, HealthEnabled: healthEnabled, Record: rec, NativeAccount: native, Admitted: admitted, AuthOnlySupported: authOnly})
		if native && !admitted && auto != healthProbeNone {
			rt.Fatalf("unreferenced native automatic probe %v", auto)
		}
		if !healthEnabled && auto == healthProbeActive {
			rt.Fatalf("health disabled automatic active probe")
		}
		if auto == healthProbeAuthOnly && !(native && admitted && authOnly && stateKind == "signin") {
			rt.Fatalf("auth-only automatic probe on %s native=%v admitted=%v cap=%v", stateKind, native, admitted, authOnly)
		}
		on, _ := decideOnDemandRecheck(onDemandRecheckInput{HealthEnabled: healthEnabled, Record: rec, NativeAccount: native, Admitted: admitted, AuthOnlySupported: authOnly, DeterministicNonQuota4xx: rapid.Bool().Draw(rt, "4xx")})
		if !healthEnabled && on == healthProbeActive {
			rt.Fatalf("health disabled on-demand active probe")
		}
		base := time.Duration(rapid.IntRange(1, 120).Draw(rt, "baseSec")) * time.Second
		max := time.Duration(rapid.IntRange(1, 3600).Draw(rt, "maxSec")) * time.Second
		prev := time.Duration(0)
		for attempts := range 10 {
			d := backoffDelay(base, max, attempts)
			if d < base {
				rt.Fatalf("backoff %v below base %v", d, base)
			}
			limit := max
			if limit < base {
				limit = base
			}
			if d > limit {
				rt.Fatalf("backoff %v above bound %v", d, limit)
			}
			if d < prev {
				rt.Fatalf("backoff decreased: %v then %v", prev, d)
			}
			prev = d
		}
	})
}

func TestRunAuthOnlyAndNativeAuthState(t *testing.T) {
	home := t.TempDir()
	managed := machineops.NewManagedLaunchers()
	cfg := launchers.NewConfig(home, t.TempDir(), "personad", home, managed, new(atomic.Pointer[string]), nil, nil)

	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "model-process")
	for _, name := range []string{"claude", "codex", "agy"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	argsFile := filepath.Join(t.TempDir(), "cursor-args")
	cursorScript := "#!/bin/sh\necho \"$@\" >> " + argsFile + "\ncase \"$1\" in status) echo \"$CURSOR_FAKE_STATUS\";; *) touch " + marker + ";; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "cursor-agent"), []byte(cursorScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("CURSOR_API_KEY", "")
	for _, k := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTIGRAVITY_CLI_CONFIG_DIR"} {
		t.Setenv(k, "")
	}
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(agyDir, "antigravity-oauth-token")
	writeToken := func() {
		t.Helper()
		if err := os.WriteFile(tokenFile, []byte(`{"token":{"access_token":"at-1","refresh_token":"rt-1"},"id_token_email":"user@example.com"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeToken := func() {
		t.Helper()
		if err := os.Remove(tokenFile); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	check := func(label string, res proto.LauncherCheck, wantOK, wantNotLoggedIn bool, wantAgent string) {
		t.Helper()
		if res.OK != wantOK || res.NotLoggedIn != wantNotLoggedIn {
			t.Fatalf("%s: got %+v, want OK=%v NotLoggedIn=%v", label, res, wantOK, wantNotLoggedIn)
		}
		if wantAgent != "" && res.Agent != wantAgent {
			t.Fatalf("%s: agent=%q, want %q", label, res.Agent, wantAgent)
		}
		if !wantOK && !wantNotLoggedIn && res.Error != "" {
			t.Fatalf("%s: ambiguous state must not set error: %+v", label, res)
		}
	}

	// Claude family: signed in, signed out, ambiguous and error all fail closed.
	for _, tc := range []struct {
		name    string
		state   string
		err     error
		wantOK  bool
		wantOut bool
	}{
		{"claude logged in", proto.ClaudeLoggedIn, nil, true, false},
		{"claude not logged in", proto.ClaudeNotLoggedIn, nil, false, true},
		{"claude unknown", proto.ClaudeAuthUnknown, nil, false, false},
		{"claude error", "", errors.New("status failed"), false, false},
	} {
		res := cfg.RunAuthOnly(t.Context(), "claude", "claude", func(context.Context, string) (proto.ClaudeAuthStatus, error) {
			return proto.ClaudeAuthStatus{State: tc.state}, tc.err
		}, nil)
		check(tc.name, res, tc.wantOK, tc.wantOut, "claude")
	}

	// Codex family: own login, signed out, missing binary, non-authoritative and unknown.
	for _, tc := range []struct {
		name          string
		st            proto.OwnServiceState
		missing       bool
		authoritative bool
		wantOK        bool
		wantOut       bool
	}{
		{"codex signed in", proto.OwnServiceState{Agent: "codex", Own: true, Known: true}, false, true, true, false},
		{"codex signed out", proto.OwnServiceState{Agent: "codex", Own: false, Known: true}, false, true, false, true},
		{"codex missing", proto.OwnServiceState{Agent: "codex", Own: false, Known: true}, true, true, false, false},
		{"codex non-authoritative", proto.OwnServiceState{Agent: "codex", Own: false, Known: true}, false, false, false, false},
		{"codex unknown", proto.OwnServiceState{Agent: "codex", Known: false}, false, true, false, false},
	} {
		res := cfg.RunAuthOnly(t.Context(), "codex", "codex", nil, func(context.Context) (proto.OwnServiceState, bool, bool) {
			return tc.st, tc.missing, tc.authoritative
		})
		check(tc.name, res, tc.wantOK, tc.wantOut, "codex")
	}

	// Agy family: token file, API key, darwin signed-out and ambiguous unknown.
	removeToken()
	if signedIn, known := cfg.AgyNativeAuthState("linux"); signedIn || known {
		t.Fatalf("linux missing token = (%v,%v), want unknown", signedIn, known)
	}
	writeToken()
	if signedIn, known := cfg.AgyNativeAuthState("linux"); !signedIn || !known {
		t.Fatalf("linux token file = (%v,%v), want signed in", signedIn, known)
	}
	check("agy token file", cfg.RunAuthOnly(t.Context(), "agy", "agy", nil, nil), true, false, "agy")
	t.Setenv("GEMINI_API_KEY", "test-key")
	if signedIn, known := cfg.AgyNativeAuthState("linux"); !signedIn || !known {
		t.Fatalf("gemini api key = (%v,%v), want signed in", signedIn, known)
	}
	t.Setenv("GEMINI_API_KEY", "")
	removeToken()
	prevStamp := agy.KeychainStampFn
	agy.KeychainStampFn = func() string { return "keychain:none" }
	if signedIn, known := cfg.AgyNativeAuthState("darwin"); signedIn || !known {
		t.Fatalf("darwin signed out = (%v,%v), want known signed out", signedIn, known)
	}
	agy.KeychainStampFn = prevStamp
	check("agy ambiguous", cfg.RunAuthOnly(t.Context(), "agy", "agy", nil, nil), false, false, "agy")

	// Managed agy never reports a native sign-in state.
	writeToken()
	managed.SetManaged([]proto.ManagedLauncher{{Name: "agy", Agent: "agy", BaseURL: "https://gw.example", APIKey: "k"}})
	check("managed agy", cfg.RunAuthOnly(t.Context(), "agy", "agy", nil, nil), false, false, "agy")
	managed.SetManaged(nil)

	// Cursor family: status command only, signed in, signed out, ambiguous and API key.
	t.Setenv("CURSOR_FAKE_STATUS", "Logged in as user@example.com")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); !signedIn || !known {
		t.Fatalf("cursor signed in = (%v,%v)", signedIn, known)
	}
	check("cursor signed in", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), true, false, "cursor")
	t.Setenv("CURSOR_FAKE_STATUS", "Not logged in")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); signedIn || !known {
		t.Fatalf("cursor signed out = (%v,%v)", signedIn, known)
	}
	check("cursor signed out", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), false, true, "cursor")
	t.Setenv("CURSOR_FAKE_STATUS", "ambiguous output")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); signedIn || known {
		t.Fatalf("cursor ambiguous = (%v,%v), want unknown", signedIn, known)
	}
	check("cursor ambiguous", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), false, false, "cursor")
	t.Setenv("CURSOR_API_KEY", "test-key")
	if signedIn, known := cfg.CursorNativeAuthState(t.Context()); !signedIn || !known {
		t.Fatalf("cursor api key = (%v,%v)", signedIn, known)
	}
	check("cursor api key", cfg.RunAuthOnly(t.Context(), "cursor", "cursor", nil, nil), true, false, "cursor")

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("auth-only checks spawned a model inference process: %v", err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(args)), "\n") {
		if line != "status" {
			t.Fatalf("cursor received non-status command %q", line)
		}
	}
}

func TestRepairFollowUpProbeAdmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		healthOn  bool
		launcher  string
		native    bool
		wantProbe int32
	}{
		{"health off blocks work", false, "work", false, 0},
		{"health on admits work", true, "work", false, 1},
		{"health on blocks unreferenced native", true, "codex", true, 0},
		{"health off blocks unreferenced native", false, "codex", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			f.hello.Agents.LauncherHealth.Enabled = new(tc.healthOn)
			if tc.native {
				f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"})
			}
			var probes atomic.Int32
			f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
				probes.Add(1)
				return proto.LauncherCheck{OK: true, Agent: "claude", Model: "m"}, nil
			})
			ctx := t.Context()
			s.RecordHealth(ctx, "l4", tc.launcher, HealthResult{Agent: "claude", Kind: ErrKindAuth, Err: "API Error: 401 invalid api key", Source: HealthSourceCheck})
			s.SetHealthState(ctx, "l4", tc.launcher, HealthRepairing, "", nil)
			s.health.Mu.Lock()
			s.health.Repairs["l4"] = &machineRepair{
				Machine: "l4", Launchers: []string{tc.launcher}, AgentMachine: "l4", SessionID: "repair-follow",
				StartedAt: time.Now().UTC().Add(-10 * time.Minute),
			}
			s.health.Mu.Unlock()
			s.FollowRepairs(ctx, s.HealthConfig(ctx))
			if got := probes.Load(); got != tc.wantProbe {
				t.Fatalf("follow-up probes = %d, want %d", got, tc.wantProbe)
			}
			r := healthState(s, "l4", tc.launcher)
			if tc.wantProbe == 0 && r.State == HealthRepairing {
				t.Fatalf("blocked follow-up left repairing state: %+v", r)
			}
			if tc.wantProbe == 1 && r.State != HealthOK {
				t.Fatalf("allowed follow-up did not recover: %+v", r)
			}
			s.health.Mu.Lock()
			_, still := s.health.Repairs["l4"]
			s.health.Mu.Unlock()
			if still {
				t.Fatal("follow-up left pending repair state")
			}
		})
	}
}

func TestNativeAdmissionFailsClosedAndPreservesSource(t *testing.T) {
	// Unreadable active references fail closed even when a partial map names the account.
	target := healthTarget{channel: proto.NativeChannel("claude"), channelKind: proto.ChannelNative, launcher: "claude", runtime: "claude"}
	if nativeAccountAdmittedWith("l4", "claude", target, proto.Launcher{Name: "claude"},
		map[string][]string{"claude": {"model_config:assistant"}}, false, discoveredOptInStore{}, false) {
		t.Fatal("unreadable active references admitted a native account")
	}
	if nativeAccountAdmittedWith("l4", "claude", target, proto.Launcher{Name: "claude"},
		map[string][]string{"claude": {"model_config:assistant"}}, true, discoveredOptInStore{}, false) != true {
		t.Fatal("readable active reference did not admit native account")
	}

	// healthReferences must use the configured default launcher, never a manufactured claude fallback.
	c, h := newRoleLaunchComponent(t)
	h.settings = NewSettingsView("box", "main", "box", "codex", "", nil, true)
	refs, _ := c.healthReferences(t.Context())
	if !slices.Contains(refs["codex"], "assistant.default") || len(refs["claude"]) != 0 {
		t.Fatalf("healthReferences default = codex:%v claude:%v, want configured codex only", refs["codex"], refs["claude"])
	}

	// Unreadable settings store fails closed for native admission.
	base := newHealthCleanupHost(t)
	unread := &unreadHost{healthCleanupHost: base, unread: "model_config.", prefixes: true}
	uc := New(unread)
	if uc.nativeAccountProbeAdmitted(t.Context(), "box", "claude", target, proto.Launcher{Name: "claude"}) {
		t.Fatal("unreadable store admitted native account")
	}

	// Source-qualified runtime opt-in matches on on-demand, stored-record and repair paths
	// even when the caller passes a source-less launcher.
	s, _ := launcherHealthHub(t)
	ctx := t.Context()
	s.models.ZshrcMu.Lock()
	s.models.Zshrc = map[string][]proto.Launcher{"l4": {{Name: "agy", Source: "runtime-agy", Agent: "agy"}}}
	s.models.ZshrcMu.Unlock()
	if err := s.PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
		Version: discoveredOptInVersion, Initialized: true,
		Enabled: []discoveredOptInEntry{{
			Key:     discoveredEntryKey(proto.DiscoveredSourceRuntimeSocket, "runtime-agy", "agy"),
			Machine: "l4", Source: "runtime-agy", Launcher: "agy", Enabled: true,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	agyTarget := s.ResolveHealthTarget(ctx, "l4", "agy")
	if !s.nativeAccountProbeAdmitted(ctx, "l4", "agy", agyTarget, proto.Launcher{Name: "agy"}) {
		t.Fatal("source-qualified opt-in was not honored on on-demand admission")
	}
	if !s.repairFollowUpProbeAllowed(ctx, "l4", "agy", HealthConfig{on: true}) {
		t.Fatal("source-qualified opt-in was not honored on repair follow-up admission")
	}
	rec := LauncherHealth{Machine: "l4", Launcher: "agy", Channel: "native:agy", ChannelKind: proto.ChannelNative, Agent: "agy"}
	refs, refsKnown := s.healthReferences(ctx)
	optIn, optInKnown := s.discoveredOptInKnown(ctx)
	if !s.nativeAccountRecordAdmitted(ctx, "l4", rec, refs, refsKnown, optIn, optInKnown) {
		t.Fatal("source-qualified opt-in was not honored on stored-record admission")
	}
}
