//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadonlyTaskPlanUsesPromptConstraintWithoutHardEnforcement(t *testing.T) {
	for _, launcher := range []proto.Launcher{
		{Name: "task-runtime", Agent: "codex"},
		{Name: "task-runtime", Agent: "claude"},
		{Name: "task-runtime", Agent: "paseo", Source: "paseo", AutoAccept: true},
	} {
		for _, permission := range []string{"", "plan", "bypassPermissions"} {
			t.Run(launcher.Agent+"/"+permission, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, f := readonlyTaskService(t)
					f.launcherList = []proto.Launcher{launcher}
					task := readonlyTestTask(permission)
					task.Launcher = launcher.Name
					if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					want := "default"
					if launcher.Agent == "claude" || launcher.AutoAccept {
						want = "bypassPermissions"
					}
					p := readonlyFeedPlan(t, s, "readonly-chat")
					if p.State != planStarted || !p.Tasks[0].Readonly || p.Tasks[0].Permission != want || p.Tasks[0].Resolved == nil ||
						p.Tasks[0].Resolved.EnforcesReadonly() || len(f.starts) != 1 || f.starts[0]["permission_mode"] != want {
						t.Fatalf("plan=%+v starts=%v, want mode %s without hard enforcement", p.Tasks, f.starts, want)
					}
					if flag, sent := f.starts[0]["enforce_readonly"]; sent {
						t.Fatalf("enforce_readonly = %v must not be sent", flag)
					}
					prompt, _ := f.starts[0]["prompt"].(string)
					if strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("")) != 1 {
						t.Fatalf("missing or repeated read-only instruction: %q", prompt)
					}
				})
			})
		}
	}
}

func TestReadonlyTaskAllowsAllRuntimesWithoutHardRefusal(t *testing.T) {
	for _, launcher := range []string{"pi", "agy"} {
		t.Run(launcher, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				f.launcherList = readonlyEngineLaunchers()
				task := readonlyTestTask("")
				task.Launcher = launcher
				ctx := context.Background()
				if _, err := s.toolTaskPlan(ctx, "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
					t.Fatalf("launcher %s must not be refused for read-only task: %v", launcher, err)
				}
				synctest.Wait()
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(f.starts) != 1 {
					t.Fatalf("expected 1 start, got %v", f.starts)
				}
				if _, sent := f.starts[0]["enforce_readonly"]; sent {
					t.Fatalf("enforce_readonly must not be sent: %v", f.starts[0])
				}
				prompt, _ := f.starts[0]["prompt"].(string)
				if strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("")) != 1 {
					t.Fatalf("missing or repeated read-only instruction: %q", prompt)
				}
			})
		})
	}
}

func TestReadonlyStartAndRetryUseNormalPermissionsWithoutEnforceReadonly(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(map[bool]string{false: "start", true: "retry"}[retry], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
				ctx := context.Background()
				task := readonlyTestTask("plan")
				task.Launcher = "codex"
				p := &TaskPlan{ID: "plan_readonly_mode", Conversation: "readonly-chat", State: planOpen, Tasks: []PlanTask{task}}
				if retry {
					todo, err := s.createTodo(ctx, task.Title, task.Prompt, p.Conversation, p.ID)
					if err != nil {
						t.Fatal(err)
					}
					if err := s.failTodo(ctx, todo.ID, "Start failed"); err != nil {
						t.Fatal(err)
					}
					p.State, p.Tasks[0].TodoID = planStarted, todo.ID
				}
				if err := s.savePlan(ctx, p); err != nil {
					t.Fatal(err)
				}
				if retry {
					if _, err := s.retryTask(ctx, p.Tasks[0].TodoID); err != nil {
						t.Fatal(err)
					}
				} else if _, err := s.startPlan(ctx, p.ID, nil, false); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if len(f.starts) != 1 || f.starts[0]["permission_mode"] != "default" || f.starts[0]["enforce_readonly"] != nil {
					t.Fatalf("starts=%v, want mode default without enforce_readonly", f.starts)
				}
				prompt, _ := f.starts[0]["prompt"].(string)
				if strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("")) != 1 {
					t.Fatalf("retry lost the instruction: %q", prompt)
				}
			})
		})
	}
}

func TestReadonlyModeLeavesExplicitPlanAndSpawnPermissionsAlone(t *testing.T) {
	for _, spawned := range []bool{false, true} {
		s, f := readonlyTaskService(t)
		f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
		task := readonlyTestTask("plan")
		task.Readonly, task.preservePermission, task.Launcher = spawned, spawned, "codex"
		if _, _, err := s.startTaskAgent(context.Background(), &task, false); err != nil {
			t.Fatal(err)
		}
		if len(f.starts) != 1 || f.starts[0]["permission_mode"] != "plan" {
			t.Fatalf("spawned=%v: ordinary plan permissions changed: %v", spawned, f.starts)
		}
	}
}
