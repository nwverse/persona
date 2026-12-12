package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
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
				// A manager's actual reply is not proof that the Hub never dispatched the write.
				{http.StatusServiceUnavailable, "{ \"code\": \"assistant_offline\" }\n"},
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

// Count actual requests, not just changed rows: a second forward could hit the stale snapshot and change nothing.
// The gate holds the real Service's return to the bus adapter, after its transaction but before the RPC reply.
type groupReplyGate struct {
	*mirrorDevices
	calls      atomic.Int32
	moveCalls  atomic.Int32
	afterFirst func()
}

func (g *groupReplyGate) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == grouptest.Rename && g.calls.Add(1) == 1 && g.afterFirst != nil {
			defer g.afterFirst()
		}
		if r.Method == http.MethodPut && r.URL.Path == grouptest.Move {
			g.moveCalls.Add(1)
		}
		next.ServeHTTP(w, r)
	})
}

type groupDeliveryFixture struct {
	h        *Hub
	srv      *httptest.Server
	manager  *db.DB
	observer *pgx.Conn
	gate     *groupReplyGate
}

func newGroupDeliveryFixture(t *testing.T) *groupDeliveryFixture {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required for the group delivery test")
	}
	ctx := t.Context()
	dsn, drop, err := dbtest.Own(ctx, base)
	requireNoError(t, err)
	t.Cleanup(drop)
	hubStore, err := db.Open(ctx, dsn, db.HubSet)
	requireNoError(t, err)
	t.Cleanup(hubStore.Close)
	manager, err := db.Open(ctx, dsn, db.ManagerSet)
	requireNoError(t, err)
	t.Cleanup(manager.Close)
	observer, err := pgx.Connect(ctx, dsn)
	requireNoError(t, err)
	t.Cleanup(func() { _ = observer.Close(context.Background()) })
	grouptest.Seed(t, manager, "box")
	h := newTestHub(t)
	h.store = hubStore
	return &groupDeliveryFixture{h, serveTestBusHub(t, h), manager, observer, &groupReplyGate{mirrorDevices: mirrorOf(h)}}
}

func (f *groupDeliveryFixture) connect(t *testing.T) {
	t.Helper()
	dialAssistantWithStore(t, f.h, f.srv.URL, false, f.manager, func(o *assistant.BusOptions) { o.Devices = f.gate })
}

func (f *groupDeliveryFixture) rename(ctx context.Context, op, body string) *httptest.ResponseRecorder {
	return f.request(ctx, http.MethodPost, grouptest.Rename, op, body)
}

func (f *groupDeliveryFixture) request(ctx context.Context, method, path, op, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+f.h.cfg.Token)
	r.Header.Set("X-Persona-Op-Id", op)
	w := httptest.NewRecorder()
	f.srv.Config.Handler.ServeHTTP(w, r)
	return w
}

func (f *groupDeliveryFixture) readReceipt(t *testing.T, op string) db.ClientOp {
	t.Helper()
	raw := taskHTTP(t, f.srv.Config.Handler, http.MethodGet, "/api/v1/ops/"+op, f.h.cfg.Token, "", "", "", http.StatusOK)
	var row db.ClientOp
	requireNoError(t, json.Unmarshal([]byte(raw), &row))
	return row
}

func (f *groupDeliveryFixture) receipt(t *testing.T, op, state string, answer *httptest.ResponseRecorder) {
	t.Helper()
	row := f.readReceipt(t, op)
	if row.ID != op || row.Kind != conversationGroupRenameOp || row.State != state {
		t.Fatalf("receipt for %s: kind=%s id=%s state=%s, want %s", op, row.Kind, row.ID, row.State, state)
	}
	if answer == nil {
		if string(row.Result) != "null" {
			t.Fatalf("pending receipt already has result: %s", row.Result)
		}
		return
	}
	var result clientOpResult
	requireNoError(t, json.Unmarshal(row.Result, &result))
	if result.Status != answer.Code || string(result.Body) != answer.Body.String() {
		t.Fatalf("receipt = %d %q; first response = %d %q", result.Status, result.Body, answer.Code, answer.Body)
	}
}

func (f *groupDeliveryFixture) replay(t *testing.T, op, body, state string, first *httptest.ResponseRecorder) {
	t.Helper()
	rows, calls := grouptest.ObservedPair(t, f.observer), f.gate.calls.Load()
	f.receipt(t, op, state, first)
	if got := f.rename(t.Context(), op, body); got.Code != first.Code || got.Body.String() != first.Body.String() {
		t.Fatalf("same-ID replay = %d %s; first = %d %s", got.Code, got.Body, first.Code, first.Body)
	}
	changed := strings.Replace(body, `"to":"plans"`, `"to":"later"`, 1)
	if got := f.rename(t.Context(), op, changed); got.Code != http.StatusConflict || strings.TrimSpace(got.Body.String()) != `{"code":"op_id_reused"}` {
		t.Fatalf("changed body with the original ID = %d %s", got.Code, got.Body)
	}
	if f.gate.calls.Load() != calls || grouptest.ObservedPair(t, f.observer) != rows {
		t.Fatal("a replay forwarded another rename or changed the durable rows")
	}
	f.receipt(t, op, state, first)
}

// One independent SQL snapshot proves both parts of the rename were committed (not just installed in a Service cache).
func (f *groupDeliveryFixture) committedRename(t *testing.T, before [2]grouptest.Row) {
	t.Helper()
	after := grouptest.ObservedPair(t, f.observer)
	var profile assistant.Settings
	var members convtags.Records
	requireNoError(t, json.Unmarshal([]byte(after[0].JSON), &profile))
	requireNoError(t, json.Unmarshal([]byte(after[1].JSON), &members))
	a, b := members[grouptest.Main], members[grouptest.Other]
	if after[0].Rev != before[0].Rev+1 || after[1].Rev != before[1].Rev+1 ||
		!slices.Equal(profile.ConversationGroups, []assistantwire.ConversationGroup{{Tag: "plans", Color: "blue"}}) ||
		!slices.Equal(profile.ConversationTagFilters, []string{"plans", "trip"}) || a == nil || b == nil ||
		!slices.Equal(a.Tags, []string{"plans", "misc"}) || !slices.Equal(b.Tags, []string{"plans", "keep"}) {
		t.Fatalf("incomplete rename: revisions %d/%d -> %d/%d, groups=%v filters=%v members=%v", before[0].Rev, before[1].Rev, after[0].Rev, after[1].Rev, profile.ConversationGroups, profile.ConversationTagFilters, members)
	}
}

func TestConversationGroupDefiniteRefusalsOverPostgres(t *testing.T) {
	f := newGroupDeliveryFixture(t)
	registerMachine(f.h, newMachine(f.h, MachineConfig{ID: "box"}))
	f.connect(t)
	grouptest.Tombstone(t, f.manager, "box")
	for _, tc := range []struct {
		kind, method, path, op, body, code string
		status                             int
		calls                              *atomic.Int32
	}{
		{conversationGroupRenameOp, http.MethodPost, grouptest.Rename, "44000000-0000-4000-8000-000000000404",
			`{"from":"absent","to":"plans","expected_conversation_groups":` + grouptest.Planning + `}`, "not_found", http.StatusNotFound, &f.gate.calls},
		{conversationGroupOp, http.MethodPut, grouptest.Move, "44000000-0000-4000-8000-000000000410",
			grouptest.Trip, "conversation_deleted", http.StatusGone, &f.gate.moveCalls},
	} {
		t.Run(tc.code, func(t *testing.T) {
			before := grouptest.ObservedPair(t, f.observer)
			first := f.request(t.Context(), tc.method, tc.path, tc.op, tc.body)
			var refusal struct{ Code string }
			requireNoError(t, json.Unmarshal(first.Body.Bytes(), &refusal))
			if first.Code != tc.status || refusal.Code != tc.code || tc.calls.Load() != 1 {
				t.Fatalf("first %s %s: %d %s; manager calls=%d", tc.method, tc.path, first.Code, first.Body, tc.calls.Load())
			}
			row := f.readReceipt(t, tc.op)
			var result clientOpResult
			requireNoError(t, json.Unmarshal(row.Result, &result))
			replay := f.request(t.Context(), tc.method, tc.path, tc.op, tc.body)
			after := grouptest.ObservedPair(t, f.observer)
			t.Logf("%s %s %s op=%s: first=%d %q; receipt=%s/%d %q; replay=%d %q; manager calls=%d; profile/book revisions=%d/%d -> %d/%d",
				tc.method, tc.path, tc.body, tc.op, first.Code, first.Body, row.State, result.Status, result.Body, replay.Code, replay.Body, tc.calls.Load(), before[0].Rev, before[1].Rev, after[0].Rev, after[1].Rev)
			if row.ID != tc.op || row.Kind != tc.kind || row.State != "failed" || result.Status != first.Code || string(result.Body) != first.Body.String() || replay.Code != first.Code || replay.Body.String() != first.Body.String() {
				t.Error("the original UUID must retain and replay the manager's definite refusal")
			}
			if tc.calls.Load() != 1 || after != before {
				t.Error("receipt lookup or replay forwarded a second write, or a refusal changed the group rows")
			}
		})
	}
}

func TestConversationGroupManagerDeliveryOverPostgres(t *testing.T) {
	const rename = `{"from":"planning","to":"plans","expected_conversation_groups":` + grouptest.Planning + `}`
	t.Run("commit before lost manager reply", func(t *testing.T) {
		const op = "44000000-0000-4000-8000-000000000010"
		f := newGroupDeliveryFixture(t)
		committed, release := make(chan struct{}), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		defer finish()
		f.gate.afterFirst = func() { close(committed); <-release }
		f.connect(t)
		before := grouptest.ObservedPair(t, f.observer)
		link := f.h.busConnOf(assistantwire.AssistantID)
		if link == nil {
			t.Fatal("manager link missing before rename")
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- f.rename(t.Context(), op, rename) }()
		receiveWithin(t, committed, 10*time.Second, "manager did not finish rename")
		f.committedRename(t, before)
		f.receipt(t, op, "pending", nil)
		requireNoError(t, link.ws.CloseNow()) // the caller stays connected; only the manager's reply is lost
		first := receiveWithin(t, done, 10*time.Second, "Hub did not report the lost manager reply")
		finish()
		var body struct {
			Code, Delivered string
			Retryable       *bool
		}
		requireNoError(t, json.Unmarshal(first.Body.Bytes(), &body))
		if first.Code != http.StatusBadGateway || body.Code != assistantwire.CodeAssistantInDoubt || body.Delivered != "unknown" || body.Retryable == nil || *body.Retryable {
			t.Errorf("after verified commit and lost manager reply: %d %s, want 502 assistant_in_doubt, delivered unknown, retryable false", first.Code, first.Body)
		}
		waitFor(t, "manager reconnect", func() bool { c := f.h.busConnOf(assistantwire.AssistantID); return c != nil && c != link })
		if f.gate.calls.Load() != 1 {
			t.Fatal("expected exactly one rename before retry")
		}
		f.replay(t, op, rename, "unknown", first)
	})
	t.Run("not dispatched then connected", func(t *testing.T) {
		const op = "44000000-0000-4000-8000-000000000011"
		f := newGroupDeliveryFixture(t)
		before := grouptest.ObservedPair(t, f.observer)
		first := f.rename(t.Context(), op, rename)
		var body struct{ Code string }
		requireNoError(t, json.Unmarshal(first.Body.Bytes(), &body))
		if first.Code != http.StatusServiceUnavailable || body.Code != assistantwire.CodeAssistantOffline || f.gate.calls.Load() != 0 || grouptest.ObservedPair(t, f.observer) != before {
			t.Fatalf("undispatched rename: %d %s, calls=%d", first.Code, first.Body, f.gate.calls.Load())
		}
		row, err := f.h.store.ClientOp(t.Context(), op)
		requireNoError(t, err)
		if row != nil {
			t.Errorf("undispatched rename kept a %s receipt", row.State)
		}
		f.connect(t)
		retry := f.rename(t.Context(), op, rename)
		if retry.Code != http.StatusOK || f.gate.calls.Load() != 1 {
			t.Fatalf("same ID after reconnect: %d %s, manager calls=%d, want 200 and one", retry.Code, retry.Body, f.gate.calls.Load())
		}
		f.committedRename(t, before)
		f.replay(t, op, rename, "done", retry)
	})
	t.Run("manager refused stale snapshot", func(t *testing.T) {
		const op = "44000000-0000-4000-8000-000000000012"
		// Both clients want the same final group, but the first last saw it named draft, not planning.
		stale := strings.ReplaceAll(rename, `"planning"`, `"draft"`)
		f := newGroupDeliveryFixture(t)
		f.connect(t)
		before := grouptest.ObservedPair(t, f.observer)
		first := f.rename(t.Context(), op, stale)
		if first.Code != http.StatusConflict || f.gate.calls.Load() != 1 || grouptest.ObservedPair(t, f.observer) != before {
			t.Fatalf("stale snapshot: %d %s, calls=%d", first.Code, first.Body, f.gate.calls.Load())
		}
		f.receipt(t, op, "failed", first)
		if other := f.rename(t.Context(), "", rename); other.Code != http.StatusOK || f.gate.calls.Load() != 2 {
			t.Fatalf("other caller's rename: %d %s, calls=%d", other.Code, other.Body, f.gate.calls.Load())
		}
		f.committedRename(t, before)
		f.replay(t, op, stale, "failed", first)
	})
}
