package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type decisionItemsHub struct {
	*permTestHub
	items map[string][]proto.Item
}

func newDecisionItemsHub() *decisionItemsHub {
	return &decisionItemsHub{permTestHub: newPermTestHub(), items: map[string][]proto.Item{}}
}

func (h *decisionItemsHub) setItems(sid string, items ...proto.Item) {
	h.items[sid] = items
}

func (h *decisionItemsHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems {
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &args)
		h.mu.Lock()
		items := append([]proto.Item(nil), h.items[args.SessionID]...)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items})
	}
	return h.permTestHub.DeviceCall(ctx, p)
}

type decisionEnv struct {
	hub     *decisionItemsHub
	svc     *assistant.Service
	db      *db.DB
	todoID  string
	session string
	askedAt time.Time
}

func newDecisionEnv(t *testing.T) decisionEnv {
	t.Helper()
	hub := newDecisionItemsHub()
	svc, database := setupPermService(t, hub)
	const sid = "rev00001"
	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: sid, MachineID: "box", Agent: "claude", Launcher: "claude",
		Cwd: "/code/app", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
	})
	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": sid, "text": "Review code",
		"task": map[string]any{"title": "Review", "done_when": []string{"findings posted"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	code, body := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos", nil)
	if code != 200 {
		t.Fatalf("todos: %d %s", code, body)
	}
	var list struct {
		Todos []struct {
			ID  string `json:"id"`
			Ask *struct {
				AskedAt string `json:"asked_at"`
			} `json:"ask"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("one todo wanted: %s", body)
	}
	todoID := list.Todos[0].ID
	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review",
		Arguments: json.RawMessage(`{"todo_id":"` + todoID + `","verdict":"needs_user","why_owner":"irreversible","prior_decision":"none","new_context":"review found a writable fix","headline":"Choose next step","recommend":"Repair","cost_of_waiting":"Blocked","options":[{"label":"Repair","leads_to":"Edit code"},{"label":"Inspect","leads_to":"Keep reading"}]}`),
	})
	if res.IsError {
		t.Fatalf("task_review: %+v", res)
	}
	askedAt := time.Now().UTC()
	if list.Todos[0].Ask != nil {
		askedAt, _ = time.Parse(time.RFC3339Nano, list.Todos[0].Ask.AskedAt)
	}
	return decisionEnv{hub: hub, svc: svc, db: database, todoID: todoID, session: sid, askedAt: askedAt}
}

type decisionLedgerEntry struct {
	DueAt      time.Time `json:"due_at,omitempty"`
	AgentReply *struct {
		Handled bool `json:"handled,omitempty"`
	} `json:"agent_reply,omitempty"`
}

func (e decisionEnv) ledger(t *testing.T) decisionLedgerEntry {
	t.Helper()
	var asks map[string]decisionLedgerEntry
	ok, err := e.db.Setting(t.Context(), "assistant.acceptance", &asks)
	if err != nil {
		t.Fatalf("read acceptance: %v", err)
	}
	if !ok {
		return decisionLedgerEntry{}
	}
	return asks[e.todoID]
}

func (e decisionEnv) waitPaused(t *testing.T, want bool) {
	t.Helper()
	waitSettleUntil(t, "decision pause", 5*time.Second, func() bool {
		got := e.ledger(t)
		return (got.AgentReply != nil) == want
	})
}

// waitDecisionStaysOpen polls until timeout and fails if the decision pauses in the window:
// event handling is asynchronous, so a single read immediately after Notify is not enough.
func waitDecisionStaysOpen(t *testing.T, e decisionEnv, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	tk := time.NewTicker(10 * time.Millisecond)
	defer tk.Stop()
	for {
		if got := e.ledger(t); got.AgentReply != nil {
			t.Fatalf("decision paused while it should stay open: %+v", got)
		}
		if !time.Now().Before(deadline) {
			return
		}
		<-tk.C
	}
}

func forwardedEnvelope() string {
	return inboxcontext.ForwardEnvelope("github", "gh:1", "reviewer", "CI failed", "Please re-check.",
		"todo_1", "https://example/repo/pull/1", "pull_request")
}

// hubEventServer is a hub that lets the test push one-way events to the manager connection.
func hubEventServer(t *testing.T, push func(*rpc.Peer)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				var hello assistantwire.Hello
				hello.Owner, hello.Locale, hello.Assistant.MachineID = "Owner", "en", "server"
				return hello, nil
			}
			return map[string]any{"ok": true}, nil
		}
		go push(peer)
		_ = peer.Serve(r.Context(), conn)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func startDecisionBus(t *testing.T, svc *assistant.Service, hubURL string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	b := assistant.NewBusHub(assistant.BusOptions{Hub: hubURL, Token: "test-only", Backoff: 10 * time.Millisecond})
	done := make(chan struct{})
	go func() { defer close(done); _ = b.Run(ctx, svc) }()
	if err := b.Wait(ctx); err != nil {
		t.Fatalf("BusHub.Wait: %v", err)
	}
	t.Cleanup(func() { cancel(); <-done })
}

func pushUserSpoke(t *testing.T, peer *rpc.Peer, sender assistantwire.UserSpokeSender, session, text string) {
	t.Helper()
	params := assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "box", SessionID: session},
		Text:       text,
		Sender:     sender,
	}
	if err := peer.Notify(assistantwire.EventUserSpoke, params); err != nil {
		t.Fatalf("notify user_spoke: %v", err)
	}
}

// The hub-authenticated owner event reaches the decision gate with the identity in context.
// An automated-looking body from an attested sender is the owner quoting it; /compact still
// must not pause the default.
func TestAttestedUserSpokeCompactDoesNotPauseDecision(t *testing.T) {
	e := newDecisionEnv(t)
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	pushUserSpoke(t, peer, assistantwire.UserSpokeSenderPerson, e.session, "/compact")
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
}

func TestAttestedOwnerPastePausesDecision(t *testing.T) {
	e := newDecisionEnv(t)
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	pushUserSpoke(t, peer, assistantwire.UserSpokeSenderPerson, e.session, forwardedEnvelope())
	e.waitPaused(t, true)
}

func TestUnattestedAutomatedSpokeDoesNotPauseDecision(t *testing.T) {
	e := newDecisionEnv(t)
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	// Sender=other: the manager's text provenance gate still rejects the envelope.
	pushUserSpoke(t, peer, assistantwire.UserSpokeSenderOther, e.session, forwardedEnvelope())
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
}

// The hook path reads the turn's prompt and honors source classification even when an older
// node reports prompt_source=user.
func TestAutomatedInputHookDoesNotPauseDecision(t *testing.T) {
	e := newDecisionEnv(t)
	now := time.Now().UTC()
	e.hub.setItems(e.session,
		proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, TS: e.askedAt.Add(time.Second), Text: forwardedEnvelope()},
		proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, TS: now, Text: "On it."},
	)
	raw, _ := json.Marshal(map[string]any{"session_id": e.session, "event": "UserPromptSubmit", "prompt_source": "user"})
	if !e.svc.NodeEvent("box", "hook.event", raw) {
		t.Fatal("hook event rejected")
	}
	// The hook waits for the transcript to sync; give it the retry window without sleeping long.
	waitSettleUntil(t, "hook decision check", 5*time.Second, func() bool {
		got := e.ledger(t)
		return got.AgentReply == nil
	})
	// A genuine owner prompt after the automated one still pauses the decision.
	e.hub.setItems(e.session,
		proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, TS: e.askedAt.Add(time.Second), Text: forwardedEnvelope()},
		proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, TS: now, Text: "On it."},
		proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, TS: now.Add(time.Second), Text: "先灰度 10% 吧"},
	)
	raw2, _ := json.Marshal(map[string]any{"session_id": e.session, "event": "UserPromptSubmit", "prompt_source": "user"})
	e.svc.NodeEvent("box", "hook.event", raw2)
	e.waitPaused(t, true)
}

// The turn-end path must not treat the automated event as a handled owner reply even when the
// Agent emits a closeout after it.
func TestAutomatedInputTurnEndDoesNotWithdrawDecision(t *testing.T) {
	e := newDecisionEnv(t)
	now := time.Now().UTC()
	e.hub.setSessions("box", proto.Session{
		SessionID: e.session, MachineID: "box", Agent: "claude", Launcher: "claude",
		Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now,
	})
	e.hub.setItems(e.session,
		proto.Item{ID: "q", Role: "assistant", Kind: proto.KindText, TS: e.askedAt.Add(time.Second), Text: "Choose?"},
		proto.Item{ID: "e", Role: "user", Kind: proto.KindText, TS: e.askedAt.Add(2 * time.Second), Text: forwardedEnvelope()},
	)
	answer := "Deploy skipped; continuing.\n<closeout status=\"done\" merged=\"yes\" deployed=\"no\">\ndid: continue\n</closeout>"
	// TurnEnded settles the turn through the delayed task-settle timer; accelerate via the
	// done path the same way production does.
	e.svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: e.session})
	e.hub.setItems(e.session,
		proto.Item{ID: "q", Role: "assistant", Kind: proto.KindText, TS: e.askedAt.Add(time.Second), Text: "Choose?"},
		proto.Item{ID: "e", Role: "user", Kind: proto.KindText, TS: e.askedAt.Add(2 * time.Second), Text: forwardedEnvelope()},
		proto.Item{ID: "a", Role: "assistant", Kind: proto.KindText, TS: now, Text: answer},
		proto.Item{Kind: "turn_duration", TS: now},
	)
	e.svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: e.session})
	waitSettleUntil(t, "turn settle", 5*time.Second, func() bool { return e.ledger(t).AgentReply == nil })
}

// Supervisor/direction conversation: the same authenticated identity applies; /compact does
// not hand the card back.
func TestAttestedCompactInSupervisorConversationDoesNotHandBack(t *testing.T) {
	e := newDecisionEnv(t)
	// The fixture's task is supervised by conv1 on the server machine.
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	// A /compact maintenance command in the supervisor chat must not hand the card back...
	params := assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "server", SessionID: "conv1"},
		Text:       "/compact",
		Sender:     assistantwire.UserSpokeSenderPerson,
	}
	if err := peer.Notify(assistantwire.EventUserSpoke, params); err != nil {
		t.Fatal(err)
	}
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
	// ...and a real option choice in the same supervisor chat does: proves the reverse
	// supervision lookup was hit rather than silently finding no candidates.
	choice := assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "server", SessionID: "conv1"},
		Text:       "Repair",
		Sender:     assistantwire.UserSpokeSenderPerson,
	}
	if err := peer.Notify(assistantwire.EventUserSpoke, choice); err != nil {
		t.Fatal(err)
	}
	e.waitPaused(t, true)
}
