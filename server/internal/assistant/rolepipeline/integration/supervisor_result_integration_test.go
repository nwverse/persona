package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The supervisor settles a review that no Agent could start through its own task_review, and nobody else can.
func TestTaskReviewStageSettlesAReviewThatDidNotStart(t *testing.T) {
	now := time.Now().UTC()
	svc, _, st := newReviewService(t, &roleTestHub{})
	id := createReviewTodo(t, svc, "Review on a computer without a read-only Agent")
	p := runningReadOnlyReviewPipeline(t, id, now)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "server", SessionID: "s-dev", Cwd: "/code/app", At: now}}
	p.Attempts = append(p.Attempts, assistantwire.RolePipelineAttempt{StageIndex: 2, Role: "@review", Kind: assistantwire.RoleReceiptBlocked, Round: 1,
		Reason: "blocked", NotStarted: assistantwire.RolePipelineNoReadonlyAgent, At: now})
	st.seedPipeline(t, id, p)
	before := st.pipelineRaw(id)
	head := strings.Repeat("a", 40)
	stage := map[string]any{"stage_index": 2, "round": 1, "verdict": "pass", "reviewed": "read the diff and ran the tests", "head": head}

	args, err := json.Marshal(map[string]any{"todo_id": id, "verdict": "stage", "stage": stage})
	if err != nil {
		t.Fatal(err)
	}
	stranger := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_review", Arguments: args, MachineID: "server", SessionID: "c_stranger"})
	if !stranger.IsError || !bytes.Equal(st.pipelineRaw(id), before) {
		t.Fatalf("a conversation that does not supervise the task: %s", toolResultText(stranger))
	}
	if res := reviewTodo(t, svc, id, map[string]any{"verdict": "stage"}); !res.IsError || !bytes.Equal(st.pipelineRaw(id), before) {
		t.Fatalf("no result given: %s", toolResultText(res))
	}
	if res := reviewTodo(t, svc, id, map[string]any{"verdict": "stage", "stage": stage}); res.IsError {
		t.Fatal(toolResultText(res))
	}
	doc := st.pipelineDocument(t, id)
	last := doc.Attempts[len(doc.Attempts)-1]
	if doc.State != assistantwire.RolePipelinePendingReview || !last.Accepted || last.Supervisor == "" || last.Summary != "read the diff and ran the tests" || last.Head != head {
		t.Fatalf("state %s, recorded %+v", doc.State, last)
	}
	// The stage is settled, not the task: its own review closes it.
	if res := reviewTodo(t, svc, id, map[string]any{"verdict": "accepted", "note": "done"}); res.IsError {
		t.Fatal(toolResultText(res))
	}
	if doc = st.pipelineDocument(t, id); doc.State != assistantwire.RolePipelineCompleted {
		t.Fatalf("after the task was accepted the pipeline is %s (%s)", doc.State, doc.ClosedReason)
	}
}
