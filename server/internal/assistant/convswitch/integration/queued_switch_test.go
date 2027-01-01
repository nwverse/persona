package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A switch chosen while its conversation works (docs/protocol/protocol.md "Queuing a switch behind the current work").
// The tests use the HTTP routes, the send path and the manager's own loops, with a fake computer on a real database.

// queuedSwitchHub is the hub with one computer, "server", which keeps what it was asked and sent.
type queuedSwitchHub struct {
	*handoffTestHub
	callMu       sync.Mutex
	methods      []string
	preparations []map[string]any
	// sent is each delivery as "message>computer session", in the order the computer got them.
	sent     []string
	refuse   map[string]error // sends, by session prefix
	fail     map[string]error // other calls, by method
	snapshot assistant.Snapshot
	// texts is the text of each delivery in sent, as the computer got it.
	texts []string
	// turn is the computer's own word on a conversation's turn.
	turn func(context.Context) (json.RawMessage, error)
}

func (h *queuedSwitchHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.handoffTestHub.Hello(ctx)
	hello.DoneDelayMS = 1
	return hello, err
}

func (h *queuedSwitchHub) Snapshot(_ context.Context, s assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.callMu.Lock()
	defer h.callMu.Unlock()
	h.snapshot = s
	return assistant.SnapshotResult{OK: true, Seq: s.Seq}, nil
}

func (h *queuedSwitchHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.callMu.Lock()
	defer h.callMu.Unlock()
	h.methods = append(h.methods, p.Method)
	if err := h.fail[p.Method]; err != nil {
		return nil, err
	}
	switch p.Method {
	case "assistant.segment.prepare":
		var target map[string]any
		_ = json.Unmarshal(p.Params, &target)
		h.preparations = append(h.preparations, target)
		id, launcher, model := fmt.Sprintf("prepared-chat-%d", len(h.preparations)), fmt.Sprint(target["launcher"]), fmt.Sprint(target["model"])
		h.set(proto.Session{SessionID: id, MachineID: "server", Assistant: true, Agent: h.engines[launcher], Launcher: launcher, Model: model, RequestedModel: &model,
			Effort: fmt.Sprint(target["effort"]), PermissionMode: fmt.Sprint(target["permission_mode"]), Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100})
		return json.Marshal(map[string]any{"session_id": id, "prepared": true})
	case "assistant.segment.turn":
		if h.turn != nil {
			h.callMu.Unlock() // it can take its time
			defer h.callMu.Lock()
			return h.turn(ctx)
		}
	case "assistant.segment.receipt":
		return json.RawMessage(`{"prepared":false}`), nil
	case assistant.DeviceAssistantHandoff:
		return json.RawMessage(`{"summary":"what was said before"}`), nil
	case assistant.DeviceAssistantSend, assistant.DeviceSessionSend: // the second is how a kept message goes
		var m struct {
			ID      string `json:"client_msg_id"`
			Session string `json:"session_id"`
			Text    string `json:"text"`
		}
		_ = json.Unmarshal(p.Params, &m)
		for prefix, err := range h.refuse {
			if strings.HasPrefix(m.Session, prefix) {
				return nil, err
			}
		}
		h.sent, h.texts = append(h.sent, m.ID+">"+m.Session), append(h.texts, m.Text)
		return json.Marshal(map[string]any{"ok": true, "session_id": m.Session})
	}
	return h.handoffTestHub.DeviceCall(ctx, p)
}

func (h *queuedSwitchHub) set(row proto.Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions[[2]string{"server", row.SessionID}] = row
}

// queuedSwitchStore counts the passes of the manager's segment sweep, whose last read is of the closures.
type queuedSwitchStore struct {
	*db.DB
	sweeps atomic.Int64
	// refuseResolves has that many answers about a claimed message fail to be saved.
	refuseResolves atomic.Int64
	// expiry, when set, follows the pass that ends a switch past its limit.
	expiry atomic.Pointer[expiryWatch]
	// rejecting stops a refused preparation before it is saved, and sending the message lateID before it is queued.
	// leasing stops a send of the second epoch before it has its lease.
	rejecting, sending, leasing atomic.Pointer[gate]
	// resolving stops an owner's retry before it is saved, and aside the failure of a switch after its messages were set
	// aside and before it is saved.
	resolving, aside atomic.Pointer[gate]
	noBook           atomic.Bool  // the switch book cannot be read
	bookWrites       atomic.Int64 // that many writes of it fail
	// noClaims leaves every message in the queue, as a conversation does that has no room for the next one.
	// oneClaim lets a single one of them go in.
	noClaims, oneClaim atomic.Bool
}

func (s *queuedSwitchStore) ResolveClaimedConversationDelivery(ctx context.Context, machine, session string, epoch int64, input db.ConversationInput, operation, outcome string) error {
	if s.refuseResolves.Add(-1) >= 0 {
		return db.ErrConversationSwitchBusy
	}
	return s.DB.ResolveClaimedConversationDelivery(ctx, machine, session, epoch, input, operation, outcome)
}

func (s *queuedSwitchStore) ConversationClosures(ctx context.Context) ([][2]string, error) {
	defer s.sweeps.Add(1)
	return s.DB.ConversationClosures(ctx)
}

type queuedSwitchDevices struct {
	*lookupTestDevices
	hub *queuedSwitchHub
}

func (d queuedSwitchDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}

// queuedSwitchRig has "busy-chat", which works, and "fresh-chat", which is idle, both on launcher "sub".
type queuedSwitchRig struct {
	t    *testing.T
	s    *assistant.Service
	d    *queuedSwitchStore
	hub  *queuedSwitchHub
	stop func()
	// devs, when set, is the devices layer with the computer's rows. Without it the hub has them.
	devs *toldDevices
	// observer is a connection of its own to the same database.
	observer *pgx.Conn

	logMu sync.Mutex
	log   []string
}

type queuedSwitchState struct {
	Epoch       int64 `json:"epoch"`
	QueueSwitch bool  `json:"queue_switch"`
	Waiting     *struct {
		OperationID                           string `json:"operation_id"`
		MachineID                             string `json:"machine_id"`
		Phase, Launcher, Model, Effort, Error string
	} `json:"queued_switch"`
}

// newQueuedSwitchRig has the manager's loops run.
func newQueuedSwitchRig(t *testing.T) *queuedSwitchRig {
	r := newStillQueuedSwitchRig(t)
	r.restart(nil)
	return r
}

// newStillQueuedSwitchRig has a manager that does nothing on its own before restart.
func newStillQueuedSwitchRig(t *testing.T) *queuedSwitchRig {
	t.Parallel()
	st, observer, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	r := &queuedSwitchRig{t: t, observer: observer, d: &queuedSwitchStore{DB: st}, hub: &queuedSwitchHub{handoffTestHub: newHandoffTestHub(), refuse: map[string]error{}, fail: map[string]error{}}}
	for name, engine := range map[string]string{"sub": "claude", "fallback": "codex", "other": "codex"} {
		r.hub.launchers = append(r.hub.launchers, proto.Launcher{Name: name, Source: "builtin", Agent: engine, Assistant: true, SupervisionPolicy: true})
		r.hub.engines[name] = engine
	}
	model := "old-model"
	for id, status := range map[string]string{"main-chat": proto.StatusIdle, "fresh-chat": proto.StatusIdle, "busy-chat": proto.StatusWorking} {
		r.hub.set(proto.Session{SessionID: id, MachineID: "server", Assistant: true, Agent: "claude", Launcher: "sub", Model: "transcript-model", RequestedModel: &model,
			Effort: "medium", Status: status, State: queuedSwitchStates[status], Rev: 100})
	}
	must(t, st.PutSetting(t.Context(), settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main-chat", "main_machine_id": "server", "follow_defaults_across_agents": true}))
	r.open(nil)
	t.Cleanup(func() { r.close() })
	return r
}

var queuedSwitchStates = map[string]string{proto.StatusIdle: proto.StateIdle, proto.StatusWorking: proto.StateWorking}

func (r *queuedSwitchRig) open(devs assistant.Devices) {
	r.s = assistant.New(assistant.Options{Hub: r.hub, Devices: devs, Store: func() assistant.Store { return r.d }, Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			r.logMu.Lock()
			defer r.logMu.Unlock()
			r.log = append(r.log, fmt.Sprintf(format, args...))
		}})
}

func (r *queuedSwitchRig) close() {
	if r.stop != nil {
		r.stop()
	}
	r.stop = nil
	r.s.Close()
}

// restart has another manager take over, with its loops: what the last one had only in memory is gone.
func (r *queuedSwitchRig) restart(devs assistant.Devices) {
	r.close()
	r.open(devs)
	r.run()
}

// run has the manager's loops go.
func (r *queuedSwitchRig) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done, s := make(chan struct{}), r.s
	go func() { defer close(done); s.Run(ctx) }()
	r.stop = func() { cancel(); <-done }
}

func (r *queuedSwitchRig) logged(words string) bool {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return slices.ContainsFunc(r.log, func(line string) bool { return strings.Contains(line, words) })
}

func (r *queuedSwitchRig) deliveries() []string {
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	return slices.Clone(r.hub.sent)
}

func (r *queuedSwitchRig) preparations() []map[string]any {
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	return slices.Clone(r.hub.preparations)
}

func (r *queuedSwitchRig) http(method, path, body string) (int, string) {
	r.t.Helper()
	w := httptest.NewRecorder()
	r.s.ServeHTTP(w, httptest.NewRequestWithContext(r.t.Context(), method, "/api/v1/assistant/"+path, strings.NewReader(body)))
	return w.Code, w.Body.String()
}

func (r *queuedSwitchRig) call(method, path, body string) (int, string) {
	r.t.Helper()
	return r.http(method, "conversations/busy-chat/"+path, body)
}

func (r *queuedSwitchRig) queue(operation, launcher, model string) {
	r.t.Helper()
	code, raw := r.call(http.MethodPost, "switch", fmt.Sprintf(`{"source_machine_id":"server","operation_id":%q,"expected_epoch":1,"machine_id":"server","launcher":%q,"model":%q,"effort":"max","queue":true}`, operation, launcher, model))
	if code != http.StatusOK || !strings.Contains(raw, `"phase":"queued"`) {
		r.t.Fatalf("queue %s: %d %s", operation, code, raw)
	}
}

func (r *queuedSwitchRig) state() queuedSwitchState {
	r.t.Helper()
	code, raw := r.call(http.MethodGet, "segments?machine_id=server", "")
	var out queuedSwitchState
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &out) != nil {
		r.t.Fatalf("segments: %d %s", code, raw)
	}
	return out
}

func (r *queuedSwitchRig) phase(operation string) (phase, reason string) {
	r.t.Helper()
	code, raw := r.call(http.MethodGet, "switch/"+operation+"?machine_id=server", "")
	var out struct{ Phase, Error string }
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &out) != nil {
		r.t.Fatalf("switch %s: %d %s", operation, code, raw)
	}
	return out.Phase, out.Error
}

// send is a client's message on its way through the manager, as the hub does it: it asks what the message runs on, then
// sends it. The message goes to the computer at once, or into the durable queue.
func (r *queuedSwitchRig) send(id string) { r.t.Helper(); r.sendTo("busy-chat", id) }

func (r *queuedSwitchRig) sendTo(session, id string) {
	r.t.Helper()
	r.hear(session, id)
	if err := r.s.Call(r.t.Context(), "server", assistant.DeviceAssistantSend, map[string]any{"session_id": session, "text": id + " words", "client_msg_id": id}, nil); err != nil {
		r.t.Fatalf("send %s: %v", id, err)
	}
}

// wake has the computer report its conversations, and the manager look at them without waiting for its next tick.
func (r *queuedSwitchRig) wake() {
	r.hub.mu.Lock()
	var rows []proto.Session
	for _, row := range r.hub.sessions {
		rows = append(rows, row)
	}
	r.hub.mu.Unlock()
	if r.devs != nil {
		r.devs.tell(rows)
	}
	r.s.SessionsChanged(r.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})
	r.s.NodeEvent("server", "sessions.revs", json.RawMessage(`{"revs":{"busy-chat":100}}`))
}

func (r *queuedSwitchRig) until(what string, ok func() bool) {
	r.t.Helper()
	look := time.NewTicker(100 * time.Millisecond)
	defer look.Stop()
	for timeout := time.After(90 * time.Second); !ok(); {
		r.wake()
		select {
		case <-look.C:
		case <-timeout:
			r.logMu.Lock()
			defer r.logMu.Unlock()
			r.t.Fatalf("no %s: deliveries %v; the service said\n%s", what, r.deliveries(), strings.Join(r.log[max(0, len(r.log)-15):], "\n"))
		}
	}
}

// wantSent waits for want and sees that nothing follows in the next passes of the manager.
func (r *queuedSwitchRig) wantSent(want ...string) {
	r.t.Helper()
	r.until(fmt.Sprint("deliveries ", want), func() bool { return len(r.deliveries()) >= len(want) })
	from := r.d.sweeps.Load()
	r.until("three more passes", func() bool { return r.d.sweeps.Load() >= from+3 })
	if got := r.deliveries(); !slices.Equal(got, want) {
		r.t.Fatalf("deliveries %v, want %v", got, want)
	}
}

func (r *queuedSwitchRig) wantWaiting(why string) {
	r.t.Helper()
	r.wantSent()
	if st := r.state(); st.Waiting == nil || st.Waiting.Phase != "queued" || len(r.preparations()) != 0 {
		r.t.Fatalf("%s: %+v", why, st.Waiting)
	}
}

// undelivered is what the apps show of busy-chat's messages that have not gone in.
func (r *queuedSwitchRig) undelivered() map[string]proto.UndeliveredMessage {
	r.t.Helper()
	r.s.Publish(r.t.Context())
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	out := map[string]proto.UndeliveredMessage{}
	for _, v := range r.hub.snapshot.Sessions {
		if v.SessionID == "busy-chat" {
			for _, m := range v.Undelivered {
				out[m.ID] = m
			}
		}
	}
	return out
}

func (r *queuedSwitchRig) setTurn(status string) {
	r.row(func(s *proto.Session) { s.Status, s.State = status, queuedSwitchStates[status] })
}

func (r *queuedSwitchRig) row(change func(*proto.Session)) { r.rowOf("busy-chat", change) }

func (r *queuedSwitchRig) rowOf(id string, change func(*proto.Session)) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	row := r.hub.sessions[[2]string{"server", id}]
	change(&row)
	r.hub.sessions[[2]string{"server", id}] = row
}

// editBook changes the saved switch book.
func (r *queuedSwitchRig) editBook(edit func(*convswitch.ConversationSwitchState)) {
	r.t.Helper()
	_, err := r.d.UpdateSetting(r.t.Context(), convswitch.SwitchesKey, func(raw json.RawMessage) (json.RawMessage, error) {
		var state convswitch.ConversationSwitchState
		if err := json.Unmarshal(raw, &state); err != nil {
			return nil, err
		}
		edit(&state)
		return json.Marshal(state)
	})
	must(r.t, err)
}

func isBusyRefusal(err error) bool {
	var refusal interface{ RefusalCode() string }
	return errors.As(err, &refusal) && refusal.RefusalCode() == "busy"
}

func TestQueuedSwitchRunsAfterTheTurnAndDeliversOnce(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	st := r.state()
	if !st.QueueSwitch || st.Waiting == nil || st.Waiting.Phase != "queued" || st.Waiting.OperationID != "op-1" ||
		st.Waiting.MachineID != "server" || st.Waiting.Launcher != "fallback" || st.Waiting.Model != "new-model" || st.Waiting.Effort != "max" {
		t.Fatalf("the waiting target is not shown: %+v", st)
	}
	r.queue("op-1", "fallback", "new-model") // a retry after a lost answer
	for _, id := range []string{"m1", "m2", "m2", "m3"} {
		r.send(id)
	}
	r.wantWaiting("the switch did not wait for the turn")
	r.hub.callMu.Lock()
	for _, method := range r.hub.methods {
		if method == "session.interrupt" || method == "assistant.segment.retire" {
			t.Errorf("the running turn was disturbed: %s", method)
		}
	}
	r.hub.callMu.Unlock()
	if m := r.undelivered(); len(m) != 3 || m["m1"].State != proto.UndeliveredWaiting || m["m1"].Error == "" {
		t.Fatalf("kept messages are not shown as waiting: %+v", m)
	}
	r.setTurn(proto.StatusIdle)
	r.wantSent("m1>prepared-chat-1", "m2>prepared-chat-1", "m3>prepared-chat-1")
	r.send("m1") // a client that sends again
	r.send("m4")
	r.wantSent("m1>prepared-chat-1", "m2>prepared-chat-1", "m3>prepared-chat-1", "m4>prepared-chat-1")
	if st := r.state(); st.Waiting != nil || st.Epoch != 2 {
		t.Fatalf("after the switch: %+v", st)
	}
	if p := r.preparations(); len(p) != 1 || p[0]["launcher"] != "fallback" || p[0]["model"] != "new-model" || p[0]["effort"] != "max" {
		t.Fatalf("prepared targets: %+v", p)
	}
	if code, raw := r.call(http.MethodDelete, "switch/op-1?machine_id=server", ""); code != http.StatusConflict {
		t.Fatalf("cancel after the switch: %d %s", code, raw)
	}
}

func TestQueuedSwitchCancel(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	r.send("m1")
	for range 2 { // two clients
		if code, raw := r.call(http.MethodDelete, "switch/op-1?machine_id=server", ""); code != http.StatusOK || !strings.Contains(raw, `"cancelled"`) {
			t.Fatalf("cancel: %d %s", code, raw)
		}
	}
	if code, _ := r.call(http.MethodDelete, "switch/op-other?machine_id=server", ""); code != http.StatusNotFound {
		t.Fatalf("cancel of an unknown switch: %d", code)
	}
	r.setTurn(proto.StatusIdle)
	r.wantSent("m1>busy-chat")
	if st := r.state(); st.Waiting != nil || st.Epoch != 1 || len(r.preparations()) != 0 {
		t.Fatalf("after the cancel: %+v", st)
	}
	code, raw := r.call(http.MethodPost, "switch", `{"source_machine_id":"server","operation_id":"op-2","expected_epoch":1,"machine_id":"server","launcher":"other","queue":true}`)
	if code != http.StatusOK || !strings.Contains(raw, `"phase":"preparing"`) {
		t.Fatalf("a settled conversation switches at once: %d %s", code, raw)
	}
	r.until("the switch to activate", func() bool { return r.state().Epoch == 2 })
}

func TestQueuedSwitchLastChoiceWins(t *testing.T) {
	t.Run("another connection", func(t *testing.T) {
		r := newQueuedSwitchRig(t)
		r.queue("op-1", "fallback", "first-model")
		r.send("m1")
		r.queue("op-2", "other", "second-model")
		if st := r.state(); st.Waiting == nil || st.Waiting.OperationID != "op-2" || st.Waiting.Model != "second-model" {
			t.Fatalf("shown target: %+v", st.Waiting)
		}
		if phase, reason := r.phase("op-1"); phase != "rejected" || reason == "" {
			t.Fatalf("replaced switch: %s %q", phase, reason)
		}
		r.setTurn(proto.StatusIdle)
		r.wantSent("m1>prepared-chat-1")
		if p := r.preparations(); len(p) != 1 || p[0]["launcher"] != "other" || p[0]["model"] != "second-model" {
			t.Fatalf("prepared targets: %+v", p)
		}
	})
	t.Run("two clients at once", func(t *testing.T) {
		r := newQueuedSwitchRig(t)
		var wg sync.WaitGroup
		codes := make([]int, 6)
		for i := range codes {
			wg.Go(func() {
				codes[i], _ = r.call(http.MethodPost, "switch", fmt.Sprintf(`{"source_machine_id":"server","operation_id":"op-%d","expected_epoch":1,"machine_id":"server","launcher":"fallback","model":"model-%d","queue":true}`, i, i))
			})
		}
		wg.Wait()
		st := r.state()
		if st.Waiting == nil || st.Waiting.Phase != "queued" {
			t.Fatalf("no switch waits: %+v, answers %v", st, codes)
		}
		for i, code := range codes { // each was taken, or told that it met another one
			if code != http.StatusOK && code != http.StatusConflict {
				t.Errorf("request %d: %d", i, code)
			}
		}
		if codes[int(st.Waiting.OperationID[len("op-")]-'0')] != http.StatusOK {
			t.Fatalf("%s waits, and its client was not told so: %v", st.Waiting.OperationID, codes)
		}
		r.send("m1")
		r.setTurn(proto.StatusIdle)
		r.wantSent("m1>prepared-chat-1")
		if p := r.preparations(); len(p) != 1 || p[0]["model"] != st.Waiting.Model {
			t.Fatalf("prepared %+v, want only %s", p, st.Waiting.Model)
		}
	})
}

func TestQueuedSwitchSurvivesRestart(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	r.send("m1")
	r.restart(nil)
	if st := r.state(); st.Waiting == nil || st.Waiting.OperationID != "op-1" || st.Waiting.Phase != "queued" {
		t.Fatalf("a restart lost the waiting switch: %+v", st)
	}
	r.send("m2")
	r.wantSent()
	r.setTurn(proto.StatusIdle)
	r.wantSent("m1>prepared-chat-1", "m2>prepared-chat-1")
}

func TestQueuedSwitchAfterAFailedOrStoppedTurn(t *testing.T) {
	for name, end := range map[string]func(*proto.Session){
		"failed":  func(s *proto.Session) { s.TurnError, s.TurnErrorCode = "upstream error", "server_error" },
		"stopped": func(s *proto.Session) { s.Status = proto.StatusDone },
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedSwitchRig(t)
			r.queue("op-1", "fallback", "new-model")
			r.send("m1")
			if name == "stopped" {
				if err := r.s.Call(t.Context(), "server", "session.interrupt", map[string]any{"session_id": "busy-chat"}, nil); err != nil {
					t.Fatalf("stop is refused while a switch waits: %v", err)
				}
			}
			r.row(func(s *proto.Session) { s.Status, s.State = proto.StatusIdle, proto.StateIdle; end(s) }) // in one step: no idle row in between
			r.wantSent("m1>prepared-chat-1")
		})
	}
}

func TestQueuedSwitchFailureKeepsMessagesFromTheOldConnection(t *testing.T) {
	cannotStart := &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Message: "it did not start", Data: json.RawMessage(`{"delivered":"none"}`)}
	refused := &rpc.Error{Code: "bad_request", Message: "model is not available", Data: json.RawMessage(`{"delivered":"none"}`)}
	for name, fail := range map[string]func(*queuedSwitchRig){
		"computer offline": func(r *queuedSwitchRig) {
			r.hub.fail["assistant.segment.check"] = apierr.ErrOffline
		},
		"model unavailable": func(r *queuedSwitchRig) {
			r.hub.fail["assistant.segment.prepare"] = refused
		},
		"first turn refused":   func(r *queuedSwitchRig) { r.hub.refuse["prepared-chat"] = refused },
		"engine did not start": func(r *queuedSwitchRig) { r.hub.refuse["prepared-chat"] = cannotStart },
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedSwitchRig(t)
			r.queue("op-1", "fallback", "new-model")
			r.send("m1")
			r.send("m2")
			r.hub.callMu.Lock()
			fail(r)
			r.hub.callMu.Unlock()
			r.setTurn(proto.StatusIdle)
			r.until("the switch to fail", func() bool {
				r.awayForAnHour()
				st := r.state()
				return st.Waiting != nil && st.Waiting.Phase == "failed"
			})
			st := r.state()
			if st.Waiting.Error == "" || st.Waiting.Launcher != "fallback" {
				t.Fatalf("the failure has no reason: %+v", st.Waiting)
			}
			r.wantSent()
			m := r.undelivered()
			for _, id := range []string{"m1", "m2"} {
				if m[id].State != proto.UndeliveredFailed || m[id].Error == "" || m[id].Text != id+" words" {
					t.Fatalf("%s is not shown as unsent: %+v", id, m[id])
				}
			}
			code, feed := r.call(http.MethodGet, "feed?machine_id=server", "")
			if code != http.StatusOK || !strings.Contains(feed, "fallback") {
				t.Fatalf("the conversation does not say why: %d %s", code, feed)
			}
			// The owner sends one again: on the connection the conversation runs on, once.
			for range 2 { // the first press delivers it, the second one nothing
				if code, raw := r.call(http.MethodPost, "undelivered/m1/retry?machine_id=server", ""); code != http.StatusOK {
					t.Fatalf("retry: %d %s", code, raw)
				}
				r.wantSent("m1>busy-chat")
			}
			if code, raw := r.call(http.MethodDelete, "switch/op-1?machine_id=server", ""); code != http.StatusOK {
				t.Fatalf("dismiss: %d %s", code, raw)
			}
			if st := r.state(); st.Waiting != nil {
				t.Fatalf("a dismissed failure is still shown: %+v", st.Waiting)
			}
		})
	}
}

// other sends a message nobody typed here, on the way Persona's own ones take: a relay has a once id, and a card answer a
// message id. Neither comes through SendParams.
func (r *queuedSwitchRig) other(id string, params map[string]any) {
	r.t.Helper()
	all := map[string]any{"session_id": "busy-chat", "text": id + " words", "message_source": &proto.MessageSource{Kind: proto.SourceConversation}}
	maps.Copy(all, params)
	if err := r.s.Call(r.t.Context(), "server", assistant.DeviceAssistantSend, all, nil); err != nil {
		r.t.Fatalf("send %s: %v", id, err)
	}
}

const relayed = proto.SegmentOnceIDPrefix + "relay-1"

// Only what the person typed is for the connection they chose. When the switch fails everything else goes to the
// connection the conversation has, by itself and once, also over a restart.
func TestQueuedSwitchOutcomeAndOtherMessages(t *testing.T) {
	setUp := func(t *testing.T) *queuedSwitchRig {
		r := newQueuedSwitchRig(t)
		r.queue("op-1", "fallback", "new-model")
		r.send("m1")
		r.other("relay-1", map[string]any{"once_id": "relay-1"})
		r.other("answer-1", map[string]any{"client_msg_id": "answer-1"})
		r.send("m2")
		if n, err := r.s.QueueWake(t.Context(), "busy-chat", "main-chat", "a conversation", "conversation_send", "", "a note of Persona's own", time.Now()); n != 1 || err != nil {
			t.Fatalf("the note is not in the relay queue: %d wait, %v", n, err)
		}
		r.wantWaiting("a message ended the wait")
		return r
	}
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed, restarted=%t", restarted), func(t *testing.T) {
			r := setUp(t)
			r.failSwitch("op-1")
			if restarted {
				r.restart(nil)
			}
			r.wantWentTo("relay-1 words", "busy-chat")
			r.wantWentTo("answer-1 words", "busy-chat")
			r.wantWentTo("Persona's own", "busy-chat")
			r.wantUnsent("m1", "m2")
			if m := r.undelivered(); len(m) != 2 {
				t.Fatalf("shown as unsent: %+v", m)
			}
			r.retry("m2")
			r.wantWentTo("m2 words", "busy-chat")
			r.wantWentTo("m1 words")
			r.wantUnsent("m1")
			if got := r.deliveries(); len(got) != 4 {
				t.Fatalf("deliveries %v", got)
			}
		})
	}
	t.Run("switched", func(t *testing.T) {
		r := setUp(t)
		r.setTurn(proto.StatusIdle)
		for _, words := range []string{"m1 words", "relay-1 words", "answer-1 words", "m2 words", "Persona's own"} {
			r.wantWentTo(words, "prepared-chat-1")
		}
		if got := r.deliveries(); len(got) != 5 || !slices.Equal(got[:4], []string{"m1>prepared-chat-1", relayed + ">prepared-chat-1", "answer-1>prepared-chat-1", "m2>prepared-chat-1"}) {
			t.Fatalf("deliveries %v", got)
		}
	})
}

// A relay read in the running turn starts none, so it does not wait for the switch, nor end the wait.
func TestQueuedSwitchLetsTheRunningTurnReadARelay(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	r.other("relay-1", map[string]any{"once_id": "relay-1", "interject_background": true})
	r.wantSent(relayed + ">busy-chat")
	if st := r.state(); st.Waiting == nil || st.Waiting.Phase != "queued" {
		t.Fatalf("the switch does not wait: %+v", st.Waiting)
	}
	r.send("m1")
	r.setTurn(proto.StatusIdle)
	r.wantSent(relayed+">busy-chat", "m1>prepared-chat-1")
}

// After a restart or a lost link nobody knows whether the turn still runs.
func TestQueuedSwitchWaitsForARealRow(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	r.send("m1")
	r.row(func(s *proto.Session) { s.Status, s.State = proto.StatusUnknown, proto.StateUnknown })
	r.restart(nil)
	r.wantWaiting("switched on a guess")
	// The manager's own row for a conversation its computer has not listed reads offline. The turn ends only once this
	// manager runs: the one before, which has no such row, could rightly start the switch.
	devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"server": {}}}
	r.restart(queuedSwitchDevices{devs, r.hub})
	r.setTurn(proto.StatusIdle)
	r.wantSent()
	if phase, _ := r.phase("op-1"); phase != "queued" {
		t.Fatalf("switched before the computer listed the conversation: %s", phase)
	}
	r.restart(nil)
	r.wantSent("m1>prepared-chat-1")
}

// The turn's end is not the end of the work: a question, background work or a compaction still needs the connection.
func TestQueuedSwitchWaitsForWhatTheTurnLeft(t *testing.T) {
	for name, left := range map[string]func(*proto.Session){
		"a question or a permission": func(s *proto.Session) { s.PendingInteractions, s.State = 1, proto.StateNeedsYou },
		"background work": func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "bg-1", Kind: proto.BackgroundTaskKindShell, Description: "a build"}}
		},
		"a compaction": func(s *proto.Session) { s.Compaction = &proto.Compaction{State: proto.CompactionRunning} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedSwitchRig(t)
			r.queue("op-1", "fallback", "new-model")
			r.send("m1")
			r.row(func(s *proto.Session) { s.Status, s.State = proto.StatusIdle, proto.StateIdle; left(s) }) // in one step, as above
			r.wantWaiting("switched over " + name)
			r.row(func(s *proto.Session) {
				s.PendingInteractions, s.State, s.Background, s.Compaction = 0, proto.StateIdle, nil, nil
			})
			r.wantSent("m1>prepared-chat-1")
		})
	}
}

// The end of a turn is told again and again, by the connection that was left too. One queued switch runs once for it, and
// the next one waits for the end of the new turn. The rows here are the conversations': which connection a row comes
// from is the devices layer's to tell.
func TestQueuedSwitchRepeatedEndSignals(t *testing.T) {
	r := newQueuedSwitchRig(t)
	again := func() {
		for i := range 5 {
			r.rowOf("prepared-chat-1", func(s *proto.Session) { s.Status, s.State, s.Rev = proto.StatusIdle, proto.StateIdle, int64(200+i) })
			r.wake()
			for _, ended := range []string{"busy-chat", "prepared-chat-1"} {
				r.s.NodeEvent("server", "session.done", json.RawMessage(fmt.Sprintf(`{"session_id":%q,"done_seq":1}`, ended)))
			}
		}
	}
	r.queue("op-1", "fallback", "new-model")
	r.send("m1")
	r.setTurn(proto.StatusIdle)
	again()
	r.wantSent("m1>prepared-chat-1")
	r.setTurn(proto.StatusWorking) // the turn of m1
	r.wake()
	r.queueAt(2, "op-2")
	r.send("m2")
	again()
	r.wantSent("m1>prepared-chat-1")
	if st := r.state(); st.Epoch != 2 || st.Waiting == nil || st.Waiting.OperationID != "op-2" || st.Waiting.Phase != "queued" || len(r.preparations()) != 1 {
		t.Fatalf("an earlier end was taken for the new turn's: %+v, prepared %d", st, len(r.preparations()))
	}
	r.setTurn(proto.StatusIdle)
	again()
	r.wantSent("m1>prepared-chat-1", "m2>prepared-chat-2")
	again()
	r.wantSent("m1>prepared-chat-1", "m2>prepared-chat-2")
	if st := r.state(); st.Epoch != 3 || st.Waiting != nil || len(r.preparations()) != 2 {
		t.Fatalf("switched again: %+v, prepared %d", st, len(r.preparations()))
	}
}

// Messages the manager queued are held by the switch, so they cannot hold it. One the computer already took can.
func TestQueuedSwitchAndEarlierMessages(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	r.send("m1")
	r.setTurn(proto.StatusIdle)
	r.row(func(s *proto.Session) { s.Queued = []string{"sent before"} })
	r.wantWaiting("switched over a message the old connection still has")
	r.close()
	r.row(func(s *proto.Session) { s.Queued = nil })
	now := time.Now()
	must(t, r.d.PutSetting(t.Context(), "assistant.relay", map[string]any{"queue": map[string]any{"busy-chat": []any{
		map[string]any{"text": "a task ended", "at": now, "queued_at": now}, map[string]any{"text": "another task ended", "at": now, "queued_at": now}}}}))
	r.restart(nil)
	r.until("the kept message", func() bool { return slices.Contains(r.deliveries(), "m1>prepared-chat-1") })
	if got := r.deliveries(); slices.ContainsFunc(got, func(s string) bool { return strings.HasSuffix(s, ">busy-chat") }) {
		t.Fatalf("a message reached the old connection: %v", got)
	}
}

// newQueuedOverABackupRig has fresh-chat on an unused usage-limit backup, with "op-1" queued over it.
func newQueuedOverABackupRig(t *testing.T) *queuedSwitchRig {
	t.Helper()
	r := newStillQueuedSwitchRig(t)
	code, raw := r.http(http.MethodPost, "conversation-switches", `{"conversation_ids":["fresh-chat"],"launcher":"other","model":"backup-model"}`)
	var backup convswitch.ConversationSwitchReport
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &backup) != nil || len(backup.Items) != 1 || backup.Items[0].OperationID == "" {
		t.Fatalf("backup: %d %s", code, raw)
	}
	r.editBook(func(state *convswitch.ConversationSwitchState) { // it waits for its first message, as a usage-limit backup does
		for i := range state.Batches {
			state.Batches[i].FirstTurn = state.Batches[i].FirstTurn || state.Batches[i].ID == backup.BatchID
		}
	})
	r.restart(nil)
	r.until("the backup to activate", func() bool {
		c, err := r.d.LogicalConversation(t.Context(), "server", "fresh-chat")
		return err == nil && c != nil && c.Switch != nil && c.Switch.OperationID == backup.Items[0].OperationID && c.Switch.Phase == "active"
	})
	r.rowOf("fresh-chat", func(s *proto.Session) { s.PendingInteractions = 1 }) // busy without a first message
	code, raw = r.http(http.MethodPost, "conversations/fresh-chat/switch",
		`{"source_machine_id":"server","operation_id":"op-1","expected_epoch":2,"machine_id":"server","launcher":"fallback","model":"new-model","queue":true}`)
	if code != http.StatusOK || !strings.Contains(raw, `"phase":"queued"`) {
		t.Fatalf("queue over a backup: %d %s", code, raw)
	}
	return r
}

// A usage-limit backup took the conversation and waits for its first message, which the queued switch keeps back.
func TestQueuedSwitchTakesOverAnUnusedBackup(t *testing.T) {
	r := newQueuedOverABackupRig(t)
	r.sendTo("fresh-chat", "m1")
	r.rowOf("fresh-chat", func(s *proto.Session) { s.PendingInteractions = 0 })
	r.wantSent("m1>prepared-chat-2")
}

// A message that reached the queue just after its switch had failed is not for the backup that is still there.
func TestQueuedSwitchLateMessageIsNotForTheBackup(t *testing.T) {
	r := newQueuedOverABackupRig(t)
	r.sendTo("fresh-chat", "m1")
	r.hub.callMu.Lock()
	r.hub.fail["assistant.segment.check"] = apierr.ErrOffline
	r.hub.callMu.Unlock()
	r.rowOf("fresh-chat", func(s *proto.Session) { s.PendingInteractions = 0 })
	state := func() (out string) {
		must(t, r.observer.QueryRow(t.Context(), `SELECT state FROM conversation_inputs WHERE client_msg_id='m1'`).Scan(&out))
		return out
	}
	r.until("the switch to fail", func() bool {
		r.awayForAnHour()
		return state() == "expired"
	})
	r.hub.callMu.Lock()
	delete(r.hub.fail, "assistant.segment.check")
	r.hub.callMu.Unlock()
	r.d.refuseResolves.Store(1) // a failed write leaves the backup alone too
	_, err := r.observer.Exec(t.Context(), `UPDATE conversation_inputs SET state='queued',expired_at=NULL,blocked_reason='' WHERE client_msg_id='m1'`)
	must(t, err)
	r.until("the late message to be set aside", func() bool { return state() == "expired" || len(r.deliveries()) > 0 })
	r.wantSent()
	if got := state(); got != "expired" || r.d.refuseResolves.Load() >= 0 {
		t.Fatalf("the late message is %s, failed writes left %d", got, r.d.refuseResolves.Load()+1)
	}
	if c, err := r.d.LogicalConversation(t.Context(), "server", "fresh-chat"); err != nil || c == nil || c.Epoch != 2 || c.Switch == nil || c.Switch.Phase != "active" {
		t.Fatalf("the backup was undone: %+v %v", c, err)
	}
}

// awayForAnHour has the computer a switch waits for out of reach since long ago.
func (r *queuedSwitchRig) awayForAnHour() {
	r.t.Helper()
	r.editBook(func(state *convswitch.ConversationSwitchState) {
		for _, b := range state.Batches {
			if b.UserQueued && b.Items[0].AwaySince != nil && b.Items[0].Outcome == convswitch.Queued {
				b.Items[0].AwaySince = new(time.Now().Add(-time.Hour))
			}
		}
	})
}

// An automatic switch, here a conversation that follows its defaults onto another agent, leaves the person's choice standing.
func TestQueuedSwitchAndAnAutomaticOne(t *testing.T) {
	for _, waits := range []bool{true, false} {
		t.Run(fmt.Sprintf("a switch waits=%t", waits), func(t *testing.T) {
			r := newStillQueuedSwitchRig(t)
			must(t, r.d.PutSetting(t.Context(), models.ModelRecordKey("assistant"), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.other", Model: "default-model"}}))
			must(t, r.d.PutSetting(t.Context(), models.FollowDefaultsKey, map[string]map[string]any{"busy-chat": {"machine_id": "server", "at": time.Now().UTC().Format(time.RFC3339)}}))
			if waits {
				r.queue("op-1", "fallback", "new-model")
			}
			r.setTurn(proto.StatusIdle)
			if _, err := r.s.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "busy-chat", Params: map[string]any{"text": "go on"}}); err != nil {
				t.Fatal(err)
			}
			c, err := r.d.LogicalConversation(t.Context(), "server", "busy-chat")
			if err != nil || (c != nil && c.Switch != nil) == waits {
				t.Fatalf("an automatic switch began, or was refused with none waiting: %+v %v", c, err)
			}
			if waits && (!r.logged("busy, handing it off to other") || r.state().Waiting == nil || r.state().Waiting.OperationID != "op-1") {
				t.Fatalf("the person's switch is gone: %+v", r.state())
			}
		})
	}
}

// A peer's message, and a later in-place pick, while a switch waits.
func TestQueuedSwitchAndOtherChoices(t *testing.T) {
	r := newQueuedSwitchRig(t)
	r.queue("op-1", "fallback", "new-model")
	for _, method := range []string{"session.a2a.send", "session.a2a.wake"} { // a peer hears busy and tries again
		if err := r.s.Call(t.Context(), "server", method, map[string]any{"session_id": "busy-chat", "text": "hello"}, nil); !isBusyRefusal(err) {
			t.Fatalf("%s: %v", method, err)
		}
	}
	r.send("m1")
	if code, raw := r.call(http.MethodPut, "model", `{"launcher":"sub","model":"picked-later","machine_id":"server"}`); code != http.StatusOK {
		t.Fatalf("pick: %d %s", code, raw)
	}
	r.setTurn(proto.StatusIdle)
	r.wantSent("m1>busy-chat")
	if st := r.state(); st.Waiting != nil || st.Epoch != 1 {
		t.Fatalf("after the pick: %+v", st)
	}
}
