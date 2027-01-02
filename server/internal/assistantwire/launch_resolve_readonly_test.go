package assistantwire

import (
	"maps"
	"testing"

	"pgregory.net/rapid"
)

func TestResolvedLaunchReadonlyModeMatrix(t *testing.T) {
	if TaskEnforcesReadonly(true, nil) || TaskEnforcesReadonly(false, nil) {
		t.Fatal("hard read-only dispatch enforcement is retired; TaskEnforcesReadonly must be false")
	}
	for _, capability := range []string{"readonly", "workspace"} {
		for _, runtime := range []string{"claude", "codex", "agy", "pi", "paseo"} {
			for _, mode := range []string{"", "sandbox", "prompt", "unknown"} {
				t.Run(capability+"/"+runtime+"/"+mode, func(t *testing.T) {
					r := (ResolvedLaunchWire{Runtime: runtime, Capability: capability}).WithReadonlyMode(mode)
					promptOnly := capability == "readonly"
					if got := r.PromptOnlyReadonly(); got != promptOnly {
						t.Fatalf("PromptOnlyReadonly() = %v, want %v", got, promptOnly)
					}
					if r.EnforcesReadonly() {
						t.Fatalf("EnforcesReadonly() = true, want false")
					}
					if TaskEnforcesReadonly(capability == "readonly", &r) {
						t.Fatalf("TaskEnforcesReadonly() = true, want false")
					}
					for _, resumeID := range []string{"", "old-session"} {
						params := map[string]any{"enforce_readonly": true}
						if resumeID != "" {
							params["resume_session_id"] = resumeID
						}
						r.ApplyToParams(params, true)
						if _, sent := params["enforce_readonly"]; sent {
							t.Fatalf("resume %q: stale enforce_readonly was not cleared: %v", resumeID, params)
						}
					}
				})
			}
		}
	}
}

func TestFollowReadonlyMode(t *testing.T) {
	readonly := ResolvedLaunchWire{Runtime: "claude", Capability: "readonly"}
	prompt, sandbox := readonly.WithReadonlyMode("prompt"), readonly.WithReadonlyMode("sandbox")
	writable := ResolvedLaunchWire{Runtime: "claude", Capability: "full"}
	for _, tc := range []struct {
		name    string
		next    ResolvedLaunchWire
		prior   ResolvedLaunchWire
		setting string
	}{
		{name: "both on instructions", next: readonly, prior: prompt, setting: "prompt"},
		{name: "legacy sandbox prior", next: readonly, prior: sandbox, setting: "sandbox"},
		{name: "dispatched before setting", next: readonly, prior: readonly, setting: ""},
		{name: "no record of prior", next: readonly, setting: ""},
		{name: "other runtime takes over", next: ResolvedLaunchWire{Runtime: "agy", Capability: "readonly"}, prior: prompt, setting: ""},
	} {
		got := tc.next.FollowReadonlyMode(tc.prior, tc.setting)
		if !got.PromptOnlyReadonly() || got.EnforcesReadonly() {
			t.Errorf("%s: PromptOnlyReadonly=%t EnforcesReadonly=%t, want true/false", tc.name, got.PromptOnlyReadonly(), got.EnforcesReadonly())
		}
	}
	if got := writable.FollowReadonlyMode(prompt, "prompt"); got.EnforcesReadonly() || got.PromptOnlyReadonly() {
		t.Errorf("a writable continuation became read-only: %+v", got)
	}

	// Unresolved resume retains prior readonly capability metadata without sending enforce_readonly.
	unresolved := ResolvedLaunchWire{Machine: "box"}
	for _, tc := range []struct {
		name     string
		prior    ResolvedLaunchWire
		readonly bool
	}{
		{name: "prior prompt", prior: prompt, readonly: true},
		{name: "prior sandbox", prior: sandbox, readonly: true},
		{name: "prior writable", prior: writable, readonly: false},
		{name: "nothing recorded", readonly: false},
	} {
		got := unresolved.FollowReadonlyMode(tc.prior, "")
		if (got.Capability == "readonly") != tc.readonly {
			t.Errorf("%s: capability = %q, want readonly=%t", tc.name, got.Capability, tc.readonly)
		}
		params := map[string]any{"resume_session_id": "old-session", "prompt": "Go on"}
		got.ApplyToParams(params, true)
		want := map[string]any{"resume_session_id": "old-session", "prompt": "Go on"}
		if !maps.Equal(params, want) {
			t.Errorf("unresolved, %s: sent %v, want %v", tc.name, params, want)
		}
	}
}

func TestRapidReadonlyModeNeverEnforces(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		runtime := rapid.SampledFrom([]string{"", "claude", "codex", "agy", "pi", "cursor", "paseo"}).Draw(rt, "runtime")
		mode := rapid.SampledFrom([]string{"", "sandbox", "prompt", "unknown"}).Draw(rt, "mode")
		capability := rapid.SampledFrom([]string{"", "readonly", "workspace", "full", "unknown"}).Draw(rt, "capability")
		r := ResolvedLaunchWire{Runtime: runtime, Capability: capability, ReadonlyMode: mode}

		if got := r.PromptOnlyReadonly(); got != (capability == "readonly") {
			rt.Fatalf("PromptOnlyReadonly() = %v, want %v for %+v", got, capability == "readonly", r)
		}
		if r.EnforcesReadonly() || TaskEnforcesReadonly(capability == "readonly", &r) {
			rt.Fatalf("hard readonly enforcement must always be false for %+v", r)
		}
		params := map[string]any{"enforce_readonly": true}
		if capability == "readonly" {
			params["resume_session_id"] = "old-session"
		}
		r.ApplyToParams(params, true)
		if _, sent := params["enforce_readonly"]; sent {
			rt.Fatalf("enforce_readonly leaked into params for %+v: %v", r, params)
		}
	})
}
