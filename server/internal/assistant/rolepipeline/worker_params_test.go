package rolepipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestStageCarriesTaskContext(t *testing.T) {
	writable := assistantwire.ResolvedLaunchWire{Capability: "full"}
	cases := []struct {
		name         string
		stage        assistantwire.RolePipelineStage
		resolved     assistantwire.ResolvedLaunchWire
		readonlyRole bool
		want         bool
	}{
		{"implement writable", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageImplement}, writable, false, true},
		{"design writable", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageDesign}, writable, false, true},
		{"custom writable", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageCustom}, writable, false, true},
		{"investigate readonly", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageInvestigate, ReadOnly: true}, writable, false, false},
		{"review kind", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageReview}, writable, false, false},
		{"verify kind", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageVerify}, writable, false, false},
		{"verdict contract", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageCustom, Contract: assistantwire.RolePipelineStageContract{Verdict: true}}, writable, false, false},
		{"parallel seats", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageCustom, ParallelRoles: []assistantwire.CollaborationRoleSlug{"@review"}}, writable, false, false},
		{"readonly capability", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageImplement}, assistantwire.ResolvedLaunchWire{Capability: "readonly"}, false, false},
		{"readonly role", assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageImplement}, writable, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StageCarriesTaskContext(tc.stage, tc.resolved, tc.readonlyRole); got != tc.want {
				t.Fatalf("StageCarriesTaskContext() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWorkerPromptOrderAndAntigravityCommand(t *testing.T) {
	writableStage := assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageImplement}
	reviewStage := assistantwire.RolePipelineStage{Kind: assistantwire.RoleStageReview, ReadOnly: true}
	agy := assistantwire.ResolvedLaunchWire{Agent: agentprompt.Antigravity, Runtime: agentprompt.Antigravity, Capability: "full"}

	var bgCalls int
	got := WorkerPrompt("/goal run checks\nstage body", writableStage, agy, false,
		func(agent, p string) string { return agentprompt.WithContext(agent, p, "ROLE_INSTR") },
		func(string) string { bgCalls++; return "TASK_BG" },
		func(p string) string {
			return agentprompt.AppendSection(p, "<persona-agent-notes>RULES</persona-agent-notes>")
		},
	)
	if bgCalls != 1 {
		t.Fatalf("background calls = %d, want 1", bgCalls)
	}
	if !strings.HasPrefix(got, "/goal run checks\n") {
		t.Fatalf("antigravity workflow command not at byte 0:\n%s", got)
	}
	roleIdx := strings.Index(got, "ROLE_INSTR")
	bgIdx := strings.Index(got, "TASK_BG")
	notesIdx := strings.Index(got, "<persona-agent-notes>")
	if roleIdx < 0 || bgIdx < 0 || notesIdx < 0 || !(roleIdx < bgIdx && bgIdx < notesIdx) {
		t.Fatalf("unexpected section order (role=%d bg=%d notes=%d):\n%s", roleIdx, bgIdx, notesIdx, got)
	}

	bgCalls = 0
	reviewGot := WorkerPrompt("review stage", reviewStage, agy, false,
		func(agent, p string) string { return agentprompt.WithContext(agent, p, "ROLE_INSTR") },
		func(string) string { bgCalls++; return "TASK_BG" },
		func(p string) string {
			return agentprompt.AppendSection(p, "<persona-agent-notes>RULES</persona-agent-notes>")
		},
	)
	if bgCalls != 0 {
		t.Fatalf("review stage called background %d times, want 0", bgCalls)
	}
	if strings.Contains(reviewGot, "TASK_BG") || !strings.Contains(reviewGot, "<persona-agent-notes>") {
		t.Fatalf("review prompt should carry notes without background:\n%s", reviewGot)
	}
}

func TestDispatchPlannedReusedReportsErrorPerTask(t *testing.T) {
	boom := errors.New("dispatch failed")
	h := &managerHostAdapter{
		DispatchFn: func(_ context.Context, id string, _ *assistantwire.RolePipeline) error {
			if id == "todo_bad" {
				return boom
			}
			return nil
		},
	}
	pipelines := map[int]*assistantwire.RolePipeline{
		0: {TodoID: "todo_ok"},
		1: {TodoID: "todo_bad"},
	}
	ids := []string{"todo_ok", "todo_bad"}
	failed := map[int]error{}
	DispatchPlannedReused(context.Background(), h, pipelines, func(i int) string { return ids[i] }, func(i int, err error) {
		failed[i] = err
	})
	if len(failed) != 1 || !errors.Is(failed[1], boom) {
		t.Fatalf("failed map = %v, want task 1 boom", failed)
	}
}
