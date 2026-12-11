//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReviewHasLandingEvidence(t *testing.T) {
	checks := []ReviewCheck{{Criterion: "c", Met: true}}
	if reviewHasLandingEvidence(Todo{}, "", nil, checks) {
		t.Fatal("empty delivery must have no landing evidence")
	}
	if !reviewHasLandingEvidence(Todo{PRURL: "https://github.com/o/r/pull/7"}, "", nil, checks) {
		t.Fatal("task PRURL must count")
	}
	if !reviewHasLandingEvidence(Todo{}, "https://github.com/o/r/pull/8", nil, checks) {
		t.Fatal("review link PR must count")
	}
	withArtifact := []ReviewCheck{{Criterion: "c", Met: true, Artifacts: []assistantwire.CriterionArtifact{{
		Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/o/r/pull/9",
	}}}}
	if !reviewHasLandingEvidence(Todo{}, "", nil, withArtifact) {
		t.Fatal("pr criterion artifact must count")
	}
	deployArtifact := []ReviewCheck{{Criterion: "c", Met: true, Artifacts: []assistantwire.CriterionArtifact{{
		Kind: assistantwire.CriterionArtifactKindDeploy, Build: "b-1",
	}}}}
	if !reviewHasLandingEvidence(Todo{}, "", nil, deployArtifact) {
		t.Fatal("deploy criterion artifact must count")
	}
}

func TestCloseoutWeakArtifact(t *testing.T) {
	report := gapReport("Artifact", "commit abc1234")
	if weak, phrase := closeoutWeakArtifact(report); !weak {
		t.Fatalf("commit artifact must be weak, phrase=%q", phrase)
	}
	prReport := "The PR is merged.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: yes\n- Deployed: n/a\n- Artifact: pr https://github.com/o/r/pull/1\n\n---" // i18n-ignore: fixture report
	if weak, _ := closeoutWeakArtifact(prReport); weak {
		t.Fatal("merged PR artifact must not be weak")
	}
}

// setBriefGoal mutates the task's existing committed brief in place, the same
// way scope/goal edits reach it in tests (putTaskBrief cannot relink a todo
// that already has a brief).
func setBriefGoal(t *testing.T, s *Service, todoID, goal string) {
	t.Helper()
	s.tbriefs.mu.Lock()
	defer s.tbriefs.mu.Unlock()
	tb := s.tbriefs.briefs[s.tbriefs.links[todoID].Brief]
	if tb == nil {
		t.Fatal("task has no brief")
	}
	tb.rec.Goal = goal
}

func landingBoolPtr(v bool) *bool { return &v }

func TestAcceptLandingGuardsOffByDefault(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
	// No setSettings: all pointers nil => guards off.
	setBriefGoal(t, s, todo.ID, "Get the fix merged upstream")
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "done", "checks": metChecks(),
	}))
	if err != nil {
		t.Fatalf("guards off must preserve historical acceptance: %v", err)
	}
}

func TestAcceptGoalLandingGuardRefusesWithoutPR(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "Implemented locally, committed on the feature branch.")
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "可合入上游")
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "committed locally", "checks": metChecks(),
	}))
	if err == nil || !strings.Contains(err.Error(), "goal landing not evidenced") {
		t.Fatalf("G1 must refuse goal-demands-merge without PR: %v", err)
	}
	if todoNow(s, todo.ID).DoneAt != nil {
		t.Fatal("refusal must not close the task")
	}
}

func TestAcceptGoalLandingGuardPassesWithFollowUp(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "Implemented locally.")
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "可合入上游")
	next := createRequestAndPiece(t, s, "conv1", "Push branch and open PR", "", todo.ID, nil)
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "local work done", "checks": metChecks(),
		"deferred_scope": "Push branch and open PR", "follow_up_todo_id": next.ID,
	}))
	if err != nil {
		t.Fatalf("G1 must pass with linked follow-up: %v", err)
	}
}

func TestAcceptUnlandedFollowupGuardRefusesLocalCommit(t *testing.T) {
	reply := "Done. " + gapReport("Artifact", "commit a1b2c3d on feature branch")
	s, _, todo := acceptanceGapTask(t, reply)
	setSettings(t, s, func(v *Settings) { v.AcceptUnlandedFollowupRequired = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "修复登录 bug 并提交代码")
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "已在本地提交", "checks": metChecks(),
	}))
	if err == nil || !strings.Contains(err.Error(), "unlanded delivery needs a follow-up") {
		t.Fatalf("G2 must refuse local-only delivery without follow-up: %v", err)
	}
}

func TestAcceptUnlandedFollowupGuardPassesWithFollowUp(t *testing.T) {
	reply := "Done. " + gapReport("Artifact", "commit a1b2c3d on feature branch")
	s, _, todo := acceptanceGapTask(t, reply)
	setSettings(t, s, func(v *Settings) { v.AcceptUnlandedFollowupRequired = landingBoolPtr(true) })
	setBriefGoal(t, s, todo.ID, "修复登录 bug")
	next := createRequestAndPiece(t, s, "conv1", "Push and open PR", "", todo.ID, nil)
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "local commit", "checks": metChecks(),
		"deferred_scope": "Push and open PR", "follow_up_todo_id": next.ID,
	}))
	if err != nil {
		t.Fatalf("G2 must pass with linked follow-up: %v", err)
	}
}

func TestAcceptStructuredHandoffGuard(t *testing.T) {
	t.Run("off keeps chat handoff accepted", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The work is done.")
		_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "PR、Issue、CI 由主对话收口", "checks": metChecks(),
		}))
		if err != nil {
			t.Fatalf("G3 off must preserve behavior: %v", err)
		}
	})
	t.Run("on refuses chat-only handoff", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The work is done.")
		setSettings(t, s, func(v *Settings) { v.HandoffRequiresStructure = landingBoolPtr(true) })
		_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "PR、Issue、CI 由主对话收口", "checks": metChecks(),
		}))
		if err == nil || !strings.Contains(err.Error(), "cross-conversation handoff is only a chat statement") {
			t.Fatalf("G3 must refuse chat-only handoff: %v", err)
		}
		if todoNow(s, todo.ID).DoneAt != nil {
			t.Fatal("refusal must not close the task")
		}
	})
	t.Run("on passes with linked follow-up", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The work is done.")
		setSettings(t, s, func(v *Settings) { v.HandoffRequiresStructure = landingBoolPtr(true) })
		next := createRequestAndPiece(t, s, "conv1", "Close PR and CI in main", "", todo.ID, nil)
		_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "PR 由主对话收口", "checks": metChecks(),
			"deferred_scope": "Close PR and CI in main", "follow_up_todo_id": next.ID,
		}))
		if err != nil {
			t.Fatalf("G3 must pass with structured follow-up: %v", err)
		}
	})
}
