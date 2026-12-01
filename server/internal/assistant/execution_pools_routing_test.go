package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// poolRoutingFleet is two online computers that both run Claude Code and Codex, and the shared channel gw.
func poolRoutingFleet(t *testing.T) (*Service, http.Handler) {
	t.Helper()
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.devices = []Device{
		{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1"},
		{ID: "m2", Name: "box-2", Online: true, Home: "/home/u2"},
	}
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"m1": {{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}},
		"m2": {{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}},
	}); err != nil {
		t.Fatal(err)
	}
	if code, raw := launcherCall(t, s, "PUT", "/api/v1/execution/channels/gw", testChannel); code != 200 {
		t.Fatalf("seed channel: %d %s", code, raw)
	}
	return s, s
}

func resolvePool(t *testing.T, mux http.Handler, body string) proto.ExecutionPoolResolveResult {
	t.Helper()
	code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/pools/resolve", body)
	if code != 200 {
		t.Fatalf("resolve %s = %d %s", body, code, raw)
	}
	var res proto.ExecutionPoolResolveResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// A candidate that names its launcher never starts under another one: a launcher that is gone blocks the candidate
// and the pool's next one is tried.
func TestExecutionPoolNamedLauncherIsNeverReplaced(t *testing.T) {
	needsPoolsModule(t)
	_, mux := poolRoutingFleet(t)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/gone", `{"launcher":"deleted-launcher"}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}
	res := resolvePool(t, mux, `{"pool":"gone"}`)
	if res.Verdict.Level != proto.CombinationBlocked || res.Reason != poolReasonNoReadyMachine {
		t.Fatalf("a pool whose only launcher is gone resolved to %s on %q (%s): %+v", res.Launcher, res.Machine, res.Reason, res.Verdict)
	}

	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/next", `{"candidates":[
		{"launcher":"deleted-launcher"},
		{"launcher":"gw-codex","spec":{"model":"m1"}}]}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}
	res = resolvePool(t, mux, `{"pool":"next"}`)
	if res.Machine == "" || res.Candidate != 1 || res.Launcher != "gw-codex" {
		t.Fatalf("the next candidate was not taken: candidate %d, launcher %q on %q", res.Candidate, res.Launcher, res.Machine)
	}
}

// A project route that names where its project runs holds while nothing is there.
func TestExecutionPoolProjectRouteToAnEmptyZone(t *testing.T) {
	needsPoolsModule(t)
	_, mux := poolRoutingFleet(t)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/topology", `{
		"zones": [{"id":"lab","name":"Lab","machines":[]}, {"id":"office","name":"Office","machines":["m2"]}],
		"project_routes": [{"id":"secret","name":"Secret","zone":"lab"}, {"id":"site","name":"Site","zone":"office"}]}`); code != 200 {
		t.Fatalf("save topology: %d %s", code, raw)
	}
	if res := resolvePool(t, mux, `{"pool":"coding","project":"secret"}`); res.Machine != "" || res.Reason != poolReasonNoReadyMachine {
		t.Fatalf("a project routed to an empty zone resolved to %q (%s)", res.Machine, res.Reason)
	}
	if res := resolvePool(t, mux, `{"pool":"coding","project":"site"}`); res.Machine != "m2" {
		t.Fatalf("a project routed to a zone resolved to %q, want m2", res.Machine)
	}
	if res := resolvePool(t, mux, `{"pool":"coding","project":"elsewhere"}`); res.Machine != "m1" {
		t.Fatalf("a project no route names resolved to %q, want m1", res.Machine)
	}
}

// A plan task in a pool runs on one of the pool's computers, in the mode the pool gave it.
func TestApplyTaskPoolStaysInsideThePool(t *testing.T) {
	needsPoolsModule(t)
	s, mux := poolRoutingFleet(t)
	ctx := context.Background()
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/only-m1", `{
		"member_mode":"explicit","machines":["m1"],
		"spec":{"runtime":"codex","channel":"gw","model":"m1"},"permission_mode":"plan"}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}

	outside := PlanTask{Pool: "only-m1", Machine: "box-2"}
	if err := s.applyTaskPool(ctx, &outside); err == nil {
		t.Fatalf("a task naming a computer outside its pool was placed on %q", outside.Machine)
	}

	none := ""
	inside := PlanTask{Pool: "only-m1", Machine: "box-1", MachinePolicy: machineFlexible, CallerPermission: &none}
	if err := s.applyTaskPool(ctx, &inside); err != nil {
		t.Fatal(err)
	}
	if inside.Machine != "m1" || inside.Launcher != "gw-codex" {
		t.Errorf("placed on %q with %q, want m1 with gw-codex", inside.Machine, inside.Launcher)
	}
	if inside.MachinePolicy != machineFixed {
		t.Errorf("machine_policy = %q: a detour could move the task to a computer outside its pool", inside.MachinePolicy)
	}
	if inside.Permission != proto.ModePlan || inside.CallerPermission == nil || *inside.CallerPermission != proto.ModePlan {
		t.Errorf("permission = %q, the start's own = %v: the start would not settle from the pool's mode", inside.Permission, inside.CallerPermission)
	}

	own := "acceptEdits"
	named := PlanTask{Pool: "only-m1", Permission: own, CallerPermission: &own}
	if err := s.applyTaskPool(ctx, &named); err != nil {
		t.Fatal(err)
	}
	if named.Permission != own || *named.CallerPermission != own {
		t.Errorf("a mode the task named was replaced: %q / %q", named.Permission, *named.CallerPermission)
	}
	readonly := PlanTask{Pool: "only-m1", Readonly: true, CallerPermission: &none}
	if err := s.applyTaskPool(ctx, &readonly); err != nil {
		t.Fatal(err)
	}
	if readonly.Permission != "" || *readonly.CallerPermission != "" {
		t.Errorf("a read-only task took the pool's mode: %q / %q", readonly.Permission, *readonly.CallerPermission)
	}
}

// A candidate cannot name a launcher and a runtime that launcher does not run.
func TestExecutionPoolRejectsALauncherOfAnotherRuntime(t *testing.T) {
	needsPoolsModule(t)
	_, mux := poolRoutingFleet(t)
	for body, want := range map[string]int{
		`{"launcher":"gw-codex","spec":{"runtime":"codex","channel":"gw","model":"m1"}}`:  200,
		`{"launcher":"gw-codex","spec":{"model":"m1"}}`:                                   200,
		`{"launcher":"gw-codex","spec":{"runtime":"claude","channel":"gw","model":"m1"}}`: 400,
		// The same runtime on another channel: the pool would check one account and start on the other.
		`{"launcher":"gw-codex","spec":{"runtime":"codex","channel":"native:codex"}}`: 400,
	} {
		if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/coding", body); code != want {
			t.Errorf("PUT %s = %d %s, want %d", body, code, raw, want)
		}
	}
}

// Native local-login pool candidates stay late-bound when no launcher is pinned so companion-named native launchers
// and managed launchers shadowing nativeRT both save, re-save, and resolve cleanly.
func TestExecutionPoolNativeChannelUsesLateBoundLauncher(t *testing.T) {
	needsPoolsModule(t)
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	ctx := context.Background()
	f.devices = []Device{{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1"}}
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"m1": {
			{Name: "antigravity", Agent: "agy", BuiltinCompanion: true},
			{Name: "claude-native", Agent: "claude", BuiltinCompanion: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// A managed launcher named "claude" shadows the runtime name on a gateway channel.
	if err := s.store().PutSetting(ctx, launchersManagedKey, []storedLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "claude",
			Agent:   "claude",
			BaseURL: "https://gw.example.com",
		},
	}}); err != nil {
		t.Fatal(err)
	}

	// 1. Built-in companion native launcher whose name differs from nativeRT ("antigravity" for native:agy).
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/agy-local", `{
		"name":"Agy Local",
		"kind":"node",
		"spec":{"runtime":"agy","channel":"native:agy"}
	}`); code != 200 {
		t.Fatalf("save agy-local: %d %s", code, raw)
	}
	code, raw := launcherCall(t, mux, "GET", "/api/v1/execution/pools/agy-local", "")
	if code != 200 {
		t.Fatalf("GET agy-local: %d %s", code, raw)
	}
	var agyView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &agyView); err != nil {
		t.Fatal(err)
	}
	if agyView.Launcher != "" {
		t.Fatalf("saved native pool launcher = %q, want empty (late-bound)", agyView.Launcher)
	}
	res := resolvePool(t, mux, `{"pool":"agy-local"}`)
	if res.Verdict.Level != proto.CombinationAllowed || res.Machine != "m1" || res.Launcher != "antigravity" || res.Spec.Channel != "native:agy" {
		t.Fatalf("resolve agy-local = %+v, want allowed on m1 via antigravity", res)
	}

	// 2. Shadowed managed launcher named "claude" must neither block native:claude resolution nor break re-saves.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/claude-local", `{
		"name":"Claude Local",
		"kind":"node",
		"spec":{"runtime":"claude","channel":"native:claude"}
	}`); code != 200 {
		t.Fatalf("save claude-local: %d %s", code, raw)
	}
	res = resolvePool(t, mux, `{"pool":"claude-local"}`)
	if res.Verdict.Level != proto.CombinationAllowed || res.Machine != "m1" || res.Launcher != "claude-native" || res.Spec.Channel != "native:claude" {
		t.Fatalf("resolve claude-local = %+v, want allowed on m1 via claude-native", res)
	}
	// Editing and re-saving the pool succeeds cleanly.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/claude-local", `{
		"name":"Claude Local Renamed",
		"kind":"node",
		"spec":{"runtime":"claude","channel":"native:claude"}
	}`); code != 200 {
		t.Fatalf("re-save claude-local: %d %s", code, raw)
	}

	// 3. Unreported native channel still saves cleanly and strips placeholder "default" model.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/codex-unreported", `{
		"name":"Codex Pending",
		"kind":"node",
		"spec":{"channel":"native:codex","model":"default"}
	}`); code != 200 {
		t.Fatalf("save unreported native:codex: %d %s", code, raw)
	}
	code, raw = launcherCall(t, mux, "GET", "/api/v1/execution/pools/codex-unreported", "")
	if code != 200 {
		t.Fatalf("GET codex-unreported: %d %s", code, raw)
	}
	var codexView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &codexView); err != nil {
		t.Fatal(err)
	}
	if codexView.Launcher != "" || codexView.Spec.Runtime != "codex" || codexView.Spec.Model != "" {
		t.Fatalf("saved unreported native:codex = launcher:%q spec:%+v", codexView.Launcher, codexView.Spec)
	}
}

// Native and gateway candidates normalize placeholder/listed models consistently on save, and runtime-optional
// passthrough channels with discovered models accept arbitrary custom model IDs while fixed channels reject them.
func TestExecutionPoolCandidateModelNormalizationAndPassthroughPolicy(t *testing.T) {
	needsPoolsModule(t)
	s, mux := poolRoutingFleet(t)
	ctx := context.Background()

	// Warm cached models for native:claude so decl.channels["native:claude"] carries a model list (passthrough).
	s.cacheLauncherModelRows(ctx, "m1", "claude", []proto.AgentModel{
		{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6", Efforts: []string{"low", "medium", "high"}},
	})

	// Native channel normalizes effort-suffixed listed model and strips placeholder "default".
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/native-norm", `{
		"name":"Native Norm",
		"kind":"node",
		"candidates":[
			{"spec":{"runtime":"claude","channel":"native:claude","model":"claude-sonnet-4-6-high"}},
			{"spec":{"runtime":"claude","channel":"native:claude","model":"default"}},
			{"spec":{"runtime":"claude","channel":"native:claude","model":"custom-unlisted-model"}}
		]
	}`); code != 200 {
		t.Fatalf("save native-norm: %d %s", code, raw)
	}
	code, raw := launcherCall(t, mux, "GET", "/api/v1/execution/pools/native-norm", "")
	if code != 200 {
		t.Fatalf("GET native-norm: %d %s", code, raw)
	}
	var normView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &normView); err != nil {
		t.Fatal(err)
	}
	if len(normView.Candidates) != 3 {
		t.Fatalf("candidates len = %d, want 3", len(normView.Candidates))
	}
	if normView.Candidates[0].Spec.Model != "claude-sonnet-4-6" || normView.Candidates[0].Spec.Effort != "high" {
		t.Fatalf("cand[0] = %+v, want canonical claude-sonnet-4-6 + effort high", normView.Candidates[0].Spec)
	}
	if normView.Candidates[1].Spec.Model != "" {
		t.Fatalf("cand[1] = %+v, want empty model after stripping default", normView.Candidates[1].Spec)
	}
	if normView.Candidates[2].Spec.Model != "custom-unlisted-model" {
		t.Fatalf("cand[2] = %+v, want unlisted custom model preserved on passthrough native channel", normView.Candidates[2].Spec)
	}

	// Seed a passthrough managed channel that also has recommended models.
	passthroughChannel := `{
		"display_name":"Open Gateway",
		"base_url":"https://open-gw.example.com",
		"endpoints":[{"protocol":"anthropic_messages"},{"protocol":"openai_responses"}],
		"model_policy":{"mode":"passthrough"},
		"models":[{"canonical":"m1","efforts":["low","high"]}]
	}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/open-gw", passthroughChannel); code != 200 {
		t.Fatalf("seed open-gw: %d %s", code, raw)
	}

	// Runtime-optional passthrough gateway accepts an unlisted custom model ID, strips "default", and canonicalizes listed suffix.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/gw-passthrough", `{
		"name":"Gateway Passthrough",
		"kind":"node",
		"candidates":[
			{"spec":{"channel":"open-gw","model":"custom-model-v2"}},
			{"spec":{"channel":"open-gw","model":"m1-high"}},
			{"spec":{"channel":"open-gw","model":"default"}}
		]
	}`); code != 200 {
		t.Fatalf("save gw-passthrough: %d %s", code, raw)
	}
	code, raw = launcherCall(t, mux, "GET", "/api/v1/execution/pools/gw-passthrough", "")
	if code != 200 {
		t.Fatalf("GET gw-passthrough: %d %s", code, raw)
	}
	var gwView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &gwView); err != nil {
		t.Fatal(err)
	}
	if gwView.Candidates[0].Spec.Model != "custom-model-v2" ||
		gwView.Candidates[1].Spec.Model != "m1" || gwView.Candidates[1].Spec.Effort != "high" ||
		gwView.Candidates[2].Spec.Model != "" {
		t.Fatalf("gw-passthrough candidates = %+v", gwView.Candidates)
	}

	// Fixed-policy gateway ("gw" has listed models and no passthrough policy) still rejects unlisted models on runtime-optional save.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/gw-fixed-bad", `{
		"name":"Gateway Fixed Bad",
		"kind":"node",
		"spec":{"channel":"gw","model":"not-offered-model"}
	}`); code != 400 {
		t.Fatalf("PUT fixed gateway unlisted model = %d %s, want 400", code, raw)
	}
}
