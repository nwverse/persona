package integration_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// newAgyReviewEnv has two reviewers configured on Antigravity, on a computer that can hold it to read-only or cannot,
// beside a Claude Code and a Codex that both could be.
func newAgyReviewEnv(t *testing.T, landlock bool) *rolePermEnv {
	t.Helper()
	roles := maps.Clone(readonlyRoles)
	roles["agy-a"], roles["agy-b"] = assistantwire.ModelTier{Launcher: "agy", Readonly: true}, assistantwire.ModelTier{Launcher: "agy", Readonly: true}
	env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
	env.hub.mu.Lock()
	defer env.hub.mu.Unlock()
	env.hub.codexLauncher, env.hub.agyLauncher, env.hub.landlock = true, true, landlock
	return env
}

func review(role string, seats ...string) map[string]any {
	stage := map[string]any{"role": "@" + role, "kind": "review", "prompt": "Review the fix."}
	if len(seats) > 0 {
		stage["parallel_roles"] = seats
	}
	return stage
}

var (
	implement   = map[string]any{"role": "@dev", "kind": "implement", "prompt": "Implement the fix."}
	implemented = map[string]any{"kind": "done", "text": "Fix implemented.", "head": strings.Repeat("a", 40), "findings": []string{}}
)

func assertAgyReview(t *testing.T, stage string, start map[string]any, held bool) {
	t.Helper()
	if start["launcher"] != "agy" || (start["enforce_readonly"] == true) != held {
		t.Errorf("%s: launcher %v, enforce_readonly %v; want agy, held %t", stage, start["launcher"], start["enforce_readonly"], held)
	}
	if !held && (start["permission_mode"] == nil || start["permission_mode"] == proto.ModePlan) {
		t.Errorf("%s on instructions starts in %v", stage, start["permission_mode"])
	}
}

// pipeline is the only pipeline there is.
func (e *rolePermEnv) pipeline(t *testing.T) assistantwire.RolePipeline {
	t.Helper()
	e.st.reviewStore.mu.Lock()
	defer e.st.reviewStore.mu.Unlock()
	if len(e.st.pipeRows) != 1 {
		t.Fatalf("%d pipelines", len(e.st.pipeRows))
	}
	var p assistantwire.RolePipeline
	for _, raw := range e.st.pipeRows {
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func (e *rolePermEnv) waitPipeline(t *testing.T, what string, is func(p assistantwire.RolePipeline) bool) assistantwire.RolePipeline {
	t.Helper()
	tick, timeout := time.NewTicker(2*time.Millisecond), time.NewTimer(10*time.Second)
	defer tick.Stop()
	defer timeout.Stop()
	for {
		p := e.pipeline(t)
		if is(p) {
			return p
		}
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatalf("%s: %s at %d, %+v", what, p.State, p.Current, p.Attempts)
		}
	}
}

func seatsBound(p assistantwire.RolePipeline) bool {
	seats := p.Stages[1].VerifySeats
	return len(seats) == 2 && seats[0].SessionID != "" && seats[1].SessionID != "" && p.Delivery == nil
}

func reviewModes(landlock bool) string {
	if landlock {
		return "sandbox"
	}
	return assistantwire.ReadonlyModeInstructions
}

// The Agent a review is configured with is the one that runs, on a computer that can hold it to read-only and on one that
// cannot: in the first stage, handed over and side by side. The record says which Agent, that it is no author, and what
// holds it (#51797).
func TestReviewRunsOnItsConfiguredAgent(t *testing.T) {
	for _, landlock := range []bool{true, false} {
		t.Run(fmt.Sprintf("landlock=%t", landlock), func(t *testing.T) {
			env := newAgyReviewEnv(t, landlock)
			env.startPipeline(t, review("agy-a"), implement, review("agy-b"))
			assertAgyReview(t, "first stage", env.waitStage(t, 1), landlock)
			env.reportStageDone(t, "rp-sess-1", map[string]any{"kind": "done", "text": "Looked.", "head": strings.Repeat("a", 40), "verdict": "pass", "artifact_ref": "review.md", "findings": []string{}})
			env.waitStage(t, 2)
			env.reportStageDone(t, "rp-sess-2", implemented)
			assertAgyReview(t, "later stage", env.waitStage(t, 3), landlock)
			p := env.waitPipeline(t, "both reviews on record", func(p assistantwire.RolePipeline) bool { return len(p.StageSessions) == 3 && p.Delivery == nil })
			for _, i := range []int{0, 2} {
				if ss := p.StageSessions[i]; !ss.ReadOnly || ss.InsteadOf != "" || ss.Agent != "agy" || ss.ReadonlyMode != reviewModes(landlock) {
					t.Errorf("review %d on record: %+v", i, ss)
				}
			}
			side := newAgyReviewEnv(t, landlock)
			side.startPipeline(t, implement, review("agy-a", "@agy-a", "@agy-b"))
			side.waitStage(t, 1)
			side.reportStageDone(t, "rp-sess-1", implemented)
			side.hub.waitStarts(t, 3)
			p = side.waitPipeline(t, "both seats", seatsBound)
			for i, seat := range p.Stages[1].VerifySeats {
				assertAgyReview(t, "seat", side.hub.startAt(i+1), landlock)
				if seat.ReadonlyMode != reviewModes(landlock) {
					t.Errorf("seat %s on record: %+v", seat.Role, seat)
				}
			}
		})
	}
}

// A read-only stage of a custom kind whose contract asks for a verdict is a review too.
func TestACustomStageThatGivesAVerdictIsAReview(t *testing.T) {
	for _, landlock := range []bool{true, false} {
		judge := map[string]any{"role": "@agy-b", "kind": "custom", "prompt": "Judge the fix.", "contract": map[string]any{"verdict": true}}
		env := newAgyReviewEnv(t, landlock)
		env.startPipeline(t, judge, implement, judge)
		assertAgyReview(t, "first stage", env.waitStage(t, 1), landlock)
		env.reportStageDone(t, "rp-sess-1", map[string]any{"kind": "done", "text": "Looked.", "verdict": "pass", "findings": []string{}})
		env.waitStage(t, 2)
		env.reportStageDone(t, "rp-sess-2", implemented)
		assertAgyReview(t, "later stage", env.waitStage(t, 3), landlock)
		p := env.waitPipeline(t, "both on record", func(p assistantwire.RolePipeline) bool { return len(p.StageSessions) == 3 && p.Delivery == nil })
		for _, i := range []int{0, 2} {
			if ss := p.StageSessions[i]; !ss.ReadOnly || ss.InsteadOf != "" || ss.Agent != "agy" || ss.ReadonlyMode != reviewModes(landlock) {
				t.Errorf("verdict %d on record: %+v", i, ss)
			}
		}
	}
}

// An inbox item's to-do keeps the hard guard also when the owner's own conversation starts an Agent on it.
func TestADirectReviewOfAnInboxItemKeepsTheGuard(t *testing.T) {
	for _, item := range []string{"", "ib_1"} {
		svc, st, hub := newNotesService(t, false, true)
		hub.agyLauncher = true
		profiles := models.ModelProfiles{Revision: 2, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: map[string]assistantwire.ModelTier{"dev": {Launcher: "claude"}, "agy-a": {Launcher: "agy", Readonly: true}}}}}
		if err := st.PutSetting(t.Context(), models.ModelProfilesKey, profiles); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if err := st.CreateTodo(t.Context(), db.TodoRow{ID: "todo_target", Title: "Look at it", ItemType: db.ItemTypeTask, Origin: "conv1", InboxItem: item, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		args, err := json.Marshal(map[string]any{"machine": "server", "cwd": "/code/app", "todo_id": "todo_target", "prompt": "Review it.", "role_pipeline": pipelineTask(review("agy-a"), implement)["role_pipeline"]})
		if err != nil {
			t.Fatal(err)
		}
		res := svc.Tool(t.Context(), assistant.ToolCall{Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: args})
		if item == "" && !res.IsError {
			hub.waitStarts(t, 1)
			assertAgyReview(t, "the owner's own", hub.startAt(0), false)
		} else if (item == "") == res.IsError || hub.startCount() != 0 {
			t.Errorf("inbox item %q: %d starts, %s", item, hub.startCount(), toolResultText(res))
		}
	}
}

// Work planned while its conversation reads outside text starts no review on instructions alone, on a new to-do or on one
// there already.
func TestAPlanStartedWhileReadingKeepsTheGuard(t *testing.T) {
	for _, reading := range []bool{false, true} {
		for _, reuse := range []bool{false, true} {
			env := newAgyReviewEnv(t, false)
			task := pipelineTask(review("agy-a"), implement)
			if reuse {
				task["todo_id"] = createReviewTodo(t, env.svc, "Look at it")
			}
			env.setting(t, `{"default_permission_mode":"default"}`) // the plan waits for its owner
			id, ctx := env.plan(t, "conv1", task), t.Context()
			if reading {
				ctx = autonomy.WithExternalDataTurnContext(ctx)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/task-plans/"+id+"/start", strings.NewReader(`{}`))
			req.Header.Set(assistantwire.ManagerHeader, "assistant")
			req.Header.Set(assistantwire.RoleHeader, "full")
			w := httptest.NewRecorder()
			env.svc.ServeHTTP(w, req)
			started, timeout := false, time.After(10*time.Second)
			if reading {
				timeout = time.After(time.Second)
			}
			for waiting := true; waiting && !started; {
				select {
				case <-env.hub.startCh:
					for i := range env.hub.startCount() {
						started = started || env.hub.startAt(i)["launcher"] == "agy"
					}
				case <-timeout:
					waiting = false
				}
			}
			if started == reading {
				t.Errorf("reading %t, to-do there already %t: the review started %t (%d %s)", reading, reuse, started, w.Code, w.Body)
			}
		}
	}
}

// A computer that says only at the start that it cannot hold the Agent has started nothing: the same Agent starts once
// more, under the same key, on its instructions.
func TestReviewStartsOnceMoreWhenNothingRan(t *testing.T) {
	env := newAgyReviewEnv(t, true)
	env.hub.mu.Lock()
	env.hub.refuseStart = func(params map[string]any) error {
		if params["enforce_readonly"] == true && params["launcher"] == "agy" {
			return &rpc.Error{Code: "readonly_unsupported", Message: "cannot", Data: json.RawMessage(`{"delivered":"none"}`)}
		}
		return nil
	}
	env.hub.mu.Unlock()
	env.startPipeline(t, implement, review("agy-a"))
	env.waitStage(t, 1)
	env.reportStageDone(t, "rp-sess-1", implemented)
	env.hub.waitStarts(t, 3)
	first, second := env.hub.startAt(1), env.hub.startAt(2)
	assertAgyReview(t, "refused start", first, true)
	assertAgyReview(t, "next start", second, false)
	if first["idempotency_key"] != second["idempotency_key"] {
		t.Errorf("keys %v and %v", first["idempotency_key"], second["idempotency_key"])
	}
	p := env.waitPipeline(t, "the review on record", func(p assistantwire.RolePipeline) bool { return len(p.StageSessions) == 2 && p.Delivery == nil })
	if ss := p.StageSessions[1]; ss.ReadonlyMode != assistantwire.ReadonlyModeInstructions || !ss.ReadOnly {
		t.Errorf("on record: %+v", ss)
	}
}

// Being a review loosens nothing for a task that was itself asked to only read: without the guard it does not start.
func TestReviewOfAReadonlyTaskKeepsTheGuard(t *testing.T) {
	for _, landlock := range []bool{true, false} {
		env := newAgyReviewEnv(t, landlock)
		task := pipelineTask(review("agy-a"))
		task["readonly"] = true
		args, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
		if err != nil {
			t.Fatal(err)
		}
		res := env.svc.Tool(t.Context(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: args})
		if id := rpPlanIDRe.FindString(toolResultText(res)); landlock {
			env.start(id)
			assertAgyReview(t, "a read-only task", env.waitStage(t, 1), true)
		} else if !res.IsError && id != "" {
			env.start(id)
			if n := env.hub.startCount(); n != 0 {
				t.Errorf("started %v without the guard", env.hub.startAt(0))
			}
		}
	}
}

// What a real report does: a pass on code that changed during the review stays on record, starts nothing and
// waits for the supervisor, also when it is sent again once the change is gone.
func TestReviewPassOnChangedCodeStartsNothing(t *testing.T) {
	env := newAgyReviewEnv(t, false)
	env.startPipeline(t, implement, review("agy-a"), implement)
	env.waitStage(t, 1)
	env.reportStageDone(t, "rp-sess-1", implemented)
	env.waitStage(t, 2)
	env.waitRecorded(t, "rp-sess-2")
	files := []any{map[string]any{"path": "retry.go", "index": ".", "worktree": "M"}}
	env.hub.mu.Lock()
	env.hub.gitStatus = func() any {
		return map[string]any{"is_repo": true, "root": "/code/app", "head": map[string]any{"hash": strings.Repeat("a", 40)}, "files": files}
	}
	env.hub.mu.Unlock()
	pass := map[string]any{"kind": "done", "text": "Read it all.", "head": strings.Repeat("a", 40), "verdict": "pass", "artifact_ref": "review.md", "findings": []string{}}
	env.reportStageDone(t, "rp-sess-2", pass)
	p := env.pipeline(t)
	last := p.Attempts[len(p.Attempts)-1]
	if p.Current != 1 || last.Accepted || last.Summary != "Read it all." || !strings.Contains(last.Reason, "retry.go") {
		t.Fatalf("%s at %d: %+v", p.State, p.Current, last)
	}
	env.hub.mu.Lock()
	env.hub.gitStatus = nil
	env.hub.mu.Unlock()
	env.reportStageDone(t, "rp-sess-2", pass)
	if again := env.pipeline(t); again.Current != 1 || len(again.Attempts) != len(p.Attempts) || env.hub.startCount() != 2 {
		t.Fatalf("a repeated pass: %s at %d, %d starts", again.State, again.Current, env.hub.startCount())
	}
}
