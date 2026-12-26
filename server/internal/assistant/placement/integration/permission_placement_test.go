package integration_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task that names no computer but names a capability is placed by its Start card only on a computer whose launcher
// can start it. healthy-disk, which placement prefers, lists a Codex launcher without Full access; the card offers the
// task on low-disk in Full access rather than a task nobody can start, and does not lower the mode to fit.
func TestStartCardPlacesTaskOnlyWhereItsModeStarts(t *testing.T) {
	svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
	hub.mu.Lock()
	for _, id := range []string{"hub-box", "low-disk", "healthy-disk"} {
		hub.launchers[id] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
	}
	hub.launchers["healthy-disk"][0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
	hub.launchers["hub-box"][0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
	hub.mu.Unlock()
	review := placedReview(t, svc, st, nil)
	if p := review.Permissions[0]; p.Machine != "low-disk" || p.Reason != "" || p.Effective != proto.ModeBypass {
		t.Fatalf("placed review = %+v, want Full access on low-disk, the computer whose launcher takes it", p)
	}
}

// placedReview is the Start card's check of a task that names no computer, with more of its fields.
func placedReview(t *testing.T, svc http.Handler, st *intMemStore, more map[string]any) (review assistantwire.PlanPermissionReview) {
	t.Helper()
	task := map[string]any{
		"title": "Journal", "prompt": "Write a journal", "cwd": "/work/repo", "role": "worker",
		"launcher": "codex", "capability": "full", "permission": proto.ModeBypass,
	}
	maps.Copy(task, more)
	raw, err := json.Marshal([]map[string]any{task})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateTaskPlan(t.Context(), db.TaskPlanRow{ID: "plan_place_full", Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_place_full/permission-preview", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("permission preview = %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	return review
}

// The computer that placement prefers does not answer. All are asked at the same time, so the card is placed on one that
// does, though that one is not quick either, and says which was silent. A computer that the task may not run on is not
// asked at all.
func TestStartCardPassesOverASilentComputer(t *testing.T) {
	for name, tc := range map[string]struct {
		more       map[string]any
		unanswered []string
		within     time.Duration
	}{
		"any computer":       {nil, []string{"Healthy Disk"}, 9 * time.Second},
		"not the silent one": {map[string]any{"placement_constraints": map[string]any{"candidate_machines": []string{"hub-box", "low-disk"}}}, nil, 4 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, hub, _, st := newIntegrationService(t, map[string]any{"enabled": true})
			hub.mu.Lock()
			hub.after, hub.asked = map[string]time.Duration{"healthy-disk": -1, "low-disk": 400 * time.Millisecond}, map[string]int{}
			for _, id := range []string{"hub-box", "low-disk", "healthy-disk"} {
				hub.launchers[id] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
			}
			hub.launchers["hub-box"][0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
			hub.mu.Unlock()
			start := time.Now()
			review := placedReview(t, svc, st, tc.more)
			if p := review.Permissions[0]; p.Machine != "low-disk" || p.Reason != "" || time.Since(start) > tc.within {
				t.Errorf("after %s: %+v, want it ready on low-disk", time.Since(start), p)
			}
			hub.mu.Lock()
			defer hub.mu.Unlock()
			if !slices.Equal(review.Unanswered, tc.unanswered) || (hub.asked["healthy-disk"] > 0) != (tc.unanswered != nil) {
				t.Errorf("unanswered %v, the silent computer was asked %d times", review.Unanswered, hub.asked["healthy-disk"])
			}
		})
	}
}
