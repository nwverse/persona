package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type planRepoConflictStore struct {
	*dispositionTestStore
	links map[string][]string
}

func (s *planRepoConflictStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	set := repository.TaskSet{TodoID: id}
	for _, url := range s.links[id] {
		set.Repositories = append(set.Repositories, repository.TaskRepository{Links: []repository.TaskLink{{CanonicalURL: url}}})
	}
	return set, nil
}

func (s *planRepoConflictStore) CreateTodoWithRepositories(ctx context.Context, row db.TodoRow, _ repository.CreateBindings) error {
	return s.CreateTodo(ctx, row)
}

func (s *planRepoConflictStore) SetTodoRepositories(_ context.Context, id string, _ repository.SetInput) (repository.TaskSet, error) {
	return s.TodoRepositories(context.Background(), id)
}

func (s *planRepoConflictStore) SetTodoRepositoryLinks(_ context.Context, id, _ string, _ repository.LinksInput) (repository.TaskSet, error) {
	return s.TodoRepositories(context.Background(), id)
}

// Sharing a repository link no longer blocks Start: the link is an advisory hint.
func TestRepositoryLinkIsAdvisoryAtStart(t *testing.T) {
	const link = "https://github.com/example/project/issues/42"
	st := &planRepoConflictStore{dispositionTestStore: newDispositionTestStore(), links: map[string][]string{}}
	now := time.Now().UTC()
	if err := st.CreateTodo(t.Context(), db.TodoRow{
		ID: "todo_repo_conflict", Title: "Existing unrelated work", Origin: "conv1", ItemType: db.ItemTypeTask,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := newReadonlyFollowupServiceStore(t, st)
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Follow up issue 42", "goal": "Investigate the linked issue", "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"readonly": false, "owner_step": "irreversible", "why": "Check the issue",
		"prompt": "Investigate " + link, "done_when": []string{"Issue findings reported"},
	}}})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("no plan id in %s", out)
	}

	// The link appears after planning; Start only warns and starts the task.
	st.links["todo_repo_conflict"] = []string{link}
	if code, body := resumeHTTPJSON(t, s, http.MethodGet, taskPlansPath+planID, nil); code != http.StatusOK {
		t.Fatalf("GET stored plan = %d %s", code, body)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-preview", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("permission preview = %d %s", code, body)
	}
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(body, &review); err != nil {
		t.Fatal(err)
	}
	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-start", map[string]any{
		"permissions": review.Permissions,
	})
	if code != http.StatusOK {
		t.Fatalf("Start = %d %s, want the advisory link to allow Start", code, body)
	}
	var started struct {
		Plan *assistant.TaskPlan `json:"plan"`
	}
	if err := json.Unmarshal(body, &started); err != nil || started.Plan == nil || started.Plan.State != "started" {
		t.Fatalf("decode started plan: %v %s", err, body)
	}
}

// A same-title, same-directory task whose Agent is still running is the blocking overlap; the Start response and the
// broadcast must both use the stored plan, including the permission attempt.
func TestRunningSameWorkConflictBroadcastUsesStoredPlan(t *testing.T) {
	const title = "Follow up issue 42"
	const link = "https://github.com/example/project/issues/42"
	st := &planRepoConflictStore{dispositionTestStore: newDispositionTestStore(), links: map[string][]string{}}
	s, h := newReadonlyFollowupServiceStore(t, st)
	aID, aSession := startReadonlyAudit(t, s, h, title, false)
	h.resumeFakeHub.mu.Lock()
	for i := range h.resumeFakeHub.sessions["box"] {
		if h.resumeFakeHub.sessions["box"][i].SessionID == aSession {
			h.resumeFakeHub.sessions["box"][i].Status = "working"
			h.resumeFakeHub.sessions["box"][i].State = "working"
		}
	}
	h.resumeFakeHub.mu.Unlock()
	st.links[aID] = []string{link}

	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": title, "goal": "Investigate the linked issue", "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"readonly": false, "owner_step": "irreversible", "why": "Check the issue",
		"prompt": "Investigate " + link, "done_when": []string{"Issue findings reported"},
	}}})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("no plan id in %s", out)
	}

	code, body := resumeHTTPJSON(t, s, http.MethodGet, taskPlansPath+planID, nil)
	if code != http.StatusOK {
		t.Fatalf("GET stored plan = %d %s", code, body)
	}
	var stored struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(body, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Plan.Tasks) != 1 || stored.Plan.Tasks[0].Title != title {
		t.Fatalf("unexpected stored plan before Start: %+v", stored.Plan.Tasks)
	}

	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-preview", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("permission preview = %d %s", code, body)
	}
	var review assistantwire.PlanPermissionReview
	if err := json.Unmarshal(body, &review); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	broadcastBeforeStart := len(h.broadcasts)
	h.mu.Unlock()
	code, body = resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/permission-start", map[string]any{
		"permissions": review.Permissions,
	})
	if code != http.StatusConflict {
		t.Fatalf("Start = %d %s, want 409 for the running same-scope overlap", code, body)
	}
	var conflict struct{ Plan *assistant.TaskPlan }
	if err := json.Unmarshal(body, &conflict); err != nil || conflict.Plan == nil || len(conflict.Plan.Tasks) != 1 {
		t.Fatalf("decode conflict: %v %s", err, body)
	}
	if conflict.Plan.Tasks[0].PermissionConfirmation == nil {
		t.Fatalf("409 response did not retain the request attempt: %+v", conflict.Plan.Tasks[0])
	}

	broadcast := assertPlanBroadcastOverlaps(t, h, planID, 1, broadcastBeforeStart)
	assertPlanBroadcastMatchesStored(t, broadcast, &stored.Plan)
}
