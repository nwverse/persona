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
	"github.com/nwverse/persona/server/internal/rpc"
)

// slowRepoHub has a computer that takes a while for each answer.
type slowRepoHub struct {
	*intTestHub
	after time.Duration
	lock  sync.Mutex
	folders
	asked []string
}

type folders struct {
	repos bool   // every folder is a repository
	link  string // where /work/link leads; "": there is no such folder
	mute  bool   // it does not say where a folder is, nor in which repository
}

func (h *slowRepoHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Device != "low-disk" {
		return h.intTestHub.DeviceCall(ctx, call)
	}
	h.lock.Lock()
	h.asked = append(h.asked, call.Method)
	now := h.folders
	h.lock.Unlock()
	after := time.After(h.after)
	if now.mute && (call.Method == "worktree.status" || call.Method == "workspace.resolve") {
		after = nil
	}
	select {
	case <-after:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var in struct{ Cwd, Path string }
	_ = json.Unmarshal(call.Params, &in)
	real := func(path string) string { return strings.Replace(path, "/work/link", now.link, 1) }
	switch call.Method {
	case "worktree.status":
		if !now.repos {
			return json.Marshal(proto.WorktreeStatus{})
		}
		return json.Marshal(proto.WorktreeStatus{Path: real(in.Cwd), Branch: "main"})
	case "workspace.resolve":
		if real(in.Path) == "" {
			return nil, &rpc.Error{Message: "resolve workspace directory: lstat /work/link: no such file or directory"} // as a node says it
		}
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

func (h *slowRepoHub) become(now folders) {
	h.lock.Lock()
	defer h.lock.Unlock()
	h.folders, h.asked = now, nil
}

// slowCard is the Start card of one task on that computer.
type slowCard struct {
	t           *testing.T
	hub         *slowRepoHub
	svc         *assistant.Service
	store       *intMemStore
	edits       []map[string]any
	permissions json.RawMessage
	said        string // the last answer, whole
}

func newSlowCard(t *testing.T, prefer string, now folders, after time.Duration, task map[string]any) *slowCard {
	t.Helper()
	st := &intMemStore{MemStore: &platformtest.MemStore{}, planUpdated: make(chan db.TaskPlanRow, 64), placementAdded: make(chan struct{}, 1)}
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "hub-box", "main": "main-sess", "orchestration_policy": "autonomous", "prompt_direct": false, "task_workspace_preference": prefer}); err != nil {
		t.Fatal(err)
	}
	hub := &slowRepoHub{intTestHub: newIntTestHub(), after: after, folders: now}
	hub.mu.Lock()
	hub.launchers["low-disk"] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
	for _, other := range []string{"hub-box", "healthy-disk"} { // no task here may start on them
		hub.launchers[other] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}}
	}
	hub.mu.Unlock()
	row := map[string]any{"title": "Journal", "prompt": "Write a journal", "cwd": "/work/repo", "machine": "low-disk", "role": "worker", "launcher": "codex", "capability": "full", "permission": proto.ModeBypass}
	maps.Copy(row, task)
	raw, _ := json.Marshal([]map[string]any{row})
	at := time.Now().UTC()
	if err := st.CreateTaskPlan(t.Context(), db.TaskPlanRow{ID: "plan_slow", Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	c := &slowCard{t: t, hub: hub, store: st}
	c.serve(hub, newIntTestDevices(hub.intTestHub), nil)
	return c
}

// serve is an assistant that has just started, on that hub and those devices, with more settings.
func (c *slowCard) serve(hub assistant.Hub, computers assistant.Devices, settings map[string]any) {
	c.t.Helper()
	for key, value := range settings {
		if err := c.store.PutSetting(c.t.Context(), key, value); err != nil {
			c.t.Fatal(err)
		}
	}
	c.svc = assistant.New(assistant.Options{ID: "assistant", Hub: hub, Devices: computers, Store: func() assistant.Store { return c.store }, Modules: []modapi.Module{}, Logf: func(string, ...any) {}})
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
	c.said = rec.Body.String()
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
		c.t.Errorf("Start: %d, want %d: %s; asked %s", code, want, c.said, c.hub.questions())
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
	c := newSlowCard(t, "prefer-new", folders{repos: true}, 1900*time.Millisecond, nil)
	c.look()
	c.start(http.StatusOK)
}

// Start does not go by what the card has kept of a folder: whichever folder its check used, on whichever computer, it asks
// about that one again. When it is a repository now, or none any more, or its link leads elsewhere, Start is refused once,
// and the new card starts.
func TestStartSeesAChangedFolder(t *testing.T) {
	saved := func(mode, cwd, path string) map[string]any { // as task_plan saves a task whose workspace it chose
		return map[string]any{"cwd": cwd, "workspace": map[string]any{"mode": mode, "existing": cwd}, "workspace_inferred": true, "workspace_resolved": map[string]any{"machine": "low-disk", "path": path}}
	}
	chosen := func() map[string]any { // by hand
		return map[string]any{"cwd": "/work/link", "workspace": map[string]any{"mode": "existing", "existing": "/work/link"}}
	}
	none, repo, linked := folders{link: "/data/real"}, folders{repos: true, link: "/data/real"}, folders{repos: true, link: "/data/other"}
	for name, tc := range map[string]struct {
		task    map[string]any
		at, now folders // at the look, and at Start
		after   time.Duration
		edits   []map[string]any
	}{
		"on a fixed computer":        {nil, none, repo, 0, nil},
		"on a slow one":              {nil, none, repo, 1900 * time.Millisecond, nil},
		"no repository any more":     {nil, repo, none, 0, nil},
		"as task_plan saves it":      {saved("none", "/work/repo", "/work/repo"), none, repo, 0, nil},
		"on no fixed computer":       {map[string]any{"machine": ""}, none, repo, 0, nil},
		"behind a link":              {saved("existing", "/work/link", "/data/real"), repo, none, 0, nil},
		"another chosen on the card": {saved("none", "/work/repo", "/work/repo"), none, repo, 0, []map[string]any{{"cwd": "/work/other"}}},
		"a link leads elsewhere":     {saved("existing", "/work/link", "/data/real"), repo, linked, 0, nil},
		"a chosen link does":         {chosen(), repo, linked, 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newSlowCard(t, "", tc.at, tc.after, tc.task)
			c.edits = tc.edits
			c.look()
			c.hub.become(tc.now)
			c.start(http.StatusConflict)
			c.look()
			c.start(http.StatusOK)
		})
	}
	t.Run("a folder that is gone, and comes back", func(t *testing.T) {
		t.Parallel()
		c := newSlowCard(t, "", repo, 0, chosen())
		c.look()
		c.hub.become(folders{})
		c.start(http.StatusConflict)
		if _, _, ready := c.post("preview", map[string]any{}); ready != 0 {
			t.Error("the card can start without its folder")
		}
		c.hub.become(repo)
		c.look() // at the first look: that it was gone is not kept
		c.start(http.StatusOK)
	})
	t.Run("a computer that does not say", func(t *testing.T) {
		t.Parallel()
		c := newSlowCard(t, "", repo, 0, chosen())
		c.look()
		silent := repo
		silent.mute = true
		c.hub.become(silent)
		c.start(http.StatusOK) // it goes by what it said a moment ago
	})
}
