package integration_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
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

func planTaskMachine(t *testing.T, e *readonlyGrantEnv, planID string) string {
	t.Helper()
	row, err := e.store.TaskPlan(t.Context(), planID)
	if err != nil || row == nil {
		t.Fatalf("TaskPlan(%s) = %+v (%v)", planID, row, err)
	}
	var tasks []struct {
		Machine string `json:"machine"`
	}
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) != 1 {
		t.Fatalf("plan tasks = %s (%v)", row.Tasks, err)
	}
	return tasks[0].Machine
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

// A grant recorded on old machine box continues on its current ID box-renamed. Grant binding must persist the canonical ID
// so retry validation, workspace admission and revocation scopes all use the same current machine.
func TestGrantAliasCanonicalizesTaskMachineForRetry(t *testing.T) {
	e, todoID, _, _ := newGrantScopeEnvWith(t, "Retry keeps canonical grant machine", func(d *noReportChannelDevices, h *readonlyFollowupHub) {
		d.aliases = map[string]string{"box": "box-renamed"}
		for i := range h.devices {
			if h.devices[i].ID == "box" {
				h.devices = append(h.devices, assistant.Device{ID: "box-renamed", Name: "Box Renamed", Home: h.devices[i].Home, ScratchWorkspace: true, Online: true, Reachable: true, ClaudeVersion: h.devices[i].ClaudeVersion, Engine: h.devices[i].Engine})
				break
			}
		}
	})
	grant := makeLegacyGrant(e, t, todoID, "")
	e.hub.mu.Lock()
	e.hub.engineCapabilities = true
	e.hub.mu.Unlock()
	startsBefore := e.hub.cleanupStarts()
	planID := startNewWorkspaceContinuationOn(t, e, todoID, grant.ID, "box-renamed", func() { e.store.failHandoff() })
	waitWorkspaceCond(t, "alias grant failed start to settle", func() bool {
		e.store.failuresMu.Lock()
		failures := len(e.store.failures)
		e.store.failuresMu.Unlock()
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return failures >= 1 && e.hub.creates == 1 && len(e.hub.removes) == 1
	})
	if got := planTaskMachine(t, e, planID); got != "box-renamed" {
		t.Fatalf("persisted machine after alias grant = %q, want canonical box-renamed", got)
	}
	clearHandoffFailure(e)
	retryFailedTodo(t, e, todoID)
	waitWorkspaceCond(t, "alias grant retry to recreate the checkout and start", func() bool {
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return e.hub.creates == 2 && e.hub.cleanupStarts() == startsBefore+1
	})
	if got := planTaskMachine(t, e, planID); got != "box-renamed" {
		t.Fatalf("retry persisted stale machine %q, want canonical box-renamed", got)
	}
	cwd, resolved := planTaskWorkspace(t, e, planID)
	if cwd != "/wt/app/fix/cleanup" || resolved == nil || resolved.Machine != "box-renamed" || !resolved.Created || resolved.Path != "/wt/app/fix/cleanup" {
		t.Fatalf("retry workspace machine/path = %q %+v, want canonical box-renamed checkout", cwd, resolved)
	}
}
