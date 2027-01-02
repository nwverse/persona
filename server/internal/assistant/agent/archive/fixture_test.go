package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// fixture exercises the real ledger, native worker, HTTP handlers and storage.
// The computer only supplies inventory and answers serialized node requests.
type fixture struct {
	o          *Owner
	h          *fakeHost
	st         *platformtest.MemStore
	mu         sync.Mutex
	rows       []proto.Session
	answers    map[string]func(string, json.RawMessage) (any, error)
	retired    []string
	retireArgs []map[string]any
	retireErr  error
	fences     idleclose.CloseFenceBook
}

type fakeHost struct {
	*platformtest.FakeBase
	f       *fixture
	pending []proto.Interaction
}

type fakeDevices struct {
	ports.Devices
	f *fixture
}

func (d fakeDevices) Session(m, id string) (proto.Session, bool) { return d.f.session(m, id) }
func (d fakeDevices) CallNode(ctx context.Context, m, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.f.callRaw(ctx, m, method, params)
}

func (h *fakeHost) Call(ctx context.Context, m, method string, params, out any) error {
	return h.f.call(ctx, m, method, params, out)
}
func (h *fakeHost) MarkSeen(context.Context, string, string, time.Time) {}
func (h *fakeHost) Late()                                               {}
func (h *fakeHost) Machine(m string) (string, bool)                     { return m, m == "mac" }
func (h *fakeHost) Machines() []string                                  { return []string{"mac"} }
func (h *fakeHost) Unarchived(string) ([]proto.Session, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return slices.Clone(h.f.rows), nil
}
func (h *fakeHost) Fold(string, []proto.Session) {}
func (h *fakeHost) ReadNodeSession(m, id string) (proto.Session, bool, error) {
	r, ok := h.f.session(m, id)
	return r, ok, nil
}
func (h *fakeHost) NodeSession(m, id string) (proto.Session, bool)      { return h.f.session(m, id) }
func (h *fakeHost) DecoratedSession(m, id string) (proto.Session, bool) { return h.f.session(m, id) }
func (h *fakeHost) PublishListAtArchiveMark(string, ...uint64) ([]proto.Session, bool) {
	return nil, true
}
func (h *fakeHost) RefreshDirectionTree(bool)               {}
func (h *fakeHost) MarkRead(context.Context, proto.Session) {}
func (h *fakeHost) EndDepartedCodexQuestions(string)        {}
func (h *fakeHost) WithdrawScreenCards(proto.Session, func(proto.Interaction) bool) int {
	return 0
}
func (h *fakeHost) PendingInteractions() []proto.Interaction { return h.pending }
func (h *fakeHost) Resolve(string, proto.Resolution) error   { return nil }
func (h *fakeHost) TodosHidden(context.Context, []string) map[string]bool {
	return nil
}
func (h *fakeHost) ExtensionHides(context.Context, string) bool { return false }
func (h *fakeHost) Restricted(context.Context) bool             { return false }

var _ Host = (*fakeHost)(nil)

func newFixture(store platform.Store, rows ...proto.Session) *fixture {
	f := &fixture{st: new(platformtest.MemStore), answers: make(map[string]func(string, json.RawMessage) (any, error)), rows: rows}
	if store == nil {
		store = f.st
	}
	h := &fakeHost{FakeBase: new(platformtest.FakeBase)}
	h.SetStore(store)
	h.f = f
	f.h = h
	devs := fakeDevices{f: f}
	o := new(Owner)
	f.o = o.Connect(h, WithCollaborators(
		func() string { return "manager" },
		nil,
		func() ports.Devices { return devs },
		func() ports.Devices { return devs },
		nil,
	))
	return f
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
func (f *fixture) callRaw(_ context.Context, m, method string, raw json.RawMessage) (json.RawMessage, error) {
	var reply any
	var err error
	if answer := f.answers[method]; answer != nil {
		reply, err = answer(m, raw)
	} else {
		switch method {
		case "session.retire", "session.retire_guarded":
			var obj map[string]any
			if err := json.Unmarshal(raw, &obj); err != nil {
				return nil, err
			}
			obj["method"] = method
			f.mu.Lock()
			f.retireArgs = append(f.retireArgs, obj)
			f.retired = append(f.retired, obj["session_id"].(string))
			f.mu.Unlock()
			reply, err = map[string]bool{"closed": true, "guard_verified": true}, f.retireErr
		case nativearchive.SessionArchive, nativearchive.SessionUnarchive:
			reply = map[string]string{"native": "done", "via": "app_server"}
		default:
			return nil, fmt.Errorf("unexpected node call %s", method)
		}
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(reply)
}
func (f *fixture) call(ctx context.Context, m, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	data, err := f.callRaw(ctx, m, method, raw)
	if err != nil || out == nil || len(data) == 0 {
		return err
	}
	return json.Unmarshal(data, out)
}

func closeFixture(t *testing.T, edit func(*proto.Session)) (*fixture, proto.Session) {
	t.Helper()
	row := proto.Session{MachineID: "mac", SessionID: "open-claude", Agent: "claude", Title: "open", PaneID: "w1:p1", Status: proto.StatusIdle, State: proto.StateIdle, StartedByPersona: true, UpdatedAt: time.Now().Add(-time.Hour).UTC()}
	if edit != nil {
		edit(&row)
	}
	return newFixture(nil, row), row
}

func archiveFixture(t *testing.T) (*fixture, []proto.Session) {
	t.Helper()
	var rows []proto.Session
	for _, agent := range []string{"claude", "codex"} {
		rows = append(rows, proto.Session{MachineID: "mac", SessionID: agent + "-session", Agent: agent, Status: proto.StatusOffline, State: proto.StateOffline, Title: agent + " history", UpdatedAt: time.Now().Add(-time.Hour)})
	}
	return newFixture(nil, rows...), rows
}

func inventory(t *testing.T, o *Owner) []proto.Session {
	t.Helper()
	list, _, err := o.Inventory(t.Context(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func archiveRequest(o *Owner, mid, sid, role string, archived bool) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.SetPathValue("sid", sid)
	r.Header.Set(assistantwire.RoleHeader, role)
	o.SetHTTP(w, r, mid, archived)
	return w
}
func archiveRows(t *testing.T, o *Owner) []proto.Session {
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
	return body.Sessions
}
func archivedIDs(t *testing.T, o *Owner) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, row := range archiveRows(t, o) {
		out[row.SessionID] = true
	}
	return out
}

type nativeNode struct {
	mu     sync.Mutex
	answer func(string) (any, error)
	got    []string
}

func playNativeNode(f *fixture, machine string) *nativeNode {
	nn := new(nativeNode)
	for _, method := range []string{nativearchive.SessionArchive, nativearchive.SessionUnarchive} {
		f.answerNode(method, func(m string, raw json.RawMessage) (any, error) {
			if m != machine {
				return nil, fmt.Errorf("unexpected machine %q", m)
			}
			var p struct {
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			nn.mu.Lock()
			nn.got = append(nn.got, method+" "+p.SessionID)
			answer := nn.answer
			nn.mu.Unlock()
			if answer != nil {
				return answer(method)
			}
			return map[string]string{"native": "done", "via": "app_server"}, nil
		})
	}
	return nn
}
func (n *nativeNode) calls() []string { n.mu.Lock(); defer n.mu.Unlock(); return slices.Clone(n.got) }
func (n *nativeNode) set(answer func(string) (any, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answer = answer
}
