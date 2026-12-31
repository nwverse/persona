package integration_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func (d *noReportChannelDevices) CurrentConnectionListed(id string) bool { return d.Has(id) }

func planTaskWorkspace(t *testing.T, e *readonlyGrantEnv, planID string) (cwd string, resolved *assistantwire.TaskWorkspaceResolved) {
	t.Helper()
	row, err := e.store.TaskPlan(t.Context(), planID)
	if err != nil || row == nil {
		t.Fatalf("TaskPlan(%s) = %+v (%v)", planID, row, err)
	}
	var tasks []struct {
		Cwd               string                               `json:"cwd"`
		WorkspaceResolved *assistantwire.TaskWorkspaceResolved `json:"workspace_resolved"`
	}
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) != 1 {
		t.Fatalf("plan tasks = %s (%v)", row.Tasks, err)
	}
	return tasks[0].Cwd, tasks[0].WorkspaceResolved
}

func clearHandoffFailure(e *readonlyGrantEnv) {
	e.store.failuresMu.Lock()
	e.store.handoffErr = nil
	e.store.failuresMu.Unlock()
}

func retryFailedTodo(t *testing.T, e *readonlyGrantEnv, todoID string) {
	t.Helper()
	waitWorkspaceCond(t, "failed task to accept a retry", func() bool {
		code, body := resumeHTTPJSON(t, e.svc, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("POST retry = %d: %s", code, body)
		}
		var view struct {
			Todo struct {
				DoneAt *string `json:"done_at"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(body, &view); err != nil {
			t.Fatalf("retry response = %s: %v", body, err)
		}
		return view.Todo.DoneAt == nil
	})
}

func TestPreLaunchFailureClearsCreatedWorktreeAndRetryRecreates(t *testing.T) {
	e, todoID, _, _ := newGrantScopeEnv(t, "Retry recreates removed checkout")
	grant := makeLegacyGrant(e, t, todoID, "")
	e.hub.mu.Lock()
	e.hub.engineCapabilities = true
	e.hub.mu.Unlock()
	startsBefore := e.hub.cleanupStarts()
	planID := startLegacyNewWorkspaceContinuation(t, e, todoID, grant.ID, func() { e.store.failHandoff() })
	waitWorkspaceCond(t, "fresh worktree to be removed after handoff failure", func() bool {
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return len(e.hub.removes) == 1 && e.hub.creates == 1
	})
	waitWorkspaceCond(t, "failed start to settle", func() bool { return e.store.lastFailure() != "" })
	cwd, resolved := planTaskWorkspace(t, e, planID)
	if cwd != "/code/app" || resolved != nil && resolved.Created {
		t.Fatalf("failed start kept deleted checkout prepared: cwd=%q resolved=%+v", cwd, resolved)
	}
	clearHandoffFailure(e)
	retryFailedTodo(t, e, todoID)
	waitWorkspaceCond(t, "retry to recreate the checkout and start", func() bool {
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return e.hub.creates == 2 && e.hub.cleanupStarts() == startsBefore+1
	})
	e.hub.mu.Lock()
	removes := len(e.hub.removes)
	e.hub.mu.Unlock()
	if removes != 1 {
		t.Fatalf("successful retry removed its recreated worktree: removes=%d", removes)
	}
	cwd, resolved = planTaskWorkspace(t, e, planID)
	if cwd != "/wt/app/fix/cleanup" || resolved == nil || !resolved.Created || resolved.Path != "/wt/app/fix/cleanup" {
		t.Fatalf("recreated checkout was not saved: cwd=%q resolved=%+v", cwd, resolved)
	}
}

func TestPreLaunchFailureKeepsPreexistingCreatedCheckoutOnRetry(t *testing.T) {
	e, todoID, _, _ := newGrantScopeEnv(t, "Retry keeps preexisting checkout")
	grant := makeLegacyGrant(e, t, todoID, "")
	e.hub.mu.Lock()
	e.hub.engineCapabilities = true
	e.hub.removeErr = errors.New("worktree busy")
	e.hub.mu.Unlock()
	planID := startLegacyNewWorkspaceContinuation(t, e, todoID, grant.ID, func() { e.store.failHandoff() })
	waitWorkspaceCond(t, "first removal attempt to fail and the task to fail", func() bool {
		e.store.failuresMu.Lock()
		failures := len(e.store.failures)
		e.store.failuresMu.Unlock()
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return failures >= 1 && len(e.hub.removes) == 1
	})
	cwd, resolved := planTaskWorkspace(t, e, planID)
	if cwd != "/wt/app/fix/cleanup" || resolved == nil || !resolved.Created {
		t.Fatalf("failed removal lost the created checkout: cwd=%q resolved=%+v", cwd, resolved)
	}
	e.hub.mu.Lock()
	e.hub.removeErr = nil
	e.hub.mu.Unlock()
	retryFailedTodo(t, e, todoID)
	waitWorkspaceCond(t, "retry pre-launch failure to settle without removing the checkout", func() bool {
		e.store.failuresMu.Lock()
		defer e.store.failuresMu.Unlock()
		return len(e.store.failures) >= 2
	})
	e.hub.mu.Lock()
	removes, creates := len(e.hub.removes), e.hub.creates
	e.hub.mu.Unlock()
	if removes != 1 || creates != 1 {
		t.Fatalf("retry removed or recreated the preexisting checkout: removes=%d creates=%d", removes, creates)
	}
	if cwd, resolved := planTaskWorkspace(t, e, planID); cwd != "/wt/app/fix/cleanup" || resolved == nil || !resolved.Created {
		t.Fatalf("preexisting checkout was lost on retry failure: cwd=%q resolved=%+v", cwd, resolved)
	}
}
