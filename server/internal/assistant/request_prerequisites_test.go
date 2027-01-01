//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func requestTestApprove(t *testing.T, env *todoEnv, plan *TaskPlan) *TaskPlan {
	t.Helper()
	response := env.must(http.MethodPost, "/api/v1/task-plans/"+plan.ID+"/start", `{}`)
	var result struct{ Plan *TaskPlan }
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result.Plan
}

func requestTestIdle(t *testing.T, service *Service) {
	t.Helper()
	waitFor(t, "dispatches to settle", func() bool { return service.taskStarting.Load() == 0 })
}

func requestTestBlockers(t *testing.T, service *Service, planID string, slot int, want ...string) {
	t.Helper()
	plan, err := service.loadPlan(context.Background(), planID)
	if err != nil {
		t.Fatal(err)
	}
	queue := plan.Tasks[slot].Queue
	if queue == nil || queue.Claimed || !slices.Equal(queue.Blockers, want) {
		t.Fatalf("queue = %+v, want blockers %v", queue, want)
	}
}

func TestRequestPrerequisitesDispatch(t *testing.T) {
	todoStores(t, func(t *testing.T, env *todoEnv, database *db.DB) {
		ctx := context.Background()
		root := requestTestSetup(t, env)
		env.must(http.MethodPatch, "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
		first := requestTestPiece(t, env.s, root, "API")
		second := requestTestPiece(t, env.s, root, "UI")
		dependent := requestTestPiece(t, env.s, root, "Integration tests", first.ID, second.ID)
		// The real task_plan entry releases the safe plan itself: no owner Start and no POST /start.
		plan := requestTestPlan(t, env.s, first, second, dependent)
		if plan.State != planStarted {
			t.Fatalf("a safe gated plan should auto-release, state=%s", plan.State)
		}
		requestTestIdle(t, env.s)
		if len(taskStartMachines(env.f)) != 2 || len(todoNow(env.s, first.ID).Agents) != 1 || len(todoNow(env.s, second.ID).Agents) != 1 {
			t.Fatal("both independent pieces should start without waiting for acceptance")
		}
		started, err := env.s.loadPlan(ctx, plan.ID)
		if err != nil {
			t.Fatal(err)
		}
		if queue := started.Tasks[2].Queue; queue == nil || queue.Claimed || !slices.Equal(queue.Blockers, []string{first.ID, second.ID}) {
			t.Fatalf("the dependent must stay queued for both blockers: %+v", queue)
		}
		if started.Tasks[2].OwnerStarted {
			t.Fatal("the automatic release must not be recorded as an owner Start")
		}
		if _, err := env.s.reusableTodo(ctx, "conv1", dependent.ID, false); err == nil {
			t.Fatal("a second plan must not take over an approved waiting start")
		}
		if closed, err := env.s.autoDoneTodo(ctx, second.ID, "Agent turn completed", time.Now()); err != nil || !closed {
			t.Fatalf("judge completion: %t, %v", closed, err)
		}
		reportCleanFindings(t, env.s, todoNow(env.s, first.ID))
		reviewTask(t, env.s, first.ID, map[string]any{"verdict": todobook.ReviewAccepted, "note": "Checked the API output"})
		env.s.sweepAdmissionQueue(ctx)
		requestTestIdle(t, env.s)
		requestTestBlockers(t, env.s, plan.ID, 2, second.ID)
		if err := env.s.reopenTodo(ctx, second.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := env.s.updateSupervision(ctx, second.ID, func(ledger *todobook.Supervision) bool {
			ledger.State = todobook.ReviewRework
			return true
		}); err != nil {
			t.Fatal(err)
		}
		env.s.sweepAdmissionQueue(ctx)
		requestTestIdle(t, env.s)
		requestTestBlockers(t, env.s, plan.ID, 2, second.ID)
		reportCleanFindings(t, env.s, todoNow(env.s, second.ID))
		reviewTask(t, env.s, second.ID, map[string]any{"verdict": todobook.ReviewAccepted, "note": "Checked the UI output"})
		// The accept's wake starts the dependent at once: let it land on this service before another takes over the
		// database, whose recovery and sweeps must then not start it again (#18842).
		requestTestIdle(t, env.s)
		if database != nil {
			env.s = newServiceOn(t, env.f, database)
			if err := env.s.recoverTaskStarts(ctx, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
		var sweeps sync.WaitGroup
		for range 8 {
			sweeps.Go(func() { env.s.sweepAdmissionQueue(ctx) })
		}
		sweeps.Wait()
		requestTestIdle(t, env.s)
		if len(taskStartMachines(env.f)) != 3 || len(todoNow(env.s, dependent.ID).Agents) != 1 {
			t.Fatalf("expected one dependent launch, got starts %v", taskStartMachines(env.f))
		}
	})
}

func TestRequestPrerequisitesMissingAndCancelled(t *testing.T) {
	for _, strict := range []bool{true, false} {
		name := "default policy"
		if strict {
			name = "explicit policy"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			env := newTodoEnv(t, nil)
			setTodosV2Enabled(t, env.s, false)
			root := requestTestSetup(t, env)
			if strict {
				env.must(http.MethodPatch, "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
			}
			first := requestTestPiece(t, env.s, root, "API")
			second := requestTestPiece(t, env.s, root, "UI")
			dependent := requestTestPiece(t, env.s, root, "Integration tests", first.ID, second.ID)
			env.must(http.MethodDelete, "/api/v1/todos/"+first.ID, "")
			if closed, err := env.s.reviewDoneTodo(ctx, second.ID, "Cancelled", false); err != nil || !closed {
				t.Fatalf("cancel: %t, %v", closed, err)
			}
			plan := requestTestPlan(t, env.s, dependent)
			if plan.State == planOpen {
				requestTestApprove(t, env, plan)
			}
			requestTestIdle(t, env.s)

		})
	}
}

func TestRequestPrerequisitesUnconfirmedStartNeverReplays(t *testing.T) {
	shortTaskStartReconcile(t)
	// The start fails at once on the fake hub (failStart below), so nothing here waits for the start's budget. The
	// budget still covers what the start reads before the hub: the task's model record from Postgres. 100 ms (the
	// helper's) was not always enough with the package's partitions sharing one server, and a start that fails there
	// never reaches the hub, so the unconfirmed launch this test is about never happens (#13557).
	shortBudget := taskStartTimeout
	taskStartTimeout = 2 * time.Second
	t.Cleanup(func() { taskStartTimeout = shortBudget })
	database := todoTestDB(t)
	env := newTodoEnv(t, database)
	ctx := context.Background()
	root := requestTestSetup(t, env)
	env.must(http.MethodPatch, "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
	first := requestTestPiece(t, env.s, root, "API")
	dependent := requestTestPiece(t, env.s, root, "Integration tests", first.ID)
	plan := requestTestPlan(t, env.s, dependent)
	requestTestApprove(t, env, plan)
	requestTestIdle(t, env.s)
	env.f.mu.Lock()
	env.f.failStart = rpc.ErrClosed
	env.f.mu.Unlock()
	reviewTask(t, env.s, first.ID, map[string]any{"verdict": todobook.ReviewAccepted, "note": "Verified the API"})
	env.s.sweepAdmissionQueue(ctx)
	requestTestIdle(t, env.s)
	loaded, err := env.s.loadPlan(ctx, plan.ID)
	if err != nil || loaded.Tasks[0].Queue == nil || !loaded.Tasks[0].Queue.Claimed || len(taskStartMachines(env.f)) != 1 {
		t.Fatalf("unconfirmed launch: loaded=%+v queue=%+v error=%v starts=%v", loaded, loaded.Tasks[0].Queue, err, taskStartMachines(env.f))
	}
	env.s = newServiceOn(t, env.f, database)
	if err := env.s.recoverTaskStarts(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	env.s.sweepAdmissionQueue(ctx)
	requestTestIdle(t, env.s)
	if starts := taskStartMachines(env.f); len(starts) != 1 {
		t.Fatalf("unconfirmed launch was replayed after restart: %v", starts)
	}
}

func TestRequestPrerequisitesCancelledTargetDoesNotStart(t *testing.T) {
	env := newTodoEnv(t, nil)
	ctx := context.Background()
	root := requestTestSetup(t, env)
	env.must(http.MethodPatch, "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
	first := requestTestPiece(t, env.s, root, "API")
	dependent := requestTestPiece(t, env.s, root, "Integration tests", first.ID)
	plan := requestTestPlan(t, env.s, dependent)
	requestTestApprove(t, env, plan)
	requestTestIdle(t, env.s)
	if closed, err := env.s.reviewDoneTodo(ctx, dependent.ID, "Cancelled", false); err != nil || !closed {
		t.Fatalf("cancel: %t, %v", closed, err)
	}
	reviewTask(t, env.s, first.ID, map[string]any{"verdict": todobook.ReviewAccepted, "note": "Verified the API"})
	env.s.sweepAdmissionQueue(ctx)
	requestTestIdle(t, env.s)
	loaded, err := env.s.loadPlan(ctx, plan.ID)
	if err != nil || loaded.Tasks[0].Queue != nil || len(taskStartMachines(env.f)) != 0 {
		t.Fatalf("ended target retained approval or launched: loaded=%+v error=%v starts=%v", loaded, err, taskStartMachines(env.f))
	}
}

func TestRequestPrerequisitesStalePlanLinksRefused(t *testing.T) {
	env := newTodoEnv(t, nil)
	root := requestTestSetup(t, env)
	env.must(http.MethodPatch, "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
	first := requestTestPiece(t, env.s, root, "API")
	task := readonlyTestTask("")
	task.Machine, task.PartOf, task.After = "server", root.ID, []string{first.ID}
	// An explicit outward owner step keeps the plan on its Start card, so the stale-link check runs on POST /start.
	task.OwnerStep = ownerStepOutward
	if _, err := env.s.toolTaskPlan(context.Background(), "conv1", readonlyTaskArgs(t, task)); err != nil {
		t.Fatal(err)
	}
	plan := readonlyFeedPlan(t, env.s, "conv1")
	env.must(http.MethodDelete, "/api/v1/todos/"+first.ID, "")
	response := env.do(http.MethodPost, "/api/v1/task-plans/"+plan.ID+"/start", `{}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), first.ID) || len(taskStartMachines(env.f)) != 0 {
		t.Fatalf("stale inline links: response=%d %s, starts=%v", response.Code, response.Body, taskStartMachines(env.f))
	}
}

func requestTestPlanTasks(t *testing.T, service *Service, tasks ...PlanTask) *TaskPlan {
	t.Helper()
	ctx := context.Background()
	output, err := service.toolTaskPlan(ctx, "conv1", readonlyTaskArgs(t, tasks...))
	if err != nil {
		t.Fatal(err)
	}
	if id := regexp.MustCompile(`plan_[0-9a-f]+`).FindString(output); id != "" {
		plan, err := service.loadPlan(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	return readonlyFeedPlan(t, service, "conv1")
}

func requestGateTask(piece todobook.Todo, mutate func(*PlanTask)) PlanTask {
	task := readonlyTestTask("")
	task.Machine, task.Title, task.ReuseTodo = "server", piece.Title, piece.ID
	if mutate != nil {
		mutate(&task)
	}
	return task
}

// TestRequestPrerequisitesRiskGatesWaitForStart checks that spending, outbound confirmation, irreversible work and
// visitor/inbox sources keep the plan on its Start card even when the request gate itself no longer does. The owner
// POST then releases the plan and the gated task still waits for its prerequisite.
func TestRequestPrerequisitesRiskGatesWaitForStart(t *testing.T) {
	todoStores(t, func(t *testing.T, _ *todoEnv, database *db.DB) {
		var store Store
		if database != nil {
			store = database
		}
		for _, tc := range []struct {
			name     string
			step     string
			outbound bool
			inbox    bool
			guest    bool
			writable bool
		}{
			{name: "money", step: ownerStepMoney},
			{name: "irreversible", step: ownerStepIrreversible},
			{name: "outward", step: ownerStepOutward},
			{name: "confirm_outbound", outbound: true},
			{name: "inbox source", inbox: true, writable: true},
			{name: "visitor source", guest: true, writable: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newTodoEnv(t, store)
				ctx := context.Background()
				root := requestTestSetup(t, env)
				env.must(http.MethodPatch, "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
				tag := strings.NewReplacer(" ", "_", "/", "_").Replace(tc.name)
				first := requestTestPiece(t, env.s, root, "API "+tag)
				dependent := requestTestPiece(t, env.s, root, "Integration "+tag, first.ID)
				if tc.inbox {
					env.s.originSet(ctx, "server", "conv1", conversationhistory.OriginInbox, "prerequisite-inbox", "")
				}
				if tc.guest {
					if err := env.s.guestSet(ctx, "server", "conv1", []string{"task_plan"}); err != nil {
						t.Fatal(err)
					}
				}
				if tc.outbound {
					// An unregistered space fails the tagging verdict closed, so applyPlanPrivacy marks the plan
					// confirm_outbound before the owner-step gate is evaluated.
					env.f.infoTagModel = true
					env.f.infoTagFails = true
					env.s.noInfoTag = false
					env.f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Space: "qa-unknown"})
				}
				task := requestGateTask(dependent, func(task *PlanTask) {
					if tc.step != "" {
						task.OwnerStep = tc.step
					}
					if tc.writable {
						task.Readonly = false
					}
				})
				plan := requestTestPlanTasks(t, env.s, task)
				if plan.State != planOpen {
					t.Fatalf("risky plan must wait for Start, state=%s", plan.State)
				}
				if plan.Tasks[0].Queue != nil || len(taskStartMachines(env.f)) != 0 {
					t.Fatalf("no task may launch before Start: queue=%+v starts=%v", plan.Tasks[0].Queue, taskStartMachines(env.f))
				}
				if tc.outbound && (plan.Tasks[0].ConfirmOutbound == nil || !*plan.Tasks[0].ConfirmOutbound) {
					t.Fatalf("confirm_outbound verdict missing: %+v", plan.Tasks[0].ConfirmOutbound)
				}
				if tc.inbox || tc.guest {
					origin, guest := env.s.taskOriginAndGuestFor(ctx, &PlanTask{}, "conv1")
					if tc.inbox && origin != conversationhistory.OriginInbox {
						t.Fatalf("inbox fixture not detected: origin=%q guest=%v", origin, guest)
					}
					if tc.guest && !guest {
						t.Fatalf("visitor fixture not detected: origin=%q guest=%v", origin, guest)
					}
				}
				requestTestApprove(t, env, plan)
				loaded, err := env.s.loadPlan(ctx, plan.ID)
				if err != nil {
					t.Fatal(err)
				}
				queue := loaded.Tasks[0].Queue
				if queue == nil || queue.Key != requestGateKey || queue.Claimed ||
					!slices.Equal(queue.Blockers, []string{first.ID}) {
					t.Fatalf("owner Start must leave the dependent queued: %+v", queue)
				}
				if !loaded.Tasks[0].OwnerStarted {
					t.Fatal("the owner POST must mark the task owner-started")
				}
				requestTestIdle(t, env.s)
				if starts := taskStartMachines(env.f); len(starts) != 0 {
					t.Fatalf("the gated dependent launched before acceptance: %v", starts)
				}
			})
		}
	})
}

// TestRequestPrerequisitesLegacyQueueRestart replays request-gate queues written by the previous release (both
// OwnerStarted values) against a restarted service: unmet prerequisites never start early, and after acceptance the
// dependent launches exactly once across recovery and repeated sweeps.
func TestRequestPrerequisitesLegacyQueueRestart(t *testing.T) {
	database := todoTestDB(t)
	ctx := context.Background()
	for _, ownerStarted := range []bool{true, false} {
		name := "automatic"
		if ownerStarted {
			name = "owner_started"
		}
		t.Run(name, func(t *testing.T) {
			env := newTodoEnv(t, database)
			root := requestTestSetup(t, env)
			env.must(http.MethodPatch, "/api/v1/todos/"+root.ID, `{"require_accepted_after":true}`)
			first := requestTestPiece(t, env.s, root, "API "+name)
			dependent := requestTestPiece(t, env.s, root, "Integration tests "+name, first.ID)
			firstTask := requestGateTask(first, nil)
			dependentTask := requestGateTask(dependent, func(task *PlanTask) {
				if ownerStarted {
					// An explicit outward step keeps the old-style owner Start card, which writes OwnerStarted=true.
					task.OwnerStep = ownerStepOutward
					firstTask.OwnerStep = ownerStepOutward
				}
			})
			plan := requestTestPlanTasks(t, env.s, firstTask, dependentTask)
			if ownerStarted {
				if plan.State != planOpen {
					t.Fatalf("owner-step plan must wait, state=%s", plan.State)
				}
				requestTestApprove(t, env, plan)
			}
			requestTestIdle(t, env.s)
			loaded, err := env.s.loadPlan(ctx, plan.ID)
			if err != nil {
				t.Fatal(err)
			}
			queue := loaded.Tasks[1].Queue
			if queue == nil || queue.Key != requestGateKey || queue.Claimed ||
				!slices.Equal(queue.Blockers, []string{first.ID}) {
				t.Fatalf("bad persisted gate queue: %+v", queue)
			}
			if loaded.Tasks[1].OwnerStarted != ownerStarted {
				t.Fatalf("OwnerStarted = %v, want %v", loaded.Tasks[1].OwnerStarted, ownerStarted)
			}
			if starts := taskStartMachines(env.f); len(starts) != 1 {
				t.Fatalf("the independent piece should be the only launch, got %v", starts)
			}

			// Upgrade/restart with the prerequisite still unmet: recovery and sweeps must not start the dependent.
			env.s = newServiceOn(t, env.f, database)
			if err := env.s.recoverTaskStarts(ctx, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			env.s.sweepAdmissionQueue(ctx)
			requestTestIdle(t, env.s)
			if starts := taskStartMachines(env.f); len(starts) != 1 {
				t.Fatalf("dependent started early after restart: %v", starts)
			}
			loaded, err = env.s.loadPlan(ctx, plan.ID)
			if err != nil {
				t.Fatal(err)
			}
			if queue := loaded.Tasks[1].Queue; queue == nil || queue.Claimed {
				t.Fatalf("gate queue changed before acceptance: %+v", queue)
			}

			// Accept the prerequisite on the restarted service; the dependent claims and launches once.
			reportCleanFindings(t, env.s, todoNow(env.s, first.ID))
			reviewTask(t, env.s, first.ID, map[string]any{"verdict": todobook.ReviewAccepted, "note": "Verified the API output"})
			env.s.sweepAdmissionQueue(ctx)
			requestTestIdle(t, env.s)
			if starts := taskStartMachines(env.f); len(starts) != 2 {
				t.Fatalf("expected one dependent launch after acceptance, got %v", starts)
			}
			if agents := len(todoNow(env.s, dependent.ID).Agents); agents != 1 {
				t.Fatalf("dependent agents = %d, want 1", agents)
			}

			// Another restart and concurrent sweeps must not replay the launch.
			env.s = newServiceOn(t, env.f, database)
			if err := env.s.recoverTaskStarts(ctx, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			var sweeps sync.WaitGroup
			for range 8 {
				sweeps.Go(func() { env.s.sweepAdmissionQueue(ctx) })
			}
			sweeps.Wait()
			requestTestIdle(t, env.s)
			if starts := taskStartMachines(env.f); len(starts) != 2 {
				t.Fatalf("dependent launch repeated after restart/sweeps: %v", starts)
			}
			if agents := len(todoNow(env.s, dependent.ID).Agents); agents != 1 {
				t.Fatalf("dependent agents after recovery = %d, want 1", agents)
			}
		})
	}
}
