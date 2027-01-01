package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPersonaStartedSessionsListAndHistory(t *testing.T) {
	n, hub := runtimeNode(t)
	const owned = "11111111-0000-4000-8000-000000000001"
	const local = "11111111-0000-4000-8000-000000000002"
	const ownedRuntime, localRuntime = "persona-run", "external-run"
	const cwd = "/src/app"
	project := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	writeHistoryTranscript(t, project, owned, "Persona work", now.Add(-time.Hour))
	writeHistoryTranscript(t, project, local, "Terminal work", now.Add(-30*time.Minute))
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method != "state.load" {
			return nil, nil, false
		}
		return map[string]any{"sessions": map[string]recordtest.Row{
			owned: {Launcher: "claude", Cwd: cwd, StartedAt: now.Add(-time.Hour)},
		}}, nil, true
	}
	hub.mu.Unlock()
	if !n.loadState(t.Context()) {
		t.Fatal("failed to load Persona's recorded launch")
	}

	hello := dshHello()
	hello["caps"].(map[string]any)["history"] = true
	runtime := dialRuntime(t, n, hello)
	runtime.mu.Lock()
	runtime.answer = historyRuntime([]map[string]any{
		{"session_id": localRuntime, "cwd": cwd, "updated_at": now.Add(-time.Minute).Format(time.RFC3339Nano)},
		{"session_id": ownedRuntime, "cwd": cwd, "updated_at": now.Add(-2 * time.Minute).Format(time.RFC3339Nano), "started_by_persona": true},
	})
	runtime.mu.Unlock()
	pushRuntime := func(includeOwned bool) {
		t.Helper()
		rows := []proto.Session{{SessionID: localRuntime, Cwd: cwd, Status: proto.StatusWorking, Starting: true, UpdatedAt: now}}
		if includeOwned {
			rows = append(rows, proto.Session{SessionID: ownedRuntime, Cwd: cwd, Status: proto.StatusIdle, StartedByPersona: true, UpdatedAt: now})
		}
		if err := runtime.peer.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
			t.Fatal(err)
		}
	}
	sessionIDs := func(rows []proto.Session) []string {
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.SessionID)
		}
		slices.Sort(ids)
		return ids
	}
	wantAll := []string{owned, local, localRuntime, ownedRuntime}
	wantOwned := []string{owned, ownedRuntime}
	pushRuntime(true)
	waitFor(t, "unfiltered live sessions", func() bool {
		return slices.Equal(sessionIDs(listedSessions(t, n)), wantAll)
	})

	configure := func(params map[string]any) {
		t.Helper()
		if _, err := nodeCall(t, n, "node.configure", params); err != nil {
			t.Fatal(err)
		}
	}
	configure(map[string]any{"machine_id": "m1", "persona_started_sessions_only": true})
	configure(map[string]any{"keep_sessions": []string{local}})
	if got := sessionIDs(listedSessions(t, n)); !slices.Equal(got, wantOwned) {
		t.Fatalf("filtered live sessions: %v, want %v", got, wantOwned)
	}
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var update struct {
		Busy bool `json:"update_busy"`
	}
	if err := json.Unmarshal(raw, &update); err != nil {
		t.Fatal(err)
	}
	if update.Busy {
		t.Fatalf("sessions.list must not report the update_busy refusal signal any more: %s", raw)
	}

	pushRuntime(false)
	waitFor(t, "filtered sessions.changed", func() bool {
		return slices.Equal(sessionIDs(hub.lastList()), []string{owned})
	})

	history := map[string]any{"since": now.Add(-24 * time.Hour).Format(time.RFC3339Nano), "limit": 1}
	first := historyCall(t, n, history)
	if len(first.Rows) != 1 || first.Rows[0].Session.SessionID != ownedRuntime || first.NextCursor == "" {
		t.Fatalf("filtered history page 1: %+v", first)
	}
	history["cursor"] = first.NextCursor
	second := historyCall(t, n, history)
	if len(second.Rows) != 1 || second.Rows[0].Session.SessionID != owned || second.NextCursor != "" {
		t.Fatalf("filtered history page 2: %+v", second)
	}

	configure(map[string]any{"machine_id": "m1"})
	if got := sessionIDs(listedSessions(t, n)); !slices.Equal(got, []string{owned, local, localRuntime}) {
		t.Fatalf("live list after disabling the filter: %v", got)
	}
	delete(history, "cursor")
	history["limit"] = 20
	answer := historyCall(t, n, history)
	var historyRows []proto.Session
	for _, row := range answer.Rows {
		historyRows = append(historyRows, row.Session)
	}
	if got := sessionIDs(historyRows); !slices.Equal(got, wantAll) {
		t.Fatalf("history after disabling the filter: %v, want %v", got, wantAll)
	}
}

func TestPersonaStartedSessionsWaitForInitialConfiguration(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "configured"
		if legacy {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			n.sessionConfigReady = make(chan struct{})
			n.sessionListingPending.Store(true)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := n.sessionsHistory(ctx, json.RawMessage(`{"since":"2026-01-01T00:00:00Z"}`)); !errors.Is(err, context.Canceled) {
				t.Fatalf("History answered before the first configuration: %v", err)
			}
			runtime := dialRuntime(t, n, dshHello())
			const local, owned = "local-session", "persona-session"
			if err := runtime.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
				{SessionID: local, Status: proto.StatusIdle},
				{SessionID: owned, Status: proto.StatusIdle, StartedByPersona: true},
			}}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "runtime inventory", func() bool {
				_, _, found := n.runtimes.RowOf(local)
				return found
			})
			n.notifySessions()
			hub.mu.Lock()
			pushed := len(hub.lists)
			hub.mu.Unlock()
			if pushed != 0 {
				t.Fatal("the node sent a session snapshot before the first configuration")
			}
			want := []string{owned}
			if legacy {
				want = append(want, local)
				listedSessions(t, n)
			} else if _, err := nodeCall(t, n, "node.configure", map[string]any{
				"machine_id": "m1", "persona_started_sessions_only": true,
			}); err != nil {
				t.Fatal(err)
			}
			n.notifySessions()
			waitFor(t, "configured snapshot", func() bool {
				return len(hub.lastList()) > 0
			})
			rows := hub.lastList()
			if len(rows) != len(want) {
				t.Fatalf("published %d sessions, want %v", len(rows), want)
			}
			for _, id := range want {
				if !slices.ContainsFunc(rows, func(row proto.Session) bool { return row.SessionID == id }) {
					t.Fatalf("published snapshot absent %s", id)
				}
			}
		})
	}
}

func TestPersonaStartedSessionsKeepCompanionStartWithoutProvenance(t *testing.T) {
	n, _ := runtimeNode(t)
	const id = "companion-started"
	const launcher = "dsh"
	hello := dshHello()
	hello["caps"].(map[string]any)["history"] = true
	runtime := dialRuntime(t, n, hello)
	now := time.Now().UTC()
	row := map[string]any{"session_id": id, "cwd": "/src/app", "updated_at": now.Add(-time.Minute).Format(time.RFC3339Nano)}
	history := historyRuntime([]map[string]any{row})
	runtime.mu.Lock()
	runtime.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": row}, nil
		}
		return history(method, params)
	}
	runtime.mu.Unlock()
	waitFor(t, "companion launcher", func() bool { return n.runtimes.LauncherRuntime(launcher) != nil })
	if _, err := nodeCall(t, n, "node.configure", map[string]any{
		"machine_id": "m1", "persona_started_sessions_only": true,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := nodeCall(t, n, "session.start", map[string]any{"launcher": launcher, "cwd": "/src/app"})
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		Session proto.Session
	}
	if err := json.Unmarshal(raw, &started); err != nil || started.Session.SessionID != id || !started.Session.StartedByPersona {
		t.Fatalf("start did not return the Persona session: %s (%v)", raw, err)
	}
	if err := runtime.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{row}}); err != nil {
		t.Fatal(err)
	}
	if got := listed(t, n)[id]; !got.StartedByPersona {
		t.Fatalf("the companion's new row lost its Persona origin: %+v", got)
	}
	answer := historyCall(t, n, map[string]any{
		"since": now.Add(-time.Hour).Format(time.RFC3339Nano), "source": "runtime",
	})
	if len(answer.Rows) != 1 || answer.Rows[0].Session.SessionID != id {
		t.Fatalf("history lost the locally recorded Persona start: %+v", answer)
	}
}

func TestPersonaStartedSessionsIncludesLocalForkFromDiscoveredSession(t *testing.T) {
	n, _ := runtimeNode(t)
	const local = "11111111-0000-4000-8000-000000000002"
	project := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	writeHistoryTranscript(t, project, local, "Terminal work", time.Now().UTC().Add(-time.Minute))
	raw, err := nodeCall(t, n, "session.fork", map[string]string{"session_id": local})
	if err != nil {
		t.Fatal(err)
	}
	var fork struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &fork); err != nil || fork.SessionID == "" || fork.SessionID == local {
		t.Fatalf("no distinct branch: %s (%v)", raw, err)
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"persona_started_sessions_only": true}); err != nil {
		t.Fatal(err)
	}
	rows := listedSessions(t, n)
	if len(rows) != 1 || rows[0].SessionID != fork.SessionID || !rows[0].StartedByPersona {
		t.Fatalf("Persona branch should be the only listed session: %v", rows)
	}
}

// Records a node of #3782 wrote for the user's sessions (only an observation, no launcher, directory or start time)
// are dropped when loaded: the session is not Persona's, and nothing of the old observation comes back with each
// restart (a resume notice could never be dismissed for good: nothing writes it again). A branch of Persona's own (no
// start time, a launcher and a directory) stays Persona's, with its observation.
func TestStoredObservationOnlyRecordsAreNotPersonas(t *testing.T) {
	n, _ := testNode(t)
	at := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	rec := recordwire.Ultracode{Since: at, Value: new(recordwire.UltracodeSwitch(true)), At: at, LostAt: &recordwire.UltracodeLoss{Time: at}}
	const branch = "22222222-2222-3333-4444-555555555555"
	recordtest.Load(n.state, map[string]recordtest.Row{
		reportSession: {Pane: "p_9", Ultracode: &rec},
		branch:        {Launcher: "claude", Cwd: "/work/project", Ultracode: &rec},
	})
	if _, ours := recordtest.Get(n.state, reportSession); ours {
		t.Fatal("an observation-only record read as Persona's session")
	}
	if !n.flow.Observation(n, n, bashGate{n}).TakesReport(hookwire.Input{SessionID: reportSession, HookEventName: "Stop"}) {
		t.Fatal("its global hooks' reports are dropped")
	}
	row := proto.Session{SessionID: reportSession, Agent: "claude", Status: proto.StatusOffline}
	n.ultraSwitches().Row(&row, ultracodePort{n: n})
	if row.Ultracode != nil || row.UltracodeLostAt != nil {
		t.Fatalf("the old observation came back: %+v", row)
	}
	if _, ours := recordtest.Get(n.state, branch); !ours {
		t.Fatal("a branch without a start time is still Persona's")
	}
	row = proto.Session{SessionID: branch, Agent: "claude", Status: proto.StatusOffline}
	n.ultraSwitches().Row(&row, ultracodePort{n: n})
	if !n.ultraSwitches().Since(branch).Equal(at) || row.Ultracode == nil || !*row.Ultracode {
		t.Fatalf("Persona's own observation was lost: %+v", row)
	}
}

// A branch Persona made (fork.go, no start time) is Persona's. A session the user started keeps its own attribution
// when Persona resumes it under the same ID: StartedByPersona follows the original launch, not the process Persona
// runs now. #29071 left that choice open, #29959 made it, and the owner kept it on 2026-12-12 at 19:54 (UTC+8):
// #30316. Either way the resume records its start.
func TestResumedBranchIsStartedByPersona(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(n *Node, cwd string)
		ours  bool // StartedByPersona after the resume: the original launch's attribution
	}{
		{"branch", func(n *Node, cwd string) {
			recordtest.Put(n.state, startID, recordtest.Row{Launcher: "claude", Cwd: cwd})
		}, true},
		{"observed before", func(n *Node, _ string) {
			n.ultraSwitches().Hooked(hookwire.Input{SessionID: startID, HookEventName: "SessionStart", Source: "startup"})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			cwd := mkdir(t, filepath.Join(home, "fresh"))
			tc.setup(n, cwd)
			f.reply("workspace.list", map[string]any{"workspaces": []any{}})
			f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w7"},
				"tab": map[string]any{"tab_id": "w7:t1"}, "root_pane": map[string]any{"pane_id": "w7:p1"}})
			startHerdr(f, "w7:p1", proto.StatusDone)
			f.setScreen("w7:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
			res, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "launcher": "claude", "resume_session_id": startID})
			if err != nil {
				t.Fatal(err)
			}
			if s := decodeSessions(t, []any{res["session"]})[0]; s.StartedByPersona != tc.ours {
				t.Fatalf("StartedByPersona %v after Persona's same-ID resume, want %v (the original launch's): %+v", s.StartedByPersona, tc.ours, s)
			}
			if st, ok := recordtest.Get(n.state, startID); !ok || st.StartedAt.IsZero() {
				t.Fatalf("record: %+v", st)
			}
		})
	}
}
