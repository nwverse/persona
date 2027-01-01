package integration_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// newAgyReviewEnv has two reviewers configured on Antigravity, beside Claude Code and Codex.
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

func assertAgyReview(t *testing.T, stage string, start map[string]any) {
	t.Helper()
	if start["launcher"] != "agy" || start["enforce_readonly"] != nil {
		t.Errorf("%s: launcher %v, enforce_readonly %v; want agy without enforce_readonly", stage, start["launcher"], start["enforce_readonly"])
	}
	if start["permission_mode"] == nil || start["permission_mode"] == proto.ModePlan {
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

// The Agent a review is configured with is the one that runs, using prompt instructions without hard enforce_readonly
// hooks: in the first stage, handed over and side by side. The record says which Agent, that it is no author, and that
// instructions hold it (#51797, #52320).
func TestReviewRunsOnItsConfiguredAgent(t *testing.T) {
	for _, landlock := range []bool{true, false} {
		t.Run(fmt.Sprintf("landlock=%t", landlock), func(t *testing.T) {
			env := newAgyReviewEnv(t, landlock)
			env.startPipeline(t, review("agy-a"), implement, review("agy-b"))
			assertAgyReview(t, "first stage", env.waitStage(t, 1))
			env.reportStageDone(t, "rp-sess-1", map[string]any{"kind": "done", "text": "Looked.", "head": strings.Repeat("a", 40), "verdict": "pass", "artifact_ref": "review.md", "findings": []string{}})
			env.waitStage(t, 2)
			env.reportStageDone(t, "rp-sess-2", implemented)
			assertAgyReview(t, "later stage", env.waitStage(t, 3))
			p := env.waitPipeline(t, "both reviews on record", func(p assistantwire.RolePipeline) bool { return len(p.StageSessions) == 3 && p.Delivery == nil })
			for _, i := range []int{0, 2} {
				if ss := p.StageSessions[i]; !ss.ReadOnly || ss.InsteadOf != "" || ss.Agent != "agy" || ss.ReadonlyMode != assistantwire.ReadonlyModeInstructions {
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
				assertAgyReview(t, "seat", side.hub.startAt(i+1))
				if seat.ReadonlyMode != assistantwire.ReadonlyModeInstructions {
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
		assertAgyReview(t, "first stage", env.waitStage(t, 1))
		env.reportStageDone(t, "rp-sess-1", map[string]any{"kind": "done", "text": "Looked.", "verdict": "pass", "findings": []string{}})
		env.waitStage(t, 2)
		env.reportStageDone(t, "rp-sess-2", implemented)
		assertAgyReview(t, "later stage", env.waitStage(t, 3))
		p := env.waitPipeline(t, "both on record", func(p assistantwire.RolePipeline) bool { return len(p.StageSessions) == 3 && p.Delivery == nil })
		for _, i := range []int{0, 2} {
			if ss := p.StageSessions[i]; !ss.ReadOnly || ss.InsteadOf != "" || ss.Agent != "agy" || ss.ReadonlyMode != assistantwire.ReadonlyModeInstructions {
				t.Errorf("verdict %d on record: %+v", i, ss)
			}
		}
	}
}

// Direct agent_start pipeline reviews start on their configured Agent without hard enforce_readonly hooks.
func TestADirectReviewStartsWithoutHardEnforceReadonly(t *testing.T) {
	svc, st, hub := newNotesService(t, false, true)
	hub.agyLauncher = true
	profiles := models.ModelProfiles{Revision: 2, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: map[string]assistantwire.ModelTier{"dev": {Launcher: "claude"}, "agy-a": {Launcher: "agy", Readonly: true}}}}}
	if err := st.PutSetting(t.Context(), models.ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CreateTodo(t.Context(), db.TodoRow{ID: "todo_target", Title: "Look at it", ItemType: db.ItemTypeTask, Origin: "conv1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]any{"machine": "server", "cwd": "/code/app", "todo_id": "todo_target", "prompt": "Review it.", "role_pipeline": pipelineTask(review("agy-a"), implement)["role_pipeline"]})
	if err != nil {
		t.Fatal(err)
	}
	res := svc.Tool(t.Context(), assistant.ToolCall{Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: args})
	if res.IsError {
		t.Fatalf("direct review failed: %s", toolResultText(res))
	}
	hub.waitStarts(t, 1)
	assertAgyReview(t, "the owner's own", hub.startAt(0))
}

// A review names no permission mode to an Agent that takes none at a start, also when its computer lists modes for it: the
// computer refuses a start that names one. It is so in the first stage, in a later one, side by side and in a direct start.
func TestReviewNamesNoModeToAnAgentThatTakesNone(t *testing.T) {
	for _, agent := range []string{"omp", "traex"} {
		for _, lists := range []proto.PermissionModeSet{0, proto.PermissionModeSetOf(proto.PermissionModes...)} {
			t.Run(fmt.Sprintf("%s/lists=%t", agent, lists != 0), func(t *testing.T) {
				roles := map[string]assistantwire.ModelTier{"dev": {Launcher: "claude"}, "look": {Launcher: agent, Readonly: true}, "check": {Launcher: agent, Readonly: true}}
				newEnv := func() (*rolePermEnv, func(what string, want int)) {
					env, accepted := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil), make(chan struct{}, 16)
					env.hub.mu.Lock()
					defer env.hub.mu.Unlock()
					env.hub.otherLaunchers = []proto.Launcher{{Name: agent, Agent: agent, PermissionModes: lists}}
					env.hub.refuseStart = func(params map[string]any) error {
						if params["launcher"] != agent {
							return nil
						}
						if mode, named := params["permission_mode"]; named {
							return &rpc.Error{Code: "bad_params", Message: fmt.Sprintf("%s takes no permission mode, got %v", agent, mode)}
						}
						accepted <- struct{}{}
						return nil
					}
					return env, func(what string, want int) {
						t.Helper()
						timeout := time.After(10 * time.Second)
						for i := range want {
							select {
							case <-accepted:
							case <-timeout:
								t.Errorf("%s: %d reviews started, want %d", what, i, want)
								return
							}
						}
					}
				}
				look := review("look")
				env, started := newEnv()
				env.startPipeline(t, look, implement)
				started("first stage", 1)
				for _, later := range []struct {
					what  string
					stage map[string]any
					want  int
				}{{"later stage", look, 1}, {"side by side", review("look", "@look", "@check"), 2}} {
					env, started = newEnv()
					env.startPipeline(t, implement, later.stage)
					env.waitStage(t, 1)
					env.reportStageDone(t, "rp-sess-1", implemented)
					started(later.what, later.want)
				}
				env, started = newEnv()
				args, err := json.Marshal(map[string]any{"machine": "box", "cwd": "/code/app", "prompt": "Review it.", "role_pipeline": pipelineTask(look, implement)["role_pipeline"]})
				if err != nil {
					t.Fatal(err)
				}
				if res := env.svc.Tool(t.Context(), assistant.ToolCall{Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: args}); res.IsError {
					t.Fatalf("direct start: %s", toolResultText(res))
				}
				started("direct start", 1)
			})
		}
	}
}

// A read-only task with a review pipeline also starts on its configured Agent using prompt constraints (#52320).
func TestReviewOfAReadonlyTaskUsesPromptConstraints(t *testing.T) {
	for _, landlock := range []bool{true, false} {
		env := newAgyReviewEnv(t, landlock)
		task := pipelineTask(review("agy-a"))
		task["readonly"] = true
		args, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
		if err != nil {
			t.Fatal(err)
		}
		res := env.svc.Tool(t.Context(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: args})
		id := rpPlanIDRe.FindString(toolResultText(res))
		if res.IsError || id == "" {
			t.Fatalf("landlock=%t: task_plan failed: %s", landlock, toolResultText(res))
		}
		env.start(id)
		start := env.waitStage(t, 1)
		if start["launcher"] != "agy" || start["enforce_readonly"] != nil {
			t.Errorf("landlock=%t: unexpected start %+v", landlock, start)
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
