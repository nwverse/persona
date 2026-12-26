package integration_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// slowRepoHub has a computer that takes a while for each answer. /work/link there is a link to /data/real.
type slowRepoHub struct {
	*intTestHub
	after time.Duration
	lock  sync.Mutex
	repos bool // every folder is a repository
	asked []string
}

func (h *slowRepoHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Device != "low-disk" {
		return h.intTestHub.DeviceCall(ctx, call)
	}
	h.lock.Lock()
	h.asked = append(h.asked, call.Method)
	repos := h.repos
	h.lock.Unlock()
	select {
	case <-time.After(h.after):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var in struct{ Cwd, Path string }
	_ = json.Unmarshal(call.Params, &in)
	real := func(path string) string { return strings.Replace(path, "/work/link", "/data/real", 1) }
	switch call.Method {
	case "worktree.status":
		if !repos {
			return json.Marshal(proto.WorktreeStatus{})
		}
		return json.Marshal(proto.WorktreeStatus{Path: real(in.Cwd), Branch: "main"})
	case "workspace.resolve":
		return json.Marshal(proto.Workspace{Cwd: real(in.Path), Available: true})
	case assistant.DeviceWorktreePrepare:
		return json.Marshal(proto.WorktreePrepare{Path: "/work/trees"})
	case assistant.DeviceSessionStart:
		return json.RawMessage(`{"session_id":"worker-1","ok":true}`), nil
	case proto.MethodGitStatus:
		return json.Marshal(proto.RepositoryIdentity{Version: 1, IsRepo: true, PathResolved: true, Cwd: in.Cwd, Root: in.Cwd, CommonDir: "/work/repo/.git", CommonDirFingerprintSupported: true, CommonDirFingerprint: "id", Origin: "file:/work/upstream.git"})
	}
	return h.intTestHub.DeviceCall(ctx, call)
}

func (h *slowRepoHub) questions() string {
	h.lock.Lock()
	defer h.lock.Unlock()
	return strings.Join(h.asked, ", ")
}

func (h *slowRepoHub) become(repos bool) {
	h.lock.Lock()
	defer h.lock.Unlock()
	h.repos, h.asked = repos, nil
}

// slowCard is the Start card of one task on that computer.
type slowCard struct {
	t           *testing.T
	hub         *slowRepoHub
	svc         *assistant.Service
	edits       []map[string]any
	permissions json.RawMessage
}

func newSlowCard(t *testing.T, prefer string, repos bool, after time.Duration, task map[string]any) *slowCard {
	t.Helper()
	st := &intMemStore{MemStore: &platformtest.MemStore{}, planUpdated: make(chan db.TaskPlanRow, 64), placementAdded: make(chan struct{}, 1)}
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "hub-box", "main": "main-sess", "orchestration_policy": "autonomous", "prompt_direct": false, "task_workspace_preference": prefer}); err != nil {
		t.Fatal(err)
	}
	hub := &slowRepoHub{intTestHub: newIntTestHub(), after: after, repos: repos}
	hub.mu.Lock()
	hub.launchers["low-disk"] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
	for _, other := range []string{"hub-box", "healthy-disk"} { // no task here may start on them
		hub.launchers[other] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}}
	}
	hub.mu.Unlock()
	row := map[string]any{"title": "Journal", "prompt": "Write a journal", "cwd": "/work/repo", "machine": "low-disk", "role": "worker", "launcher": "codex", "capability": "full", "permission": proto.ModeBypass}
	maps.Copy(row, task)
	raw, _ := json.Marshal([]map[string]any{row})
	now := time.Now().UTC()
	if err := st.CreateTaskPlan(t.Context(), db.TaskPlanRow{ID: "plan_slow", Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: hub, Devices: newIntTestDevices(hub.intTestHub), Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: func(string, ...any) {}})
	return &slowCard{t: t, hub: hub, svc: svc}
}

func (c *slowCard) post(what string, body map[string]any) (code int, permissions json.RawMessage, ready int) {
	if c.edits != nil {
		body["tasks"] = c.edits
	}
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_slow/permission-"+what, strings.NewReader(string(data)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	c.svc.ServeHTTP(rec, req)
	var review struct {
		Permissions json.RawMessage `json:"permissions"`
		Ready       int             `json:"ready_count"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &review)
	return rec.Code, review.Permissions, review.Ready
}

// look opens the card, and checks it again until it can start.
func (c *slowCard) look() {
	c.t.Helper()
	for range 3 {
		_, permissions, ready := c.post("preview", map[string]any{})
		if c.permissions = permissions; ready == 1 {
			return
		}
	}
	c.t.Fatalf("the card is never ready; asked %s", c.hub.questions())
}

func (c *slowCard) start(want int) {
	c.t.Helper()
	code, now, _ := c.post("start", map[string]any{"permissions": c.permissions})
	if code != want {
		c.t.Errorf("Start: %d, want %d; asked %s", code, want, c.hub.questions())
	}
	if code == http.StatusConflict && string(now) == string(c.permissions) {
		c.t.Error("the refusal shows the old card")
	}
}

// A new worktree needs so many answers, one after the other, that a computer which takes two seconds for each cannot give
// them all in one check. Each look at the card keeps some for the next. A card that says it can start does start, however
// long ago its first answers came.
func TestStartGoesThroughOnceTheCardIsReady(t *testing.T) {
	t.Parallel()
	c := newSlowCard(t, "prefer-new", true, 1900*time.Millisecond, nil)
	c.look()
	c.start(http.StatusOK)
}

// Start does not go by what the card has kept of a folder: whichever folder its check used, on whichever computer, it asks
// about that one again. When it is a repository now, or none any more, Start is refused once, and the new card starts.
func TestStartSeesAChangedFolder(t *testing.T) {
	saved := func(mode, cwd, path string) map[string]any { // as task_plan saves a task whose workspace it chose
		return map[string]any{"cwd": cwd, "workspace": map[string]any{"mode": mode, "existing": cwd}, "workspace_inferred": true, "workspace_resolved": map[string]any{"machine": "low-disk", "path": path}}
	}
	for name, tc := range map[string]struct {
		task  map[string]any
		repos bool // at the look
		after time.Duration
		edits []map[string]any
	}{
		"on a fixed computer":        {nil, false, 0, nil},
		"on a slow one":              {nil, false, 1900 * time.Millisecond, nil},
		"no repository any more":     {nil, true, 0, nil},
		"as task_plan saves it":      {saved("none", "/work/repo", "/work/repo"), false, 0, nil},
		"on no fixed computer":       {map[string]any{"machine": ""}, false, 0, nil},
		"behind a link":              {saved("existing", "/work/link", "/data/real"), true, 0, nil},
		"another chosen on the card": {saved("none", "/work/repo", "/work/repo"), false, 0, []map[string]any{{"cwd": "/work/other"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newSlowCard(t, "", tc.repos, tc.after, tc.task)
			c.edits = tc.edits
			c.look()
			c.hub.become(!tc.repos)
			c.start(http.StatusConflict)
			c.look()
			c.start(http.StatusOK)
		})
	}
}
