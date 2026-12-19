//go:build !assistant_shard || assistant_task

package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func permissionRequest(t *testing.T, s *Service, path string, in planStartInput, status int) planPermissionReview {
	t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/batch/"+path, bytes.NewReader(data))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s: got %d, want %d: %s", path, w.Code, status, w.Body.String())
	}
	var result planPermissionReview
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestBatchPermissionPartialStartAndResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, calls := scratchTaskService(t)
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Agent: "codex"})
		p := &TaskPlan{ID: "batch", Conversation: "conv", State: planOpen, CreatedAt: time.Now(), UpdatedAt: time.Now(),
			Tasks: []PlanTask{
				{Title: "Trip", Prompt: "Plan a trip", Machine: "box", Launcher: "claude", Permission: proto.ModeBypass, Workspace: &TaskWorkspace{Mode: workspaceScratch}, ReservedTodoID: "todo_trip"},
				{Title: "Journal", Prompt: "Write a journal", Machine: "box", Launcher: "codex", Permission: proto.ModeDefault, Workspace: &TaskWorkspace{Mode: workspaceScratch}, ReservedTodoID: "todo_journal"},
			},
		}
		ctx := t.Context()
		mustDo(t, s.savePlan(ctx, p))
		review := permissionRequest(t, s, "permission-preview", planStartInput{}, 200)
		if review.ReadyCount != 1 || review.BlockedCount != 1 || review.Permissions[0].Effective != proto.ModeBypass || review.Permissions[1].Reason != "unsupported" {
			t.Fatalf("review = %+v", review)
		}
		for _, call := range *calls {
			if !call.DryRun {
				t.Fatal("preview created a workspace")
			}
		}
		in := planStartInput{Permissions: review.Permissions}
		permissionRequest(t, s, "permission-start", in, 409)
		permissionRequest(t, s, "permission-start", planStartInput{StartReadyOnly: true}, 409)
		in.StartReadyOnly = true
		permissionRequest(t, s, "permission-start", in, 200)
		synctest.Wait()
		got, err := s.loadPlan(ctx, p.ID)
		if err != nil || got.State != planStarted || got.Tasks[0].TodoID != "todo_trip" || got.Tasks[0].PermissionConfirmation == nil || got.Tasks[1].TodoID != "" || !got.Tasks[1].PermissionDeferred || got.Tasks[1].Skipped || got.Tasks[1].OwnerStarted {
			t.Fatalf("invalid partial admission: %+v %v", got, err)
		}
		if len(f.starts) != 1 || f.starts[0]["permission_mode"] != proto.ModeBypass {
			t.Fatalf("starts=%v error=%s", f.starts, got.Tasks[0].Error)
		}
		if pending, err := s.openTaskPlans(ctx); err != nil || len(pending) != 1 {
			t.Fatalf("pending plans = %v, %v", pending, err)
		}
		permissionRequest(t, s, "permission-start", in, 409)
		permissionRequest(t, s, "start", planStartInput{}, 200)
		resume := planStartInput{Tasks: []PlanTask{{Title: "Ignored", Permission: proto.ModeDefault}, {Permission: proto.ModeBypass}}}
		review = permissionRequest(t, s, "permission-preview", resume, 200)
		if review.ReadyCount != 1 || review.BlockedCount != 0 || review.Permissions[0].Revision != "" || review.Permissions[1].Effective != proto.ModeBypass {
			t.Fatalf("resume review=%+v", review)
		}
		resume.Permissions = review.Permissions
		permissionRequest(t, s, "permission-start", resume, 200)
		synctest.Wait()
		got, err = s.loadPlan(ctx, p.ID)
		if err != nil || hasDeferredPermissions(got) || got.Tasks[0].Title != "Trip" || got.Tasks[0].TodoID != "todo_trip" || got.Tasks[1].TodoID != "todo_journal" || got.Tasks[1].PermissionSource != "once" {
			t.Fatalf("resume failed: %v %+v", err, got)
		}
		if len(f.starts) != 2 || f.starts[1]["permission_mode"] != proto.ModeBypass {
			t.Fatalf("starts=%v error=%s", f.starts, got.Tasks[1].Error)
		}
		if pending, err := s.openTaskPlans(ctx); err != nil || len(pending) > 0 {
			t.Fatalf("pending plans = %v, %v", pending, err)
		}
		permissionRequest(t, s, "permission-start", resume, 200)
		synctest.Wait()
		if len(f.starts) != 2 {
			t.Fatalf("replay started more tasks: %v", f.starts)
		}
		if err := s.checkRetryPermissions(ctx, got.Tasks[0]); err != nil {
			t.Fatal(err)
		}
		got.Tasks[0].Launcher = "codex"
		if err := s.checkRetryPermissions(ctx, got.Tasks[0]); !errors.Is(err, errExecutionPermissionChanged) {
			t.Fatalf("changed retry not refused: %v", err)
		}
	})
}

func TestBatchPermissionUnverifiedTargetPauses(t *testing.T) {
	s, f, _ := scratchTaskService(t)
	p := &TaskPlan{ID: "batch", Conversation: "conv", State: planOpen, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Tasks: []PlanTask{{Title: "Check", Prompt: "Check the logs", Machine: "missing-box", Launcher: "claude", Permission: proto.ModeBypass, Workspace: &TaskWorkspace{Mode: workspaceScratch}}}}
	mustDo(t, s.savePlan(t.Context(), p))
	review := permissionRequest(t, s, "permission-preview", planStartInput{}, 200)
	if review.ReadyCount != 0 || review.BlockedCount != 1 || review.Permissions[0].Reason != "unverified" {
		t.Fatalf("unverified review = %+v", review)
	}
	for _, in := range []planStartInput{{Permissions: review.Permissions}, {Permissions: review.Permissions, StartReadyOnly: true}} {
		permissionRequest(t, s, "permission-start", in, 409)
	}
	got, err := s.loadPlan(t.Context(), p.ID)
	if err != nil || got.State != planOpen || len(f.starts) > 0 {
		t.Fatalf("unverified preview started a task: %+v, %v", got, err)
	}
}

func TestRetryPermissionReverification(t *testing.T) {
	s, f := launcherRetryHub(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "work2", Agent: "claude"}}
	f.mu.Unlock()
	res, err := s.toolTaskPlan(t.Context(), "conv1", json.RawMessage(`{"tasks":[{"title":"Repair","prompt":"Repair the code","machine":"box","cwd":"/code/app","launcher":"claude","permission":"bypassPermissions"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.loadPlan(t.Context(), planID(t, res))
	if err != nil {
		t.Fatal(err)
	}
	review, err := s.reviewPlanPermissions(ownerStart(t.Context()), p, nil, planStartOptions{})
	if err != nil || review.ReadyCount != 1 || review.Permissions[0].Reason != "" || review.Permissions[0].Effective != proto.ModeBypass {
		t.Fatalf("review = %+v, err = %v", review, err)
	}
	f.setFailStart(errDiskFull)
	if _, err := s.startPlanWithOptions(ownerStart(t.Context()), p.ID, nil, false, planStartOptions{permissions: review.Permissions}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the confirmed start to fail", func() bool { return onlyTodo(s).StartError != "" && s.taskStarting.Load() == 0 })
	todo := onlyTodo(s)
	before := len(startsOf(f))
	status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/retry", "en", `{"launcher":"work2"}`)
	if status != http.StatusConflict || body["code"] != "execution_permission_changed" {
		t.Fatalf("changed target retry = %d %v", status, body)
	}
	if got := onlyTodo(s); got.ID != todo.ID || got.DoneAt == nil || got.StartError == "" || len(startsOf(f)) != before {
		t.Fatalf("refused retry changed the failed start: %+v, starts %d -> %d", got, before, len(startsOf(f)))
	}
	p, err = s.loadPlan(t.Context(), p.ID)
	if err != nil || p.Tasks[0].PermissionConfirmation == nil || p.Tasks[0].Error == "" {
		t.Fatalf("confirmed plan changed: %+v, %v", p, err)
	}
	f.setFailStart(nil)
	if status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/retry", "en", `{"launcher":"claude"}`); status != http.StatusOK {
		t.Fatalf("same-target retry = %d %v", status, body)
	}
	waitFor(t, "the retried start", func() bool { return len(startsOf(f)) > before })
	if last := startsOf(f)[len(startsOf(f))-1]; last["launcher"] != "claude" || last["permission_mode"] != proto.ModeBypass {
		t.Fatalf("retry did not keep the confirmed permission: %v", last)
	}
}

func TestBatchPermissionPreviewGuards(t *testing.T) {
	s, f, _ := scratchTaskService(t)
	p := &TaskPlan{ID: "batch", Conversation: "conv", State: planOpen, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Tasks: []PlanTask{
			{Title: "A", Prompt: "A", Machine: "box", Launcher: "claude", Permission: proto.ModeBypass, Workspace: &TaskWorkspace{Mode: workspaceScratch}, ReservedTodoID: "todo_a", PartOf: "todo_b"},
			{Title: "B", Prompt: "B", Machine: "box", Launcher: "claude", Permission: proto.ModeBypass, Workspace: &TaskWorkspace{Mode: workspaceScratch}, ReservedTodoID: "todo_b", After: []string{"todo_c"}},
			{Title: "C", Prompt: "C", Machine: "box", Launcher: "claude", Permission: proto.ModePlan, Workspace: &TaskWorkspace{Mode: workspaceScratch}, ReservedTodoID: "todo_c", Readonly: true},
		}}
	mustDo(t, s.savePlan(t.Context(), p))
	edits := planStartInput{Tasks: []PlanTask{{}, {}, {Permission: proto.ModeBypass}}}
	blocked := permissionRequest(t, s, "permission-preview", edits, 200)
	if blocked.ReadyCount != 0 || blocked.BlockedCount != 3 || blocked.Permissions[0].Reason != "blocked_dependency" || blocked.Permissions[1].Reason != "blocked_dependency" || blocked.Permissions[2].Reason != "readonly" {
		t.Fatalf("dependencies = %+v", blocked)
	}
	edits.Permissions, edits.StartReadyOnly = blocked.Permissions, true
	permissionRequest(t, s, "permission-start", edits, 409)
	in := planStartInput{SkipIndices: []int{0, 1}}
	review := permissionRequest(t, s, "permission-preview", in, 200)
	if review.ReadyCount != 1 || review.BlockedCount != 0 || review.Permissions[2].Effective != proto.ModePlan {
		t.Fatalf("readonly preview = %+v", review)
	}
	in.Permissions = review.Permissions
	in.Permissions[2].Effective = proto.ModeBypass
	permissionRequest(t, s, "permission-start", in, 409)
	in.Permissions[2].Effective = proto.ModePlan
	in.Tasks = []PlanTask{{}, {}, {Prompt: "Different prompt"}}
	permissionRequest(t, s, "permission-start", in, 409)
	in.AllowOverlapIndices = []int{1}
	permissionRequest(t, s, "permission-preview", in, 400)
	got, err := s.loadPlan(t.Context(), p.ID)
	if err != nil || got.State != planOpen || len(f.starts) > 0 || got.Tasks[0].Skipped || got.Tasks[2].Permission != proto.ModePlan {
		t.Fatalf("refusal persisted an edit: %+v %v", got, err)
	}
	for _, path := range []string{"permission-preview", "permission-start"} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/batch/"+path, nil)
		r.Header.Set(RoleHeader, "readonly")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("read-only %s = %d", path, w.Code)
		}
	}
}

func TestBatchPermissionAutoPlacement(t *testing.T) {
	s, f, d := admissionHub(t)
	healthyIdle(d)
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
	f.ownModels = true
	p := &TaskPlan{ID: "batch", Conversation: "conv", State: planOpen, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Tasks: []PlanTask{{Title: "A", Prompt: "A", Launcher: "claude", Cwd: "~/work", Permission: proto.ModeBypass, Workspace: &TaskWorkspace{Mode: workspaceNone}}}}
	mustDo(t, s.savePlan(t.Context(), p))
	review := permissionRequest(t, s, "permission-preview", planStartInput{}, 200)
	if review.ReadyCount != 1 || review.Permissions[0].Machine != "idle" || review.Permissions[0].Workspace != "/home/me/work" {
		t.Fatalf("auto review = %+v", review)
	}
	if len(s.admission.machineClaims) > 0 || len(f.starts) > 0 {
		t.Fatal("preview claimed a machine")
	}
	d.samples["idle"] = admissionSample(99, 16<<30, 15<<30, 40)
	permissionRequest(t, s, "permission-start", planStartInput{Permissions: review.Permissions}, 409)
	got, err := s.loadPlan(t.Context(), p.ID)
	if err != nil || got.State != planOpen || got.Tasks[0].Machine != "" || len(f.starts) > 0 {
		t.Fatalf("stale auto preview persisted: %+v, %v", got, err)
	}
}

func TestBatchPermissionFirstPipelineStage(t *testing.T) {
	s, f, _ := newProfileTaskService(t)
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}}
	enablePipeline(t, s, nil)
	empty := ""
	tasks := []PlanTask{{
		Title: "Book", Prompt: "Review and edit this book", Machine: "box", Launcher: "codex", Cwd: "/code/app",
		Permission: proto.ModeBypass, CallerPermission: &empty, Workspace: &TaskWorkspace{Mode: workspaceNone},
		RolePipeline: &assistantwire.RolePipelinePlanSpec{Enabled: true, Stages: []assistantwire.RolePipelineStage{
			{Role: "@codeinsight", Prompt: "Read the text and make suggestions.", ReadOnly: true},
			{Role: "@dev", Prompt: "Edit the book."},
		}},
	}}
	p := &TaskPlan{ID: "batch", Conversation: "conv", State: planOpen, CreatedAt: time.Now(), UpdatedAt: time.Now(), Tasks: tasks}
	ctx := ownerStart(t.Context())
	review, err := s.reviewPlanPermissions(ctx, p, nil, planStartOptions{})
	if err != nil || review.ReadyCount != 1 || review.Permissions[0].RoleID != "codeinsight" || review.Permissions[0].Effective != proto.ModePlan || review.Permissions[0].Launcher != "claude" {
		t.Fatalf("role preview=%+v err=%v", review, err)
	}
	opts := planStartOptions{permissions: review.Permissions}
	mustDo(t, s.confirmPlanPermissions(ctx, p, nil, &opts))
	task := p.Tasks[0]
	if readonly, ok := opts.pipelineReadonly[0]; !ok || readonly || !task.Readonly || task.Tier != "codeinsight" || task.Permission != proto.ModePlan || task.PermissionConfirmation == nil {
		t.Fatalf("stage applied incorrectly: readonly=%v, stage=%+v", opts.pipelineReadonly, task)
	}
}

func TestBatchPermissionSaveKeepsConcurrentSibling(t *testing.T) {
	s, _ := newTaskService(t)
	ctx := t.Context()
	p := &TaskPlan{ID: "batch", Conversation: "conv", State: planStarted, CreatedAt: time.Now(), UpdatedAt: time.Now(), Tasks: []PlanTask{
		{TodoID: "running", Title: "Sibling"}, {Title: "Admitted", After: []string{"running"}},
	}}
	mustDo(t, s.savePlan(ctx, p))
	mustDo(t, s.patchPlanTask(ctx, p.ID, 0, func(task *PlanTask) {
		task.NativePermission = proto.ModeBypass
		task.StartPermission = proto.ModeBypass
	}))
	p.Tasks[1].TodoID = "next"
	saved, err := s.saveAdmittedTasks(ctx, p, planStartOptions{excluded: map[int]bool{0: true}})
	if err != nil || !saved {
		t.Fatalf("save=%v err=%v", saved, err)
	}
	got, err := s.loadPlan(ctx, p.ID)
	if err != nil || got.Tasks[0].NativePermission != proto.ModeBypass || got.Tasks[0].StartPermission != proto.ModeBypass || got.Tasks[1].TodoID != "next" || len(got.Tasks[1].After) != 1 || got.Tasks[1].After[0] != "running" {
		t.Fatalf("lost binding: %+v err=%v", got, err)
	}
}
