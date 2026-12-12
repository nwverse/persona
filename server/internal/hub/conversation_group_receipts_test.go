package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func newGroupReceiptHub(t *testing.T) (*Hub, *receiptStore) {
	t.Helper()
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: make(map[string]db.ClientOp)}}
	h.store = store
	return h, store
}

func groupReceiptHTTP(t *testing.T, mux http.Handler, method, path, token, manager, op, language, body string, status int) string {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept-Language", language)
	if manager != "" {
		r.Header.Set(ManagerHeader, manager)
	}
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s (%s): status %d, want %d: %s", method, path, language, w.Code, status, w.Body)
	}
	return w.Body.String()
}

func TestConversationGroupWriteReceipts(t *testing.T) {
	const expected = `"expected_conversation_groups":[]`
	for _, tc := range []struct{ name, pattern, body string }{
		{"replace", assistantwire.RouteConversationGroups, `{"conversation_groups":[{"tag":"Work","color":"teal"}],` + expected + `}`},
		{"move", assistantwire.RouteConversationGroup, `{"group":"Work",` + expected + `}`},
		{"rename", assistantwire.RouteConversationGroupRename, `{"from":"Home","to":"Work",` + expected + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method, path, _ := strings.Cut(strings.Replace(tc.pattern, "{id}", "chat-1", 1), " ")
			h, store := newGroupReceiptHub(t)
			manager, _ := connectInboxManager(t, h)
			var calls atomic.Int32
			var answer atomic.Value
			manager.mu.Lock()
			manager.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
				calls.Add(1)
				if r.Method != method || r.Path != path || string(r.Body) != tc.body || http.Header(r.Header).Get(assistantwire.RoleHeader) != roleFull {
					return nil, fmt.Errorf("unexpected group relay: %s %s %s", r.Method, r.Path, r.Body)
				}
				return answer.Load(), nil
			}
			manager.mu.Unlock()
			mux := h.routes()
			// A replacement Hub shares only the receipt store. It cannot produce a manager reply itself.
			other := newTestHub(t)
			other.store = store
			cold := other.routes()
			for _, outcome := range []struct {
				status int
				body   string
			}{
				{http.StatusOK, "{ \"ok\" : true, \"changed\" : true }\n"},
				// A localizable error makes the change of Accept-Language observable if replay rewrites the response.
				{http.StatusConflict, "{ \"error\": \"no such inbox item\", \"code\": \"groups_changed\" }\n"},
				{http.StatusNotFound, "{ \"error\": \"No such group.\" }\n"},
			} {
				op := fmt.Sprintf("44000000-0000-4000-8000-%012d", outcome.status)
				answer.Store(assistantwire.HTTPResponse{Status: outcome.status, Body: []byte(outcome.body)})
				before := calls.Load()
				first := groupReceiptHTTP(t, mux, method, path, h.cfg.Token, "", op, "en", tc.body, outcome.status)
				replay := groupReceiptHTTP(t, mux, method, path, h.cfg.Token, "", op, "ja", tc.body, outcome.status)
				persisted := groupReceiptHTTP(t, cold, method, path, other.cfg.Token, "", op, "zh-Hans", "\n"+tc.body+" ", outcome.status)
				if first != outcome.body || replay != first || persisted != first {
					t.Fatalf("manager/first/replay/cold replay: %q / %q / %q / %q", outcome.body, first, replay, persisted)
				}
				changed := strings.Replace(tc.body, expected, `"expected_conversation_groups":[{"tag":"Home","color":"blue"}]`, 1)
				if got := taskHTTP(t, mux, method, path, h.cfg.Token, "", op, changed, http.StatusConflict); strings.TrimSpace(got) != `{"code":"op_id_reused"}` {
					t.Fatalf("different expected snapshot reused the receipt: %s", got)
				}
				if got := calls.Load() - before; got != 1 {
					t.Fatalf("status %d: %d manager forwards, want 1", outcome.status, got)
				}
			}
			before, receipts := calls.Load(), len(receiptStates(store))
			answer.Store(assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{}`)})
			for range 2 {
				taskHTTP(t, mux, method, path, h.cfg.Token, "", "", tc.body, http.StatusOK)
			}
			if calls.Load()-before != 2 || len(receiptStates(store)) != receipts {
				t.Fatal("legacy requests should each reach the manager without claiming a receipt")
			}
		})
	}
}

func TestConversationGroupWriteManagerScope(t *testing.T) {
	const personal, team = assistantwire.AssistantID, "m-44a001"
	const list = "/api/v1/assistant/conversation-groups"
	const move = "/api/v1/assistant/conversations/chat-1/group"
	const groups = `{"conversation_groups":[],"expected_conversation_groups":[]}`
	const group = `{"group":"Work","expected_conversation_groups":[]}`
	const op = "44000000-0000-4000-8000-000000000001"
	const moveOp = "44000000-0000-4000-8000-000000000002"
	h, store := newGroupReceiptHub(t)
	devices := newPairStore()
	store.memStore.sharedStore = devices
	requireNoError(t, devices.CreateDeviceToken(t.Context(), db.DeviceToken{ID: "device-watch", Role: roleAnswer}, hashToken("example-watch")))
	h.bus.idents = newMemManagerStore()
	srv := serveTestBusHub(t, h)
	mux := srv.Config.Handler
	var personalCalls, teamCalls atomic.Int32
	connect := func(id string, calls *atomic.Int32) *guardManager {
		return connectGuardManager(t, h, srv.URL, id, func(method string, _ json.RawMessage) (any, error) {
			if method != assistantwire.MethodHTTP {
				return nil, nil
			}
			calls.Add(1)
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(id)}, nil
		})
	}
	a := connect(personal, &personalCalls)
	connect(team, &teamCalls)
	requireNoError(t, a.call(t, assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: "personal", Seq: 1,
		Sessions: []assistantwire.SessionView{{SessionID: "chat-1", MachineID: "box"}}}, nil))

	put := func(path, token, manager, id, body string, status int) string {
		t.Helper()
		return taskHTTP(t, mux, http.MethodPut, path, token, manager, id, body, status)
	}
	put(list, "", "", op, groups, http.StatusUnauthorized)
	put(list, "example-watch", "", op, groups, http.StatusForbidden)
	put(list, h.cfg.Token, "missing-manager", op, groups, http.StatusNotFound)
	put(list, h.cfg.Token, "", "not-a-uuid", groups, http.StatusBadRequest)
	if len(receiptStates(store)) != 0 || personalCalls.Load()+teamCalls.Load() != 0 {
		t.Fatal("failed admission claimed a receipt or reached a manager")
	}
	if got := put(list, h.cfg.Token, "", op, groups, http.StatusOK); got != personal {
		t.Fatalf("default manager: %q", got)
	}
	requireNoError(t, h.managerStore().PutSetting(t.Context(), managerDefaultKey, team))
	h.ownersChanged()
	if got := put(list, h.cfg.Token, "", op, groups, http.StatusConflict); strings.TrimSpace(got) != `{"code":"op_id_reused"}` {
		t.Fatalf("a changed default reused the old manager's receipt: %s", got)
	}
	for _, sel := range []struct{ path, header string }{{list, personal}, {list + "?manager=" + personal, ""}} {
		if got := put(sel.path, h.cfg.Token, sel.header, op, groups, http.StatusOK); got != personal {
			t.Fatalf("explicit original manager after a default switch: %s", got)
		}
	}
	put(list, "example-watch", personal, op, groups, http.StatusForbidden) // a receipt does not confer permission
	put(list+"?other=1", h.cfg.Token, personal, op, groups, http.StatusConflict)
	if got := put(move, h.cfg.Token, "", moveOp, group, http.StatusOK); got != personal {
		t.Fatalf("the owning manager, not the new default, must receive the move: %s", got)
	}
	put(move, h.cfg.Token, team, moveOp, group, http.StatusConflict)
	put(move, h.cfg.Token, personal, op, groups, http.StatusConflict) // same body, different route
	if got := put(move, h.cfg.Token, team, "44000000-0000-4000-8000-000000000003", group, http.StatusOK); got != team {
		t.Fatalf("a fresh, explicitly selected move went to %s", got)
	}
	if personalCalls.Load() != 2 || teamCalls.Load() != 1 {
		t.Fatalf("manager forwards: personal=%d team=%d", personalCalls.Load(), teamCalls.Load())
	}
}

// The app disconnects while the manager holds the write. A retry may arrive before persistence; neither request
// should send another mutation, and the retry must receive the manager's bytes rather than an uncertain-delivery reply.
func TestConversationGroupWriteLostClientResponse(t *testing.T) {
	const path = "/api/v1/assistant/conversation-groups/rename"
	const body = `{"from":"Old","to":"New","expected_conversation_groups":[]}`
	const op = "44000000-0000-4000-8000-000000000004"
	const reply = "{ \"ok\": true, \"changed\": true }\n"
	h, store := newGroupReceiptHub(t)
	store.ops.read = make(chan struct{}, 1)
	manager, _ := connectInboxManager(t, h)
	var calls atomic.Int32
	arrived, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	manager.mu.Lock()
	manager.http = func(context.Context, assistantwire.HTTPRequest) (any, error) {
		if calls.Add(1) == 1 {
			close(arrived)
			<-release
		}
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(reply)}, nil
	}
	manager.mu.Unlock()
	mux := h.routes()
	firstRequest := make(chan context.Context, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstRequest <- r.Context()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, strings.NewReader(body))
	requireNoError(t, err)
	r.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	r.Header.Set("X-Persona-Op-Id", op)
	lost := make(chan error, 1)
	go func() {
		resp, err := srv.Client().Do(r)
		if resp != nil {
			resp.Body.Close()
		}
		lost <- err
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the write never reached the manager")
	}
	cancel()
	if err := <-lost; !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller received a response instead of disconnecting: %v", err)
	}
	// The Hub has seen the disconnect, but its admitted operation is still waiting on the manager.
	select {
	case <-(<-firstRequest).Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the disconnect did not reach the Hub")
	}
	retry := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	retry.RemoteAddr = "127.0.0.1:12345"
	retry.Header = r.Header.Clone()
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(w, retry)
	}()
	select {
	case <-store.ops.read: // duplicate polled the pending receipt, not another manager call
	case <-done:
		t.Fatalf("retry returned before the manager answered: %d %s", w.Code, w.Body)
	case <-time.After(5 * time.Second):
		t.Fatal("retry did not wait on the receipt")
	}
	finish()
	<-done
	if w.Code != http.StatusOK || w.Body.String() != reply || calls.Load() != 1 || receiptStates(store)[op] != "done" {
		t.Fatalf("after disconnect: %d %q, forwards=%d, receipt=%s", w.Code, w.Body, calls.Load(), receiptStates(store)[op])
	}
}
