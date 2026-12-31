package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyOn is Antigravity as a computer lists it: with Landlock its companion says that it can hold it to read-only.
func agyOn(landlock bool) proto.Launcher {
	return proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: landlock}
}

// A review runs on the Agent it is configured with, whatever the computer can enforce and whoever else could: held to
// read-only where it can be, else on its instructions, and the launch says which. Without that leave it is refused.
func TestPipelineReviewKeepsItsAgent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher proto.Launcher
		held     bool
	}{
		{"agy with Landlock", agyOn(true), true},
		{"agy without Landlock", agyOn(false), false},
		{"agy as a shell launcher", proto.Launcher{Name: "agy-shell", Agent: "agy", Source: "zshrc"}, false},
		{"codex", proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"}, true},
		{"codex with options against it", proto.Launcher{Name: "codex-open", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true}, false},
		{"claude", proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc"}, true},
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
			req := readonlyStageRequest(assistantwire.LaunchDraftInput{Preset: "@review"})
			req.Draft.ReadonlyElsewhere, req.Draft.PipelineReview = false, true
			wire, _, err := c.ResolveTaskPlacement(t.Context(), req)
			if err != nil || wire.LegacyLauncher != tc.launcher.Name || wire.Runtime != tc.launcher.Agent || wire.Capability != "readonly" || wire.ReadonlyFallback != nil || !wire.PipelineReview {
				t.Fatalf("launch = %+v, %v", wire, err)
			}
			params := map[string]any{}
			c.ApplyResolvedToParams(t.Context(), wire, params)
			if (params["enforce_readonly"] == true) != tc.held || wire.EnforcesReadonly() != tc.held || wire.PromptOnlyReadonly() == tc.held {
				t.Fatalf("held = %v, want %t; readonly_mode %q", params["enforce_readonly"], tc.held, wire.ReadonlyMode)
			}

			// The same request of a visitor, of the inbox or of a task that is itself read-only.
			tier.Candidates = tier.Candidates[:1]
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"review": tier})
			req.Draft.PipelineReview = false
			wire, _, err = c.ResolveTaskPlacement(t.Context(), req)
			if tc.held && (err != nil || !wire.EnforcesReadonly()) || !tc.held && !refusedReadonly(err) {
				t.Fatalf("with the hard guard: %+v, %v", wire, err)
			}
		})
	}
}

// The check before a plan starts gives the same answer: alone, side by side, and only for reviews.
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
		if err := c.PipelineStageCompatibility(t.Context(), base, []assistantwire.RolePipelineStage{review}, "box", true, false); !IsReadonlyRefusal(err) {
			t.Fatalf("%d seats with the hard guard: %v", len(review.ParallelRoles), err)
		}
	}
	targets := pipelineStageTargets([]assistantwire.RolePipelineStage{{Role: "@review", Kind: assistantwire.RolePipelineStageKindInvestigate, ReadOnly: true}})
	if req := stageCompatibilityReq(LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{PipelineReview: true}}, targets[0], "box", i18n.En); req.Draft.PipelineReview || !req.Draft.ReadonlyElsewhere {
		t.Fatalf("an investigation is no review: %+v", req.Draft)
	}
}

// An Agent that takes over a review which ran on instructions goes on the same way, or held where that works by now.
func TestSuccessorOfAReviewOnInstructions(t *testing.T) {
	for _, landlock := range []bool{false, true} {
		c, h := newRoleLaunchComponent(t, agyOn(landlock))
		putRoleLaunchProfile(t, h, map[string]ModelTier{"review": {Launcher: "agy", Readonly: true}})
		m := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
		last := proto.Session{SessionID: "s1", Launcher: "agy", Agent: "agy", Cwd: "/code", PermissionMode: proto.ModeDefault}
		prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "t1", Runtime: "agy", LegacyLauncher: "agy", Preset: "review", Capability: "readonly", ReadonlyMode: assistantwire.ReadonlyModeInstructions}
		var fit StartAgent
		got, _, err := c.ResolveTaskSuccessor(t.Context(), m, last, "t1", "", &prev, "", "", &fit)
		if err != nil || got.Runtime != "agy" || got.Capability != "readonly" || got.FollowReadonlyMode(prev, "sandbox").EnforcesReadonly() != landlock {
			t.Fatalf("Landlock %t: %+v, %v", landlock, got, err)
		}
		prev.ReadonlyMode = "sandbox"
		if _, _, err := c.ResolveTaskSuccessor(t.Context(), m, last, "t1", "", &prev, "", "", &fit); (err == nil) != landlock {
			t.Fatalf("Landlock %t: work that was held: %v", landlock, err)
		}
	}
}
