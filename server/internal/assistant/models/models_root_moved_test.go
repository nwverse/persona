package models

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Four launchers of the same gateway (Claude Code, Codex, Antigravity, a direct Messages API) fold into one channel of
// three protocols: their names stay their runtimes' aliases, their addresses their protocols'.
func TestReplaceLaunchersMergesIntoOneMultiProtocolChannel(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	for _, l := range []string{
		`{"name":"gate","base_url":"https://gate.example.com","model":"m1","small_model":"m1-small","compact_window":150000,"api_key":"` + fakeKey + `"}`,
		`{"name":"gate-codex","agent":"codex","base_url":"https://gate.example.com/v1","model":"gpt-x","args":["--search"],"api_key":"` + fakeKey + `"}`,
		`{"name":"agy-gate","agent":"agy","base_url":"https://gate.example.com/gemini","model":"gemini-4-neon","api_key":"` + fakeKey + `"}`,
		`{"name":"gate_api","kind":"api","api":"messages","base_url":"https://gate.example.com","model":"m1","api_key":"` + fakeKey + `"}`,
	} {
		if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", l); code != 200 {
			t.Fatal(code, raw)
		}
	}
	body := `{"base_url":"https://gate.example.com","endpoints":[{"protocol":"anthropic_messages"},{"protocol":"openai_responses"},{"protocol":"gemini_native"}],
		"model_policy":{"mode":"passthrough"},"replace_launchers":["gate","gate-codex","agy-gate","gate_api"]}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gate", body); code != 200 {
		t.Fatal(code, raw)
	}
	want := map[string]string{"gate": "https://gate.example.com", "gate-codex": "https://gate.example.com/v1",
		"agy-gate": "https://gate.example.com/gemini", "gate_api": "https://gate.example.com"}
	for name, url := range want {
		l, ok := s.ManagedNamed(ctx, name)
		if !ok || l.ChannelAlias != "gate" || l.BaseURL != url || l.KeySealed == "" {
			t.Fatalf("%s = %+v %v", name, l, ok)
		}
	}
	if l, _ := s.ManagedNamed(ctx, "gate_api"); l.Kind != "api" {
		t.Fatalf("the direct API stays one: %+v", l)
	}
	// The launch tuning of each folded launcher lives on in its alias, so older computers start it as before.
	if l, _ := s.ManagedNamed(ctx, "gate"); l.SmallModel != "m1-small" || l.CompactWindow != 150000 {
		t.Fatalf("claude alias lost its tuning: %+v", l.ManagedLauncher)
	}
	if l, _ := s.ManagedNamed(ctx, "gate-codex"); !slices.Equal(l.Args, []string{"--search"}) {
		t.Fatalf("codex alias lost its args: %+v", l.ManagedLauncher)
	}
	if l, _ := s.ManagedNamed(ctx, "gate-omp"); l.SmallModel != "" || l.CompactWindow != 0 || len(l.Args) != 0 {
		t.Fatalf("a runtime never folded takes no other runtime's tuning: %+v", l.ManagedLauncher)
	}
	// Saving the channel again, as an older client does with bindings naming only the alias, keeps the tuning.
	resave := `{"base_url":"https://gate.example.com","endpoints":[{"protocol":"anthropic_messages"},{"protocol":"openai_responses"},{"protocol":"gemini_native"}],
		"model_policy":{"mode":"passthrough"},"bindings":[{"runtime":"claude","alias":"gate"},{"runtime":"codex","alias":"gate-codex"}]}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gate", resave); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.ManagedNamed(ctx, "gate"); l.SmallModel != "m1-small" || l.CompactWindow != 150000 {
		t.Fatalf("a resave dropped claude's tuning: %+v", l.ManagedLauncher)
	}
	if l, _ := s.ManagedNamed(ctx, "gate-codex"); !slices.Equal(l.Args, []string{"--search"}) {
		t.Fatalf("a resave dropped codex's args: %+v", l.ManagedLauncher)
	}
	if l, ok := s.ManagedNamed(ctx, "gate-omp"); !ok || l.Agent != "omp" {
		t.Fatalf("omp speaks Messages and runs on the channel too: %+v %v", l, ok)
	}
	d := s.ExecDecl(ctx)
	if sup := d.Channels["gate"]; sup.Runtime != "" || !slices.Equal(sup.Runtimes, []string{"agy", "claude", "codex", "omp"}) {
		t.Fatalf("one channel, every runtime by protocol: %+v", sup)
	}
	// A second launcher of a runtime already folded is refused.
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", `{"name":"gate2","base_url":"https://gate.example.com","model":"m1"}`); code != 200 {
		t.Fatal(code, raw)
	}
	again := strings.Replace(body, `"replace_launchers":["gate","gate-codex","agy-gate","gate_api"]`, `"replace_launchers":["gate2"]`, 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gate", strings.Replace(again, `"replace_launchers":["gate2"]`, `"replace_launchers":["gate2","gate2"]`, 1)); code != 400 {
		t.Fatalf("folded twice = %d %s", code, raw)
	}
}

// "Answering questions" is a category of its own: by default on the triage's connection with Opus when that connection serves Claude
// models, the triage's model on another vendor's; a model the user picks for it wins, and the triage does not move.
func TestDelegateModel(t *testing.T) {
	for _, tc := range []struct{ triage, want string }{
		{"claude-haiku-5-5", "claude-opus-5-5"},
		{"gpt-5-mini", "gpt-5-mini"},
	} {
		f := newFakeHub()
		f.ownModels = true
		key := t.TempDir() + "/key"
		if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.hello.Models.AI = ai.Config{BaseURL: "http://127.0.0.1:1", APIKeyFile: key, Model: tc.triage}
		s := newTestService(t, f)
		ctx := context.Background()
		b, err := s.ResolveModel(ctx, "agent.delegate")
		if err != nil || b.Model != tc.want || b.Provider != "legacy.triage" {
			t.Fatalf("%s: agent.delegate %+v %v, want %s", tc.triage, b, err, tc.want)
		}
		if b, _ := s.ResolveModel(ctx, "agent.triage"); b.Model != tc.triage {
			t.Fatalf("agent.triage moved: %+v", b)
		}
		p, err := s.ModelPurpose(ctx, "agent.delegate", s.ModelProviders(ctx))
		if err != nil || p.CategoryID != "agent.delegate" || len(p.Fields) == 0 || p.Effective.Model != tc.want {
			t.Fatalf("%s: settings show %+v %v", tc.triage, p, err)
		}
		// "Inherited From" says what it runs on: the triage's connection, and the model actually on it.
		if want := "跟「信息筛选」同一个接入（Persona 服务器分拣 API），模型 " + tc.want; p.InheritedFrom != want {
			t.Fatalf("%s: inherited from %q, want %q", tc.triage, p.InheritedFrom, want)
		}
		setModel(t, s, "agent.delegate", assistantwire.ModelBinding{Model: "claude-sonnet-5-5"})
		if b, _ := s.ResolveModel(ctx, "agent.delegate"); b.Model != "claude-sonnet-5-5" {
			t.Fatalf("the user's pick: %+v", b)
		}
		if p, _ := s.ModelPurpose(ctx, "agent.delegate", s.ModelProviders(ctx)); p.InheritedFrom != "跟「信息筛选」同一个接入（Persona 服务器分拣 API）" {
			t.Fatalf("%s: a model of the user's: inherited from %q", tc.triage, p.InheritedFrom)
		}
		setModel(t, s, "agent.delegate", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-5-5"})
		if p, _ := s.ModelPurpose(ctx, "agent.delegate", s.ModelProviders(ctx)); p.InheritedFrom != "" {
			t.Fatalf("%s: a connection of the user's: inherited from %q", tc.triage, p.InheritedFrom)
		}
	}
}

// When no computer in the fleet reports claude_version or lists plain claude, native:claude is not declared at all.
func TestNativeClaudeAbsentWithoutClaudeVersion(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []assistantwire.Device{
		{ID: "box", Name: "Workstation", Online: true, Reachable: true},
	}
	s.ModelsConfigState().ZshrcMu.Lock()
	s.ModelsConfigState().Zshrc = map[string][]proto.Launcher{
		"box": {{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"}},
	}
	s.ModelsConfigState().ZshrcSync = map[string]LauncherSync{
		"box": {Machine: "box", Name: "Workstation", State: "ok", SyncedAt: &now},
	}
	s.ModelsConfigState().ZshrcMu.Unlock()

	d := s.ExecDecl(ctx)
	if _, ok := d.Channels[proto.NativeChannel("claude")]; ok {
		t.Fatalf("native:claude declared without claude_version: %+v", d.Channels)
	}
	if _, ok := d.Alias("claude"); ok {
		t.Fatalf("claude alias declared without claude_version: %+v", d.Aliases)
	}
	v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}, "box")
	if !v.Blocked() || !slices.Contains(reasonCodes(v), proto.ReasonChannelUnknown) {
		t.Fatalf("verdict without claude_version = %+v, want blocked channel_unknown", v)
	}
}

// withBindingTurn populates exec turn metadata for plain "claude" even when launchers.zshrc only lists shell aliases
// (plain claude comes from assistantwire.Device.ClaudeVersion).
func TestWithBindingTurnPlainClaudeWithShellAliasOnly(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []assistantwire.Device{
		{ID: "box", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
	}
	s.ModelsConfigState().ZshrcMu.Lock()
	s.ModelsConfigState().Zshrc = map[string][]proto.Launcher{
		"box": {{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"}},
	}
	s.ModelsConfigState().ZshrcSync = map[string]LauncherSync{
		"box": {Machine: "box", Name: "Workstation", State: "ok", SyncedAt: &now},
	}
	s.ModelsConfigState().ZshrcMu.Unlock()

	params := map[string]any{}
	s.WithBindingTurn(ctx, params, "claude", "", "")
	turn, ok := params["exec"].(proto.ExecTurn)
	if !ok || turn.Spec.Runtime != "claude" || turn.Spec.Channel != proto.NativeChannel("claude") {
		t.Fatalf("withBindingTurn(claude) params[exec] = %#v, want native:claude", params["exec"])
	}
}

func TestLauncherHealthManualProbeCannotEraseNewLimit(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	oldReset, newReset := time.Now().Add(time.Hour), time.Now().Add(7*24*time.Hour)
	s.RecordHealth(ctx, "l4", "work", HealthResult{Err: "You've hit your session limit", Kind: ErrKindUsageLimit, ResetsAt: &oldReset, Source: HealthSourceSession})
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, _ json.RawMessage) (any, error) {
		s.RecordHealth(ctx, "l4", "work", HealthResult{Err: "You've hit your weekly limit", Kind: ErrKindUsageLimit, ResetsAt: &newReset, Source: HealthSourceSession})
		return proto.LauncherCheck{OK: true, Model: "m"}, nil
	})
	postJSON(t, s, "/api/v1/launchers/work/check?machine=l4")
	if r := healthState(s, "l4", "work"); !r.Unusable() || r.ResetsAt == nil || !r.ResetsAt.Equal(newReset) {
		t.Fatalf("manual probe erased new weekly exhaustion: %+v", r)
	}
}

func TestExternalNeverEntersAutomaticFallbackCandidates(t *testing.T) {
	s, _, l := externalPickFixture(t)
	fakeShell := l
	fakeShell.Source = "path" // the reserved identity still wins over a stale/misclassified source
	for _, list := range [][]proto.Launcher{{l}, {fakeShell}, {l, {Name: "ordinary", Source: "path"}}} {
		if got := LauncherInstead(assistantwire.Device{}, list); proto.IsExternalLauncher(got) {
			t.Fatalf("external launcher chosen as an Agent fallback: %s", got)
		}
	}
	if got := s.MainChatInstead(t.Context(), assistantwire.Device{ID: "server"}, "missing", "claude", []assistantwire.ConfiguredLauncher{{Launcher: l, AgentType: "claude"}}, []string{l.Name}); got != "" {
		t.Fatalf("external launcher chosen as main-chat fallback: %s", got)
	}
	withoutList, _ := s.LauncherWithoutInventory(t.Context(), "mac", l.Name)
	if StartableLauncher(l) || StartableLauncher(fakeShell) || withoutList.Agent != "" {
		t.Fatal("reserved external identity was treated as an ordinary automatic launcher")
	}
	if !StartableLauncher(proto.Launcher{Name: "external_example", Source: "path"}) {
		t.Fatal("the reserved prefix accidentally captured an ordinary shell launcher")
	}
	// A corrupt old managed record cannot participate in an API fallback.
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: l.Name, BaseURL: "https://example.invalid", Model: "vendor/model-one"}, KeySealed: "sealed"})
	if got := s.FallbackAPIProvider(t.Context()); got != "" {
		t.Fatalf("external launcher chosen as API fallback: %s", got)
	}
	if names, _, err := s.HealthLaunchers(t.Context(), "server"); err != nil || slices.Contains(names, l.Name) {
		t.Fatalf("reserved managed record became a health candidate: %v %v", names, err)
	}
	// The manual availability-test endpoint is not permission to execute this source.
	r := request(s, "POST", "/api/v1/launchers/"+l.Name+"/check", "")
	if r.Code != 400 {
		t.Fatalf("external availability probe: %d %s", r.Code, r.Body.String())
	}
}

func TestExternalFailureDoesNotTriggerHealthChecks(t *testing.T) {
	s, f, l := externalPickFixture(t)
	s.RecordStartFailure(t.Context(), "server", l.Name, errors.New("adapter_config_conflict"))
	if _, ok := s.LauncherHealth(t.Context(), "server", l.Name); ok {
		t.Fatal("adapter configuration failure became provider health")
	}
	if _, asked := s.ProbeLauncherHealth(t.Context(), "server", l.Name); asked {
		t.Fatal("external source was automatically probed")
	}
	list, _, err := s.HealthLaunchers(t.Context(), "server")
	if err != nil || slices.Contains(list, l.Name) || len(f.checked) != 0 {
		t.Fatalf("external source entered automatic health polling: %v %v %v", list, err, f.checked)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.ApplyPick(ctx, map[string]any{}, ModelPick{MachineID: "server", Launcher: l.Name, Model: "vendor/model-one"}); err == nil {
		t.Fatal("an arbitrary modelPick struct granted external scope")
	}
}

func TestSavedDefaultPlaceholderDoesNotReachExecutionWire(t *testing.T) {
	s, mux := launcherTestService(t)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", testChannelM8); code != 200 {
		t.Fatal(code, raw)
	}
	params := map[string]any{"model": "default"}
	pick := s.WithExecTurn(t.Context(), params, ModelPick{Launcher: "gw-codex", Runtime: "codex", Channel: "gw", Model: "default"})
	if pick.Model != "" || params["model"] != nil {
		t.Fatalf("saved placeholder reached send: %+v %+v", pick, params)
	}
	params = map[string]any{"model": "default"}
	s.WithBindingTurn(t.Context(), params, "gw-codex", "default", "")
	if params["model"] != nil {
		t.Fatal("legacy binding forwarded a placeholder")
	}
}

// Every change is a rollback point; a rollback restores it (the launchers a change folded in included) and is a point
// itself, so it can be undone.
func TestChannelLedgerRollback(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", `{"name":"gw-claude","base_url":"https://old.example.com","model":"m1","api_key":"`+fakeKey+`"}`); code != 200 {
		t.Fatal(code, raw)
	}
	folded := strings.Replace(testChannelM8, `"bindings"`, `"replace_launchers":["gw-claude"],"bindings"`, 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", folded); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.ManagedNamed(ctx, "gw-claude"); l.ChannelAlias != "gw" {
		t.Fatalf("gw-claude not folded into the channel: %+v", l)
	}
	moved := strings.Replace(testChannelM8, "https://gw.example.com", "https://new.example.com", 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw?x=1", strings.Replace(moved, `{"base_url"`, `{"revision":2,"base_url"`, 1)); code != 409 {
		t.Fatalf("a stale revision = %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", strings.Replace(moved, `{"base_url"`, `{"revision":1,"base_url"`, 1)); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.ManagedNamed(ctx, "gw-codex"); l.BaseURL != "https://new.example.com" {
		t.Fatalf("after the move: %+v", l)
	}
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/rollback", ""); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.ManagedNamed(ctx, "gw-codex"); l.BaseURL != "https://gw.example.com" {
		t.Fatalf("rolled back: %+v", l)
	}
	v, err := s.ChannelCatalogView(ctx)
	if err != nil || v.Revision != 3 || len(v.Rollbacks) != 2 || v.Rollbacks[0].Action != "rollback" {
		t.Fatalf("ledger = %+v %v", v, err)
	}
	// Back to before the channel: gw-claude is the launcher of its own again, its key kept.
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/rollback", `{}`); code != 200 {
		t.Fatal(code, raw)
	}
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/rollback", `{"revision":`+jsonInt(v.Rollbacks[1].Revision)+`}`); code != 200 {
		t.Fatal(code, raw)
	}
	l, ok := s.ManagedNamed(ctx, "gw-claude")
	if !ok || l.ChannelAlias != "" || l.BaseURL != "https://old.example.com" || l.KeySealed == "" {
		t.Fatalf("gw-claude restored = %+v %v", l, ok)
	}
	if _, ok := s.ManagedNamed(ctx, "gw-codex"); ok {
		t.Fatal("the channel's alias outlived the channel")
	}
	if code, raw := launcherCall(t, mux, "DELETE", "/api/v1/execution/channels/nope", ""); code != 404 {
		t.Fatalf("delete unknown = %d %s", code, raw)
	}
}

func TestHealthRecognizesIndividualQuota(t *testing.T) {
	s, _ := launcherHealthHubOnL2(t, newStorelessService)
	r := s.RecordHealth(context.Background(), "box", "agy", HealthResult{Err: "API Error: Individual quota reached. Resets in 72h.", Source: HealthSourceCheck})
	if r.Kind != ErrKindUsageLimit || !r.Unusable() || r.RepairNow() || r.ResetsAt == nil || time.Until(*r.ResetsAt) < 71*time.Hour {
		t.Fatalf("quota treated as repairable failure: %+v", r)
	}
	if ClassifyLauncherError("API Error: 429 quota reached") == ErrKindUsageLimit {
		t.Fatal("generic gateway quota misclassified")
	}
}

func TestTierUnreadableCatalogStaysUnknown(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	f.launcherList = []proto.Launcher{{Name: "fast"}, {Name: "claude"}}
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{
		"dev": {Launcher: "fast", Model: "m0", Candidates: []TierCandidate{{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"}}},
	}, nil)
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return nil, errors.New("model list unavailable")
	})
	pick, err := s.PickTierCandidate(context.Background(), "dev", TierFacts{Machine: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 0 || pick.Checks[0].ModelRejected {
		t.Fatalf("an unreadable catalog became proof of removal: %+v", pick)
	}
}

// Editing or deleting a profile tells the apps, as a switch does.
func TestProfileEditTellsTheApps(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	if _, err := s.SaveModelProfile(ctx, nil, "custom", ProfileActor{Kind: "hub"}, func(p *ModelProfile, _ bool) error {
		p.Name = "Custom"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := eventTypesB1(f); got != "model_profile" {
		t.Fatalf("save: %q", got)
	}
	if err := s.DeleteModelProfile(ctx, nil, "custom", ProfileActor{Kind: "hub"}); err != nil {
		t.Fatal(err)
	}
	if got := eventTypesB1(f); got != "model_profile model_profile" {
		t.Fatalf("delete: %q", got)
	}
}

func TestModelProfilesInheritedOverridesAndValidation(t *testing.T) {
	for _, tt := range []struct {
		name      string
		b         assistantwire.ModelBinding
		want      assistantwire.ModelBinding
		api       string
		wantError bool
	}{
		{"inherited model", assistantwire.ModelBinding{Model: "test-selected"}, assistantwire.ModelBinding{Provider: "legacy.triage", Model: "test-selected"}, "responses", false},
		{"inherited effort", assistantwire.ModelBinding{Effort: "high"}, assistantwire.ModelBinding{Effort: "high"}, "responses", false},
		{"messages effort", assistantwire.ModelBinding{Effort: "high"}, assistantwire.ModelBinding{Effort: "high"}, "messages", false},
		{"chat effort", assistantwire.ModelBinding{Effort: "high"}, assistantwire.ModelBinding{Effort: "high"}, "chat", false},
		{"missing provider", assistantwire.ModelBinding{Provider: "launcher.missing", Model: "test-selected"}, assistantwire.ModelBinding{}, "responses", true},
		{"bad effort", assistantwire.ModelBinding{Effort: "invalid"}, assistantwire.ModelBinding{}, "responses", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, st := modelService(t)
			ctx := context.Background()
			f.hello.Models.AI = ai.Config{API: tt.api, BaseURL: "https://example.invalid", APIKey: "test-key", Model: "test-original"}
			storeProfiles(t, st, ModelProfile{ID: "selected", Name: "Selected", Purposes: map[string]assistantwire.ModelBinding{"inbox.triage": tt.b}})
			before, puts := profileStoreSnapshot(st)
			_, err := s.ApplyModelProfile(ctx, "selected", ProfileActor{Kind: "hub"})
			if (err != nil) != tt.wantError {
				t.Fatalf("switch error: %v", err)
			}
			if tt.wantError {
				requireProfileStoreUnchanged(t, st, before, puts)
				if eventTypesB1(f) != "" {
					t.Fatal("failed validation broadcast an event")
				}
			} else if r, err := s.ModelRecord(ctx, "inbox.triage"); err != nil || r.Binding != tt.want {
				t.Fatalf("binding = %+v, want %+v (err=%v)", r, tt.want, err)
			}
		})
	}
}

func TestAGYPartialQuotaRecoveryNotifiesModelCatalog(t *testing.T) {
	s, f := launcherHealthHub(t)
	fail := HealthResult{Agent: "agy", Model: "carbon", Kind: ErrKindUsageLimit, Err: "usage limit reached", Source: HealthSourceSession}
	s.RecordHealth(t.Context(), "l4", "agy", fail)
	fail.Model = "hydrogen"
	s.RecordHealth(t.Context(), "l4", "agy", fail)
	before := strings.Count(eventTypesB1(f), "launcher_health")
	s.RecordHealth(t.Context(), "l4", "agy", HealthResult{Ok: true, Agent: "agy", Model: "carbon", Source: HealthSourceCheck})
	if got := strings.Count(eventTypesB1(f), "launcher_health"); got != before+1 {
		t.Fatalf("partial recovery events %d, want %d", got, before+1)
	}
}

func TestChatSaveTierAliasRollbackOnlyKeepsProfileRevision(t *testing.T) {
	s, f, st := chatAliasFixtureM8(t)
	ctx := context.Background()
	profiles := ModelProfiles{Revision: 9, Profiles: []ModelProfile{{ID: "one", Name: "One"}}}
	launchers := LauncherModels{
		Model: ProfileValue("sonnet"), SmallModel: ProfileValue("haiku"), SubagentModel: ProfileValue("sonnet"),
		OpusModel: ProfileValue("haiku"), SonnetModel: ProfileValue("sonnet"), HaikuModel: ProfileValue("haiku"),
		FableModel: ProfileValue("sonnet"), Effort: ProfileValue("high"),
	}
	state := ModelProfileState{Active: "one", Previous: &ModelProfileImage{
		Purposes:  map[string]assistantwire.ModelBinding{"kb": {Provider: "launcher.chat", Model: "sonnet"}},
		Launchers: map[string]LauncherModels{"chat": launchers},
	}}
	if err := st.PutSettings(ctx, map[string]any{ModelProfilesKey: profiles, ModelProfileStateKey: state}); err != nil {
		t.Fatal(err)
	}
	if code, body := clearChatAliasTiersM8(t, s); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	var gotProfiles ModelProfiles
	if _, err := st.Setting(ctx, ModelProfilesKey, &gotProfiles); err != nil {
		t.Fatal(err)
	}
	if gotProfiles.Revision != 9 {
		t.Fatalf("rollback-only save changed profile revision to %d", gotProfiles.Revision)
	}
	gotState, err := s.ReadModelProfileState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotState.Previous.Purposes["kb"].Model != "gw/sonnet" {
		t.Fatalf("rollback purpose = %+v", gotState.Previous.Purposes["kb"])
	}
	modelList := gotState.Previous.Launchers["chat"]
	for _, field := range LauncherModelFields(&modelList, nil) {
		if *field.Set == nil {
			t.Fatalf("%s was cleared", field.Name)
		}
		want := "gw/sonnet"
		if field.Name == "small_model" || field.Name == "opus_model" || field.Name == "haiku_model" {
			want = "gw/fast"
		} else if field.Name == "effort" {
			want = "high"
		}
		if **field.Set != want {
			t.Fatalf("%s = %q, want %q", field.Name, **field.Set, want)
		}
	}
	if eventTypesB1(f) != "model_profile" {
		t.Fatalf("rollback-only event = %q", eventTypesB1(f))
	}
}
