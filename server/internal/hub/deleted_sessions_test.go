package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

func TestDeleteSessionUnanswerableClaudeBg(t *testing.T) {
	for _, src := range []string{proto.SourceClaudeBg, proto.SourceClaudeTerminal} {
		base := proto.Session{SessionID: "claude-ext", Cwd: "/code/app", SourceKind: src,
			Status: proto.StatusBlocked, State: proto.StateNeedsYou, UpdatedAt: time.Now().UTC().Add(-time.Hour)}
		for _, tc := range []struct {
			name   string
			change func(*proto.Session)
			want   int
		}{
			{"no capabilities", func(*proto.Session) {}, http.StatusOK},
			{"no terminal or approval", func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Close: proto.Bool(true)} }, http.StatusOK},
			{"ordinary blocked", func(s *proto.Session) { s.SourceKind = "" }, http.StatusConflict},
			{"other source blocked", func(s *proto.Session) { s.SourceKind = proto.SourceRuntime }, http.StatusConflict},
			{"approval", func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Approve: true} }, http.StatusConflict},
			{"terminal", func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Terminal: true} }, http.StatusConflict},
			{"pending interaction", func(s *proto.Session) { s.PendingInteractions = 1 }, http.StatusConflict},
			{"starting", func(s *proto.Session) { s.Starting = true }, http.StatusConflict},
			{"working", func(s *proto.Session) { s.Status = proto.StatusWorking }, http.StatusConflict},
		} {
			t.Run(src+"/"+tc.name, func(t *testing.T) {
				h := newTestHub(t)
				h.store = &settingsStore{vals: map[string][]byte{}}
				m := newMachine(h, MachineConfig{ID: "desk"})
				registerMachine(h, m)
				row := base
				tc.change(&row)
				editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{row} })
				w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/api/v1/sessions/desk/"+row.SessionID, nil)
				r.SetPathValue("sid", row.SessionID)
				if h.deleteSession(w, r, m); w.Code != tc.want {
					t.Fatalf("delete: %d %s, want %d", w.Code, w.Body, tc.want)
				}
				at, deleted := h.deletions().For("desk").Lookup(row.ConversationID())
				if tc.want != http.StatusOK {
					if deleted {
						t.Fatal("refused deletion wrote a tombstone")
					}
					return
				}
				if !deleted {
					t.Fatal("successful deletion did not write a tombstone")
				}
				for range 2 {
					editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{row} })
					if got := h.deletions().Shown("desk", h.decorated(m)); len(got) != 0 {
						t.Fatalf("unchanged blocked poll revived deletion: %+v", got)
					}
				}
				restarted := newTestHub(t)
				restarted.store = h.store
				if got := restarted.deletions().Shown("desk", h.decorated(m)); len(got) != 0 {
					t.Fatalf("restart revived deletion: %+v", got)
				}
				for _, activity := range []string{"working", "timestamp"} {
					active := row
					if activity == "working" {
						active.Status, active.State = proto.StatusWorking, proto.StateWorking
					} else {
						active.UpdatedAt = at.Add(time.Second)
					}
					editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{active} })
					if got := h.deletions().Shown("desk", h.decorated(m)); len(got) != 1 {
						t.Fatalf("%s activity did not revive deletion: %+v", activity, got)
					}
				}
			})
		}
	}
}

// Deleting a conversation takes an offline one out of what the apps get (the list, the pushes), kept across a
// restart; a running one, the assistant's and an unknown one can't be deleted; used again, it is listed again.
func TestDeleteSessions(t *testing.T) {
	h, n := conversationsHub(t)
	now := time.Now().UTC()
	editSessions(n.m, func(list []proto.Session) []proto.Session {
		return append(list,
			proto.Session{SessionID: "old-0007", Cwd: "/code/app", Status: proto.StatusOffline, UpdatedAt: now.Add(-time.Hour)},
			proto.Session{SessionID: "fail-0008", Cwd: "/code/app", Status: proto.StatusOffline, UpdatedAt: now.Add(-time.Minute),
				StartError: "claude did not become ready within 1m0s"},
			proto.Session{SessionID: "run-0009", Cwd: "/code/app", Status: proto.StatusWorking, UpdatedAt: now},
			proto.Session{SessionID: "boot-0010", Cwd: "/code/app", Status: proto.StatusOffline, Starting: true, UpdatedAt: now},
			proto.Session{SessionID: "done-0011", Cwd: "/code/app", Status: proto.StatusDone, UpdatedAt: now.Add(-time.Hour)},
			proto.Session{SessionID: "busy-0012", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: now},
			proto.Session{SessionID: "stopped-0013", Cwd: "/code/app", Status: proto.StatusInterrupted, UpdatedAt: now.Add(-time.Hour)},
			proto.Session{SessionID: "keep-0014", Cwd: "/code/app", Status: proto.StatusInterrupted, UpdatedAt: now.Add(-time.Hour)},
		)
	})
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api/v1/sessions/{mid}/{sid}", h.withMachine(h.deleteSession))
	mux.HandleFunc("GET /api/v1/sessions", h.listSessions)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	del := func(path string) int {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+path, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	listed := func() string {
		res, err := http.Get(srv.URL + "/api/v1/sessions")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var v struct {
			Sessions []proto.Session `json:"sessions"`
		}
		_ = json.NewDecoder(res.Body).Decode(&v)
		return ids(v.Sessions)
	}

	for _, id := range []string{"old-0007", "fail-0008", "done-0011", "stopped-0013"} {
		if c := del("/api/v1/sessions/server/" + id); c != http.StatusOK {
			t.Fatalf("delete %s: %d", id, c)
		}
	}
	got := listed()
	if strings.Contains(got, "old-0007") || strings.Contains(got, "fail-0008") || strings.Contains(got, "done-0011") || !strings.Contains(got, "run-0009") {
		t.Fatalf("deleted ones are left out of the list: %s", got)
	}
	if got := ids(h.deletions().Shown("server", h.decorated(n.m))); strings.Contains(got, "old-0007") {
		t.Fatalf("and out of the pushes: %s", got)
	}
	if got := ids(h.decorated(n.m)); !strings.Contains(got, "old-0007") {
		t.Fatalf("the hub itself still knows it: %s", got)
	}
	if strings.Contains(got, "stopped-0013") || !strings.Contains(got, "keep-0014") {
		t.Fatalf("only the deleted interrupted session is hidden: %s", got)
	}
	for path, want := range map[string]int{
		"/api/v1/sessions/server/run-0009":  http.StatusConflict,
		"/api/v1/sessions/server/boot-0010": http.StatusConflict,
		"/api/v1/sessions/server/busy-0012": http.StatusConflict,
		"/api/v1/sessions/server/trip-0002": http.StatusBadRequest, // the assistant's: archived instead
		"/api/v1/sessions/server/nope-0000": http.StatusNotFound,
		"/api/v1/sessions/elsewhere/x":      http.StatusNotFound,
	} {
		if c := del(path); c != want {
			t.Fatalf("delete %s: %d, want %d", path, c, want)
		}
	}

	// Kept across a restart (the database's settings, not memory).
	h2 := newTestHub(t)
	h2.store = h.store
	if _, ok := h2.deletions().For("server").Lookup("old-0007"); !ok {
		t.Fatal("not kept")
	}
	// A node restart may classify an unchanged offline transcript as interrupted.
	// Reloaded deletion notes must still filter both HTTP lists and socket snapshots.
	editSessions(n.m, func(list []proto.Session) []proto.Session {
		list = slices.Clone(list)
		for i := range list {
			if list[i].SessionID == "old-0007" {
				list[i].Status = proto.StatusInterrupted
			}
		}
		return list
	})
	for _, rows := range []string{listed(), ids(h2.deletions().Shown("server", h.decorated(n.m)))} {
		if strings.Contains(rows, "old-0007") || strings.Contains(rows, "stopped-0013") || !strings.Contains(rows, "keep-0014") {
			t.Fatalf("reconnected lists retain deletion by ID: %s", rows)
		}
	}

	// Used again (resumed, a new message): listed again.
	editSessions(n.m, func(list []proto.Session) []proto.Session {
		list = slices.Clone(list)
		for i := range list {
			if list[i].SessionID == "old-0007" {
				list[i].UpdatedAt = time.Now().UTC().Add(time.Second)
			}
		}
		return list
	})
	if got := listed(); !strings.Contains(got, "old-0007") || strings.Contains(got, "fail-0008") {
		t.Fatalf("a session used again is back: %s", got)
	}
}

// A deletion made on a terminal row survives a Hub restart and follows the
// conversation to its companion row or a new pane. The old pane can be reused.
func TestAgyDeleteFollowsConversation(t *testing.T) {
	h := newTestHub(t)
	h.store = &settingsStore{vals: map[string][]byte{}}
	const machine = "desk"
	m := newMachine(h, MachineConfig{ID: machine})
	registerMachine(h, m)
	pane := proto.Session{MachineID: machine, SessionID: "agy-w1-p1", PaneID: "w1:p1", Agent: "agy",
		Title: "Notes", Cwd: "/work", Status: proto.StatusIdle}
	const conversation = "agy-conversation-c"
	pane.SetAliases([]string{conversation})
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{pane} })
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	if code, body := ownershipGet(t, h, srv, http.MethodDelete, "/api/v1/sessions/desk/"+pane.SessionID, nil); code != http.StatusOK {
		t.Fatalf("delete: %d %v", code, body)
	}

	restarted := newTestHub(t)
	restarted.store = h.store
	own := pane
	own.SessionID, own.PaneID, own.Status = conversation, "", proto.StatusDone
	own.SetAliases(nil) // the restarted node has no memory of the pane
	own.UpdatedAt = time.Now().UTC().Add(-time.Hour)
	reused := pane // same name and workspace, different conversation
	reused.SetAliases([]string{"agy-conversation-d"})
	reused.UpdatedAt = own.UpdatedAt
	m, _ = historyNode(t, restarted, machine, nodeHistory(historyRows(t, historywire.SourceRuntime, own, reused)))
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{own, reused} })
	restarted.bus.idents = &memIdents{}
	after := httptest.NewServer(restarted.routes())
	defer after.Close()
	manager := connectGuardManager(t, restarted, after.URL, assistantwire.AssistantID, func(method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return nil, fmt.Errorf("unexpected manager call %s", method)
		}
		rows := []proto.Session{own, reused}
		for i := range rows {
			rows[i].Archived = true
		}
		body, err := json.Marshal(map[string]any{"sessions": rows})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, err
	})
	archiveManagerCapability(t, manager, true)
	for _, path := range []string{"/api/v1/sessions", "/api/v1/sessions/archived?machine_id=desk",
		"/api/v1/sessions?include_inactive=1&since=" + own.UpdatedAt.Add(-time.Hour).Format(time.RFC3339Nano)} {
		code, body := ownershipGet(t, restarted, after, http.MethodGet, path, nil)
		rows := archiveReplyRows(t, body)
		if code != http.StatusOK || len(rows) != 1 || rows[0].SessionID != reused.SessionID {
			t.Errorf("%s: %d, listed %q, want only %s", path, code, ids(rows), reused.SessionID)
		}
	}
	if restarted.privateSessions().CanControl(m, own.SessionID) || !restarted.privateSessions().CanControl(m, reused.SessionID) {
		t.Error("extension controls must allow only the new conversation")
	}
	newPane := pane
	newPane.SessionID, newPane.PaneID = "agy-w2-p2", "w2:p2"
	if got := restarted.deletions().Shown(machine, []proto.Session{newPane}); len(got) != 0 {
		t.Errorf("same conversation in a new pane is visible: %s", ids(got))
	}
	if got := restarted.deletions().Shown("laptop", []proto.Session{own}); len(got) != 1 {
		t.Error("deletion hid the conversation ID on another machine")
	}
	own.UpdatedAt = time.Now().Add(time.Second)
	if got := restarted.deletions().Shown(machine, []proto.Session{own}); len(got) != 1 {
		t.Error("a new turn in the original conversation must restore it")
	}
}

// An untouched start can be removed by the Hub while the machine is offline. The inventory remains the node's.
func TestRemoveUntouchedStartWithoutNode(t *testing.T) {
	h, n := conversationsHub(t)
	const sid = "ghost-0026"
	row := proto.Session{SessionID: sid, Cwd: "/work", Status: proto.StatusUnknown, StartedByPersona: true, PaneID: "w1:p1"}
	editSessions(n.m, func(list []proto.Session) []proto.Session { return append(list, row) })
	n.m.mu.Lock()
	n.m.peer = nil
	n.m.online = false
	n.m.mu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api/v1/sessions/{mid}/{sid}", h.withMachine(h.deleteSession))
	remove := func(role string) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/sessions/server/"+sid, nil)
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: role}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}
	if got := remove(roleAnswer); got != http.StatusForbidden {
		t.Fatalf("restricted device removed session: %d", got)
	}
	if got := remove(roleFull); got != http.StatusOK {
		t.Fatalf("offline list removal: %d", got)
	}
	if strings.Contains(ids(h.deletions().Shown("server", h.decorated(n.m))), sid) {
		t.Fatal("removed session still listed")
	}
	if _, found := h.decoratedSession(n.m, sid); !found {
		t.Fatal("Hub forgot the node's inventory")
	}
	row.UpdatedAt = time.Now().Add(time.Second)
	if len(h.deletions().Shown("server", []proto.Session{row})) != 1 {
		t.Fatal("new activity did not revive the row")
	}
}

// A finished session still open on its computer (idle: seen, a Codex App thread the App lists for days) can be
// deleted too: it stays out of the lists whatever its finished status reads next (done, idle, unknown), across a
// reload, and comes back only when it works again, is used again or asks the user something.
func TestDeleteIdleSessions(t *testing.T) {
	h, n := conversationsHub(t)
	now := time.Now().UTC()
	desk := proto.Session{SessionID: "desk-0021", Cwd: "/code/app", Status: proto.StatusIdle, UpdatedAt: now.Add(-2 * time.Hour),
		Agent: "codex", SourceKind: "codex_history", SpaceKind: "codex_app", Capabilities: &proto.SessionCapabilities{Read: true, Send: true}}
	editSessions(n.m, func(list []proto.Session) []proto.Session {
		return append(list,
			proto.Session{SessionID: "seen-0020", Cwd: "/code/app", Status: proto.StatusIdle, UpdatedAt: now.Add(-time.Hour)},
			desk,
			proto.Session{SessionID: "open-0022", Cwd: "/code/app", Status: proto.StatusIdle, UpdatedAt: now.Add(-time.Hour)},
		)
	})
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api/v1/sessions/{mid}/{sid}", h.withMachine(h.deleteSession))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, id := range []string{"seen-0020", "desk-0021"} {
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/sessions/server/"+id, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("delete %s: %d", id, res.StatusCode)
		}
	}
	set := func(id string, f func(*proto.Session)) {
		editSessions(n.m, func(list []proto.Session) []proto.Session {
			for i := range list {
				if list[i].SessionID == id {
					f(&list[i])
				}
			}
			return list
		})
	}
	shown := func() string { return ids(h.deletions().Shown("server", h.decorated(n.m))) }
	if got := shown(); strings.Contains(got, "seen-0020") || strings.Contains(got, "desk-0021") || !strings.Contains(got, "open-0022") {
		t.Fatalf("deleted idle sessions leave the list, the others stay: %s", got)
	}
	// Its finished status changing with no new work (the App marks it unread, then seen; a restart reads unknown) does
	// not bring it back, nor does a reload of the notes.
	for _, st := range []string{proto.StatusDone, proto.StatusUnknown, proto.StatusIdle} {
		set("desk-0021", func(s *proto.Session) { s.Status = st })
		if got := shown(); strings.Contains(got, "desk-0021") {
			t.Fatalf("status %s brought it back: %s", st, got)
		}
	}
	h2 := newTestHub(t)
	h2.store = h.store
	if got := ids(h2.deletions().Shown("server", h.decorated(n.m))); strings.Contains(got, "seen-0020") || strings.Contains(got, "desk-0021") {
		t.Fatalf("kept across a restart: %s", got)
	}
	// A turn running brings it back while it runs, and the turn's newer activity keeps it back.
	set("desk-0021", func(s *proto.Session) { s.Status = proto.StatusWorking })
	if got := shown(); !strings.Contains(got, "desk-0021") {
		t.Fatalf("a working session is listed: %s", got)
	}
	set("desk-0021", func(s *proto.Session) { s.Status, s.UpdatedAt = proto.StatusDone, time.Now().UTC().Add(time.Second) })
	if got := shown(); !strings.Contains(got, "desk-0021") {
		t.Fatalf("used again, it stays listed: %s", got)
	}
	// A question waiting for the user brings it back too.
	set("seen-0020", func(s *proto.Session) { s.PendingInteractions = 1 })
	if got := shown(); !strings.Contains(got, "seen-0020") {
		t.Fatalf("a session waiting for an answer is listed: %s", got)
	}
}
