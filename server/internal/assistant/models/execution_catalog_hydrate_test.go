package models

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Moved from the root's execution_test.go: the execution catalog and validation are this component's routes.
func TestCatalogHydratesNativeModelsAndAssistantPurpose(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.devices = []assistantwire.Device{{ID: "server", Name: "Mac Studio", Online: true, Reachable: true, ClaudeVersion: "2.1.0"}}
	setSeen := func(ls []proto.Launcher) {
		s.ModelsConfigState().ZshrcMu.Lock()
		s.ModelsConfigState().Zshrc = map[string][]proto.Launcher{"server": ls}
		s.ModelsConfigState().ZshrcSync = map[string]LauncherSync{"server": {Machine: "server", Name: "Mac Studio"}}
		s.ModelsConfigState().ZshrcMu.Unlock()
	}
	setSeen([]proto.Launcher{
		{Name: "claude", Agent: "claude", Assistant: true},
		{Name: "codex", Agent: "codex", Assistant: true},
		{Name: "agy", Agent: "agy", Assistant: false},
		{Name: "omp", Agent: "omp", Assistant: false},
	})
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
		var req struct{ Name string }
		_ = json.Unmarshal(raw, &req)
		if req.Name == "codex" {
			return proto.LauncherModels{
				Agent: "codex",
				Models: []proto.AgentModel{
					{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", Default: true, Efforts: []string{"low", "medium", "high", "ultra"}, DefaultEffort: "low"},
					{ID: "gpt-6.1-terra", Name: "GPT-6.1 Terra", Efforts: []string{"low", "high"}, DefaultEffort: "high"},
				},
			}, nil
		}
		return proto.LauncherModels{
			Agent: "claude",
			Models: []proto.AgentModel{
				{ID: "claude-opus-4-6", Name: "Claude Opus 4.6", Efforts: []string{"low", "high", "max"}},
				{ID: "claude-haiku-4-5", Name: "Claude Haiku 4.5"},
			},
		}, nil
	})
	for _, launcher := range []string{"codex", "claude"} {
		if _, err := s.AskLauncherModels(ctx, "server", launcher, false); err != nil {
			t.Fatal(err)
		}
	}

	code, body := launcherCall(t, f, "GET", "/api/v1/execution/catalog?machine=server&purpose=assistant", "")
	if code != 200 {
		t.Fatalf("catalog = %d %s", code, body)
	}
	var cat proto.ExecutionCatalog
	if err := json.Unmarshal([]byte(body), &cat); err != nil {
		t.Fatal(err)
	}
	var nativeCodex *proto.ChannelSupply
	for i := range cat.Channels {
		if cat.Channels[i].Name == proto.NativeChannel("codex") {
			nativeCodex = &cat.Channels[i]
			break
		}
	}
	if nativeCodex == nil || len(nativeCodex.Models) != 2 {
		t.Fatalf("native:codex channel = %+v", nativeCodex)
	}
	if nativeCodex.Models[0].Canonical != "gpt-6.2-sol" || nativeCodex.Models[0].Name != "GPT-6.2 Sol" || nativeCodex.Models[0].DefaultEffort != "low" ||
		!slices.Equal(nativeCodex.Models[0].Efforts, []string{"low", "medium", "high", "ultra"}) {
		t.Fatalf("hydrated codex model = %+v", nativeCodex.Models[0])
	}
	if nativeCodex.ModelPolicy == nil || nativeCodex.ModelPolicy.Mode != proto.ModelPolicyPassthrough {
		t.Fatalf("native:codex policy = %+v, want passthrough", nativeCodex.ModelPolicy)
	}

	var solEfforts []string
	var agyVerdict, ompVerdict, claudeHaiku *proto.CombinationVerdict
	for i := range cat.Verdicts {
		c := &cat.Verdicts[i]
		if c.Spec.Channel == proto.NativeChannel("codex") && c.Spec.Model == "gpt-6.2-sol" && c.Recommended {
			solEfforts = append(solEfforts, c.Spec.Effort)
		}
		if c.Spec.Channel == proto.NativeChannel("claude") && c.Spec.Model == "claude-haiku-4-5" {
			claudeHaiku = c
		}
		if c.Spec.Runtime == "agy" {
			agyVerdict = c
		}
		if c.Spec.Runtime == "omp" {
			ompVerdict = c
		}
	}
	if !slices.Equal(solEfforts, []string{"low", "medium", "high", "ultra"}) {
		t.Fatalf("expanded codex efforts = %v", solEfforts)
	}
	if claudeHaiku == nil || claudeHaiku.Level != proto.CombinationAllowed || claudeHaiku.Spec.Effort != "" {
		t.Fatalf("claude haiku without efforts = %+v", claudeHaiku)
	}
	if agyVerdict == nil || agyVerdict.Level != proto.CombinationBlocked || agyVerdict.Recommended || len(agyVerdict.Reasons) == 0 || agyVerdict.Reasons[0].Code != proto.ReasonNotAssistantCapable {
		t.Fatalf("disconnected agy in assistant catalog = %+v", agyVerdict)
	}
	if len(agyVerdict.Alternatives) == 0 || !slices.ContainsFunc(agyVerdict.Alternatives, func(alt proto.ExecutionSpec) bool {
		return alt.Runtime == "codex" || alt.Runtime == "claude"
	}) {
		t.Fatalf("disconnected agy alternatives = %+v, want runnable assistant alternatives", agyVerdict.Alternatives)
	}
	if ompVerdict == nil || ompVerdict.Level != proto.CombinationBlocked || ompVerdict.Reasons[0].Code != proto.ReasonNotAssistantCapable {
		t.Fatalf("omp in assistant catalog = %+v", ompVerdict)
	}

	// Custom unlisted model on passthrough hydrated native:codex runs with notice, not blocked as model_not_offered.
	code, body = launcherCall(t, f, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"codex","channel":"native:codex","model":"custom-model"},"machine":"server","purpose":"assistant"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	var customVerdict proto.CombinationVerdict
	if err := json.Unmarshal([]byte(body), &customVerdict); err != nil {
		t.Fatal(err)
	}
	if customVerdict.Level == proto.CombinationBlocked {
		t.Fatalf("unlisted model on native:codex blocked = %+v", customVerdict)
	}

	// Disconnected agy validates as blocked with assistant alternatives when purpose=assistant, allowed otherwise.
	code, body = launcherCall(t, f, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"agy","channel":"native:agy"},"machine":"server","purpose":"assistant"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	var v proto.CombinationVerdict
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	if v.Level != proto.CombinationBlocked || len(v.Reasons) == 0 || v.Reasons[0].Code != proto.ReasonNotAssistantCapable || len(v.Alternatives) == 0 {
		t.Fatalf("validate agy assistant = %+v", v)
	}
	code, body = launcherCall(t, f, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"agy","channel":"native:agy"},"machine":"server"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Level != proto.CombinationAllowed {
		t.Fatalf("validate agy without purpose = %+v (%v)", v, err)
	}

	// When companion connects (Assistant: true), agy becomes allowed for assistant too.
	setSeen([]proto.Launcher{
		{Name: "claude", Agent: "claude", Assistant: true},
		{Name: "codex", Agent: "codex", Assistant: true},
		{Name: "agy", Agent: "agy", Assistant: true},
	})
	code, body = launcherCall(t, f, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"agy","channel":"native:agy"},"machine":"server","purpose":"assistant"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Level != proto.CombinationAllowed {
		t.Fatalf("connected agy assistant = %+v (%v)", v, err)
	}
}
