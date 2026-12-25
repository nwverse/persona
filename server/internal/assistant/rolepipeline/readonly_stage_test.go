package rolepipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// reviewStartHost is at a review whose Agent is about to be chosen; receipts are applied for real.
type reviewStartHost struct {
	*handoffTestHost
	resolved assistantwire.ResolvedLaunchWire
	refusal  error
	drafts   []assistantwire.LaunchDraftInput
}

func (h *reviewStartHost) Agent(string) (machine, session, agent, cwd string, ok bool) {
	return "box", "s_dev", "agy", "/code", true
}
func (h *reviewStartHost) ResolvedLaunchFor(string, string) (assistantwire.ResolvedLaunchWire, bool) {
	return assistantwire.ResolvedLaunchWire{}, false
}
func (h *reviewStartHost) ObservedMode(string, string) string { return "" }
func (h *reviewStartHost) ResolveLaunch(_ context.Context, _ string, d assistantwire.LaunchDraftInput, _ any) (assistantwire.ResolvedLaunchWire, any, error) {
	h.drafts = append(h.drafts, d)
	return h.resolved, nil, h.refusal
}
func (h *reviewStartHost) ApplyReceipt(_ context.Context, _ string, in assistantwire.RolePipelineReceipt, _ int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := Decide(h.pipeline, in, now)
	return Clone(h.pipeline), d, err
}

func atReview(t *testing.T) *reviewStartHost {
	p := testPipeline(t, 2)
	p.State, p.Current = assistantwire.RolePipelineRunning, 2
	p.Stages[2].ReadOnly = true
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "box", SessionID: "s_dev", Agent: "agy", Cwd: "/code", At: time.Now()}}
	return &reviewStartHost{handoffTestHost: newHandoffTestHost(p)}
}

func reason(p *assistantwire.RolePipeline) string {
	return SummaryWithFacts(p, nil, time.Now(), TaskFacts{Lang: "en"}).HumanReason
}

// The stage's record and what the owner reads say which Agent reviews, and which one it stands in for.
func TestReviewOnAnotherAgentSaysSo(t *testing.T) {
	h := atReview(t)
	h.resolved = assistantwire.ResolvedLaunchWire{Machine: "box", Workdir: "/code", Runtime: "claude", LegacyLauncher: "claude", Capability: "readonly",
		ReadonlyFallback: &assistantwire.ReadonlyFallbackWire{Preferred: "Antigravity", Actual: "Claude Code", Reason: assistantwire.ReadonlyFallbackOutsideRole}}
	p, _ := h.snapshot()
	p.Stages[2].Model = "the-role-s-model"
	plan, err := PlanStageDispatch(t.Context(), h, "t1", p, 2, time.Now())
	if err != nil || plan == nil || plan.Existing || !plan.Target.ReadOnly || plan.Target.InsteadOf != "Antigravity" || plan.Target.Used != "Claude Code" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	session := plan.Target
	session.SessionID = "s_review"
	if !BindStageSession(p, session, time.Now()) {
		t.Fatal("the review was not bound")
	}
	if got, _ := StageSessionFor(p, 2); got.Model != "" {
		t.Fatalf("Claude Code is recorded on the role's model %q", got.Model)
	}
	if got := reason(p); !strings.Contains(got, "with Claude Code") || !strings.Contains(got, "Antigravity cannot be held to read-only") {
		t.Fatalf("reason = %q", got)
	}
	// The role's first candidate, and its second.
	for _, own := range []*assistantwire.ReadonlyFallbackWire{nil, {Preferred: "agy-first", Actual: "claude", Reason: "enforced_readonly_unavailable"}} {
		h.resolved.ReadonlyFallback = own
		if plan, err = PlanStageDispatch(t.Context(), h, "t1", p, 2, time.Now()); err != nil || plan.Target.InsteadOf != "" || plan.Target.Used != "" {
			t.Fatalf("the role's own Agent stands in for nobody: %+v, %v", plan, err)
		}
	}
}

// Reviews that run side by side are there to differ, so a seat whose Agent cannot be held to read-only fails as before.
func TestOnlyAStageOfItsOwnRunsElsewhere(t *testing.T) {
	h := atReview(t)
	h.refusal = &rpc.Error{Code: "readonly_unsupported"}
	p, _ := h.snapshot()
	if _, err := PlanStageDispatch(t.Context(), h, "t1", p, 2, time.Now()); err == nil || len(h.drafts) != 1 || !h.drafts[0].ReadonlyElsewhere {
		t.Fatalf("a review: %+v, %v", h.drafts, err)
	}
	p.Stages[2].ReadOnly = false
	if draft, _, _ := HandoffDraft(p, p.Stages[2], assistantwire.RolePipelineStageSession{}, "", "", h.ResolvedLaunchFor); draft.ReadonlyElsewhere {
		t.Fatal("work that writes")
	}
	side := parallelPipeline(t, 2, "@review", "@qa")
	side.State, side.Current = assistantwire.RolePipelineRunning, 1
	reserveParallelStage(side, 1, time.Now())
	for i := range side.Stages[1].VerifySeats {
		side.Stages[1].VerifySeats[i].MachineID = "box"
	}
	h = &reviewStartHost{handoffTestHost: newHandoffTestHost(side), refusal: h.refusal}
	seat := side.Stages[1]
	seat.Role, seat.ReadOnly = "@qa", true
	_, err := StartSeatWorker(t.Context(), h, "t1", side, seat, assistantwire.RolePipelineStageSession{MachineID: "box", Cwd: "/code"}, "head")
	if err == nil || len(h.drafts) != 1 || !h.drafts[0].ReadonlyWork || h.drafts[0].ReadonlyElsewhere {
		t.Fatalf("a seat: %+v, %v", h.drafts, err)
	}
}

// A review that nothing on the computer can run read-only is blocked with that said, not as a decision to make. What an
// Agent reports as blocked, or any other failure to start, reads as before.
func TestReviewWithoutAReadonlyAgentSaysSo(t *testing.T) {
	refused := &rpc.Error{Code: "readonly_unsupported", Message: "Antigravity cannot enforce read-only access on box."}
	none := &assistantwire.NoReadonlyAgentError{Refusal: refused}
	for _, tc := range []struct {
		name, want string
		stop       func(h *reviewStartHost, p *assistantwire.RolePipeline) error
	}{
		{"no Agent can", "@review needs an Agent that can be held to read-only", func(h *reviewStartHost, p *assistantwire.RolePipeline) error {
			h.refusal = none
			return HandoffStage(t.Context(), h, "t1", p, 2)
		}},
		{"the Agent chosen for it cannot", "is blocked and needs your decision", func(h *reviewStartHost, p *assistantwire.RolePipeline) error {
			h.refusal = refused
			return HandoffStage(t.Context(), h, "t1", p, 2)
		}},
		{"another failure", "is blocked and needs your decision", func(h *reviewStartHost, p *assistantwire.RolePipeline) error {
			h.refusal = errors.New("the computer is offline")
			return HandoffStage(t.Context(), h, "t1", p, 2)
		}},
		{"the reviewer reports it", "is blocked and needs your decision", func(h *reviewStartHost, _ *assistantwire.RolePipeline) error {
			_, _, err := h.ApplyReceipt(t.Context(), "t1", assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptBlocked, Summary: refused.Message}, 0, time.Now())
			return errors.Join(err, errors.New("reported"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := atReview(t)
			p, _ := h.snapshot()
			if err := tc.stop(h, p); err == nil {
				t.Fatal("the stage went on")
			}
			p, _ = h.snapshot()
			if p.State != assistantwire.RolePipelineNeedsUser || h.startCalls != 0 {
				t.Fatalf("state %s, %d started", p.State, h.startCalls)
			}
			if got := reason(p); !strings.Contains(got, tc.want) || p.Attempts[len(p.Attempts)-1].Reason != "blocked" {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
			// Blocked again without an attempt of its own: a start that nothing answered.
			later := Clone(p)
			later.BlockedAt = later.BlockedAt.Add(time.Minute)
			if got := reason(later); !strings.Contains(got, "is blocked and needs your decision") {
				t.Fatalf("the reason outlived its attempt: %q", got)
			}
			if _, err := PrepareResume(p, time.Now()); err != nil {
				t.Fatalf("it cannot be tried again: %v", err)
			}
		})
	}
}
