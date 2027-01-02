package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type readonlyPreflightHost struct{ *applyBindingHost }

func TestReadonlyCodexUnplacedPreflight(t *testing.T) {
	h := readonlyPreflightHost{newApplyBindingHost(t)}
	h.SetDevices(assistantwire.Device{ID: "box", Online: true})
	if err := h.MemStore().PutSetting(t.Context(), discoveredOptInKey, defaultDiscoveredOptInStore()); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	c.models.Zshrc = map[string][]proto.Launcher{"box": {{Name: "codex", Agent: "codex", ReadonlyUnsupported: true}}}
	in := assistantwire.LaunchDraftInput{Launcher: "codex", ReadonlyWork: true}
	if err := c.PreflightTaskDraft(t.Context(), LaunchResolveReq{Draft: in, Lang: i18n.En}); err != nil {
		t.Fatalf("unplaced readonly preflight must not refuse prompt-constrained codex: %v", err)
	}
}

func TestTaskLaunchModelEffortPreflight(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	c.models.Rows = map[string][]proto.AgentModel{
		"box\x00codex":  {{ID: "example-model", Efforts: []string{"low", "medium"}}},
		"box\x00claude": {{ID: "example-model", Efforts: []string{"low", "medium", "high"}}},
	}
	now := time.Now()
	c.models.RowsAt = map[string]time.Time{"box\x00codex": now, "box\x00claude": now}
	tiers := map[string]ModelTier{
		"review": {Launcher: "codex", Model: "example-model", Effort: "max"},
		"dev":    {Launcher: "claude", Model: "example-model", Effort: "high"},
	}
	profiles := ModelProfiles{Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}}}
	if err := h.MemStore().PutSetting(t.Context(), ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, launcher, preset, effort, inherited string
		refused, wantChannel, wantEffort          string
	}{
		{name: "explicit high", launcher: "codex", effort: "high", refused: "high"},
		{name: "inherits space default max", launcher: "codex", inherited: "max", refused: "max"},
		{name: "inherits profile preset max", preset: "review", refused: "max"},
		{name: "explicit effort overrides profile", preset: "review", effort: "medium", wantChannel: "native:codex", wantEffort: "medium"},
		{name: "Claude Code profile supports high", preset: "dev", wantChannel: "native:claude", wantEffort: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := assistantwire.LaunchDraftInput{Machine: "box", Launcher: tc.launcher, Preset: tc.preset, Effort: tc.effort, ReadonlyWork: true}
			if tc.launcher != "" {
				draft.Model = "example-model"
			}
			resolved, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
				Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true,
				SpaceDefaults: &assistantwire.LaunchDefaultsInput{Effort: tc.inherited},
			})
			if tc.refused != "" {
				var refusal *assistantwire.LaunchRefusalError
				if !errors.As(err, &refusal) || refusal.Code != assistantwire.LaunchFailEffortUnsupported {
					t.Fatalf("resolved %s/%s with effort %q, error = %v, want refusal", resolved.Channel, resolved.EffectiveModel(), resolved.Effort, err)
				}
				for _, part := range []string{tc.refused, "native:codex", "example-model", "low, medium"} {
					if !strings.Contains(refusal.Message, part) {
						t.Errorf("refusal %q doesn't include %q", refusal.Message, part)
					}
				}
				return
			}
			if err != nil || resolved.Machine != "box" || resolved.Channel != tc.wantChannel ||
				resolved.EffectiveModel() != "example-model" || resolved.WireEffort != tc.wantEffort || resolved.Capability != "readonly" {
				t.Fatalf("read-only launch = %+v, error = %v", resolved, err)
			}
		})
	}
}

func TestTaskTierEffortFallback(t *testing.T) {
	const gateway = "example-gateway"
	const noThinking = "example-no-thinking"
	const codexModel = "example-codex"
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: gateway, Agent: "claude", Source: "persona"})
	if err := h.MemStore().PutSetting(t.Context(), LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
		Name: gateway, Kind: "launcher", Agent: "claude", BaseURL: "https://api.example.com",
		Model: noThinking, Effort: "medium",
		Models: []proto.ProviderModel{{ID: noThinking, NoEffort: true}, {ID: "example-thinking", Efforts: []string{"low"}}},
	}}}); err != nil {
		t.Fatal(err)
	}
	c.models.Rows = map[string][]proto.AgentModel{"box\x00codex": {{ID: codexModel, Efforts: []string{"medium"}}}}
	c.models.RowsAt = map[string]time.Time{"box\x00codex": time.Now()}
	for _, tc := range []struct {
		name, tier, model, effort, secondEffort, explicitEffort string
		wantCandidate                                           int
		wantEffort, wantNote                                    string
	}{
		{name: "dev with launcher default", tier: "dev", model: noThinking, secondEffort: "medium", wantEffort: "none", wantNote: "only runs without thinking"},
		{name: "core with tier default", tier: "core", model: noThinking, effort: "high", secondEffort: "medium", wantEffort: "none", wantNote: "only runs without thinking"},
		{name: "core with saved none", tier: "core", model: noThinking, effort: "none", secondEffort: "medium", wantEffort: "none"},
		{name: "next compatible candidate", tier: "core", model: "example-thinking", effort: "high", secondEffort: "medium", wantCandidate: 1, wantEffort: "medium", wantNote: "after an incompatible thinking level"},
		{name: "all incompatible", tier: "core", model: "example-thinking", effort: "high", secondEffort: "high", wantCandidate: -1},
		{name: "explicit effort keeps its refusal", tier: "core", model: noThinking, secondEffort: "medium", explicitEffort: "high", wantCandidate: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered, Candidates: []TierCandidate{
				{Launcher: gateway, Model: tc.model, Effort: tc.effort},
				{Launcher: "codex", Model: codexModel, Effort: tc.secondEffort},
			}}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{tc.tier: tier})
			req := LaunchResolveReq{Lang: i18n.En, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true,
				Draft: assistantwire.LaunchDraftInput{Machine: "box", Preset: tc.tier, Effort: tc.explicitEffort, ReadonlyWork: true}}
			wire, pick, err := c.ResolveLaunch(t.Context(), req)
			if tc.wantCandidate < 0 {
				if !IsEffortRefusal(err) {
					t.Fatalf("expected incompatible effort refusal, got %+v, %v", wire, err)
				}
				if tc.name == "all incompatible" && (!strings.Contains(err.Error(), tc.model) || !strings.Contains(err.Error(), codexModel)) {
					t.Fatalf("refusal omitted a candidate: %v", err)
				}
				return
			}
			wantModel := tier.Candidates[tc.wantCandidate].Model
			if err != nil || pick == nil || pick.Candidate != tc.wantCandidate || wire.Effort != tc.wantEffort ||
				wire.EffectiveModel() != wantModel || wire.Capability != "readonly" {
				t.Fatalf("launch = %+v, pick = %+v, error = %v", wire, pick, err)
			}
			if tc.wantEffort == "none" && wire.WireEffort != "" {
				t.Fatalf("no-thinking model received wire effort %q", wire.WireEffort)
			}
			if tc.wantNote != "" {
				var receipt strings.Builder
				pick.Dispatch().WriteReceiptNotes(&receipt, tc.tier)
				if !strings.Contains(receipt.String(), tc.wantNote) || !strings.Contains(receipt.String(), wantModel) {
					t.Fatalf("receipt = %q", receipt.String())
				}
			}
			if tc.model == noThinking {
				view, _, err := c.ActiveModelProfileResolved(t.Context())
				if err != nil || view == nil || view.Tiers[tc.tier].Effort != "none" {
					t.Fatalf("snapshot = %+v, error = %v", view, err)
				}
			}
		})
	}
}

func TestDispatchEffortPreflightReadsTargetCatalog(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {Launcher: "claude", Model: "preset-model"}})
	h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		switch method {
		case assistantwire.DeviceLaunchersList:
			return map[string]any{"launchers": c.models.Zshrc[machine]}, nil
		case assistantwire.DeviceLaunchersModels:
			if machine != "box" || params.(map[string]any)["name"] != "codex" {
				t.Errorf("model catalog requested on %s with %v", machine, params)
			}
			return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{
				{ID: "example-model", Efforts: []string{"low", "medium"}},
			}}, nil
		default:
			return nil, assistantwire.ErrNoDevice
		}
	})
	req := LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: "box", Runtime: "codex", Channel: "native:codex", Model: "example-model"},
		DraftFn: launchadapt.DraftFromDispatchStart, RequireCompatibleEffort: true,
		SpaceDefaults: &assistantwire.LaunchDefaultsInput{Effort: "max"},
	}
	if _, _, err := c.ResolveLaunch(t.Context(), req); !IsEffortRefusal(err) {
		t.Fatalf("dispatch preflight = %v, want refusal with the target launcher catalog", err)
	}
	req.SpaceDefaults.Effort = "medium"
	resolved, pick, err := c.ResolveLaunch(t.Context(), req)
	if err != nil || pick == nil || !pick.Bypass || resolved.Preset != "dev" ||
		resolved.Channel != "native:codex" || resolved.EffectiveModel() != "example-model" || resolved.WireEffort != "medium" {
		t.Fatalf("dispatch lost the role or explicit channel after loading the catalog: %+v, pick %+v, error %v", resolved, pick, err)
	}
}

func TestUnplacedTaskEffortPreflightChecksOtherComputers(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {Launcher: "codex", Model: "example-model"}})
	h.SetDevices(assistantwire.Device{ID: "box", Online: true}, assistantwire.Device{ID: "other", Online: true})
	c.models.Zshrc["other"] = c.models.Zshrc["box"]
	c.models.Rows = map[string][]proto.AgentModel{
		"box\x00codex":   {{ID: "example-model", Efforts: []string{"low", "medium"}}},
		"other\x00codex": {{ID: "example-model", Efforts: []string{"medium", "max"}}},
	}
	now := time.Now()
	c.models.RowsAt = map[string]time.Time{"box\x00codex": now, "other\x00codex": now}
	req := LaunchResolveReq{
		Draft:         assistantwire.LaunchDraftInput{Launcher: "codex", Model: "example-model"},
		SpaceDefaults: &assistantwire.LaunchDefaultsInput{Effort: "max"},
	}
	if err := c.PreflightTaskDraft(t.Context(), req); err != nil {
		t.Fatalf("preflight refused with another compatible computer: %v", err)
	}
	c.models.Rows["other\x00codex"] = c.models.Rows["box\x00codex"]
	if err := c.PreflightTaskDraft(t.Context(), req); !IsEffortRefusal(err) {
		t.Fatalf("preflight = %v, want refusal when every computer rules out the inherited effort", err)
	}
}

func TestReadonlyCodexLauncherPreflight(t *testing.T) {
	d := testDecl()
	native := proto.NativeChannel("codex")
	d.Channels[native] = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: "codex"}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: native}})
	machine := d.Machines["m1"]
	machine.Channels = append(machine.Channels, native)
	d.Machines["m1"] = machine
	d.readonlyUnsupported = map[string][]string{"m1": {"gw-codex"}}
	facts := d.factsSnapshot("")
	facts.ModelDefaults = assistantwire.LaunchDefaultsInput{Launcher: "gw-codex"}
	facts.Caller = assistantwire.LaunchCallerInput{Ceiling: "full"}
	in := assistantwire.LaunchResolveInput{Draft: assistantwire.LaunchDraftInput{Machine: "m1", Launcher: "gw-codex", ReadonlyWork: true}, Facts: facts}
	wire, fail := kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if fail != nil || wire.LegacyLauncher != "gw-codex" || wire.Capability != "readonly" {
		t.Fatalf("readonly explicit launcher should not be refused: %+v, %v", wire, fail)
	}
	in.Draft.Launcher = ""
	wire, fail = kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if fail != nil || wire.LegacyLauncher != "gw-codex" || wire.Capability != "readonly" {
		t.Fatalf("read-only default should stay on gw-codex without reroute: %+v, %v", wire, fail)
	}
	in.Draft.Launcher, in.Draft.ReadonlyWork = "gw-codex", false
	wire, fail = kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if fail != nil || wire.LegacyLauncher != "gw-codex" {
		t.Fatalf("writable request selected %+v, %v", wire, fail)
	}
}

// A runtime's own agy launcher starts on that runtime, which holds plan, so a read-only A2A or dispatch start may use it
// (#24499). A pane or PATH launcher, a Persona entry without a managed provider, and a shell definition that shadows the
// runtime's launcher do not count.
func TestRuntimeRunsAgyLauncher(t *testing.T) {
	acp := proto.LauncherEnvelope{Name: "agy", Agent: "agy", Source: "antigravity"}
	for _, tc := range []struct {
		name string
		list []proto.LauncherEnvelope
		want bool
	}{
		{"the runtime's own", []proto.LauncherEnvelope{acp}, true},
		{"PATH wrapper", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "path"}}, false},
		{"login shell", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "zshrc"}}, false},
		{"Persona entry without a managed provider", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "persona"}}, false},
		{"a runtime launcher of another kind", []proto.LauncherEnvelope{{Name: "agy", Agent: "codex", Source: "dsh"}}, false},
		{"shadowed by a shell definition", []proto.LauncherEnvelope{acp, {Name: "agy", Agent: "agy", Source: "shell"}}, false},
		{"another name", []proto.LauncherEnvelope{{Name: "agy-2", Agent: "agy", Source: "antigravity"}}, false},
	} {
		if got := runtimeRuns(tc.list, "agy") && !shellLauncherShadows(tc.list, "agy"); got != tc.want {
			t.Errorf("%s: runtime runs it = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFormatLaunchFailureRefusalHelper(t *testing.T) {
	var offers []launch.ModelOffer
	for i := 1; i <= 11; i++ {
		id := domaintest.Ok(t, launch.ParseModelID("synth-model-"+strconv.Itoa(i)))
		b := launch.NewModelOfferBuilder(id).WithEfforts(
			launch.NewEffortList([]launch.Effort{launch.EffortLow(), launch.EffortHigh()}),
			opt.None[launch.Effort](),
		)
		if i == 2 {
			b = b.WithWire(launch.EdgeTierBridgedExperimental(), opt.None[launch.ModelID](), launch.EffortWireCLIFlag())
		}
		offers = append(offers, domaintest.Ok(t, b.Build()))
	}
	alt := launch.NewExecAlternative(
		domaintest.Ok(t, launch.ParseRuntimeName("codex")),
		domaintest.Ok(t, launch.ParseChannelName("gw-alt")),
		launch.EdgeTierBridgedExperimental(),
	)
	cands := domaintest.Ok(t, launch.NewModelCandidatesBuilder(launch.CatalogStateKnown(), launch.ModelPolicyFixed()).
		WithOffers(launch.NewModelOfferList(offers)).
		WithAlternatives(launch.NewExecAlternativeList([]launch.ExecAlternative{alt})).
		Build())

	_, notFound := kitoutcome.Unpack(launch.MatchModel(domaintest.Ok(t, launch.ParseModelQuery("nonexistent-model")), opt.None[launch.Effort](), cands))
	if notFound == nil {
		t.Fatal("expected model_not_found failure")
	}
	zhErr := FormatLaunchFailure(notFound, i18n.ZhHans).Error()
	for _, want := range []string{"nonexistent-model", "synth-model-1 (low/high)", "synth-model-2 (low/high; 兼容桥（实验）)", "还有 3 个，用 a2a_sessions 查", "codex / gw-alt (兼容桥（实验）)"} {
		if !strings.Contains(zhErr, want) {
			t.Errorf("zh refusal missing %q:\n%s", want, zhErr)
		}
	}
	if strings.Contains(zhErr, "synth-model-9") {
		t.Errorf("zh refusal exceeded 8-model cap:\n%s", zhErr)
	}

	enErr := FormatLaunchFailure(notFound, i18n.En).Error()
	if !strings.Contains(enErr, "3 more (check with a2a_sessions)") || !strings.Contains(enErr, "compatibility bridge (experimental)") {
		t.Errorf("en refusal = %q", enErr)
	}

	_, ambigPrefix := kitoutcome.Unpack(launch.MatchModel(domaintest.Ok(t, launch.ParseModelQuery("synth-model")), opt.None[launch.Effort](), cands))
	if ambigPrefix == nil {
		t.Fatal("expected model_ambiguous for prefix synth-model")
	}
	ambigErr := FormatLaunchFailure(ambigPrefix, i18n.ZhHans).Error()
	if !strings.Contains(ambigErr, "对应多个模型") || !strings.Contains(ambigErr, "还有 3 个，用 a2a_sessions 查") {
		t.Errorf("ambiguous refusal = %q", ambigErr)
	}
}

type roleLaunchTestHost struct {
	tierAliasHost
	settings SettingsView
}

func (h *roleLaunchTestHost) Settings(context.Context) SettingsView { return h.settings }

func (*roleLaunchTestHost) GatewayPool(context.Context, string) (GatewayQuotaPool, bool) {
	return GatewayQuotaPool{}, false
}

func newRoleLaunchComponent(t *testing.T, extra ...proto.Launcher) (*Component, *roleLaunchTestHost) {
	t.Helper()
	h := &roleLaunchTestHost{
		tierAliasHost: tierAliasHost{newApplyBindingHost(t)},
		settings:      NewSettingsView("box", "main", "box", "claude", "", nil, true),
	}
	launchers := append([]proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "codex", Agent: "codex", Source: "zshrc"},
	}, extra...)
	h.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	h.SetDevices(assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true})
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": launchers}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	if err := h.MemStore().PutSetting(t.Context(), ModelProfileStateKey, ModelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	c.discoveredAllowAll = true
	c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
	return c, h
}

func TestApplyResolvedToParamsLauncherModes(t *testing.T) {
	listed := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)
	for _, tc := range []struct {
		agent, source string
		modes         proto.PermissionModeSet
		takes         bool
	}{
		{"pi", "pi-companion", listed, true},
		{"pi", "path", 0, false},
		{"omp", "path", listed, false},
		{"traex", "path", listed, false},
	} {
		t.Run(tc.agent+"/"+tc.source, func(t *testing.T) {
			l := proto.Launcher{Name: tc.agent, Agent: tc.agent, Source: tc.source, PermissionModes: tc.modes}
			c, _ := newRoleLaunchComponent(t, l)
			fit := StartAgent{Agent: tc.agent, Source: tc.source, PermissionModes: tc.modes}
			if fit.TakesModes() != tc.takes {
				t.Fatalf("TakesModes() = %v", fit.TakesModes())
			}
			for _, mode := range []string{proto.ModeBypass, proto.ModeDefault, proto.ModePlan, "auto", "acceptEdits", ""} {
				r := assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: tc.agent, LegacyLauncher: l.Name, LegacyMode: mode}
				for _, fits := range [][]StartAgent{nil, {fit}} {
					params := map[string]any{}
					if !tc.takes {
						params["permission_mode"] = proto.ModeBypass
					}
					c.ApplyResolvedToParams(t.Context(), r, params, fits...)
					got, sent := params["permission_mode"]
					if sent != (tc.takes && listed.Has(mode)) || sent && got != mode {
						t.Errorf("mode %q, fits %v: params = %v", mode, fits, params)
					}
				}
			}
		})
	}
}

func TestTaskStartMode(t *testing.T) {
	listed := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)
	pi := StartAgent{Agent: "pi", Source: "pi-companion", PermissionModes: listed}
	narrow := StartAgent{Agent: "pi", Source: "pi-companion", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}
	for _, tc := range []struct {
		name                    string
		fit                     StartAgent
		mode, request, resolved string
		readonly                bool
		want                    string
	}{
		{"cursor auto", StartAgent{Agent: "cursor"}, "auto", "", "full", false, "auto"},
		{"cursor global auto", StartAgent{Agent: "cursor"}, "", "", "full", false, "auto"},
		{"claude legacy", StartAgent{Agent: "claude"}, "dontAsk", "", "full", false, "dontAsk"},
		{"claude allow all", StartAgent{Agent: "claude"}, "", "", "full", false, proto.ModeBypass},
		{"narrow codex plan", StartAgent{Agent: "codex", PermissionModes: narrow.PermissionModes}, proto.ModeBypass, "plan", "workspace", false, proto.ModePlan},
		{"pi readonly", pi, proto.ModeBypass, "", "full", true, proto.ModeBypass},
		{"pi resolved readonly", pi, proto.ModeBypass, "", "readonly", false, proto.ModeBypass},
		{"pi requested workspace", pi, proto.ModeBypass, "workspace", "full", false, ""},
		{"pi resolved workspace", pi, "", "full", "workspace", false, ""},
		{"pi workspace default", pi, "", "workspace", "workspace", false, proto.ModeDefault},
		{"pi full", pi, "", "full", "full", false, proto.ModeBypass},
		{"pi unlisted auto", pi, "auto", "", "full", false, ""},
		{"pi unlisted plan", narrow, "", "", "readonly", true, ""},
		{"pi unlisted full", narrow, "", "full", "full", false, ""},
		{"pi terminal", StartAgent{Agent: "pi", Source: "path"}, proto.ModeBypass, "full", "full", false, ""},
	} {
		r := assistantwire.ResolvedLaunchWire{Runtime: tc.fit.Agent, Capability: tc.resolved}
		got := tc.fit.TaskStartMode(tc.mode, tc.request, r, nil, tc.readonly, func() string { return "auto" })
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPiReplayCannotWidenCapability(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	fit := StartAgent{Agent: "pi", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)}
	r := assistantwire.ResolvedLaunchWire{Runtime: "pi", Capability: "workspace", LegacyMode: proto.ModeBypass}
	params := map[string]any{"permission_mode": proto.ModeBypass}
	c.ApplyResolvedToParams(t.Context(), r, params, fit)
	if params["permission_mode"] == proto.ModeBypass {
		t.Errorf("workspace launch widened: %v", params)
	}
	rRO := assistantwire.ResolvedLaunchWire{Runtime: "pi", Capability: "readonly", LegacyMode: proto.ModeBypass}
	paramsRO := map[string]any{"permission_mode": proto.ModeBypass}
	c.ApplyResolvedToParams(t.Context(), rRO, paramsRO, fit)
	if paramsRO["enforce_readonly"] != nil {
		t.Errorf("readonly launch must not set enforce_readonly: %v", paramsRO)
	}
}

func TestResolveLaunchCollaborationRoleFallback(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := t.Context()
	if err := c.SaveModelRecord(ctx, "agent.new", 0, assistantwire.ModelBinding{
		Provider: "launcher.claude", Model: "legacy-model", PermissionMode: "plan",
	}); err != nil {
		t.Fatal(err)
	}
	tiers := map[string]ModelTier{
		"dev":    {Launcher: "claude", Model: "development-model", DisplayName: "Development", Prompt: "Verify the result."},
		"review": {Launcher: "codex", Model: "review-model", DisplayName: "Review"},
	}
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}}}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name            string
		draft           assistantwire.LaunchDraftInput
		space           *assistantwire.LaunchDefaultsInput
		preset, display string
		launcher, model string
	}{
		{name: "implicit dev", preset: "dev", display: "Development", launcher: "claude", model: "development-model"},
		{name: "explicit model on implicit role", draft: assistantwire.LaunchDraftInput{Model: "chosen-model"}, preset: "dev", display: "Development", launcher: "claude", model: "chosen-model"},
		{name: "explicit preset", draft: assistantwire.LaunchDraftInput{Preset: "review"}, preset: "review", display: "Review", launcher: "codex", model: "review-model"},
		{name: "explicit launcher", draft: assistantwire.LaunchDraftInput{Launcher: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "launcher bypasses named preset", draft: assistantwire.LaunchDraftInput{Preset: "dev", Launcher: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "explicit runtime", draft: assistantwire.LaunchDraftInput{Runtime: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "runtime bypasses a different preset", draft: assistantwire.LaunchDraftInput{Preset: "dev", Runtime: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "explicit channel", draft: assistantwire.LaunchDraftInput{Channel: proto.NativeChannel("codex")}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "channel bypasses a different preset", draft: assistantwire.LaunchDraftInput{Preset: "dev", Channel: proto.NativeChannel("codex")}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "space launcher", space: &assistantwire.LaunchDefaultsInput{Launcher: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "space runtime", space: &assistantwire.LaunchDefaultsInput{Runtime: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "space channel", space: &assistantwire.LaunchDefaultsInput{Channel: proto.NativeChannel("codex")}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "explicit preset before space launcher", draft: assistantwire.LaunchDraftInput{Preset: "dev"}, space: &assistantwire.LaunchDefaultsInput{Launcher: "codex"}, preset: "dev", display: "Development", launcher: "claude", model: "development-model"},
	} {
		t.Run(test.name, func(t *testing.T) {
			draft := test.draft
			draft.Machine, draft.Workdir = "box", "/code/app"
			got, pick, err := c.ResolveLaunch(ctx, LaunchResolveReq{
				Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, SpaceDefaults: test.space,
			})
			requested := cmp.Or(draft.Preset, test.preset)
			if err != nil || got.Preset != test.preset || got.RequestedPreset != requested || got.PresetDisplayName != test.display ||
				got.LegacyLauncher != test.launcher || got.EffectiveModel() != test.model || got.ConfiguredLegacyMode() == "plan" || (pick != nil) != (test.preset != "") {
				t.Fatalf("resolved %s: %+v, pick %+v, error %v", test.name, got, pick, err)
			}
			if test.preset == "dev" && test.launcher == "codex" && (!pick.Bypass || pick.Tier.Prompt != "Verify the result." || pick.TaskDispatch(nil, false).Tier != "dev") {
				t.Fatalf("execution override lost the role: %+v", pick)
			}
		})
	}
	manual := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"}}
	r, pick, err := c.ResolveLaunch(WithPersonStart(ctx), manual)
	if err != nil || pick != nil || r.Preset != "" || r.LegacyLauncher != "claude" || r.EffectiveModel() != "legacy-model" || r.ConfiguredLegacyMode() != "plan" {
		t.Fatalf("manual New Agent did not use its own binding: %+v, %+v, %v", r, pick, err)
	}
	h.settings.collaborationRoles = false
	r, pick, err = c.ResolveLaunch(ctx, manual)
	if err != nil || pick != nil || r.Preset != "" || r.LegacyLauncher != "claude" || r.EffectiveModel() != "legacy-model" || r.ConfiguredLegacyMode() != "plan" {
		t.Fatalf("Labs off did not use the legacy binding: %+v, %+v, %v", r, pick, err)
	}
}

func TestResolveLaunchDefaultRolePicksAvailableCandidate(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := t.Context()
	profile := ModelProfile{ID: "economy", Name: "Economy", DefaultRole: "review", Tiers: map[string]ModelTier{
		"dev": {Launcher: "claude", Model: "development-model"},
		"review": {Launcher: "missing", DisplayName: "Review", CandidatePolicy: CandidatePolicyOrdered,
			Candidates: []TierCandidate{{Launcher: "missing"}, {Launcher: "codex", Model: "review-model"}}},
	}}
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{profile}}); err != nil {
		t.Fatal(err)
	}

	draft := assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"}
	resolved, pick, err := c.ResolveLaunch(ctx, LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true})
	if err != nil || pick == nil || pick.Candidate != 1 || pick.Reason != TierReasonUnavailable || resolved.Preset != "review" || resolved.LegacyLauncher != "codex" {
		t.Fatalf("default role did not advance to the available candidate: %+v, %+v, %v", resolved, pick, err)
	}
	role := profile.Tiers["review"]
	role.Candidates = nil
	profile.Tiers["review"] = role
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{profile}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan}); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("an unavailable sole candidate must not escape to the legacy binding: %v", err)
	}
}
func putRoleLaunchProfile(t *testing.T, h *roleLaunchTestHost, tiers map[string]ModelTier) {
	t.Helper()
	if err := h.MemStore().PutSetting(t.Context(), ModelProfilesKey, ModelProfiles{
		Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}},
	}); err != nil {
		t.Fatal(err)
	}
}

// One candidate starts exactly as a tier did before candidates: the same launcher, model, effort, speed and permission
// mode, nothing read of the computer, and the reason "only".
func TestSingleCandidateTierStartsAsBefore(t *testing.T) {
	tier := ModelTier{Launcher: "absent", Model: "m-one", Effort: "high", Speed: "fast", PermissionMode: "plan", Description: "Dev"}
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": tier})
	req := LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{Machine: "box", Preset: "dev"}, DraftFn: launchadapt.DraftFromAgentStart,
		SkipModelDefaults: true, AllowUnlistedMachine: true, SkipPresenceCheck: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	r, pick, err := c.ResolveLaunch(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{}
	c.ApplyResolvedToParams(t.Context(), r, params)
	for key, want := range map[string]string{"launcher": "absent", "model": "m-one", "effort": "high", "speed": "fast", "permission_mode": "plan"} {
		if got, _ := params[key].(string); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	if _, ok := params["tier"]; ok {
		t.Fatal("tier leaked to the node")
	}
	if pick == nil || pick.Reason != TierReasonOnly || pick.Of != 1 || pick.Candidate != 0 {
		t.Fatalf("pick: %+v", pick)
	}
	d := pick.Dispatch()
	if d.Tier != "dev" || d.Launcher != "absent" || d.Model != "m-one" || d.Reason != "only" || d.Of != 1 || d.Args != nil {
		t.Fatalf("dispatch: %+v", d)
	}
	req.Draft.Launcher, req.SkipModelDefaults = "claude", false
	if _, pick, err := c.ResolveLaunch(t.Context(), req); err != nil || pick != nil {
		t.Fatalf("own launcher: %v %+v", err, pick)
	}
}

// Several candidates: one this computer lacks or whose health check failed is passed over, the first usable one in
// order is taken, and with none usable the first; nothing outside the list is ever chosen.
func TestTierCandidatesFilterInOrder(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "fast", Agent: "claude", Source: "zshrc", Model: "m-fast"})
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{
		"dev":  {Launcher: "missing", Candidates: []TierCandidate{{Launcher: "missing", Model: "m0"}, {Launcher: "fast", Model: "m1"}, {Launcher: "claude", Model: "m2"}}},
		"none": {Launcher: "gone", Candidates: []TierCandidate{{Launcher: "gone", Model: "g0"}, {Launcher: "away", Model: "g1"}}},
	})
	ctx := context.Background()
	pick, err := c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 1 || pick.Tier.Launcher != "fast" || pick.Tier.Model != "m1" || pick.Of != 3 || pick.Reason != TierReasonUnavailable ||
		len(pick.Checks) != 3 || pick.Checks[0].Available || !pick.Checks[1].Available || !pick.Checks[2].Available {
		t.Fatalf("pick: %+v", pick)
	}
	if d := pick.Dispatch(); d.Candidate != 1 || d.Of != 3 || d.Reason != "unavailable" || !slices.Equal(d.Args["passed_over"].([]string), []string{"missing"}) {
		t.Fatalf("dispatch: %+v", d)
	}
	// A failed health check passes fast over too.
	c.RecordStartFailure(ctx, "box", "fast", &rpc.Error{Code: proto.CodeLauncherMissing, Message: "command not found: fast"})
	if pick, _ = c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"}); pick.Candidate != 2 || pick.Tier.Launcher != "claude" {
		t.Fatalf("an unhealthy candidate was taken: %+v", pick)
	}
	// None usable: the first, for the start's own refusal to say why.
	if pick, _ = c.PickTierCandidate(ctx, "none", TierFacts{Machine: "box"}); pick.Candidate != 0 || pick.Tier.Launcher != "gone" || pick.Reason != TierReasonFirst {
		t.Fatalf("none usable: %+v", pick)
	}
	// The ranker (#14701) may take another usable one, never an unusable or unlisted one.
	c.tierRank = func(_ context.Context, in TierRankInput) (int, string, bool) { return 0, "score", true }
	if pick, _ = c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"}); pick.Candidate != 2 {
		t.Fatalf("the ranker took an unusable candidate: %+v", pick)
	}
	c.tierRank = func(_ context.Context, in TierRankInput) (int, string, bool) { return 2, "score", true }
	c.RecordStartSuccess(ctx, "box", "fast")
	if pick, _ = c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"}); pick.Candidate != 2 || pick.Reason != "score" {
		t.Fatalf("the ranker's pick: %+v", pick)
	}
	c.tierRank = nil
	_, tiers := c.PickerTiers(ctx, "box", []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: "claude"}}, {Launcher: proto.Launcher{Name: "fast"}}})
	if len(tiers) != 1 || tiers[0].Name != "dev" || tiers[0].Launcher != "fast" || tiers[0].Candidate != 1 || tiers[0].Candidates != nil {
		t.Fatalf("picker tiers: %+v", tiers)
	}
}

func TestResolveLaunchRoleMatchesAnExplicitFallback(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {
		DisplayName: "Development", Prompt: "Verify the result.", CandidatePolicy: CandidatePolicyOrdered,
		Candidates: []TierCandidate{{Launcher: "claude"}, {Launcher: "codex", Model: "review-model"}},
	}})
	for _, draft := range []assistantwire.LaunchDraftInput{
		{Preset: "@dev", Launcher: "codex"}, {Runtime: "codex"}, {Channel: proto.NativeChannel("codex")},
	} {
		draft.Machine, draft.Workdir = "box", "/code/app"
		resolved, pick, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true})
		if err != nil || pick == nil || pick.Bypass || pick.Candidate != 1 || resolved.Preset != "dev" || resolved.LegacyLauncher != "codex" || resolved.EffectiveModel() != "review-model" {
			t.Fatalf("explicit execution did not select the compatible fallback: %+v, %+v, %v", resolved, pick, err)
		}
	}
}

func TestSystemRoleRefusesWorkerDispatchOnly(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	p := &ModelProfile{Tiers: map[string]ModelTier{
		SuperviseRole: {Launcher: "claude"},
		"dev":         {Launcher: "codex"},
		"review":      {Launcher: "claude"},
	}}
	for _, role := range []string{SuperviseRole, "@" + SuperviseRole} {
		_, err := c.PickTierCandidate(t.Context(), role, TierFacts{Profile: p, TaskDispatch: true})
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			text := i18n.Localize(err, lang)
			if err == nil || !strings.Contains(text, "@supervise") || !strings.Contains(text, "@dev, @review") {
				t.Fatalf("system role dispatch returned %v (%s)", err, lang)
			}
		}
	}
	pick, err := c.PickTierCandidate(t.Context(), SuperviseRole, TierFacts{Profile: p})
	if err != nil || pick.Name != SuperviseRole {
		t.Fatalf("system execution should still resolve: %+v, %v", pick, err)
	}
}

func TestResolveLaunchSharedChannelVariantScope(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true})
	ctx := t.Context()
	if err := h.MemStore().PutSetting(ctx, ExecChannelsKey, []StoredChannel{sharedVariantChannel()}); err != nil {
		t.Fatal(err)
	}
	c.CacheLauncherModelRows(ctx, "box", "example-agy", []proto.AgentModel{{ID: "sample-low"}, {ID: "sample-high"}})
	d := c.ExecDecl(ctx)
	for _, rt := range []string{"agy", "claude"} {
		spec := proto.ExecutionSpec{Runtime: rt, Channel: "example", Model: "sample", Effort: "high"}
		want, effort := "sample", "high"
		if rt == "agy" {
			want, effort = "sample-high", ""
		}
		out, ok := d.ExecTurnOn(spec, "box")
		if !ok || out.Turn.Spec != spec || out.Turn.WireModel != want || out.Turn.WireEffort != effort || out.Folded != (rt == "agy") {
			t.Fatalf("%s turn = %+v, ok=%v", rt, out, ok)
		}
		wire, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true,
			Draft: assistantwire.LaunchDraftInput{Machine: "box", Launcher: "example-" + rt, Model: "sample", Effort: "high"}})
		if err != nil || wire.WireModel != want || wire.WireEffort != effort || wire.Folded != (rt == "agy") {
			t.Fatalf("%s launch = %+v, %v", rt, wire, err)
		}
	}
}

func TestResolveLaunchRejectsUnknownRuntimeModel(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true})
	ctx := t.Context()
	if err := h.MemStore().PutSetting(ctx, ExecChannelsKey, []StoredChannel{sharedVariantChannel()}); err != nil {
		t.Fatal(err)
	}
	c.CacheLauncherModelRows(ctx, "box", "example-agy", []proto.AgentModel{{ID: "sample-low"}, {ID: "sample-high"}})
	req := LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true,
		Draft: assistantwire.LaunchDraftInput{Machine: "box", Launcher: "example-agy", Model: "missing", Effort: "high"}}
	_, _, err := c.ResolveLaunch(ctx, req)
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != proto.CodeModelNotOffered || !strings.Contains(string(refusal.Data), "sample-high") {
		t.Fatalf("task refusal = %v", err)
	}
	_, err = c.ResolveAgentLaunch(ctx, req, StartPick{Launcher: "example-agy", Model: "missing"})
	if !errors.As(err, &refusal) || refusal.Code != proto.CodeModelNotOffered {
		t.Fatalf("agent refusal = %v", err)
	}
}

func TestResolveLaunchInitializesRuntimeCatalog(t *testing.T) {
	c, h, _ := modelService(t)
	h.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "sample-high"}}}, nil
	})
	d := ExecDecl{Aliases: []ExecAlias{{Name: "agy", Spec: proto.ExecutionSpec{Runtime: "agy", Channel: "example"}}}}
	if !c.loadChannelModels(t.Context(), &d, "server", "agy", "example", "") || len(d.agyCatalogs[execModelScope{machine: "server", launcher: "agy"}]) != 1 {
		t.Fatal("missing runtime catalog")
	}
}

func TestLoadChannelModelsNormalizesClaudeAliasesConsistently(t *testing.T) {
	c, h, _ := modelService(t)
	h.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent: "claude",
			Models: []proto.AgentModel{
				{ID: "opus", Name: "Opus 5.5", Resolved: "claude-opus-5-5", Efforts: []string{"low", "high", "xhigh"}},
				{ID: "sonnet", Name: "Sonnet 5.5", Resolved: "claude-sonnet-5-5"},
			},
		}, nil
	})
	d := ExecDecl{
		Channels: map[string]proto.ChannelSupply{
			proto.NativeChannel("claude"): {Name: proto.NativeChannel("claude"), Kind: proto.ChannelNative, Runtime: "claude"},
		},
		Aliases: []ExecAlias{{Name: "claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}}},
	}
	if !c.loadChannelModels(t.Context(), &d, "server", "claude", proto.NativeChannel("claude"), "") {
		t.Fatal("expected loadChannelModels to succeed")
	}
	if target, conflict := d.modelAlias("server", "claude", "opus"); conflict || target != "claude-opus-5-5" {
		t.Fatalf("modelAlias(opus) = (%q, %v), want (claude-opus-5-5, false)", target, conflict)
	}
	models := d.machineChannels["server"][proto.NativeChannel("claude")].Models
	if len(models) == 0 || models[0].Canonical != "claude-opus-5-5" {
		t.Fatalf("hydrated models = %+v, want canonical claude-opus-5-5", models)
	}
}

func TestHydrateExecDeclTargetFiltersByExplicitRuntimeAndSkipsSignedOut(t *testing.T) {
	launchers := []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "builtin"},
		{Name: "codex", Agent: "codex", Source: "builtin"},
		{Name: "cursor", Agent: "cursor", Source: "builtin"},
	}
	c, h := newRoleLaunchComponent(t, launchers[2])
	var probed []string
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		switch method {
		case assistantwire.DeviceLaunchersList:
			return map[string]any{"launchers": launchers}, nil
		case assistantwire.DeviceLaunchersModels:
			var in struct {
				Name string `json:"name"`
			}
			if raw, err := json.Marshal(params); err == nil {
				_ = json.Unmarshal(raw, &in)
			}
			probed = append(probed, in.Name)
			if in.Name == "claude" {
				return proto.LauncherModels{
					Agent:  "claude",
					Models: []proto.AgentModel{{ID: "opus", Resolved: "claude-opus-5-5", Efforts: []string{"low", "high", "xhigh"}}},
				}, nil
			}
			return nil, errors.New("unrelated launcher should not be probed")
		}
		return nil, assistantwire.ErrNoDevice
	})
	ctx := t.Context()
	wire, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{
		DraftFn:      launchadapt.DraftFromTaskPlan,
		TaskDispatch: true,
		Draft: assistantwire.LaunchDraftInput{
			Machine:    "box",
			Runtime:    "claude",
			Model:      "opus",
			Effort:     "xhigh",
			Capability: "full",
		},
	})
	if err != nil {
		t.Fatalf("ResolveLaunch(runtime=claude, model=opus): %v", err)
	}
	if wire.Runtime != "claude" || wire.Model != "claude-opus-5-5" || wire.Effort != "xhigh" {
		t.Fatalf("resolved = %+v, want claude / claude-opus-5-5 / xhigh", wire)
	}
	for _, name := range probed {
		if name != "claude" {
			t.Fatalf("probed unrelated launcher %q when runtime=claude was explicit (all=%v)", name, probed)
		}
	}
}

func TestOrderedRoleReadonlyFallback(t *testing.T) {
	c, h := newRoleLaunchComponent(t,
		proto.Launcher{Name: "agy-first", Agent: "agy", Source: "zshrc"},
		proto.Launcher{Name: "codex-open", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true},
		proto.Launcher{Name: "claude-open", Agent: "claude", Source: "zshrc", ReadonlyUnsupported: true},
	)
	candidates := []TierCandidate{{Launcher: "agy-first"}, {Launcher: "codex-open"}, {Launcher: "codex"}, {Launcher: "claude"}}
	tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered, Candidates: slices.Clone(candidates)}
	tier.Normalize()
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": tier})
	wire, pick, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
		Lang: i18n.En, Draft: assistantwire.LaunchDraftInput{Machine: "box", Preset: "dev", ReadonlyWork: true},
		TaskDispatch: true, FailClosedReadonly: true, EntryPoint: "task_plan", DraftFn: launchadapt.DraftFromTaskPlan,
	})
	if err != nil || pick == nil || pick.Candidate != 0 || wire.LegacyLauncher != "agy-first" || wire.Capability != "readonly" || wire.ReadonlyFallback != nil {
		t.Fatalf("readonly role must keep first candidate without fallback: wire=%+v pick=%+v err=%v", wire, pick, err)
	}
}

func TestResolveLaunchTierReadonlyFallback(t *testing.T) {
	extra := []proto.Launcher{
		{Name: "agy", Agent: "agy", Source: "zshrc"},
		{Name: "pi", Agent: "pi", Source: "zshrc"},
	}
	c, h := newRoleLaunchComponent(t, extra...)
	h.settings.collaborationRoles = true
	tier := ModelTier{
		CandidatePolicy: CandidatePolicyOrdered,
		Candidates: []TierCandidate{
			{Launcher: "agy", Model: "gemini-2.5-flash"},
			{Launcher: "claude", Model: "claude-sonnet-4-6"},
		},
	}
	tier.Normalize()
	putRoleLaunchProfile(t, h, map[string]ModelTier{"light": tier})
	wire, pick, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
		Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Capability: "readonly"},
		DraftFn:            launchadapt.DraftFromAgentStart,
		EntryPoint:         "agent_start",
		DescribePreset:     true,
		TaskDispatch:       true,
		FailClosedReadonly: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if err != nil || pick == nil || pick.Candidate != 0 || wire.LegacyLauncher != "agy" || wire.Capability != "readonly" {
		t.Fatalf("readonly tier must keep first candidate without fallback: wire=%+v pick=%+v err=%v", wire, pick, err)
	}
}

func TestPreflightInboxAgentEdgeCases(t *testing.T) {
	t.Run("empty machine and empty settings machineID never call MachineByName with empty string", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"})
		h.settings.machineID = ""
		h.settings.collaborationRoles = false
		h.SetDevices(assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true, SSHHost: ""})
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": {Launcher: "agy"}})

		resolved, err := c.PreflightInboxAgent(t.Context(), "", "light", "", true, "", "")
		if err != nil || resolved != "light" {
			t.Fatalf("empty targetName must fail open without matching SSHHost==\"\", got (%q, %v)", resolved, err)
		}
	})
}

func TestAutoRetrySwapsDefaultPairOffUnhealthyWithNotice(t *testing.T) {
	t.Run("swaps to healthy pair on same machine with pair_switched_unhealthy", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "claude", Agent: "claude", Source: "path"},
			proto.Launcher{Name: "gw-claude", Agent: "claude", Source: "zshrc"},
		)
		h.settings.collaborationRoles = false
		h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceLaunchersList {
				return map[string]any{"launchers": []proto.Launcher{
					{Name: "claude", Agent: "claude", Source: "path"},
					{Name: "gw-claude", Agent: "claude", Source: "zshrc"},
				}}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})
		// Default agent.new points to native claude; simulate a start failure making claude unhealthy.
		c.RecordStartFailure(t.Context(), "box", "claude", errors.New("session.start: context deadline exceeded"))

		resolved, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(t.Context(), true), LaunchResolveReq{
			Draft:        assistantwire.LaunchDraftInput{Machine: "box"},
			DraftFn:      launchadapt.DraftFromTaskPlan,
			EntryPoint:   "task_plan",
			TaskDispatch: true,
			Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if err != nil {
			t.Fatalf("auto-retry ResolveLaunch failed: %v", err)
		}
		if resolved.Channel != "shell:gw-claude" {
			t.Fatalf("expected auto-retry to swap to healthy shell:gw-claude, got %+v", resolved)
		}
		if !slices.ContainsFunc(resolved.Notices, func(n assistantwire.LaunchNoticeWire) bool {
			return n.Kind == assistantwire.LaunchNoticePairSwitchedUnhealthy
		}) {
			t.Fatalf("expected pair_switched_unhealthy notice, got %+v", resolved.Notices)
		}
	})

	t.Run("falls back to sole unhealthy default when no healthy pair exists", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "claude", Agent: "claude", Source: "path"},
		)
		h.settings.collaborationRoles = false
		h.SetDevices(assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true, ClaudeVersion: "2.1.300"})
		h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceLaunchersList {
				return map[string]any{"launchers": []proto.Launcher{
					{Name: "claude", Agent: "claude", Source: "path"},
				}}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})
		c.RecordStartFailure(t.Context(), "box", "claude", errors.New("session.start: context deadline exceeded"))
		c.RecordStartFailure(t.Context(), "box", "codex", errors.New("session.start: context deadline exceeded"))

		resolved, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(t.Context(), true), LaunchResolveReq{
			Draft:        assistantwire.LaunchDraftInput{Machine: "box"},
			DraftFn:      launchadapt.DraftFromTaskPlan,
			EntryPoint:   "task_plan",
			TaskDispatch: true,
			Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if err != nil {
			t.Fatalf("sole unhealthy auto-retry ResolveLaunch failed: %v", err)
		}
		if resolved.Channel != "native:claude" {
			t.Fatalf("expected fallback to native:claude, got %+v", resolved)
		}
		if !slices.ContainsFunc(resolved.Notices, func(n assistantwire.LaunchNoticeWire) bool {
			return n.Kind == assistantwire.LaunchNoticePairUsedUnhealthy
		}) {
			t.Fatalf("expected pair_used_unhealthy notice on unhealthy fallback, got %+v", resolved.Notices)
		}
	})
}

func preferPolicySoleClaudeComponent(t *testing.T) *Component {
	t.Helper()
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "gw-claude", Agent: "claude", Source: "zshrc"})
	h.settings.collaborationRoles = false
	launchers := []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}, {Name: "gw-claude", Agent: "claude", Source: "zshrc"}}
	h.SetDevices(assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true, ClaudeVersion: "2.1.300"})
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": launchers}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	return c
}

func preferPolicyTaskReq(launcher string) LaunchResolveReq {
	return LaunchResolveReq{
		Draft:        assistantwire.LaunchDraftInput{Machine: "box", Launcher: launcher},
		DraftFn:      launchadapt.DraftFromTaskPlan,
		EntryPoint:   "task_plan",
		TaskDispatch: true,
		Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
}

func TestPreferPolicyNativeSignOutStillRefuses(t *testing.T) {
	c := preferPolicySoleClaudeComponent(t)
	ctx := t.Context()
	c.RecordHealth(ctx, "box", "claude", HealthResult{NotLoggedIn: true, Err: "Not logged in · Please run /login", Source: HealthSourceCheck})
	c.RecordHealth(ctx, "box", "gw-claude", HealthResult{Err: "API Error: 500 upstream", Source: HealthSourceCheck, Kind: ErrKindOther})
	for _, launcher := range []string{"claude", ""} {
		w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), preferPolicyTaskReq(launcher))
		if err == nil && w.Channel == proto.NativeChannel("claude") {
			t.Errorf("launcher %q: Prefer started signed-out native channel: %+v", launcher, w)
		}
	}
}

func TestPreferPolicyAllowsOnlyDeferrableSoleUnhealthyKinds(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour)
	for _, tc := range []struct {
		name  string
		rec   HealthResult
		allow bool
	}{
		{"timeout from failed start", HealthResult{Err: "session.start: context deadline exceeded", Source: HealthSourceStart, Kind: ErrKindTimeout}, true},
		{"usage limit until known reset", HealthResult{Err: "You've hit your usage limit", Source: HealthSourceCheck, Kind: ErrKindUsageLimit, ResetsAt: &reset}, false},
		{"crashing CLI", HealthResult{Err: "segmentation fault (core dumped)", Source: HealthSourceCheck, Kind: ErrKindOther}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := preferPolicySoleClaudeComponent(t)
			ctx := t.Context()
			c.RecordHealth(ctx, "box", "claude", tc.rec)
			c.RecordHealth(ctx, "box", "gw-claude", tc.rec)
			c.RecordHealth(ctx, "box", "codex", tc.rec)
			if w, _, err := c.ResolveLaunch(ctx, preferPolicyTaskReq("")); err == nil {
				t.Fatalf("Refuse policy started %q although every launcher is unhealthy", w.Channel)
			}
			w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), preferPolicyTaskReq(""))
			if tc.allow {
				if err != nil {
					t.Fatalf("Prefer refused deferrable %s record: %v", tc.rec.Kind, err)
				}
				if !slices.ContainsFunc(w.Notices, func(n assistantwire.LaunchNoticeWire) bool {
					return n.Kind == assistantwire.LaunchNoticePairUsedUnhealthy
				}) {
					t.Fatalf("expected pair_used_unhealthy notice on unhealthy fallback, got %+v", w.Notices)
				}
				return
			}
			if err == nil {
				t.Errorf("Prefer started %q despite non-deferrable %s record", w.Channel, tc.rec.Kind)
			}
		})
	}
}

func TestPreferPolicyRefusesNonNativeNotLoggedIn(t *testing.T) {
	c := preferPolicySoleClaudeComponent(t)
	ctx := t.Context()
	c.RecordHealth(ctx, "box", "gw-claude", HealthResult{NotLoggedIn: true, Err: "Not logged in · Please run /login", Source: HealthSourceCheck})
	if r, ok := c.LauncherHealth(ctx, "box", "gw-claude"); !ok || r.Kind != ErrKindAuth || !r.Failing() {
		t.Fatalf("record: %+v %v", r, ok)
	}
	if _, _, err := c.ResolveLaunch(ctx, preferPolicyTaskReq("gw-claude")); err == nil {
		t.Fatal("Refuse policy started signed-out gateway launcher")
	}
	if w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), preferPolicyTaskReq("gw-claude")); err == nil {
		t.Errorf("Prefer started signed-out gateway launcher %q", w.Channel)
	}
}

func TestPreferPolicyRefusesUsageLimitedPreset(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := t.Context()
	tiers := map[string]ModelTier{"dev": {Launcher: "claude", Model: "development-model", DisplayName: "Development"}}
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}}}); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(3 * time.Hour)
	for _, l := range []string{"claude", "codex"} {
		c.RecordHealth(ctx, "box", l, HealthResult{Err: "You've hit your usage limit", Source: HealthSourceCheck, Kind: ErrKindUsageLimit, ResetsAt: &reset})
	}
	req := LaunchResolveReq{
		Draft:        assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app", Preset: "dev"},
		DraftFn:      launchadapt.DraftFromTaskPlan,
		EntryPoint:   "task_plan",
		TaskDispatch: true,
		Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	if w, _, err := c.ResolveLaunch(ctx, req); err == nil {
		t.Fatalf("Refuse policy started usage-limited preset pair %q", w.Channel)
	}
	if w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), req); err == nil {
		t.Errorf("Prefer started preset %q on usage-limited pair %q", w.Preset, w.Channel)
	}
}

func TestPlacementHealthIsScopedToTheNamedLauncher(t *testing.T) {
	ctx := t.Context()
	c, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "work", Agent: "claude", Source: "zshrc"})
	c.RecordHealth(ctx, "box", "work", HealthResult{Err: "start timed out", Kind: ErrKindTimeout, Source: HealthSourceCheck})
	req := LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: "box", Launcher: "work"},
		DraftFn: launchadapt.DraftFromTaskPlan,
		Caller:  assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	refused := func(r LaunchResolveReq) {
		t.Helper()
		_, _, err := c.ResolveLaunch(ctx, r)
		if refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); !ok || refusal.Code != assistantwire.LaunchFailChannelUnavailable {
			t.Fatalf("expected unavailable channel, got %v", err)
		}
	}
	refused(req)
	recheck := req.WithPlacementHealth()
	wire, _, err := c.ResolveLaunch(ctx, recheck)
	if err != nil || wire.Runtime != "claude" || wire.Channel != "shell:work" {
		t.Fatalf("the original launcher must reach its dispatch health gate: %+v, %v", wire, err)
	}
	if _, bad := c.LauncherUnusable(ctx, "box", "work"); !bad {
		t.Fatal("a preview changed the health record")
	}
	refused(req) // the second pass did not change the shared declaration
	recheck.Draft = assistantwire.LaunchDraftInput{Machine: "box", Runtime: "claude", Channel: "shell:work"}
	refused(recheck) // an explicit pair remains pinned
}

func TestEnforcedReadonlyAgyResolutionAndRefusal(t *testing.T) {
	c, h := newRoleLaunchComponent(t,
		proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: false},
		proto.Launcher{Name: "agy-wrapper", Agent: "agy", Source: "zshrc", EnforceReadonly: false},
	)
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{"light": {Launcher: "agy"}})
	for _, draft := range []assistantwire.LaunchDraftInput{
		{Machine: "box", Preset: "light", Capability: "readonly"},
		{Machine: "box", Launcher: "agy-wrapper", Capability: "readonly"},
		{Machine: "box", Launcher: "agy", Host: proto.EngineHerdr, Capability: "readonly"},
	} {
		wire, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              draft,
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if err != nil || wire.Capability != "readonly" {
			t.Fatalf("draft %+v must resolve readonly without hard enforcement refusal: wire=%+v err=%v", draft, wire, err)
		}
		params := map[string]any{}
		c.ApplyResolvedToParams(t.Context(), wire, params)
		if params["enforce_readonly"] != nil {
			t.Fatalf("draft %+v leaked enforce_readonly: %v", draft, params)
		}
	}
}

func TestCompatibleReadonlyTiersGenericEnforcedRuntime(t *testing.T) {
	// A generic local external runtime that declares the capability is recommended; a same-family launcher
	// without it is marked readonly-unsupported and must not be recommended as a read-only alternative.
	c, h := newRoleLaunchComponent(t,
		proto.Launcher{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		proto.Launcher{Name: "acme-plain", Agent: "acme", Source: "zshrc"},
	)
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{
		"fast":  {Launcher: "acme"},
		"plain": {Launcher: "acme-plain"},
		"heavy": {Launcher: "claude"},
	})
	live := []proto.Launcher{
		{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		{Name: "acme-plain", Agent: "acme", Source: "zshrc"},
	}
	tiers := c.compatibleReadonlyTiers(t.Context(), assistantwire.Device{ID: "box", Name: "box", Online: true}, true, "heavy",
		live, false, true)
	if !slices.Contains(tiers, "fast (acme)") {
		t.Fatalf("compatibleReadonlyTiers = %v, want fast (acme) when EnforceReadonly=true", tiers)
	}
	if slices.Contains(tiers, "plain (acme-plain)") {
		t.Fatalf("compatibleReadonlyTiers = %v, must omit the unflagged same-family launcher", tiers)
	}

	// Without a same-family enforcing launcher the catalog records no family block; the explicit-cap gate still
	// admits a runtime that reports the capability, while the decl's unsupported list never blocks the enforcing one.
	c2, h2 := newRoleLaunchComponent(t,
		proto.Launcher{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
	)
	h2.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h2, map[string]ModelTier{"fast": {Launcher: "acme"}, "heavy": {Launcher: "claude"}})
	tiers2 := c2.compatibleReadonlyTiers(t.Context(), assistantwire.Device{ID: "box", Name: "box", Online: true}, true, "heavy",
		[]proto.Launcher{{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true}}, false, true)
	if !slices.Contains(tiers2, "fast (acme)") {
		t.Fatalf("compatibleReadonlyTiers = %v, want fast (acme) for the cap-declaring runtime", tiers2)
	}
}

func TestEnforcedReadonlyGenericRuntimeCatalog(t *testing.T) {
	c, h := newRoleLaunchComponent(t,
		proto.Launcher{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		proto.Launcher{Name: "acme-wrapper", Agent: "acme", Source: "zshrc", EnforceReadonly: false},
	)
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{"light": {Launcher: "acme"}})
	for _, draft := range []assistantwire.LaunchDraftInput{
		{Machine: "box", Preset: "light", Capability: "readonly"},
		{Machine: "box", Launcher: "acme-wrapper", Capability: "readonly"},
	} {
		wire, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              draft,
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if err != nil || wire.Runtime != "acme" || wire.Capability != "readonly" {
			t.Fatalf("draft %+v: wire=%+v err=%v", draft, wire, err)
		}
		params := map[string]any{}
		c.ApplyResolvedToParams(t.Context(), wire, params)
		if params["enforce_readonly"] != nil {
			t.Fatalf("params leaked enforce_readonly: %v", params)
		}
	}
}

func TestExecDeclGenericEnforcedReadonlyFamily(t *testing.T) {
	c, _ := newRoleLaunchComponent(t,
		proto.Launcher{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		proto.Launcher{Name: "acme-wrapper", Agent: "acme", Source: "zshrc"},
	)
	decl := c.ExecDecl(t.Context())
	if !slices.Contains(decl.enforcedReadonlyRuntimes["box"], "acme") {
		t.Fatalf("enforced runtimes = %v, want acme", decl.enforcedReadonlyRuntimes["box"])
	}
	if !slices.Contains(decl.readonlyUnsupported["box"], "acme-wrapper") {
		t.Fatalf("unsupported = %v, want acme-wrapper", decl.readonlyUnsupported["box"])
	}
	if slices.Contains(decl.readonlyUnsupported["box"], "acme") {
		t.Fatalf("enforcing launcher must not be marked unsupported: %v", decl.readonlyUnsupported["box"])
	}
	for _, name := range []string{"claude", "codex"} {
		if slices.Contains(decl.readonlyUnsupported["box"], name) {
			t.Fatalf("built-in %s must not be marked unsupported: %v", name, decl.readonlyUnsupported["box"])
		}
	}

	cNoCap, _ := newRoleLaunchComponent(t,
		proto.Launcher{Name: "acme", Agent: "acme", Source: "acme"},
	)
	declNoCap := cNoCap.ExecDecl(t.Context())
	if len(declNoCap.enforcedReadonlyRuntimes["box"]) != 0 || len(declNoCap.readonlyUnsupported["box"]) != 0 {
		t.Fatalf("cap-less runtime must create no readonly facts: %+v / %+v",
			declNoCap.enforcedReadonlyRuntimes["box"], declNoCap.readonlyUnsupported["box"])
	}
}

func TestReadonlyLaunchersOnAdmitsGenericEnforcedRuntime(t *testing.T) {
	c, _ := newRoleLaunchComponent(t,
		proto.Launcher{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		proto.Launcher{Name: "acme-plain", Agent: "acme", Source: "zshrc"},
	)
	got := c.ReadonlyLaunchersOn(t.Context(), "box", "")
	for _, name := range []string{"acme", "acme-plain", "claude", "codex"} {
		if !slices.Contains(got, name) {
			t.Fatalf("ReadonlyLaunchersOn = %v, want %s", got, name)
		}
	}
}

func TestSessionLaunchersKeepsDiscoveredEnforceReadonly(t *testing.T) {
	discovered := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true}},
	}
	// A same-name configured override changes only the fields SessionLaunchers owns; the node-reported capability stays.
	configured := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "acme", Agent: "acme", Model: "override-model"}, AgentType: "acme"},
	}
	got := SessionLaunchers(discovered, configured)
	if len(got) != 1 {
		t.Fatalf("launchers = %d, want one merged entry: %+v", len(got), got)
	}
	if !got[0].EnforceReadonly {
		t.Fatalf("EnforceReadonly lost through configured merge: %+v", got[0])
	}
	if got[0].Model != "override-model" {
		t.Fatalf("model override not applied: %+v", got[0])
	}
}

func TestTaskSuccessorResolvesCurrentRole(t *testing.T) {
	for _, tc := range []struct {
		name, preset, source, want string
		off, readonly              bool
	}{
		{"reselect role", "builder", "preset", "current", false, false},
		{"previous plan supplied a model", "builder", "explicit", "current", false, false},
		{"disabled", "builder", "preset", "previous", true, false},
		{"unassigned", "", "preset", "previous", false, false},
		{"removed", "removed", "preset", "", false, false},
		{"role tightened", "reader", "preset", "current", false, false},
		{"read only", "builder", "preset", "current", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c, h := newRoleLaunchComponent(t)
			h.settings.collaborationRoles = !tc.off
			putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "claude", Model: "current", DisplayName: "Builder"}, "reader": {Launcher: "claude", Model: "current", DisplayName: "Reader", Readonly: true}})
			last := proto.Session{MachineID: "box", SessionID: "stopped", Cwd: "/code/app", Agent: "claude", Launcher: "claude"}
			prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: tc.preset, Runtime: "claude", LegacyLauncher: "claude", Model: "previous", Sources: assistantwire.LaunchSourcesWire{Model: tc.source}}
			last.PermissionMode = "bypassPermissions"
			if tc.readonly {
				prev.Capability = "readonly"

			}
			got, _, err := c.ResolveTaskSuccessor(ctx, assistantwire.Device{ID: "box", Online: true, Reachable: true}, last, "todo", "", &prev, "", "", nil)
			if tc.want == "" {
				if err == nil {
					t.Fatal("missing role accepted")
				}
				return
			}
			if err != nil || got.Model != tc.want || !tc.off && got.Preset != tc.preset {
				t.Fatalf("successor launch = %+v, %v", got, err)
			}
			params := map[string]any{}
			c.ApplyResolvedToParams(ctx, got, params)
			if params["model"] != tc.want || params["cwd"] != last.Cwd {
				t.Fatalf("start = %v", params)
			}
			if (tc.readonly || tc.preset == "reader") && (params["enforce_readonly"] != nil || got.Capability != "readonly") {
				t.Fatalf("unexpected readonly ceiling/enforcement: %+v, params=%v", got, params)
			}
		})
	}
}

func TestTaskSuccessorPermissionIntent(t *testing.T) {
	for _, tc := range []struct{ name, ceiling, mode, preset, wantCap, wantMode string }{
		{"workspace plan", "workspace", "plan", "", "workspace", "plan"},
		{"full plan", "full", "plan", "", "full", "plan"},
		{"bare plan", "", "plan", "", "readonly", "plan"},
		{"writable", "full", "bypassPermissions", "", "full", "bypassPermissions"},
		{"tighter role", "full", "bypassPermissions", "plan", "readonly", "plan"},
		{"read-only runtime bypass", "readonly", "bypassPermissions", "", "readonly", "plan"},
		{"workspace ceiling", "workspace", "bypassPermissions", "", "workspace", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t)
			h.settings.collaborationRoles = true
			putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "claude", DisplayName: "Builder", PermissionMode: tc.preset}})
			last := proto.Session{MachineID: "box", SessionID: "old", Agent: "claude", Launcher: "claude", Cwd: "/code/app", PermissionMode: tc.mode}
			prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: "builder", Runtime: "claude", Capability: tc.ceiling}
			r, _, err := c.ResolveTaskSuccessor(t.Context(), assistantwire.Device{ID: "box", Online: true, Reachable: true}, last, "todo", "", &prev, "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			params := map[string]any{}
			c.ApplyResolvedToParams(t.Context(), r, params)
			mode, _ := params["permission_mode"].(string)
			if r.Capability != tc.wantCap || mode != tc.wantMode || params["enforce_readonly"] != nil {
				t.Fatalf("resolved %+v, sent %v", r, params)
			}
		})
	}
}

func TestTaskSuccessorPiLauncherModes(t *testing.T) {
	listed := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)
	for _, tc := range []struct {
		name, source string
		modes        proto.PermissionModeSet
		cap, mode    string
		want         string
	}{
		{"full", "pi-companion", listed, "full", proto.ModeBypass, proto.ModeBypass},
		{"default", "pi-companion", listed, "workspace", proto.ModeDefault, proto.ModeDefault},
		{"default under full ceiling", "pi-companion", listed, "full", proto.ModeDefault, proto.ModeDefault},
		{"no previous mode", "pi-companion", listed, "full", "", ""},
		{"workspace ceiling", "pi-companion", listed, "workspace", proto.ModeBypass, ""},
		{"readonly ceiling", "pi-companion", listed, "readonly", proto.ModeBypass, proto.ModePlan},
		{"withdrawn", "pi-companion", proto.PermissionModeSetOf(proto.ModeDefault), "full", proto.ModeBypass, ""},
		{"terminal", "path", 0, "full", proto.ModeBypass, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := proto.Launcher{Name: "pi", Agent: "pi", Source: tc.source, PermissionModes: tc.modes, EnforceReadonly: tc.modes.Has(proto.ModePlan)}
			c, h := newRoleLaunchComponent(t, l)
			h.settings.collaborationRoles = true
			putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: l.Name, DisplayName: "Builder"}})
			last := proto.Session{MachineID: "box", SessionID: "old", Cwd: "/code/app", Agent: l.Agent, Launcher: l.Name, PermissionMode: tc.mode}
			prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: "builder", Runtime: l.Agent, Capability: tc.cap}
			target := assistantwire.Device{ID: "box", Online: true, Reachable: true}
			var fit StartAgent
			for _, out := range []*StartAgent{&fit, nil} {
				r, pick, err := c.ResolveTaskSuccessor(t.Context(), target, last, "todo", "", &prev, "", "", out)
				if err != nil || pick == nil || r.Runtime != l.Agent || r.Capability != tc.cap {
					t.Fatalf("successor = %+v, err = %v", r, err)
				}
				// Launcher defaults carry a projection of the ceiling, not an inherited mode.
				if r.EffectiveLegacyMode() != tc.want || (tc.want == "") != (r.Sources.Capability == "launcher_default") {
					t.Fatalf("mode %q from %q, want effective %q", r.LegacyMode, r.Sources.Capability, tc.want)
				}
				if tc.want != "" && (r.LegacyMode != tc.want || r.Sources.Capability != "explicit") {
					t.Fatalf("expected explicit %q, got %q from %q", tc.want, r.LegacyMode, r.Sources.Capability)
				}
				if out != nil && (fit.Agent != l.Agent || fit.Snapshot != l.Agent || fit.Source != tc.source || fit.PermissionModes != tc.modes) {
					t.Fatalf("wrong successor launcher: %+v", fit)
				}
				params := map[string]any{}
				c.ApplyResolvedToParams(t.Context(), r, params)
				if mode, sent := params["permission_mode"]; sent != (tc.want != "") || sent && mode != tc.want || params["enforce_readonly"] != nil {
					t.Fatalf("successor params = %v", params)
				}
			}
		})
	}
}

func TestTaskSuccessorPreservesReadonlyWithoutRole(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	last := proto.Session{MachineID: "box", SessionID: "old", Agent: "claude", Launcher: "claude", Cwd: "/code/app", PermissionMode: proto.ModeBypass}
	prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Runtime: "claude", Capability: "readonly", LegacyMode: proto.ModeBypass}
	r, _, err := c.ResolveTaskSuccessor(t.Context(), assistantwire.Device{ID: "box", Online: true, Reachable: true}, last, "todo", "", &prev, "", "", nil)
	params := map[string]any{"permission_mode": last.PermissionMode}
	c.ApplyResolvedToParams(t.Context(), r, params)
	if err != nil || r.Capability != "readonly" || params["enforce_readonly"] != nil {
		t.Fatalf("read-only successor: %+v, %v, %v", r, params, err)
	}
}

func TestTaskSuccessorConfirmedPlan(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = true
	putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "claude", DisplayName: "Builder", PermissionMode: "acceptEdits"}})
	last := proto.Session{MachineID: "box", SessionID: "old", Cwd: "/code/app", PermissionMode: "plan", Agent: "claude", Launcher: "claude"}
	target := assistantwire.Device{ID: "box", Online: true, Reachable: true}
	for _, cap := range []string{"workspace", "full"} {
		for _, role := range []string{"", "builder"} {
			prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: role, Runtime: "claude", Capability: cap, LegacyMode: "plan"}
			var fit StartAgent
			r, _, err := c.ResolveTaskSuccessor(t.Context(), target, last, "todo", "", &prev, "plan", cap, &fit)
			if err != nil || r.LegacyMode != "plan" || r.Capability != cap || !fit.SupportsPermissionMode("plan") {
				t.Errorf("role %q, approved %s, got %+v, %v", role, cap, r, err)
			}
		}
	}
}

func TestTaskSuccessorPreservesPlanAcrossCandidates(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"})
	h.settings.collaborationRoles = true
	putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "agy", DisplayName: "Builder", CandidatePolicy: CandidatePolicyOrdered, Candidates: []TierCandidate{{Launcher: "agy"}, {Launcher: "claude"}}}})
	last := proto.Session{MachineID: "box", SessionID: "old", Cwd: "/code/app", PermissionMode: "plan", Agent: "claude", Launcher: "claude"}
	prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: "builder", Runtime: "claude", Capability: "workspace"}
	target := assistantwire.Device{ID: "box", Online: true, Reachable: true}
	got, pick, err := c.ResolveTaskSuccessor(t.Context(), target, last, "todo", "", &prev, "", "", nil)
	if err != nil || got.Runtime != "claude" || got.Capability != "workspace" || got.LegacyMode != "plan" || pick == nil || pick.Candidate != 1 {
		t.Fatalf("fallback: %+v, %+v, %v", got, pick, err)
	}
	if _, _, err := c.ResolveTaskSuccessor(t.Context(), target, last, "todo", "agy", &prev, "", "", nil); err == nil {
		t.Fatal("substituted a different runtime or dropped the plan requirement")
	}
}

func TestResolveLaunchProbesFailingAgyCatalogOncePerRequest(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"}, proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc"})
	probes := 0
	h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		switch method {
		case assistantwire.DeviceLaunchersList:
			return map[string]any{"launchers": c.models.Zshrc[machine]}, nil
		case assistantwire.DeviceLaunchersModels:
			if params.(map[string]any)["name"] == "agy" {
				probes++
			}
			return nil, context.DeadlineExceeded
		}
		return nil, assistantwire.ErrNoDevice
	})
	for i := 1; i <= 2; i++ {
		req := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: "box", Launcher: "agy", Model: "gemini-test"}, DraftFn: launchadapt.DraftFromHTTPSession}
		wire, _, err := c.ResolveLaunch(t.Context(), req)
		if err != nil || wire.LegacyLauncher != "agy" {
			t.Fatalf("unexpected resolution %v, %v", wire, err)
		}
		if probes != i {
			t.Fatalf("after %d starts, got %d catalog probes, want one per start", i, probes)
		}
	}
}

func TestAgentStartParamsSkipsUnrelatedModelDiscovery(t *testing.T) {
	for _, selected := range []string{"codex", ""} {
		t.Run("launcher="+selected, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t,
				proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"},
				proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"},
				proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc"})
			asked := map[string]bool{}
			h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
				switch method {
				case assistantwire.DeviceLaunchersList:
					return map[string]any{"launchers": c.models.Zshrc[machine]}, nil
				case assistantwire.DeviceLaunchersModels:
					asked[params.(map[string]any)["name"].(string)] = true
					return nil, context.DeadlineExceeded
				}
				return nil, assistantwire.ErrNoDevice
			})
			p := assistantwire.AgentStartParams{MachineID: "box", Params: map[string]any{"cwd": "/work", "launcher": selected, "model": "gpt-5.4"}}
			got, _, _, err := c.ResolveHTTPStart(t.Context(), p, i18n.En)
			if selected != "" && (err != nil || got.LegacyLauncher != "codex" || asked["cursor"] || asked["agy"]) {
				t.Fatalf("explicit launch: %v %v probes=%v", got, err, asked)
			}
			if selected == "" && (!asked["cursor"] || !asked["agy"]) {
				t.Fatalf("implicit route lost discovery: %v, %v", asked, err)
			}
		})
	}
}

func stringPtr(s string) *string { return &s }

func putDiscoveredOptIn(t *testing.T, h *roleLaunchTestHost, enabled ...proto.DiscoveredOptInEntry) {
	t.Helper()
	store := discoveredOptInStore{
		Version:     discoveredOptInVersion,
		Initialized: true,
		Enabled:     enabled,
	}
	if err := h.MemStore().PutSetting(t.Context(), discoveredOptInKey, store); err != nil {
		t.Fatal(err)
	}
}

func readonlyLaunchResolveReq(launcher string) LaunchResolveReq {
	return LaunchResolveReq{
		Draft:              assistantwire.LaunchDraftInput{Machine: "box", Launcher: launcher, Capability: "readonly"},
		DraftFn:            launchadapt.DraftFromAgentStart,
		EntryPoint:         "agent_start",
		FailClosedReadonly: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
}

func TestEnforcedReadonlyRejectsRestrictedSourcesAndFamilies(t *testing.T) {
	ctx := t.Context()
	for _, src := range []string{
		"", "builtin", "zshrc", "path",
		proto.SourceClaudeDesktop, proto.SourceCodexApp,
		proto.EnginePaseo, proto.EngineCindy, proto.EngineT3Code,
	} {
		t.Run("source="+src, func(t *testing.T) {
			c, _ := newRoleLaunchComponent(t, proto.Launcher{
				Name: "widget", Agent: "widget", Source: src, EnforceReadonly: true,
			})
			decl := c.ExecDecl(ctx)
			if len(decl.enforcedReadonlyRuntimes["box"]) != 0 {
				t.Fatalf("source %q must not back enforced runtime: %v", src, decl.enforcedReadonlyRuntimes["box"])
			}
			if len(decl.readonlyUnsupported["box"]) != 0 {
				t.Fatalf("source %q claim must not create unsupported facts: %v", src, decl.readonlyUnsupported["box"])
			}
		})
	}

	t.Run("managed non-agy source", func(t *testing.T) {
		c, _ := newRoleLaunchComponent(t, proto.Launcher{
			Name: "widget", Agent: "widget", Source: "persona", EnforceReadonly: true,
		})
		decl := c.ExecDecl(ctx)
		if len(decl.enforcedReadonlyRuntimes["box"]) != 0 || len(decl.readonlyUnsupported["box"]) != 0 {
			t.Fatalf("non-agy managed claim accepted: %+v / %+v",
				decl.enforcedReadonlyRuntimes["box"], decl.readonlyUnsupported["box"])
		}
	})

	t.Run("managed agy source qualifies", func(t *testing.T) {
		c, _ := newRoleLaunchComponent(t, proto.Launcher{
			Name: "agy-managed", Agent: "agy", Source: "persona", EnforceReadonly: true,
		})
		decl := c.ExecDecl(ctx)
		if !slices.Contains(decl.enforcedReadonlyRuntimes["box"], "agy") {
			t.Fatalf("managed agy claim missing: %v", decl.enforcedReadonlyRuntimes["box"])
		}
	})

	for _, family := range []string{"claude", "codex", "cursor"} {
		t.Run("built-in family "+family, func(t *testing.T) {
			c, _ := newRoleLaunchComponent(t,
				proto.Launcher{Name: family + "-cap", Agent: family, Source: "runtime-socket", EnforceReadonly: true},
				proto.Launcher{Name: family + "-plain", Agent: family, Source: "zshrc"},
			)
			decl := c.ExecDecl(ctx)
			if len(decl.enforcedReadonlyRuntimes["box"]) != 0 {
				t.Fatalf("%s claim entered enforced runtimes: %v", family, decl.enforcedReadonlyRuntimes["box"])
			}
			for _, name := range []string{family, family + "-cap", family + "-plain"} {
				if slices.Contains(decl.readonlyUnsupported["box"], name) {
					t.Fatalf("%s fact polluted by the rejected claim: %v", name, decl.readonlyUnsupported["box"])
				}
			}
		})
	}
}

func TestCompatibleReadonlyTiersLiveSnapshot(t *testing.T) {
	ctx := t.Context()
	target := assistantwire.Device{ID: "box", Name: "box", Online: true}

	t.Run("fresh live capability replaces stale empty cache", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t)
		c.models.Zshrc = map[string][]proto.Launcher{"box": {
			{Name: "acme", Agent: "acme", Source: "acme"},
		}}
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"fast":  {Launcher: "acme"},
			"plain": {Launcher: "acme-plain"},
		})
		live := []proto.Launcher{
			{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
			{Name: "acme-plain", Agent: "acme", Source: "zshrc"},
		}
		tiers := c.compatibleReadonlyTiers(ctx, target, false, "", live, false, true)
		if !slices.Contains(tiers, "fast (acme)") {
			t.Fatalf("tiers = %v, want fast (acme) from the live list", tiers)
		}
		if slices.Contains(tiers, "plain (acme-plain)") {
			t.Fatalf("tiers = %v, must omit the unflagged same-family wrapper", tiers)
		}
	})

	t.Run("live recovery overrides stale unsupported cache", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t)
		c.models.Zshrc = map[string][]proto.Launcher{"box": {
			{Name: "acme-good", Agent: "acme", Source: "acme", EnforceReadonly: true},
			{Name: "acme", Agent: "acme", Source: "acme"},
		}}
		putRoleLaunchProfile(t, h, map[string]ModelTier{"fast": {Launcher: "acme"}})
		live := []proto.Launcher{{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true}}

		tiers := c.compatibleReadonlyTiers(ctx, target, false, "", live, false, true)
		if !slices.Contains(tiers, "fast (acme)") {
			t.Fatalf("tiers = %v, recovered launcher must not be blocked by stale cache", tiers)
		}

		// A runtime-engine host trusts only the explicit live flag; the stale family block must not apply.
		tiers = c.compatibleReadonlyTiers(ctx, target, false, "", live, true, true)
		if !slices.Contains(tiers, "fast (acme)") {
			t.Fatalf("host-runtime tiers = %v, want fast (acme)", tiers)
		}
	})

	t.Run("unknown live inventory falls back to declaration facts", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t)
		c.models.Zshrc = map[string][]proto.Launcher{"box": {
			{Name: "acme-good", Agent: "acme", Source: "acme", EnforceReadonly: true},
			{Name: "acme", Agent: "acme", Source: "acme"},
		}}
		putRoleLaunchProfile(t, h, map[string]ModelTier{"fast": {Launcher: "acme"}})
		tiers := c.compatibleReadonlyTiers(ctx, target, false, "", nil, false, false)
		if slices.Contains(tiers, "fast (acme)") {
			t.Fatalf("tiers = %v, stale unsupported fact must still block without live inventory", tiers)
		}

		c.models.Zshrc = map[string][]proto.Launcher{"box": {
			{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		}}
		tiers = c.compatibleReadonlyTiers(ctx, target, false, "", nil, false, false)
		if !slices.Contains(tiers, "fast (acme)") {
			t.Fatalf("tiers = %v, clean declaration should recommend the runtime", tiers)
		}
	})
}

func TestEnforcedReadonlyExternalAdapterBlocked(t *testing.T) {
	ctx := t.Context()
	name := proto.ExternalLauncherName("example-adapter", "target")
	adapter := proto.Launcher{
		Name: name, Agent: "claude", Source: proto.ExternalLauncherSource,
		EnforceReadonly: true, ReadonlyUnsupported: true,
	}
	c, h := newRoleLaunchComponent(t, adapter)
	h.SetDevices(assistantwire.Device{
		ID: "box", Name: "box", Online: true, Reachable: true, ExternalInventory: true,
	})

	decl := c.ExecDecl(ctx)
	if len(decl.enforcedReadonlyRuntimes["box"]) != 0 {
		t.Fatalf("external adapter entered enforced runtimes: %v", decl.enforcedReadonlyRuntimes["box"])
	}
	if slices.Contains(decl.readonlyUnsupported["box"], name) {
		t.Fatalf("external adapter polluted unsupported facts: %v", decl.readonlyUnsupported["box"])
	}

	list, _, known, err := c.MachineLaunchersOn(ctx, "box", "")
	if err != nil || !known {
		t.Fatalf("list = %v known=%v err=%v", list, known, err)
	}
	if !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name }) {
		t.Fatalf("test setup: adapter should be listed with external inventory: %+v", list)
	}

	if got := c.ReadonlyLaunchersOn(ctx, "box", ""); slices.Contains(got, name) {
		t.Fatalf("ReadonlyLaunchersOn = %v, must omit external adapter", got)
	}
	if _, _, err := c.ResolveLaunch(ctx, readonlyLaunchResolveReq(name)); err == nil {
		t.Fatal("external adapter must not resolve as a local readonly runtime")
	}

	putRoleLaunchProfile(t, h, map[string]ModelTier{"fast": {Launcher: name}})
	tiers := c.compatibleReadonlyTiers(ctx, assistantwire.Device{ID: "box", Online: true}, false, "", list, false, true)
	if slices.Contains(tiers, "fast ("+name+")") {
		t.Fatalf("compatibleReadonlyTiers = %v, must omit external adapter", tiers)
	}
}

// TestManagedAgyEnforceReadonlyProjectionGated verifies that a managed agy launcher only inherits the
// EnforceReadonly projection from a companion entry that passes the same gates as the kept catalog entries.

// TestAgyProfileEnforceReadonlyAccepted keeps the companion account profiles eligible for enforced read-only even
// though they are not the base "agy" companion: the node lists them as "agy@<id>" with source "agy-profile", and the
// protocol-side usage-source form is "agy-profile:<id>". An unrelated same-family alias stays rejected.

// TestReadonlyLaunchersOnExcludesUnsupportedFamilies checks that explicitly unsupported entries never qualify,
// including the built-in claude/codex/agy families that the replacement-compatibility branch would otherwise admit.

// TestCompatibleReadonlyTiersHostSnapshots verifies each tier is judged against the inventory of the host it starts on,
// fetched through the same listing pipeline, and that an unconfirmable host omits the tier fail-closed.
func TestCompatibleReadonlyTiersHostSnapshots(t *testing.T) {
	ctx := t.Context()

	// hostList answers DeviceLaunchersList keyed by the requested start host and records calls.
	hostList := func(t *testing.T, target assistantwire.Device, defaultList []proto.Launcher, defaultRuntime bool,
		other map[string]map[string]any) (*Component, *roleLaunchTestHost, map[string]int) {
		t.Helper()
		c, h := newRoleLaunchComponent(t)
		h.SetDevices(target)
		calls := map[string]int{}
		h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
			if method != assistantwire.DeviceLaunchersList {
				return nil, assistantwire.ErrNoDevice
			}
			host := ""
			if p, ok := params.(map[string]any); ok {
				if v, ok := p["host"].(string); ok {
					host = v
				}
			}
			calls[host]++
			if answer, ok := other[host]; ok {
				if answer["__err__"] != nil {
					return nil, errors.New("host listing unavailable")
				}
				return answer, nil
			}
			return map[string]any{"launchers": defaultList, "host_runtime": defaultRuntime}, nil
		})
		// Warm declaration caches so call counts only cover the snapshot fetches under test.
		c.ExecDecl(ctx)
		clear(calls)
		return c, h, calls
	}

	paseoTarget := assistantwire.Device{ID: "box", Name: "box", Online: true, Engine: proto.EnginePaseo}
	terminalTarget := assistantwire.Device{ID: "box", Name: "box", Online: true}

	t.Run("paseo default with explicit herdr tier uses the terminal inventory", func(t *testing.T) {
		terminalList := []proto.Launcher{
			{Name: "pi", Agent: "pi", Source: "pi-runtime"},
		}
		paseoList := []proto.Launcher{
			{Name: "pi", Agent: "pi", Source: "pi-runtime"},
		}
		c, h, calls := hostList(t, paseoTarget, paseoList, true, map[string]map[string]any{
			"": {"launchers": terminalList},
		})
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"pi-herdr": {Launcher: "pi", Host: stringPtr(proto.EngineHerdr)},
		})

		tiers := c.compatibleReadonlyTiers(ctx, paseoTarget, false, "", paseoList, true, true)
		if len(tiers) != 0 {
			t.Fatalf("tiers = %v, pi without capability on the terminal host must be omitted", tiers)
		}
		if calls[""] != 1 || calls["paseo"] != 0 {
			t.Fatalf("listing calls = %v, want one terminal-host fetch and no default-host refetch", calls)
		}
	})

	t.Run("herdr tier with capable pi admits it and blocks the same-family plain launcher", func(t *testing.T) {
		terminalList := []proto.Launcher{
			{Name: "pi", Agent: "pi", Source: "pi-runtime", EnforceReadonly: true},
			{Name: "pi-plain", Agent: "pi", Source: "zshrc"},
		}
		paseoList := []proto.Launcher{
			{Name: "pi", Agent: "pi", Source: "pi-runtime", EnforceReadonly: true},
		}
		c, h, calls := hostList(t, paseoTarget, paseoList, true, map[string]map[string]any{
			"": {"launchers": terminalList},
		})
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"pi-herdr":       {Launcher: "pi", Host: stringPtr(proto.EngineHerdr)},
			"pi-plain-herdr": {Launcher: "pi-plain", Host: stringPtr(proto.EngineHerdr)},
		})

		tiers := c.compatibleReadonlyTiers(ctx, paseoTarget, false, "", paseoList, true, true)
		if !slices.Contains(tiers, "pi-herdr (pi)") {
			t.Fatalf("tiers = %v, want capable pi on the terminal host", tiers)
		}
		if slices.Contains(tiers, "pi-plain-herdr (pi-plain)") {
			t.Fatalf("tiers = %v, must omit the same-family unflagged launcher", tiers)
		}
		if calls[""] != 1 {
			t.Fatalf("terminal host listed %d times, want one snapshot shared by both herdr tiers: %v", calls[""], calls)
		}
	})

	t.Run("unavailable terminal listing omits the herdr tier fail-closed", func(t *testing.T) {
		paseoList := []proto.Launcher{{Name: "pi", Agent: "pi", Source: "pi-runtime"}}
		c, h, calls := hostList(t, paseoTarget, paseoList, true, map[string]map[string]any{
			"": {"__err__": true},
		})
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"pi-herdr": {Launcher: "pi", Host: stringPtr(proto.EngineHerdr)},
		})

		tiers := c.compatibleReadonlyTiers(ctx, paseoTarget, false, "", paseoList, true, true)
		if len(tiers) != 0 {
			t.Fatalf("tiers = %v, an unconfirmable terminal host must yield no recommendation", tiers)
		}
		if calls[""] == 0 {
			t.Fatalf("expected the terminal host listing to be attempted, calls = %v", calls)
		}
	})

	t.Run("terminal default with explicit paseo tier uses the paseo inventory", func(t *testing.T) {
		// The terminal host's same-family enforcer marks plain acme unsupported; the engine host reports its own acme
		// capable, and that local family block must not carry over.
		terminalList := []proto.Launcher{
			{Name: "acme-good", Agent: "acme", Source: "acme", EnforceReadonly: true},
			{Name: "acme", Agent: "acme", Source: "zshrc"},
		}
		paseoList := []proto.Launcher{
			{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		}
		c, h, calls := hostList(t, terminalTarget, terminalList, false, map[string]map[string]any{
			"paseo": {"launchers": paseoList, "host_runtime": true},
		})
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"paseo-acme": {Launcher: "acme", Host: stringPtr(proto.EnginePaseo)},
		})

		tiers := c.compatibleReadonlyTiers(ctx, terminalTarget, false, "", terminalList, false, true)
		if !slices.Contains(tiers, "paseo-acme (acme)") {
			t.Fatalf("tiers = %v, want acme judged from the paseo inventory", tiers)
		}
		if calls["paseo"] != 1 || calls[""] != 0 {
			t.Fatalf("listing calls = %v, want one paseo fetch and no terminal refetch", calls)
		}
	})

	for _, tc := range []struct {
		name   string
		answer map[string]any
	}{
		{name: "listing fails", answer: map[string]any{"__err__": true}},
		{name: "inventory unknown", answer: map[string]any{}},
		{name: "host runtime mismatch", answer: map[string]any{"launchers": []proto.Launcher{
			{Name: "acme", Agent: "acme", Source: "acme", EnforceReadonly: true},
		}, "host_runtime": false}},
	} {
		t.Run("paseo unconfirmable omits the tier: "+tc.name, func(t *testing.T) {
			terminalList := []proto.Launcher{
				{Name: "acme-good", Agent: "acme", Source: "acme", EnforceReadonly: true},
				{Name: "acme", Agent: "acme", Source: "zshrc"},
			}
			c, h, _ := hostList(t, terminalTarget, terminalList, false, map[string]map[string]any{
				"paseo": tc.answer,
			})
			putRoleLaunchProfile(t, h, map[string]ModelTier{
				"paseo-acme": {Launcher: "acme", Host: stringPtr(proto.EnginePaseo)},
			})

			tiers := c.compatibleReadonlyTiers(ctx, terminalTarget, false, "", terminalList, false, true)
			if slices.Contains(tiers, "paseo-acme (acme)") {
				t.Fatalf("tiers = %v, must omit the tier when the paseo host is unconfirmed", tiers)
			}
		})
	}

	t.Run("engine listing separates owned entries from appended external runtimes", func(t *testing.T) {
		// A host-runtime listing interleaves the engine's own launchers with entries appended from other runtimes,
		// which start on those runtimes. Only the engine-owned source gets the engine contract; appended entries
		// keep the same-family enforcement block and must qualify in their own right.
		paseoList := []proto.Launcher{
			{Name: "paseo-claude", Agent: "claude", Source: proto.EnginePaseo},
			{Name: "ext-plain", Agent: "ext", Source: "ext", EnforceReadonly: false},
			{Name: "ext-ro", Agent: "ext", Source: "ext", EnforceReadonly: true},
			{Name: "ext-unboxed", Agent: "ext", Source: "ext-shell", EnforceReadonly: false},
		}
		c, h, _ := hostList(t, paseoTarget, paseoList, true, nil)
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"paseo-owned": {Launcher: "paseo-claude", Host: stringPtr(proto.EnginePaseo)},
			"ext-plain":   {Launcher: "ext-plain", Host: stringPtr(proto.EnginePaseo)},
			"ext-capable": {Launcher: "ext-ro", Host: stringPtr(proto.EnginePaseo)},
			"ext-shell":   {Launcher: "ext-unboxed", Host: stringPtr(proto.EnginePaseo)},
		})

		tiers := c.compatibleReadonlyTiers(ctx, paseoTarget, false, "", paseoList, true, true)
		if !slices.Contains(tiers, "paseo-owned (paseo-claude)") {
			t.Fatalf("tiers = %v, want the engine-owned entry on the engine contract", tiers)
		}
		if !slices.Contains(tiers, "ext-capable (ext-ro)") {
			t.Fatalf("tiers = %v, want the appended external entry that declares enforcement", tiers)
		}
		if slices.Contains(tiers, "ext-plain (ext-plain)") {
			t.Fatalf("tiers = %v, must omit the appended external entry without enforcement", tiers)
		}
		if slices.Contains(tiers, "ext-shell (ext-unboxed)") {
			t.Fatalf("tiers = %v, must omit the same-family appended entry without enforcement", tiers)
		}
	})
}

// TestPreflightInboxAgentPaseoTierUsesEngineListing covers the inbox refusal path end to end: the default terminal
// listing refuses readonly, and the compatible-tier search fetches the explicit paseo host's own inventory.

// TestPaseoHostStrictReadonlyPerRow checks that strict read-only resolution on a runtime-engine host uses the same
// per-row source rule as compatibleReadonlyTiers: engine-owned entries run under the engine contract, and an appended
// external runtime launcher must claim enforcement itself. The same-runtime external launcher without the claim is
// refused, while the claiming external launcher and the engine-owned providers pass.

type previewLaunchHost struct{ *roleLaunchTestHost }

func (previewLaunchHost) MachinePending(_ context.Context, machine string) bool {
	return machine == "pending"
}

func TestPlanLaunchHintsPinnedCatalog(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	c.host = previewLaunchHost{h}
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		t.Errorf("preview contacted a node: %s", method)
		return nil, assistantwire.ErrNoDevice
	})
	h.SetDevices(assistantwire.Device{ID: "box", Online: true}, assistantwire.Device{ID: "other", Online: true}, assistantwire.Device{ID: "pending", Online: true})
	c.models.Zshrc["other"] = []proto.Launcher{{Name: "private-launcher", Agent: "codex"}}
	now := time.Now()
	health := []LauncherHealth{{Machine: "box", Launcher: "codex", Channel: "native:codex", ChannelKind: proto.ChannelNative,
		State: HealthNotLoggedIn, CheckedAt: now, SignedOutAt: now}}
	c.health.cachedRecs.Store(&health)
	rows := []struct{ machine, runtime, channel, launcher, want string }{
		{"box", "", "", "", ""},
		{"", "", "native:codex", "", ""},
		{"box", "claude", "native:claude", "", ""},
		{"box", " Claude ", "native:claude", "", ""},
		{"box", "Claude", "native:Claude", "", "No matching channel"},
		{"box", "", "", "claude", ""},
		{"box", "codex", "native:claude", "", "No matching channel"},
		{"box", "", "native:codex", "", "No matching channel"},
		{"box", "", "", "codex", "No matching launcher"},
		{"box", "", "", "private-launcher", "Availability unknown"},
		{"missing", "", "native:claude", "", "availability unknown"},
		{"pending", "", "native:claude", "", "availability unknown"},
	}
	selection := func(i int) (string, string, string, string) {
		r := rows[i]
		return r.machine, r.runtime, r.channel, r.launcher
	}
	reads := 0
	hint := c.PlanLaunchHints(t.Context(), func() bool { reads++; return true }, selection)
	hidden := c.PlanLaunchHints(t.Context(), func() bool { return false }, selection)
	for i, r := range rows {
		got := hint(i)
		if (got == "") != (r.want == "") || !strings.Contains(got, r.want) || strings.Contains(got, "private-launcher") ||
			(got != "" && r.machine == "box" && !strings.Contains(got, `machines_list(detail="launch", machine_id="box")`)) {
			t.Errorf("row %d: %q, want %q", i, got, r.want)
		}
		if hidden(i) != "" || (i < 2 && reads != 0) {
			t.Fatalf("row %d: restricted or implicit selection exposed catalog data", i)
		}
	}
	if hint(len(rows)-1) != hint(len(rows)-2) {
		t.Error("pending machine was distinguishable from a missing machine")
	}
	if reads != 1 {
		t.Fatalf("visibility checks = %d", reads)
	}
}

func TestPlanLaunchHintsIncompleteSnapshot(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "custom", Agent: "claude", Source: "zshrc"})
	c.host = previewLaunchHost{h}
	c.discoveredAllowAll = false
	for _, partial := range []bool{true, false} {
		c.models.zshrcPartial = map[string]bool{"box": partial}
		hint := c.PlanLaunchHints(t.Context(), func() bool { return true }, func(int) (string, string, string, string) {
			return "box", "", "", "custom"
		})
		if got := hint(0); !strings.Contains(got, "availability unknown") {
			t.Fatalf("partial=%t: %q", partial, got)
		}
	}
	var cfg discoveredOptInStore
	if found, err := h.MemStore().Setting(t.Context(), discoveredOptInKey, &cfg); err != nil || found {
		t.Fatalf("preview initialized discovery: found=%t, err=%v", found, err)
	}
}
