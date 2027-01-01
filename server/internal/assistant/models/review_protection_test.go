package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyOn is Antigravity as a computer lists it: with Landlock its companion says that it can hold it to read-only.
func agyOn(landlock bool) proto.Launcher {
	return proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: landlock}
}

func reviewStageRequest(draft assistantwire.LaunchDraftInput) LaunchResolveReq {
	if draft.Machine == "" {
		draft.Machine = "box"
	}
	if draft.Workdir == "" {
		draft.Workdir = "/code"
	}
	draft.Capability = "readonly"
	draft.ReadonlyWork = true
	return LaunchResolveReq{
		Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, EntryPoint: "task_plan",
		FailClosedReadonly: true, Lang: i18n.En, Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
}

// A review runs on the Agent it is configured with using prompt instructions without hard enforce_readonly hooks.
func TestPipelineReviewKeepsItsAgent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher proto.Launcher
	}{
		{"agy with Landlock", agyOn(true)},
		{"agy without Landlock", agyOn(false)},
		{"agy as a shell launcher", proto.Launcher{Name: "agy-shell", Agent: "agy", Source: "zshrc"}},
		{"codex", proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"}},
		{"codex with options against it", proto.Launcher{Name: "codex-open", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true}},
		{"claude", proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var extra []proto.Launcher
			if tc.launcher.Name != "codex" && tc.launcher.Name != "claude" {
				extra = append(extra, tc.launcher)
			}
			c, h := newRoleLaunchComponent(t, extra...)
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered, Readonly: true,
				Candidates: []TierCandidate{{Launcher: tc.launcher.Name}, {Launcher: "claude"}, {Launcher: "codex"}}}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"review": tier})
			req := reviewStageRequest(assistantwire.LaunchDraftInput{Preset: "@review"})
			req.Draft.ReadonlyElsewhere, req.Draft.PipelineReview = false, true
			wire, _, err := c.ResolveTaskPlacement(t.Context(), req)
			if err != nil || wire.LegacyLauncher != tc.launcher.Name || wire.Runtime != tc.launcher.Agent || wire.Capability != "readonly" || wire.ReadonlyFallback != nil || !wire.PipelineReview {
				t.Fatalf("launch = %+v, %v", wire, err)
			}
			params := map[string]any{}
			c.ApplyResolvedToParams(t.Context(), wire, params)
			if params["enforce_readonly"] != nil || wire.EnforcesReadonly() || !wire.PromptOnlyReadonly() || wire.ReadonlyMode != assistantwire.ReadonlyModeInstructions {
				t.Fatalf("enforce_readonly = %v, readonly_mode = %q; want prompt-only instructions", params["enforce_readonly"], wire.ReadonlyMode)
			}

			// Non-pipeline-review read-only launches also run on the configured Agent without hard enforcement refusal.
			tier.Candidates = tier.Candidates[:1]
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"review": tier})
			req.Draft.PipelineReview = false
			wire, _, err = c.ResolveTaskPlacement(t.Context(), req)
			if err != nil || wire.LegacyLauncher != tc.launcher.Name || wire.EnforcesReadonly() || !wire.PromptOnlyReadonly() {
				t.Fatalf("non-pipeline read-only: %+v, %v", wire, err)
			}
		})
	}
}

// The check before a plan starts accepts configured review Agents without requiring hard read-only enforcement.
func TestPipelineReviewPreflightKeepsItsAgent(t *testing.T) {
	c, h := newRoleLaunchComponent(t, agyOn(false))
	putRoleLaunchProfile(t, h, map[string]ModelTier{"review": {Launcher: "agy", Readonly: true}, "qa": {Launcher: "agy", Readonly: true}, "dev": {Launcher: "claude"}})
	dev := assistantwire.RolePipelineStage{ID: "stage-1", Role: "@dev", Kind: assistantwire.RolePipelineStageKindImplement}
	one := assistantwire.RolePipelineStage{ID: "stage-2", Role: "@review", Kind: assistantwire.RolePipelineStageKindReview, ReadOnly: true}
	two := one
	two.ParallelRoles = []assistantwire.CollaborationRoleSlug{"@review", "@qa"}
	for _, review := range []assistantwire.RolePipelineStage{one, two} {
		base := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Workdir: "/code/app", PipelineReview: true}, EntryPoint: "task_plan", Lang: i18n.En}
		for _, stages := range [][]assistantwire.RolePipelineStage{{review}, {dev, review}} {
			if err := c.PipelineStageCompatibility(t.Context(), base, stages, "box", true, false); err != nil {
				t.Fatalf("%d seats: %v", len(review.ParallelRoles), err)
			}
		}
		base.Draft.PipelineReview = false
		if err := c.PipelineStageCompatibility(t.Context(), base, []assistantwire.RolePipelineStage{review}, "box", true, false); err != nil {
			t.Fatalf("%d seats without PipelineReview: %v", len(review.ParallelRoles), err)
		}
	}
	targets := pipelineStageTargets([]assistantwire.RolePipelineStage{{Role: "@review", Kind: assistantwire.RolePipelineStageKindInvestigate, ReadOnly: true}})
	if req := stageCompatibilityReq(LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{PipelineReview: true}}, targets[0], "box", i18n.En); req.Draft.PipelineReview || !req.Draft.ReadonlyElsewhere {
		t.Fatalf("an investigation is no review: %+v", req.Draft)
	}
}

// An Agent that takes over a read-only review stays on the configured Agent with prompt instructions.
func TestSuccessorOfAReviewOnInstructions(t *testing.T) {
	for _, landlock := range []bool{false, true} {
		c, h := newRoleLaunchComponent(t, agyOn(landlock))
		putRoleLaunchProfile(t, h, map[string]ModelTier{"review": {Launcher: "agy", Readonly: true}})
		m := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
		last := proto.Session{SessionID: "s1", Launcher: "agy", Agent: "agy", Cwd: "/code", PermissionMode: proto.ModeDefault}
		prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "t1", Runtime: "agy", LegacyLauncher: "agy", Preset: "review", Capability: "readonly", ReadonlyMode: assistantwire.ReadonlyModeInstructions}
		var fit StartAgent
		got, _, err := c.ResolveTaskSuccessor(t.Context(), m, last, "t1", "", &prev, "", "", &fit)
		if err != nil || got.Runtime != "agy" || got.Capability != "readonly" || got.FollowReadonlyMode(prev, "").EnforcesReadonly() {
			t.Fatalf("Landlock %t: %+v, %v", landlock, got, err)
		}
		prev.ReadonlyMode = "sandbox"
		if got, _, err := c.ResolveTaskSuccessor(t.Context(), m, last, "t1", "", &prev, "", "", &fit); err != nil || got.EnforcesReadonly() {
			t.Fatalf("Landlock %t: legacy sandbox record: %+v, %v", landlock, got, err)
		}
	}
}
