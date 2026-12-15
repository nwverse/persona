package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type guidedPgStore struct {
	*repositorystore.Store
	mu            sync.Mutex
	compareErr    error
	onSettingRead func(key string)
	compareHook   func(key string, rev int64)
}

func (s *guidedPgStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	hook := s.onSettingRead
	s.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	return s.Store.Setting(ctx, key, out)
}

func (s *guidedPgStore) CompareSetting(ctx context.Context, key string, rev int64, v any) (bool, error) {
	s.mu.Lock()
	err := s.compareErr
	hook := s.compareHook
	s.mu.Unlock()
	if hook != nil {
		hook(key, rev)
	}
	if err != nil {
		return false, err
	}
	return s.Store.CompareSetting(ctx, key, rev, v)
}

type guidedPgHub struct {
	*fleetTestHub
	mu          sync.Mutex
	gitStatus   func(machine, cwd string) (proto.RepositoryIdentity, error)
	itemsFn     func(machine, session string) ([]proto.Item, error)
	startPrompt []string
	startedCh   chan struct{}
}

func newGuidedPgHub() *guidedPgHub {
	base := newFleetTestHub(false,
		assistant.Device{ID: "server", Name: "server", Home: "/home/example", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistant.Device{ID: "box", Name: "box", Home: "/home/example", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistant.Device{ID: "box2", Name: "box2", Home: "/home/example", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	)
	base.launchers["box2"] = base.launchers["box"]
	base.sessions["server"] = []proto.Session{
		{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions"},
		{SessionID: "chat-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions"},
	}
	base.sessions["box"] = nil
	base.sessions["box2"] = nil
	return &guidedPgHub{
		fleetTestHub: base,
		startedCh:    make(chan struct{}, 16),
		itemsFn: func(string, string) ([]proto.Item, error) {
			return []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Handle this task"}}, nil
		},
	}
}

func (h *guidedPgHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case "git.status":
		var p struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		fn := h.gitStatus
		h.mu.Unlock()
		if fn == nil {
			return nil, errors.New("git.status unavailable")
		}
		id, err := fn(call.Device, p.Cwd)
		if err != nil {
			return nil, err
		}
		return json.Marshal(id)
	case "session.items":
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		fn := h.itemsFn
		h.mu.Unlock()
		if fn == nil {
			return nil, errors.New("session.items unavailable")
		}
		items, err := fn(call.Device, p.SessionID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"items": items})
	case "workspace.naming.resolve":
		var src workspacenaming.Source
		if err := json.Unmarshal(call.Params, &src); err != nil {
			return nil, err
		}
		return json.Marshal(workspacenaming.Resolve(src, workspacenaming.NodeContext{Home: "/home/example"}))
	case "task.workspace.capabilities":
		return json.Marshal(map[string]any{"capability": taskworkspace.Capability, "start": true})
	case "session.start":
		var p struct {
			Cwd    string `json:"cwd"`
			Prompt string `json:"prompt"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		h.startPrompt = append(h.startPrompt, p.Prompt)
		h.mu.Unlock()
		select {
		case h.startedCh <- struct{}{}:
		default:
		}
		return h.fleetTestHub.DeviceCall(ctx, call)
	default:
		return h.fleetTestHub.DeviceCall(ctx, call)
	}
}

func (h *guidedPgHub) prompts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.startPrompt))
	copy(out, h.startPrompt)
	return out
}

func openGuidedPgStore(t *testing.T) (*guidedPgStore, *db.DB) {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires " + dbtest.Env)
	}
	database, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	st := &guidedPgStore{Store: repositorystore.New(database)}
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	seedGuidedOwner(t, st, "chat-1")
	return st, database
}

type guidedPgDevices struct {
	*fleetTestDevices
	pgHub *guidedPgHub
}

func (d *guidedPgDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.pgHub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

func newGuidedPgService(t *testing.T, st *guidedPgStore, hub *guidedPgHub) *assistant.Service {
	t.Helper()
	var ended atomic.Bool
	t.Cleanup(func() { ended.Store(true) })
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Devices: &guidedPgDevices{fleetTestDevices: &fleetTestDevices{hub: hub.fleetTestHub}, pgHub: hub},
		Trust:   &fleetTestTrust{},
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if !ended.Load() {
				t.Logf(format, args...)
			}
		},
	})
	return s
}

func seedStandingRow(t *testing.T, st *guidedPgStore, rev int64, grants ...assistant.StandingAuthorization) {
	t.Helper()
	if err := st.PutSetting(t.Context(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
		Revision:       rev,
		Authorizations: grants,
	}); err != nil {
		t.Fatal(err)
	}
}

func deleteStandingHTTP(t *testing.T, s *assistant.Service, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/standing-authorizations/"+id, nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func callTaskPlan(t *testing.T, s *assistant.Service, session string, task map[string]any) (proto.ToolResult, string) {
	t.Helper()
	if _, ok := task["role"]; !ok {
		task["role"] = "worker"
	}
	if _, ok := task["done_when"]; !ok {
		task["done_when"] = []string{"checks pass"}
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		t.Fatal(err)
	}
	res := s.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: session,
		Arguments: raw,
	})
	return res, toolText(res)
}

func waitForStarts(t *testing.T, hub *guidedPgHub, want int) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for len(hub.prompts()) < want {
		select {
		case <-hub.startedCh:
		case <-timer.C:
			t.Fatalf("timed out waiting for %d start(s), got %d", want, len(hub.prompts()))
		}
	}
}

// Item 1: Revoking the last standing authorization (directory or message-only) must not block unrelated directories or machines.
func TestGuidedRevokingLastStandingAuthDoesNotBlockUnrelatedDirsPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if machine != "box" {
			return proto.RepositoryIdentity{}, errors.New("offline")
		}
		switch cwd {
		case "/code/app":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/app", Root: "/code/app", CommonDir: "/code/app/.git"}, nil
		case "/code/other":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/other", Root: "/code/other", CommonDir: "/code/other/.git"}, nil
		}
		return proto.RepositoryIdentity{}, errors.New("unknown path")
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_last", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge after green CI", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)

	if w := deleteStandingHTTP(t, s, grant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE last grant = %d %s", w.Code, w.Body)
	}
	// Recreate Service on the same Postgres DB to prove persistence across restart.
	s2 := newGuidedPgService(t, st, hub)

	// Revoked scope waits.
	if _, text := callTaskPlan(t, s2, "chat-1", map[string]any{
		"title": "Touch revoked repo", "prompt": "Fix bug", "machine": "box", "cwd": "/code/app",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("revoked scope auto-started: %s", text)
	}
	// Disjoint directory on the same machine still auto-starts even though registry is empty with Revision > 0.
	if res, text := callTaskPlan(t, s2, "chat-1", map[string]any{
		"title": "Touch other repo", "prompt": "Fix bug", "machine": "box", "cwd": "/code/other",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("disjoint dir on same machine blocked after revoking last grant: err=%v text=%s", res.IsError, text)
	}
	// Unrelated machine still auto-starts even when git.status is unavailable there.
	if res, text := callTaskPlan(t, s2, "chat-1", map[string]any{
		"title": "Touch other machine", "prompt": "Fix bug", "machine": "box2", "cwd": "/code/anywhere",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("unrelated machine blocked after revoking last grant: err=%v text=%s", res.IsError, text)
	}

	// Revoking a message-only last grant must also leave all directories auto-startable.
	stMsg, _ := openGuidedPgStore(t)
	hubMsg := newGuidedPgHub()
	msgGrant := assistant.StandingAuthorization{
		ID: "sa_msg", Actions: []string{"send"}, Conditions: []string{}, Quote: "Send status", Source: "Main", Reversible: true,
		Messages: &assistant.MessageAuthorization{Channel: "lark", Target: "oc_123"},
	}
	seedStandingRow(t, stMsg, 1, msgGrant)
	sMsg := newGuidedPgService(t, stMsg, hubMsg)
	if w := deleteStandingHTTP(t, sMsg, msgGrant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE message grant = %d %s", w.Code, w.Body)
	}
	if res, text := callTaskPlan(t, sMsg, "chat-1", map[string]any{
		"title": "Work after msg revoke", "prompt": "Run tests", "machine": "box2", "cwd": "/code/anywhere",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("message-only revocation blocked directory dispatch: err=%v text=%s", res.IsError, text)
	}
}

// Item 2: An active matching standing authorization (no user_requested, no tasks.trust, non-supervisor)
// must still allow ordinary reversible audited auto-start and inject the active grant into the prompt.
func TestGuidedActiveStandingAuthStillAllowsAuditedAutoStartPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: "/code/app", CommonDir: "/code/app/.git"}, nil
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_active", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{"CI green"}, Quote: "Merge after CI", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)

	res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix bug with active grant", "prompt": "Fix the bug", "machine": "box", "cwd": "/code/app",
	})
	if res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("active grant blocked ordinary audited auto-start: err=%v text=%s", res.IsError, text)
	}
	waitForStarts(t, hub, 1)
	if !strings.Contains(hub.prompts()[0], grant.ID) {
		t.Fatalf("dispatched prompt omitted active standing authorization %s:\n%s", grant.ID, hub.prompts()[0])
	}
}

// Item 3: Revoked targets block ALL release paths (user_requested, production main supervisor) while
// non-revoked targets keep supervisor release; terminal cleanup intent waits on Start across all paths.
func TestGuidedRevokedTargetAndTerminalIntentBlockAllReleasePathsPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		switch cwd {
		case "/code/app":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/app", Root: "/code/app", CommonDir: "/code/app/.git"}, nil
		case "/code/other":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/other", Root: "/code/other", CommonDir: "/code/other/.git"}, nil
		}
		return proto.RepositoryIdentity{}, errors.New("unknown")
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_rev", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, grant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body)
	}

	// Revoked target with user_requested=true from side chat must wait.
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Requested on revoked", "prompt": "Fix", "machine": "box", "cwd": "/code/app", "user_requested": true,
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("user_requested bypassed revoked scope: %s", text)
	}
	// Revoked target from production main supervisor (mainPlansWait == false) must wait.
	if _, text := callTaskPlan(t, s, "main-1", map[string]any{
		"title": "Supervisor on revoked", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("main supervisor bypassed revoked scope: %s", text)
	}
	// Terminal cleanup intent from production main supervisor on non-revoked target must wait (never silently dropped).
	if _, text := callTaskPlan(t, s, "main-1", map[string]any{
		"title": "Main terminal cleanup", "prompt": "Fix", "machine": "box", "cwd": "/code/other", "close_tab_on_accept": true,
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("main supervisor silently dropped close_tab_on_accept: %s", text)
	}
	// Terminal cleanup intent with user_requested=true from side chat must wait.
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Requested terminal cleanup", "prompt": "Fix", "machine": "box", "cwd": "/code/other", "user_requested": true, "close_tab_on_accept": true,
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("user_requested silently dropped close_tab_on_accept: %s", text)
	}
	// Non-revoked target without terminal cleanup from production main supervisor still auto-starts.
	if res, text := callTaskPlan(t, s, "main-1", map[string]any{
		"title": "Supervisor on clean repo", "prompt": "Fix", "machine": "box", "cwd": "/code/other",
	}); res.IsError || !strings.Contains(text, "without asking") {
		t.Fatalf("main supervisor lost auto-start on non-revoked repo: err=%v text=%s", res.IsError, text)
	}
}

// Item 4: Revocation commits registry + revoked_scopes atomically in one versioned CAS write,
// propagates write errors (DELETE never returns 200 on failure), and reads one consistent snapshot.
func TestGuidedStandingRevocationAtomicWriteAndConsistentReadPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	g1 := assistant.StandingAuthorization{
		ID: "sa_app", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	g2 := assistant.StandingAuthorization{
		ID: "sa_other", MachineID: "box", Directory: "/code/other",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge other", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, g1, g2)
	s := newGuidedPgService(t, st, hub)

	// Fault the atomic CAS write: DELETE must fail (503, never 200) and leave Postgres untouched.
	st.mu.Lock()
	st.compareErr = errors.New("simulated db write error")
	st.mu.Unlock()
	if w := deleteStandingHTTP(t, s, g1.ID); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE with failed write returned %d %s, want 503", w.Code, w.Body)
	}
	var saved assistant.StandingAuthorizations
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 1 || len(saved.Authorizations) != 2 || len(saved.RevokedScopes) != 0 {
		t.Fatalf("failed DELETE mutated registry: %+v", saved)
	}

	// Clear fault: DELETE commits both removal and revoked scope in revision 2.
	st.mu.Lock()
	st.compareErr = nil
	st.mu.Unlock()
	if w := deleteStandingHTTP(t, s, g1.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE after recovery = %d %s", w.Code, w.Body)
	}
	saved = assistant.StandingAuthorizations{}
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 2 || len(saved.Authorizations) != 1 || len(saved.RevokedScopes) != 1 {
		t.Fatalf("atomic DELETE did not commit both registry and revoked scope: %+v", saved)
	}

	// Concurrent revocation between planning read and automatic admission must fail closed without starting.
	st2, _ := openGuidedPgStore(t)
	hub2 := newGuidedPgHub()
	hub2.gitStatus = hub.gitStatus
	seedStandingRow(t, st2, 1, g1, g2)
	s2 := newGuidedPgService(t, st2, hub2)
	var revOnce sync.Once
	st2.mu.Lock()
	st2.onSettingRead = func(key string) {
		if key == "assistant.standing_authorizations" {
			revOnce.Do(func() {
				go func() {
					_ = deleteStandingHTTP(t, s2, g1.ID)
				}()
			})
		}
	}
	st2.mu.Unlock()
	// Also test deterministic race: revoke g1 right after first plan read (before startPlanWithReleaseOptions recheck).
	st3, _ := openGuidedPgStore(t)
	hub3 := newGuidedPgHub()
	hub3.gitStatus = hub.gitStatus
	seedStandingRow(t, st3, 1, g1, g2)
	s3 := newGuidedPgService(t, st3, hub3)
	reads := 0
	st3.mu.Lock()
	st3.onSettingRead = func(key string) {
		if key != "assistant.standing_authorizations" {
			return
		}
		reads++
		if reads == 2 {
			// Mutate revision in Postgres right before admission recheck.
			st3.mu.Lock()
			st3.onSettingRead = nil
			st3.mu.Unlock()
			sc, _ := cardpolicy.NewRevokedScope("box", "/code/app", nil)
			_ = st3.Store.PutSetting(context.Background(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
				Revision:       2,
				Authorizations: []assistant.StandingAuthorization{g2},
				RevokedScopes:  []cardpolicy.RevokedScope{sc},
			})
		}
	}
	st3.mu.Unlock()
	res, text := callTaskPlan(t, s3, "chat-1", map[string]any{
		"title": "Concurrent revoke race", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
	})
	if !res.IsError && !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("concurrent revocation still auto-started: err=%v text=%s", res.IsError, text)
	}
	if len(hub3.prompts()) != 0 {
		t.Fatalf("agent started despite concurrent standing revocation: %d", len(hub3.prompts()))
	}
}

// Item 5: Three-state revocation matching (Match / NoMatch / Unknown) across linked worktrees,
// git.status failures, and multi-repo containers.
func TestGuidedRevocationThreeStateAndAllRepoPathsPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	var failStatus bool
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if failStatus {
			return proto.RepositoryIdentity{}, errors.New("old node or git.status failed")
		}
		switch {
		case cwd == "/code/app" || strings.HasSuffix(cwd, "/app"):
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: "/real/app/.git"}, nil
		case cwd == "/wt/app/server":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/wt/app/server", Root: "/wt/app", CommonDir: "/real/app/.git"}, nil
		case cwd == "/code/other" || strings.HasSuffix(cwd, "/other"):
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: "/real/other/.git"}, nil
		default:
			return proto.RepositoryIdentity{Version: 1, IsRepo: false, Cwd: cwd}, nil
		}
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_app", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, grant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body)
	}

	// 1. Linked worktree of revoked repo -> ScopeMatch -> waits.
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Worktree of revoked repo", "prompt": "Fix", "machine": "box", "cwd": "/wt/app/server",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("linked worktree bypassed revocation: %s", text)
	}
	// 2. git.status failure on machine WITH revocation -> ScopeUnknown -> waits.
	failStatus = true
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Uncertain path on revoked machine", "prompt": "Fix", "machine": "box", "cwd": "/code/other",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("git.status failure on machine with revocation auto-started: %s", text)
	}
	// 3. Same git.status failure on machine WITHOUT revocations (box2) -> ScopeNoMatch -> auto-starts.
	if res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Clean machine without git.status", "prompt": "Fix", "machine": "box2", "cwd": "/code/other",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("machine without revocations blocked on git.status failure: err=%v text=%s", res.IsError, text)
	}
	// 4. Multi-repo container workspace whose container root is unrelated but includes revoked repo -> waits.
	failStatus = false
	otherRepoID, err := repository.Parse("https://github.com/example/other", "")
	if err != nil {
		t.Fatal(err)
	}
	appRepoID, err := repository.Parse("https://github.com/example/app", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.repositories", map[string]any{
		"revision": 1,
		"repositories": []assistant.RepositoryBinding{
			{Identity: otherRepoID, ID: "repo_other", VerifiedAt: time.Now().UTC()},
			{Identity: appRepoID, ID: "repo_app", VerifiedAt: time.Now().UTC()},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title":   "Multi-repo container with revoked repo",
		"prompt":  "Check both repos",
		"machine": "box",
		"workspace": map[string]any{
			"container": map[string]any{"selected_repo_ids": []string{"repo_other", "repo_app"}, "host": "herdr"},
		},
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("multi-repo container bypassed revoked repo check: %s", text)
	}
}

// Item 6: Three-state turn provenance (error / empty / truncated -> TurnUnknown -> writable plan waits;
// patrol -> TurnScheduled -> waits; ordinary interactive owner prompt -> TurnInteractive -> auto-starts).
func TestGuidedTurnProvenanceThreeStatePostgres(t *testing.T) {
	patrolText := prompts.MessageSourceText("Run scheduled dependency check", &proto.MessageSource{Kind: proto.SourcePatrol})
	truncatedCap := make([]proto.Item, sharedelegation.HandoffTurnMost)
	truncatedCap[0] = proto.Item{Role: "user", Kind: proto.KindText, Text: "Huge turn"}
	for i := 1; i < len(truncatedCap); i++ {
		truncatedCap[i] = proto.Item{Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("step %d", i)}
	}

	cases := []struct {
		name          string
		itemsFn       func(string, string) ([]proto.Item, error)
		userRequested bool
		wantAutoStart bool
	}{
		{
			name:          "read_error_waits",
			itemsFn:       func(string, string) ([]proto.Item, error) { return nil, errors.New("node offline") },
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name:          "empty_turn_waits",
			itemsFn:       func(string, string) ([]proto.Item, error) { return []proto.Item{}, nil },
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "truncated_missing_user_prompt_waits",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return []proto.Item{
					{Role: "assistant", Kind: proto.KindText, Text: "continuing work"},
					{Role: "user", Kind: proto.KindToolResult, Text: "ok"},
				}, nil
			},
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "truncated_page_cap_waits",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return truncatedCap, nil
			},
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "forgotten_patrol_turn_waits",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return []proto.Item{{Role: "user", Kind: proto.KindText, Text: patrolText}}, nil
			},
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "ordinary_owner_turn_after_patrol_auto_starts",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return []proto.Item{
					{Role: "user", Kind: proto.KindText, Text: patrolText},
					{Role: "assistant", Kind: proto.KindText, Text: "Patrol finished."},
					{Role: "user", Kind: proto.KindText, Text: "Please run the unit tests now"},
				}, nil
			},
			userRequested: false,
			wantAutoStart: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			hub.itemsFn = tc.itemsFn
			s := newGuidedPgService(t, st, hub)

			res, text := callTaskPlan(t, s, "chat-1", map[string]any{
				"title":          "Check turn provenance",
				"prompt":         "Run tests",
				"machine":        "box",
				"cwd":            "/code/other",
				"user_requested": tc.userRequested,
			})
			if res.IsError {
				t.Fatalf("unexpected tool error: %s", text)
			}
			if tc.wantAutoStart {
				if !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
					t.Fatalf("expected audited auto-start, got: %s", text)
				}
			} else {
				if !strings.Contains(text, "needs the user's Start") {
					t.Fatalf("expected waiting Start card, got: %s", text)
				}
			}
		})
	}
}
