package integration_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func (e *readingEnv) waitStageSession(t *testing.T, seq int) string {
	t.Helper()
	e.hub.waitStarts(t, seq)
	id := fmt.Sprintf("notes-sess-%d", seq)
	e.until(t, "stage session "+id+" recorded", func() bool {
		return e.st.recordedStage(t, id)
	})
	waitLinkedSession(t, e.svc, e.hub, id)
	return id
}

func (e *readingEnv) assertStartCount(t *testing.T, want int) {
	t.Helper()
	e.hub.waitStarts(t, want)
	if got := e.hub.startCount(); got != want {
		t.Fatalf("started %d agents, want %d", got, want)
	}
}

func (e *readingEnv) waitNoExtraStart(t *testing.T, want int) {
	t.Helper()
	e.hub.waitStarts(t, want)
	e.until(t, "pipeline delivery settled", func() bool {
		return e.pipelineDoc(t).Delivery == nil
	})
	if got := e.hub.startCount(); got != want {
		t.Fatalf("started %d agents, want %d", got, want)
	}
}

func (e *readingEnv) pipelineDoc(t *testing.T) assistantwire.RolePipeline {
	t.Helper()
	code, body := e.request(t, http.MethodGet, "/api/v1/todos/"+e.todoID(t)+"/pipeline", "")
	if code != http.StatusOK {
		t.Fatalf("GET pipeline: %d %s", code, body)
	}
	var wrap struct {
		Pipeline assistantwire.RolePipeline `json:"pipeline"`
	}
	if err := json.Unmarshal([]byte(body), &wrap); err != nil {
		t.Fatalf("decode pipeline: %v (%s)", err, body)
	}
	return wrap.Pipeline
}

// Single-stage and two-stage review pipelines on an existing to-do must start only the stage reviewers, never the plan's
// own Agent, while keeping untrusted read-only starts in plan mode and trusted starts in their normal mode.
func TestReusedTodoReviewOnlyPipelinesStartOnlyReviewers(t *testing.T) {
	sources := []struct {
		from     readingSource
		wantMode string
	}{
		{readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn}, proto.ModeBypass},
		{readingSource{name: "to-do of an inbox item", conv: "conv1", todo: &db.TodoRow{Origin: "conv1", InboxItem: "ib_1"}, turn: ownerTurn}, proto.ModePlan},
		{readingSource{name: outsideTurn, conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: autonomy.WithExternalDataTurnContext}, proto.ModePlan},
	}

	t.Run("single-stage review", func(t *testing.T) {
		for _, tc := range sources {
			t.Run(tc.from.name, func(t *testing.T) {
				e := newReadingEnv(t, tc.from, "claude")
				task := stagesTask(review("look"))
				task["launcher"] = "omp" // plan's own launcher must never start
				said := e.plan(t, task)
				if !strings.Contains(said, "without asking") {
					t.Fatalf("expected automatic start, got: %s", said)
				}
				stage0 := e.stageAgent(t, 1)
				e.waitNoExtraStart(t, 1)
				start := e.hub.startAt(0)
				if start["launcher"] != "claude" {
					t.Fatalf("stage 0 launcher = %v, want claude", start["launcher"])
				}
				if start["permission_mode"] != tc.wantMode {
					t.Fatalf("stage 0 permission_mode = %v, want %s", start["permission_mode"], tc.wantMode)
				}
				e.reports(t, stage0, maps.Clone(passed))
				e.until(t, "pipeline reaches pending_review", func() bool {
					return e.pipelineDoc(t).State == assistantwire.RolePipelinePendingReview
				})
				e.waitNoExtraStart(t, 1)
			})
		}
	})

	t.Run("two-stage review with hub restart between stages", func(t *testing.T) {
		for _, tc := range sources {
			t.Run(tc.from.name, func(t *testing.T) {
				e := newReadingEnv(t, tc.from, "claude")
				said := e.plan(t, stagesTask(review("look"), review("check")))
				if !strings.Contains(said, "without asking") {
					t.Fatalf("expected automatic start, got: %s", said)
				}
				stage0 := e.stageAgent(t, 1)
				e.waitNoExtraStart(t, 1)
				if mode := e.hub.startAt(0)["permission_mode"]; mode != tc.wantMode {
					t.Fatalf("stage 0 permission_mode = %v, want %s", mode, tc.wantMode)
				}
				e.restart()
				e.request(t, http.MethodGet, "/api/v1/todos", "") // load persisted to-dos on the restarted service
				e.ok(t, "/api/v1/tasks/"+e.todoID(t)+"/pipeline/receipt", fmt.Sprintf(`{"receipt":{"stage_index":0,"kind":"done","head":%q,"verdict":"pass","artifact_ref":"review.md","summary":"Looked."}}`, strings.Repeat("a", 40)))
				stage1 := e.waitStageSession(t, 2)
				if stage1 == stage0 {
					t.Fatalf("expected distinct stage 1 session, got %s", stage1)
				}
				e.waitNoExtraStart(t, 2)
				if mode := e.hub.startAt(1)["permission_mode"]; mode != tc.wantMode {
					t.Fatalf("stage 1 permission_mode = %v, want %s", mode, tc.wantMode)
				}
			})
		}
	})
}

// Parallel two-seat review pipelines on an existing to-do must not launch an extra plan Agent before stage 0: both a
// pure read-only commit-bearing stage followed by parallel review seats and a write-then-parallel-review pipeline start
// exactly one stage-0 Agent and then two parallel review seats.
func TestReusedTodoParallelReviewStartsNoExtraPlanAgent(t *testing.T) {
	commitRead := map[string]any{
		"role": "@look", "kind": "investigate", "prompt": "Identify commit to verify.",
		"contract": map[string]any{"commit": true},
	}
	cases := []struct {
		name     string
		from     readingSource
		stages   []map[string]any
		auto     bool
		wantMode string
		report0  map[string]any
	}{
		{
			name:     "readonly_commit_then_parallel_review/owner_todo",
			from:     readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn},
			stages:   []map[string]any{commitRead, review("look", "@look", "@check")},
			auto:     true,
			wantMode: proto.ModeBypass,
			report0:  map[string]any{"text": "Found commit.", "head": strings.Repeat("a", 40), "findings": []string{}},
		},
		{
			name:     "readonly_commit_then_parallel_review/inbox_todo",
			from:     readingSource{name: "to-do of an inbox item", conv: "conv1", todo: &db.TodoRow{Origin: "conv1", InboxItem: "ib_1"}, turn: ownerTurn},
			stages:   []map[string]any{commitRead, review("look", "@look", "@check")},
			auto:     true,
			wantMode: proto.ModePlan,
			report0:  map[string]any{"text": "Found commit.", "head": strings.Repeat("a", 40), "findings": []string{}},
		},
		{
			name:     "write_then_parallel_review/owner_todo",
			from:     readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn},
			stages:   []map[string]any{implement, review("look", "@look", "@check")},
			auto:     false,
			wantMode: proto.ModeDefault, // owner-approved card caps review mode to default (TaskReadonlyMode)
			report0:  maps.Clone(implemented),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newReadingEnv(t, tc.from, "claude")
			said := e.plan(t, stagesTask(tc.stages...))
			if tc.auto {
				if !strings.Contains(said, "without asking") {
					t.Fatalf("expected automatic start, got: %s", said)
				}
			} else {
				e.startPlan(t, said)
			}
			stage0 := e.stageAgent(t, 1)
			e.waitNoExtraStart(t, 1)
			e.reports(t, stage0, tc.report0)
			e.until(t, "both parallel review seats bound", func() bool {
				p := e.pipelineDoc(t)
				seats := p.Stages[1].VerifySeats
				return len(seats) == 2 && seats[0].SessionID != "" && seats[1].SessionID != "" && p.Delivery == nil
			})
			e.waitNoExtraStart(t, 3)
			for _, idx := range []int{1, 2} {
				if mode := e.hub.startAt(idx)["permission_mode"]; mode != tc.wantMode {
					t.Fatalf("parallel seat start %d permission_mode = %v, want %s", idx, mode, tc.wantMode)
				}
			}
		})
	}
}

// Write-then-review pipelines on both new and existing to-dos start one author, hand off to one reviewer, and route
// requested changes back to the original author.
func TestWriteThenReviewAndReworkReturnsToAuthorOnNewAndReusedTodo(t *testing.T) {
	for _, tc := range []struct {
		name string
		from readingSource
	}{
		{"new_todo", readingSource{name: "owner", conv: "conv1", turn: ownerTurn}},
		{"reused_todo", readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReadingEnv(t, tc.from, "claude")
			e.startPlan(t, e.plan(t, stagesTask(implement, review("look"))))
			author := e.waitStageSession(t, 1)
			e.waitNoExtraStart(t, 1)
			authorCwd, _ := e.hub.startAt(0)["cwd"].(string)
			e.reports(t, author, maps.Clone(implemented))
			reviewer := e.waitStageSession(t, 2)
			if reviewer == author {
				t.Fatalf("expected distinct reviewer session, got author %s", reviewer)
			}
			e.waitNoExtraStart(t, 2)
			e.reports(t, reviewer, map[string]any{
				"text": "Needs a test.", "head": strings.Repeat("a", 40),
				"verdict": "changes", "artifact_ref": "review.md", "evidence": []string{"add unit test"},
			})
			e.until(t, "rework returned to stage 0 author checkout", func() bool {
				p := e.pipelineDoc(t)
				return p.State == assistantwire.RolePipelineStateRework && p.Current == 0 && p.Delivery == nil &&
					e.hub.startCount() >= 3
			})
			e.waitNoExtraStart(t, 3)
			if gotCwd, _ := e.hub.startAt(2)["cwd"].(string); gotCwd != authorCwd {
				t.Fatalf("rework cwd = %q, want author checkout %q", gotCwd, authorCwd)
			}
		})
	}
}

// Adding a review while the author is still active leaves the author running and starts only the review.
func TestReviewWhileAuthorIsActiveUnchanged(t *testing.T) {
	t.Run("task_plan_manual_review_beside_author", func(t *testing.T) {
		e := newReadingEnv(t, readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn}, "claude")
		e.startPlan(t, e.plan(t, map[string]any{"role": "worker", "tier": "dev"}))
		e.hub.waitStarts(t, 1)
		waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
		var said string
		e.until(t, "author start released takeover claim", func() bool {
			said = e.plan(t, map[string]any{"role": "worker", "tier": "look", "task_type": "review", "title": "Review it"})
			return !strings.Contains(said, "another plan is starting an agent on it")
		})
		if !strings.Contains(said, "without asking") {
			t.Fatalf("expected automatic review start, got: %s", said)
		}
		e.assertStartCount(t, 2)
	})

	t.Run("rest_pipeline_review_while_author_live", func(t *testing.T) {
		e := newReadingEnv(t, readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn}, "claude")
		e.startPlan(t, e.plan(t, map[string]any{"role": "worker", "tier": "dev"}))
		e.hub.waitStarts(t, 1)
		waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
		e.ok(t, "/api/v1/todos/todo_target/pipeline", `{"stages":[{"role":"@look","kind":"review","prompt":"Review it."}]}`)
		e.waitStageSession(t, 2)
		e.waitNoExtraStart(t, 2)
	})
}

// A queued review-only pipeline on an existing to-do that recovers across a hub restart must start only the reviewer,
// never the plan's own Agent, and keep untrusted sources in plan mode.
func TestReusedTodoQueuedReviewAfterHubRestartStartsOnlyReviewer(t *testing.T) {
	for _, tc := range []struct {
		from     readingSource
		wantMode string
	}{
		{readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn}, proto.ModeBypass},
		{readingSource{name: "to-do of an inbox item", conv: "conv1", todo: &db.TodoRow{Origin: "conv1", InboxItem: "ib_1"}, turn: ownerTurn}, proto.ModePlan},
	} {
		t.Run(tc.from.name, func(t *testing.T) {
			e := newReadingEnv(t, tc.from, "claude")
			task := stagesTask(review("look"), review("check"))
			task["machine"] = ""
			said := e.plan(t, task)
			if !strings.Contains(said, "without asking") {
				t.Fatalf("expected queued automatic start, got: %s", said)
			}
			e.restart()
			e.place(t)
			e.stageAgent(t, 1)
			e.waitNoExtraStart(t, 1)
			if mode := e.hub.startAt(0)["permission_mode"]; mode != tc.wantMode {
				t.Fatalf("restored stage 0 permission_mode = %v, want %s", mode, tc.wantMode)
			}
		})
	}
}

// An untrusted review-only pipeline on a launcher without plan mode on an existing to-do waits for the owner's card, and
// confirming through permission-preview + permission-start launches only the reviewer.
func TestReusedTodoUntrustedOmpReviewPermissionStartStartsOnlyReviewer(t *testing.T) {
	e := newReadingEnv(t, readingSource{name: "to-do of an inbox item", conv: "conv1", todo: &db.TodoRow{Origin: "conv1", InboxItem: "ib_1"}, turn: ownerTurn}, "omp")
	said := e.plan(t, stagesTask(review("look"), review("check")))
	if n := e.hub.startCount(); n != 0 || !strings.Contains(said, "needs the user's Start") {
		t.Fatalf("%d started: %s", n, said)
	}
	planID := rpPlanIDRe.FindString(said)
	if planID == "" {
		t.Fatalf("missing plan id: %s", said)
	}
	code, previewBody := e.request(t, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", `{}`)
	if code != http.StatusOK {
		t.Fatalf("permission-preview: %d %s", code, previewBody)
	}
	var reviewResp struct {
		Permissions []assistantwire.TaskPermissionPreview `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(previewBody), &reviewResp); err != nil {
		t.Fatalf("decode permission-preview: %v (%s)", err, previewBody)
	}
	startBody, err := json.Marshal(map[string]any{"permissions": reviewResp.Permissions})
	if err != nil {
		t.Fatal(err)
	}
	code, resp := e.request(t, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", string(startBody))
	if code != http.StatusOK {
		t.Fatalf("permission-start: %d %s", code, resp)
	}
	e.stageAgent(t, 1)
	e.waitNoExtraStart(t, 1)
	if launcher := e.hub.startAt(0)["launcher"]; launcher != "omp" {
		t.Fatalf("stage 0 launcher = %v, want omp", launcher)
	}
}

// With several Agents allowed on a to-do, a review pipeline beside a live author starts the reviewer, not the plan's own
// Agent too.
func TestReviewPipelineBesideALiveAuthorStartsOnlyTheReviewer(t *testing.T) {
	e := newReadingEnv(t, readingSource{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn}, "claude")
	e.notes.todosConfig = &assistantwire.TodosConfig{AllowMultiAgentReuse: proto.BoolTrue}
	e.startPlan(t, e.plan(t, map[string]any{"role": "worker", "tier": "dev"}))
	e.hub.waitStarts(t, 1)
	waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
	task := stagesTask(review("look"))
	task["launcher"] = "omp" // the plan's own launcher must never start
	said := e.plan(t, task)
	e.waitStageSession(t, 2)
	e.waitNoExtraStart(t, 2)
	if launcher := e.hub.startAt(1)["launcher"]; launcher != "claude" {
		t.Errorf("started %v, want the reviewer's claude: %s", launcher, said)
	}
}
