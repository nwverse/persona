//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGoalLandingDemandRules(t *testing.T) {
	for _, tc := range []struct {
		name string
		goal string
		mode assistantwire.CompletionMode
		want bool
	}{
		{"english merge upstream", "Get the fix merged upstream", "", true},
		{"open a PR", "Open a pull request for the feature", "", true},
		{"chinese merge upstream", "把修复合入上游 main", "", true},
		{"chinese PR", "提交一个 PR 并等 CI", "", true},
		{"japanese merge", "修正をプルリクエストでマージする", "", true},
		{"deploy goal", "Deploy the service to production", "", true},
		{"chinese deploy", "上线发布到生产环境", "", true},
		{"landed mode", "anything", assistantwire.CompletionModeLanded, true},
		{"verified mode", "anything", assistantwire.CompletionModeVerified, true},
		{"draft mode goal", "Write a design draft", assistantwire.CompletionModeDraft, false},
		{"research goal", "Investigate the crash and write a report", "", false},
		{"local only goal english", "Commit locally only, do not push or open a PR", "", false},
		{"local only goal chinese", "只本地 commit，不 push、不建 PR", "", false},
		{"local only clause but positive goal", "Make it mergeable upstream; only local commit for now", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, phrase := goalLandingDemand(tc.goal, tc.mode)
			if got != tc.want {
				t.Fatalf("goalLandingDemand(%q, %q) = %v (%q), want %v", tc.goal, tc.mode, got, phrase, tc.want)
			}
		})
	}
}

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

func TestLocalOnlyAndWeakArtifactSignals(t *testing.T) {
	if sig := localOnlyDeliverySignal("", "I committed locally on a feature branch", ""); sig == "" {
		t.Fatal("english local commit must be detected")
	}
	if sig := localOnlyDeliverySignal("", "", "已在本地提交，尚未推送"); sig == "" {
		t.Fatal("chinese local commit must be detected")
	}
	report := gapReport("Artifact", "commit abc1234")
	if weak, phrase := closeoutWeakArtifact(report); !weak {
		t.Fatalf("commit artifact must be weak, phrase=%q", phrase)
	}
	prReport := "The PR is merged.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: yes\n- Deployed: n/a\n- Artifact: pr https://github.com/o/r/pull/1\n\n---" // i18n-ignore: fixture report
	if weak, _ := closeoutWeakArtifact(prReport); weak {
		t.Fatal("merged PR artifact must not be weak")
	}
}

func TestUnlandedProposalSignalResearchExempt(t *testing.T) {
	// A pure research goal whose deliverable is the report is not code work.
	if ok, _ := unlandedProposalSignal("调研崩溃原因并写报告", "here is the proposal report", "", "", false); ok {
		t.Fatal("research-only report must be exempt from G2")
	}
	// A code goal with proposal wording is in scope.
	if ok, _ := unlandedProposalSignal("修复登录 bug 并实现重试", "draft proposal only", "", "", false); !ok {
		t.Fatal("code goal with proposal delivery must be flagged")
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

func TestAcceptLandingGuardsOffByDefault(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
	// No setSettings: both pointers nil => guards off.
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
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = boolPtr(true) })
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
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = boolPtr(true) })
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
	setSettings(t, s, func(v *Settings) { v.AcceptUnlandedFollowupRequired = boolPtr(true) })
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
	setSettings(t, s, func(v *Settings) { v.AcceptUnlandedFollowupRequired = boolPtr(true) })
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

func TestCrossConversationHandoffPattern(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"incident chinese", "PR、Issue、CI 由主对话收口", true},
		{"chinese handoff sentence", "剩余的合并和发布交给主对话跟进", true},
		{"chinese to other chat", "我把收尾转给另一个对话处理", true},
		{"english handoff", "The PR and CI will be handled by the main conversation", true},
		{"english handed off", "PR merge and release are handed off to another conversation", true},
		{"japanese", "PR と CI はメイン会話に引き継いで対応します", true},
		{"ordinary chat mention", "我在主对话里看到了这个需求", false},
		{"no handoff verb", "PR is open and CI is green", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := crossConversationHandoffText(tc.text) != ""; got != tc.want {
				t.Fatalf("crossConversationHandoffText(%q) matched=%v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestTurnHasStructuredHandoff(t *testing.T) {
	transferOK := []proto.Item{
		{Kind: proto.KindToolUse, ToolName: "agent_transfer", ToolUseID: "c1", ToolInput: json.RawMessage(`{"supervisor":"conv-main"}`)},
		{Kind: proto.KindToolResult, ToolUseID: "c1"},
	}
	if !turnHasStructuredHandoff(transferOK) {
		t.Fatal("successful agent_transfer must count as structured handoff")
	}
	transferFailed := []proto.Item{
		{Kind: proto.KindToolUse, ToolName: "agent_transfer", ToolUseID: "c1"},
		{Kind: proto.KindToolResult, ToolUseID: "c1", IsError: true},
	}
	if turnHasStructuredHandoff(transferFailed) {
		t.Fatal("failed agent_transfer must not count")
	}
	move := []proto.Item{
		{Kind: proto.KindToolUse, ToolName: "todo_update", ToolUseID: "c2", ToolInput: json.RawMessage(`{"transfer_supervision":true,"direction_id":""}`)},
		{Kind: proto.KindToolResult, ToolUseID: "c2"},
	}
	if !turnHasStructuredHandoff(move) {
		t.Fatal("todo_update transfer_supervision must count")
	}
	handoffSend := []proto.Item{
		{Kind: proto.KindToolUse, ToolName: "agent_send", ToolUseID: "c3", ToolInput: json.RawMessage(`{"handoff":{"todo_id":"t1","receiving_todo_id":"t2"}}`)},
		{Kind: proto.KindToolResult, ToolUseID: "c3"},
	}
	if !turnHasStructuredHandoff(handoffSend) {
		t.Fatal("agent_send handoff must count")
	}
	plainSend := []proto.Item{
		{Kind: proto.KindToolUse, ToolName: "agent_send", ToolUseID: "c4", ToolInput: json.RawMessage(`{"text":"hello"}`)},
		{Kind: proto.KindToolResult, ToolUseID: "c4"},
	}
	if turnHasStructuredHandoff(plainSend) {
		t.Fatal("plain agent_send must not count as handoff")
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
		setSettings(t, s, func(v *Settings) { v.HandoffRequiresStructure = boolPtr(true) })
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
		setSettings(t, s, func(v *Settings) { v.HandoffRequiresStructure = boolPtr(true) })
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

func boolPtr(v bool) *bool { return &v }
