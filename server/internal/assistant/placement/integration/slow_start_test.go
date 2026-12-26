package integration_test

import (
	"context"
	"encoding/json"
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

// slowRepoHub has a computer that takes two seconds, less a little, for each answer. Its folder is a repository.
type slowRepoHub struct {
	*intTestHub
	lock  sync.Mutex
	path  string // of the repository
	asked []string
}

func (h *slowRepoHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Device != "low-disk" {
		return h.intTestHub.DeviceCall(ctx, call)
	}
	h.lock.Lock()
	h.asked = append(h.asked, call.Method)
	path := h.path
	h.lock.Unlock()
	select {
	case <-time.After(1900 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	switch call.Method {
	case "worktree.status":
		return json.Marshal(proto.WorktreeStatus{Path: path, Branch: "main"})
	case "workspace.resolve":
		return json.Marshal(proto.Workspace{Cwd: "/work/repo", Available: true})
	case assistant.DeviceWorktreePrepare:
		return json.Marshal(proto.WorktreePrepare{Path: "/work/trees"})
	case assistant.DeviceSessionStart:
		return json.RawMessage(`{"session_id":"worker-1","ok":true}`), nil
	case proto.MethodGitStatus:
		return json.Marshal(proto.RepositoryIdentity{Version: 1, IsRepo: true, PathResolved: true, Cwd: "/work/repo", Root: "/work/repo", CommonDir: "/work/repo/.git", CommonDirFingerprintSupported: true, CommonDirFingerprint: "id", Origin: "file:/work/upstream.git"})
	}
	return h.intTestHub.DeviceCall(ctx, call)
}

func (h *slowRepoHub) questions() string {
	h.lock.Lock()
	defer h.lock.Unlock()
	return strings.Join(h.asked, ", ")
}

// A new worktree needs so many answers, one after the other, that such a computer cannot give them all in one check. Each
// look at the card keeps some for the next. A card that says it can start does start, however long ago its first answers
// came. When the folder is in no repository any more, Start is refused, and the next look has the new state.
func TestStartGoesThroughOnceTheCardIsReady(t *testing.T) {
	for name, repository := range map[string]string{"nothing changed": "/work/repo", "the repository is gone": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &intMemStore{MemStore: &platformtest.MemStore{}, planUpdated: make(chan db.TaskPlanRow, 64), placementAdded: make(chan struct{}, 1)}
			if err := st.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "hub-box", "main": "main-sess", "orchestration_policy": "autonomous", "prompt_direct": false, "task_workspace_preference": "prefer-new"}); err != nil {
				t.Fatal(err)
			}
			hub := &slowRepoHub{intTestHub: newIntTestHub(), path: "/work/repo"}
			hub.mu.Lock()
			hub.launchers["low-disk"] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}}
			hub.mu.Unlock()
			svc := assistant.New(assistant.Options{ID: "assistant", Hub: hub, Devices: newIntTestDevices(hub.intTestHub), Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: func(string, ...any) {}})
			raw, _ := json.Marshal([]map[string]any{{"title": "Journal", "prompt": "Write a journal", "cwd": "/work/repo", "machine": "low-disk", "role": "worker", "launcher": "codex", "capability": "full", "permission": proto.ModeBypass}})
			now := time.Now().UTC()
			if err := st.CreateTaskPlan(t.Context(), db.TaskPlanRow{ID: "plan_slow", Conversation: "main-sess", State: "open", Tasks: raw, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			post := func(what string, body map[string]any, out any) int {
				data, _ := json.Marshal(body)
				req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/plan_slow/permission-"+what, strings.NewReader(string(data)))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(assistant.RoleHeader, "full")
				rec := httptest.NewRecorder()
				svc.ServeHTTP(rec, req)
				_ = json.Unmarshal(rec.Body.Bytes(), out)
				return rec.Code
			}
			var card struct {
				Permissions json.RawMessage `json:"permissions"`
				Ready       int             `json:"ready_count"`
			}
			for looks := 0; card.Ready != 1; looks++ {
				if looks == 3 {
					t.Fatalf("the card is never ready; asked %s", hub.questions())
				}
				post("preview", map[string]any{}, &card)
			}
			hub.lock.Lock()
			hub.path, hub.asked = repository, nil
			hub.lock.Unlock()
			var refused struct {
				Permissions json.RawMessage `json:"permissions"`
			}
			want := http.StatusOK
			if repository == "" {
				want = http.StatusConflict
			}
			if code := post("start", map[string]any{"permissions": card.Permissions}, &refused); code != want {
				t.Errorf("Start: %d, want %d; asked %s", code, want, hub.questions())
			}
			if want == http.StatusConflict && string(refused.Permissions) == string(card.Permissions) {
				t.Error("the refusal shows the old card")
			}
		})
	}
}
