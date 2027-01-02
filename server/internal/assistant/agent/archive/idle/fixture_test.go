package idle

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fixture drives the real archive ledger and idle owner. The host is only the assistant facts and node transport.
type fixture struct {
	archives *agentarchive.Owner
	idle     *Owner
	host     *idleHost
	st       *platformtest.MemStore

	mu      sync.Mutex
	rows    []proto.Session
	answers map[string]func(string, json.RawMessage) (any, error)
	retired []string

	fences  idleclose.CloseFenceBook
	nowFunc func() time.Time
}

type idleHost struct {
	*platformtest.FakeBase
	f          *fixture
	connection MachineStatus
	pending    []proto.Interaction
	reserve    func(string, []string) (func(), string, bool)
	openReason func(string, []string) string
}

func (h *idleHost) Call(ctx context.Context, m, method string, params, out any) error {
	return h.f.call(ctx, m, method, params, out)
}
func (h *idleHost) NodeCall(ctx context.Context, m, method string, params, out any) error {
	return h.f.call(ctx, m, method, params, out)
}
func (h *idleHost) PhysicalSession(m, id string) (proto.Session, bool)  { return h.f.session(m, id) }
func (h *idleHost) MarkSeen(context.Context, string, string, time.Time) {}
func (h *idleHost) Late()                                               {}
func (h *idleHost) Canonical(m string) string                           { return m }
func (h *idleHost) Machine(m string) (string, bool)                     { return m, m == "mac" }
func (h *idleHost) Machines() []string                                  { return []string{"mac"} }
func (h *idleHost) Connection() MachineStatus                           { return h.connection }
func (h *idleHost) Unarchived(string) ([]proto.Session, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return slices.Clone(h.f.rows), nil
}
func (h *idleHost) Fold(string, []proto.Session) {}
func (h *idleHost) ReadNodeSession(m, id string) (proto.Session, bool, error) {
	r, ok := h.f.session(m, id)
	return r, ok, nil
}
func (h *idleHost) NodeSession(m, id string) (proto.Session, bool)      { return h.f.session(m, id) }
func (h *idleHost) DecoratedSession(m, id string) (proto.Session, bool) { return h.f.session(m, id) }
func (h *idleHost) Visible(_ string, rows []proto.Session) []proto.Session {
	return rows
}
func (h *idleHost) PublishList(string) []proto.Session { return nil }
func (h *idleHost) PublishListAtArchiveMark(string, ...uint64) ([]proto.Session, bool) {
	return nil, true
}
func (h *idleHost) RefreshDirectionTree(bool)               {}
func (h *idleHost) MarkRead(context.Context, proto.Session) {}
func (h *idleHost) Reclaim(context.Context, string, string, string) {
}
func (h *idleHost) EndDepartedCodexQuestions(string) {}
func (h *idleHost) WithdrawScreenCards(proto.Session, func(proto.Interaction) bool) int {
	return 0
}
func (h *idleHost) PendingInteractions() []proto.Interaction { return h.pending }
func (h *idleHost) Resolve(string, proto.Resolution) error   { return nil }
func (h *idleHost) Directions(context.Context) (map[string]direction.Direction, bool) {
	return nil, true
}
func (h *idleHost) MainConversationID(context.Context) string { return "" }
func (h *idleHost) Leader(context.Context, string) bool       { return false }
func (h *idleHost) EnsureTodosLoaded(context.Context) error   { return nil }
func (h *idleHost) TodoInputs() ([]archiveread.TodoLinkInput, map[[2]string]bool) {
	return nil, nil
}
func (h *idleHost) ResponsibleSessions() []todobook.SessionRef { return nil }
func (h *idleHost) ReserveIdleClose(mid string, ids []string) (func(), string, bool) {
	return h.reserve(mid, ids)
}
func (h *idleHost) CheckOpen(mid string, ids []string) string { return h.openReason(mid, ids) }
func (h *idleHost) TodosHidden(context.Context, []string) map[string]bool {
	return nil
}
func (h *idleHost) Manager() string { return "manager" }
func (h *idleHost) WithExtensionReader(ctx context.Context, _ string) context.Context {
	return ctx
}
func (h *idleHost) ExtensionHides(context.Context, string) bool { return false }
func (h *idleHost) Restricted(context.Context) bool             { return false }

var (
	_ agentarchive.Host = (*idleHost)(nil)
	_ Host              = (*idleHost)(nil)
)

func newIdleFixture(store platform.Store, rows ...proto.Session) *fixture {
	f := &fixture{st: new(platformtest.MemStore), answers: make(map[string]func(string, json.RawMessage) (any, error)), rows: rows}
	if store == nil {
		store = f.st
	}
	h := &idleHost{FakeBase: new(platformtest.FakeBase), f: f}
	h.SetStore(store)
	f.host = h
	a := new(agentarchive.Owner).Connect(h)
	f.archives = a
	o := new(Owner).Connect(h, a)
	f.idle = o
	o.SetClockForTest(func() time.Time {
		if f.nowFunc != nil {
			return f.nowFunc()
		}
		return time.Now()
	})
	h.openReason = o.openReason
	h.reserve = func(mid string, ids []string) (func(), string, bool) {
		if reason := o.openReason(mid, ids); reason != "" {
			return nil, reason, false
		}
		var keys [][2]string
		for _, id := range ids {
			if id != "" {
				keys = append(keys, [2]string{mid, id})
			}
		}
		return f.fences.Acquire(keys), "", true
	}
	return f
}

func closeIdleFixture(t *testing.T, edit func(*proto.Session)) (*fixture, proto.Session) {
	t.Helper()
	row := proto.Session{MachineID: "mac", SessionID: "open-claude", Agent: "claude", Title: "open", PaneID: "w1:p1", Status: proto.StatusIdle, State: proto.StateIdle, StartedByPersona: true, UpdatedAt: time.Now().Add(-time.Hour).UTC()}
	if edit != nil {
		edit(&row)
	}
	return newIdleFixture(nil, row), row
}

func (f *fixture) list(rows []proto.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = slices.Clone(rows)
}

func (f *fixture) session(m, id string) (proto.Session, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rows {
		if r.MachineID == m && r.SessionID == id {
			return r, true
		}
	}
	return proto.Session{}, false
}

func (f *fixture) answerNode(method string, answer func(string, json.RawMessage) (any, error)) {
	f.answers[method] = answer
}

func (f *fixture) call(_ context.Context, m, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var reply any
	if answer := f.answers[method]; answer != nil {
		reply, err = answer(m, raw)
	} else {
		switch method {
		case "session.retire", "session.retire_guarded":
			var obj map[string]any
			if err := json.Unmarshal(raw, &obj); err != nil {
				return err
			}
			f.mu.Lock()
			f.retired = append(f.retired, obj["session_id"].(string))
			f.mu.Unlock()
			reply = map[string]bool{"closed": true, "guard_verified": true}
		default:
			return fmt.Errorf("unexpected node call %s", method)
		}
	}
	if err != nil || out == nil {
		return err
	}
	data, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func archivedIDs(t *testing.T, o *agentarchive.Owner) map[string]bool {
	t.Helper()
	w := httptest.NewRecorder()
	o.ListHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/archived", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("archives: %d %s", w.Code, w.Body)
	}
	var body struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, row := range body.Sessions {
		out[row.SessionID] = true
	}
	return out
}

var _ = assistantwire.RoleHeader

// openReason is the task book's answer over the fixture's facts.
func (svc *Owner) openReason(mid string, candidates []string) string {
	links := agentarchive.SessionLinks(svc.host)
	for _, id := range candidates {
		if open, _, _, _ := links.Link(mid, id); open {
			return "session is linked to an open to-do"
		}
	}
	if svc.HasOpenResponsibleTodo(mid, candidates) {
		return "session is responsible for an open to-do"
	}
	return ""
}
