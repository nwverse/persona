package integration_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type readonlyModeStore struct {
	*legacyFindingsStore
	custodyMu sync.Mutex
	custody   map[[2]string]db.CustodyRow
	failed    atomic.Pointer[string]
}

func (s *readonlyModeStore) FailTodo(_ context.Context, _, reason string, _ time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	s.failed.Store(&reason)
	return nil, db.ErrTodoCompleted
}

func (s *readonlyModeStore) PutCustody(_ context.Context, r db.CustodyRow) error {
	s.custodyMu.Lock()
	defer s.custodyMu.Unlock()
	key := [2]string{r.ChildMachine, r.ChildSession}
	if len(r.ResolvedLaunch) == 0 {
		r.ResolvedLaunch = s.custody[key].ResolvedLaunch
	}
	s.custody[key] = r
	return nil
}

func (s *readonlyModeStore) Custody(_ context.Context, machine, session string) (*db.CustodyRow, error) {
	s.custodyMu.Lock()
	defer s.custodyMu.Unlock()
	if r, ok := s.custody[[2]string{machine, session}]; ok {
		return &r, nil
	}
	return nil, nil
}

type readonlyModeEnv struct {
	svc   *assistant.Service
	hub   *noReportChannelHub
	store *readonlyModeStore
}

func newReadonlyModeEnv(t *testing.T, _ string) *readonlyModeEnv {
	t.Helper()
	base := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{"conv1": {{Role: "user", Kind: proto.KindText, Text: "Proceed"}}},
	}
	e := &readonlyModeEnv{
		hub: &noReportChannelHub{readonlyFollowupHub: base, launchers: []proto.Launcher{
			{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"},
		}},
		store: &readonlyModeStore{legacyFindingsStore: &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()},
			custody: map[[2]string]db.CustodyRow{}},
	}
	if err := e.store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1", "tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	e.restart()
	return e
}

func (e *readonlyModeEnv) restart() {
	e.svc = newService(assistant.Options{
		Hub: e.hub,
		Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}),
			hub: e.hub.readonlyFollowupHub}, hub: e.hub},
		Store: func() assistant.Store { return e.store },
		Logf:  func(string, ...any) {},
	})
}

func (e *readonlyModeEnv) setRoles(t *testing.T, roles map[string]assistantwire.ModelTier) {
	t.Helper()
	for key, value := range map[string]any{
		models.ModelProfilesKey:     models.ModelProfiles{Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}}},
		models.ModelProfileStateKey: models.ModelProfileState{Active: "test"},
	} {
		if err := e.store.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]bool{"collaboration_roles": true})
}

func (e *readonlyModeEnv) edit(sessionID string, change func(*proto.Session)) {
	h := e.hub.resumeFakeHub
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.sessions["box"] {
		if c := &h.sessions["box"][i]; c.SessionID == sessionID {
			change(c)
		}
	}
}

func (e *readonlyModeEnv) stop(sessionID string, cause proto.StopCause) {
	e.edit(sessionID, func(c *proto.Session) {
		c.Status, c.State, c.ReadOnlyReason, c.LastText = proto.StatusOffline, proto.StateOffline, "stopped", "Half done"
		c.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: cause}
		c.UpdatedAt = time.Now().UTC()
	})
}

func (e *readonlyModeEnv) replace(t *testing.T, todoID string, n int) map[string]any {
	t.Helper()
	requireCleanupHTTP(t, e.svc, http.MethodPost, "/api/v1/assistant/conversations/conv1/route", map[string]string{"todo_id": todoID, "text": "Go on"})
	waitWorkspaceCond(t, "the replacement Agent to start", func() bool { return e.hub.cleanupStarts() == n+1 })
	return e.start(n)
}

func (e *readonlyModeEnv) start(n int) map[string]any {
	e.hub.wsMu.Lock()
	defer e.hub.wsMu.Unlock()
	return e.hub.backendStarts[n]
}

func assertReadonlyStart(t *testing.T, what string, start map[string]any, enforced bool) {
	t.Helper()
	if flag, sent := start["enforce_readonly"]; sent != enforced || sent && flag != true {
		t.Errorf("%s: enforce_readonly = %v (sent %t), want enforced %t", what, flag, sent, enforced)
	}
}

func assertPromptOnlyStart(t *testing.T, what string, start map[string]any, mode string) {
	t.Helper()
	if start["permission_mode"] != mode {
		t.Errorf("%s: permission_mode = %v, want %s", what, start["permission_mode"], mode)
	}
	prompt, _ := start["prompt"].(string)
	if got := strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("English")); got != 1 {
		t.Errorf("%s: the message says it is read-only %d times, want once: %q", what, got, prompt)
	}
}

func TestReadonlyReplacementAndContinueUsePromptConstraints(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, wantMode string
	}{
		{"claude", "claude", proto.ModeBypass},
		{"codex", "codex", proto.ModeDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReadonlyModeEnv(t, "")
			todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Inspect repo", tc.launcher, nil)
			first := e.start(0)
			assertReadonlyStart(t, "first Agent", first, false)
			assertPromptOnlyStart(t, "first Agent", first, tc.wantMode)

			e.stop(sid, proto.StopUser)
			next := e.replace(t, todoID, 1)
			assertReadonlyStart(t, "replacement Agent", next, false)
			assertPromptOnlyStart(t, "replacement Agent", next, tc.wantMode)
		})
	}
}
