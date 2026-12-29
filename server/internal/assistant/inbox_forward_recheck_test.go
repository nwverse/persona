//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const auditPR = "https://github.com/example/repo/pull/777"

func auditPark(s *Service, id string, at time.Time) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	td := s.todos.todos[id]
	td.Supervision = &Supervision{Supervisor: "conv1", State: reviewParked, Reviews: []TaskReview{{At: at, Verdict: reviewParked, WaitingOn: parkExternalEvent}}}
}

func auditItem(s *Service) *record.InboxItem {
	it := &record.InboxItem{ID: "github:pr777", Source: "github", Kind: KindMention, Title: "PR #777", Sender: "reviewer", Preview: "Please review", Last: "c1", UpdatedAt: time.Now(), Connector: &InboxConnector{URL: auditPR}}
	s.inbox.Hold()
	defer s.inbox.Release()
	s.inbox.look().Items()[it.ID] = it
	return it
}

func TestAuditTimeoutThenPark(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	it := auditItem(s)
	f.mu.Lock()
	f.failSend = context.DeadlineExceeded
	f.mu.Unlock()
	s.forwardInboxToTodos(t.Context())
	if it.TodoForward != nil || len(s.inbox.forwardPending) != 1 {
		t.Fatal("missing uncertain send")
	}
	auditPark(s, task.ID, time.Now())
	f.mu.Lock()
	f.failSend = nil
	f.mu.Unlock()
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	if n := len(sentToAgent(f)) - before; n != 0 {
		t.Fatalf("parked worker accepted %d new send(s) on retry", n)
	}
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Supervision = task.Supervision
	s.todos.mu.Unlock()
	s.forwardInboxToTodos(t.Context())
	if len(sentToAgent(f)) != before+1 || it.TodoForward == nil || it.TodoForward.Status != TodoForwardSent || hasFallbackDelivery(s, f, "conv1", it.ID) {
		t.Fatal("restored worker did not receive retry")
	}
}

func TestAuditClosedBetweenScanAndSend(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	it := auditItem(s)
	idx := newInboxForwardTodoIndex()
	idx.add(todoNow(s, task.ID), s.loadOpenTodoRepositories(t.Context(), []string{task.ID})[task.ID], nil)
	m, ok := idx.match(inboxlink.SubjectOf(it))
	if !ok {
		t.Fatal("missing candidate")
	}
	candidate := s.inboxLinks().Forwards("", func(sub inboxlink.Subject) bool { return sub.ID() == it.ID })[0]
	s.inbox.Hold()
	it.Done(time.Now(), "user")
	s.inbox.Release()
	before := len(sentToAgent(f))
	s.forwardOneInboxItemToTodo(t.Context(), candidate, m)
	if n := len(sentToAgent(f)) - before; n != 0 {
		t.Fatalf("user completed row before claim, still got %d worker send(s)", n)
	}
}

func TestAuditAcceptedBeforeLedgerFailure(t *testing.T) {
	ledger := &flakyLedger{failPut: true}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, ledger.store())
	if _, err := s.updateSettings(t.Context(), func(v *Settings) error { v.Main = "conv1"; return nil }); err != nil {
		t.Fatal(err)
	}
	forwardInbox(t, s, f, nil)
	task := agentTask(t, s, f)
	setTodoPRURL(s, auditPR, task)
	it := auditItem(s)
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	if len(sentToAgent(f)) != before+1 || it.TodoForward != nil || hasFallbackDelivery(s, f, "conv1", it.ID) {
		t.Fatal("expected worker acceptance before failed ledger write")
	}
	ledger.mu.Lock()
	ledger.failPut = false
	ledger.mu.Unlock()
	s.inbox.forwardMu.Lock()
	s.inbox.forwardLoaded = false
	s.inbox.forwardLedger = nil
	s.inbox.forwardPending = nil
	s.inbox.forwardMu.Unlock()
	f.mu.Lock()
	f.known["conv1"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
	auditPark(s, task.ID, time.Now())
	s.forwardInboxToTodos(t.Context())
	if hasFallbackDelivery(s, f, "conv1", it.ID) {
		if it.TodoForward == nil || it.TodoForward.Status != TodoForwardFallback || it.TodoForward.Reason != reviewParked {
			t.Fatal("missing committed supervisor fallback")
		}
		t.Fatal("same event accepted by worker and supervisor after failed receipt and reload")
	}
}

func TestAuditRemovedLink(t *testing.T) {
	fixture := auditDatabasePR(t)
	s, f := fixture.Service, fixture.hub
	ctx := t.Context()
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	task := todoNow(s, "todo_audit")
	it := auditItem(s)
	idx := newInboxForwardTodoIndex()
	idx.add(todoNow(s, task.ID), s.loadOpenTodoRepositories(t.Context(), []string{task.ID})[task.ID], nil)
	m, ok := idx.match(inboxlink.SubjectOf(it))
	if !ok {
		t.Fatal("missing candidate")
	}
	candidate := s.inboxLinks().Forwards("", func(sub inboxlink.Subject) bool { return sub.ID() == it.ID })[0]
	bound, err := fixture.store.TodoRepositories(ctx, task.ID)
	if err != nil || len(bound.Repositories) != 1 {
		t.Fatalf("binding: %v", err)
	}
	edited, err := fixture.store.SetTodoRepositoryLinks(ctx, task.ID, bound.Repositories[0].RepoID, repository.LinksInput{ExpectedRevision: &bound.Revision, Links: []repository.LinkInput{}})
	if err != nil {
		t.Fatal(err)
	}
	excluded, err := s.stagePRExclusions(ctx, task.ID)
	if err != nil || !excluded[normalizePRKey(auditPR)] {
		t.Fatalf("missing deletion receipt: %v", err)
	}
	fresh := newInboxForwardTodoIndex()
	fresh.add(todoNow(s, task.ID), edited.Repositories, excluded)
	if _, ok := fresh.match(inboxlink.SubjectOf(it)); ok {
		t.Fatal("link still registered")
	}
	before := len(sentToAgent(f))
	s.forwardOneInboxItemToTodo(t.Context(), candidate, m)
	if n := len(sentToAgent(f)) - before; n != 0 {
		t.Fatalf("removed PR link still caused %d send(s) to former owner", n)
	}
	if _, err := fixture.store.SetTodoRepositoryLinks(ctx, task.ID, bound.Repositories[0].RepoID, repository.LinksInput{ExpectedRevision: &edited.Revision, Links: []repository.LinkInput{{URL: auditPR, Role: "delivery"}}}); err != nil {
		t.Fatal(err)
	}
	s.forwardInboxToTodos(ctx)
	if len(sentToAgent(f)) != before+1 {
		t.Fatal("restored link did not forward")
	}
}

func auditDatabasePR(t *testing.T) externalRoutingFixture {
	t.Helper()
	f := newExternalRoutingFixture(t)
	f.Service.inbox.handing.Lock()
	t.Cleanup(f.Service.inbox.handing.Unlock)
	target := f.todo(t, "todo_audit", "audit_agent")
	if _, _, err := f.store.ImportTodoRepositoryLinkDetails(t.Context(), string(target.ID), []repository.LinkInput{{URL: auditPR, Role: "delivery"}}, "explicit"); err != nil {
		t.Fatal(err)
	}
	f.Service.followStagePRs(t.Context(), string(target.ID), []string{auditPR})
	turnInboxTodoForwardOn(t, f.Service)
	return f
}

func TestAuditRestartBeforeForwardReceipt(t *testing.T) {
	f := auditDatabasePR(t)
	s := f.Service
	ctx := t.Context()
	s.inbox.forwarding.Lock()
	defer s.inbox.forwarding.Unlock()
	f.collect(t, assistantwire.InboxSource{ID: "github", Via: "github"})
	at := time.Now().UTC().Add(-time.Minute)
	st := TodoPRStatus{URL: auditPR, Own: true, Conflicts: true, State: "open", HeadOID: "head-a", BaseOID: "base", CheckedAt: at}
	if err := s.publishReviewConflict(ctx, "todo_audit", st); err != nil {
		t.Fatal(err)
	}
	s.inbox.Hold()
	var snap record.InboxItem
	for _, it := range s.inbox.look().Items() {
		if it.Last == st.HeadOID && it.Open() {
			snap = *it
		}
	}
	s.inbox.Release()
	if snap.ID == "" || snap.ExternallyRouted() {
		t.Fatal("missing legacy candidate")
	}
	task := todoNow(s, "todo_audit")
	ok, p, err := s.claimTodoForward(ctx, snap.ID, task.ID, snap.Last)
	if !ok || err != nil || p != nil {
		t.Fatalf("first claim: %v", err)
	}
	if won, err := s.claimLegacyExternalInbox(ctx, snap, task.ID); !won || err != nil {
		t.Fatalf("first external claim: %v", err)
	}
	text := formatInboxTodoForwardEnvelope(&snap, task, auditPR, todoForwardMatchPR)
	accepted := s.deliverInboxForwardToTodo(ctx, &snap, task, auditPR, text, p)
	if !accepted.commitLedger || accepted.sessionID != "audit_agent" || len(f.sent()) != 1 {
		t.Fatalf("expected accepted send, got %+v", accepted)
	}
	next := New(Options{Hub: f.hub, Store: func() Store { return f.store }, Logf: testLogf(t)})
	f.hub.inbox.svc = next
	if err := next.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	if err := next.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := next.updateSettings(ctx, func(v *Settings) error { v.MachineID = "server"; v.Main = "conv1"; return nil }); err != nil {
		t.Fatal(err)
	}
	f.hub.mu.Lock()
	f.hub.known["conv1"] = true
	f.hub.mu.Unlock()
	f.hub.setSessions("server", proto.Session{MachineID: "server", SessionID: "audit_agent", Status: proto.StatusWorking}, proto.Session{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
	clean := st
	clean.HeadOID, clean.Conflicts, clean.CheckedAt = "head-b", false, at.Add(time.Second)
	next.todos.mu.Lock()
	next.todos.todos[task.ID].PRURL = auditPR
	next.todos.todos[task.ID].PRStatus = &clean
	next.todos.mu.Unlock()
	auditPark(next, task.ID, at.Add(2*time.Second))
	if err := next.loadTodoForwardLedger(ctx); err != nil {
		t.Fatal(err)
	}
	pending := next.inbox.forwardPending[inboxTodoForwardKey(snap.ID, task.ID)]
	if pending.SessionID != "audit_agent" || pending.ClientMsgID != accepted.clientMsgID {
		t.Fatalf("restart lost destination: %+v", pending)
	}
	rows, err := next.todoFeed(ctx, task.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.Kind == feedRouted && strings.Contains(string(row.Body), snap.ID) && strings.Contains(string(row.Body), todoForwardUncertain) {
			found = true
		}
	}
	if !found {
		t.Fatal("restart lost pending delivery evidence")
	}
	next.forwardInboxToTodos(ctx)
	if hasFallbackDelivery(next, f.hub, "conv1", snap.ID) {
		next.inbox.Hold()
		got := next.inbox.look().Items()[snap.ID].TodoForward
		next.inbox.Release()
		if got == nil || got.Reason != reviewParked || got.Status != TodoForwardFallback || got.SessionID != "conv1" || got.Last != st.HeadOID {
			t.Fatalf("unexpected supervisor receipt: %+v", got)
		}
		t.Fatal("one stored conflict reached worker before restart and supervisor after restart")
	}
}

func TestAuditRetryReleasedAgent(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	it := auditItem(s)
	f.mu.Lock()
	f.failSend = context.DeadlineExceeded
	f.mu.Unlock()
	s.forwardInboxToTodos(t.Context())
	if it.TodoForward != nil || len(s.inbox.forwardPending) != 1 {
		t.Fatal("missing uncertain send")
	}
	at := time.Now().UTC()
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Agents[0].ReleasedAt = &at
	s.todos.mu.Unlock()
	if s.resolveLatestBoundAgent(t.Context(), todoNow(s, task.ID)).found {
		t.Fatal("binding still active")
	}
	f.mu.Lock()
	f.failSend = nil
	f.mu.Unlock()
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	if n := len(sentToAgent(f)) - before; n != 0 {
		t.Fatalf("unbound session accepted %d send(s) on retry", n)
	}
}

func TestForwardDispatchRace(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	it := auditItem(s)
	store := s.store().(*fakeTodoRepoStore)
	changed := false
	store.onPut = func(key string, _ any) {
		if key == forwardIntentKey && !changed {
			changed = true
			auditPark(s, task.ID, time.Now())
		}
	}
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	if !changed || len(sentToAgent(f)) != before || it.TodoForward != nil || hasFallbackDelivery(s, f, "conv1", it.ID) {
		t.Fatal("stale dispatch after parking during intent write")
	}
	s.forwardInboxToTodos(t.Context())
	if it.TodoForward == nil || it.TodoForward.Status != TodoForwardFallback {
		t.Fatal("unsent event did not reach supervisor")
	}
}

func TestForwardConcurrentScans(t *testing.T) {
	s, f, _, _ := prForwardHub(t, nil)
	it := auditItem(s)
	before := len(sentToAgent(f))
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	f.beforeNodeCall(DeviceSessionSend, func(ctx context.Context, _ DeviceCall) error {
		close(entered)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	go func() { defer close(done); s.forwardInboxToTodos(t.Context()) }()
	select {
	case <-entered:
	case <-done:
		t.Fatal("no dispatch")
	case <-time.After(10 * time.Second):
		t.Fatal("dispatch blocked")
	}
	s.forwardInboxToTodos(t.Context())
	close(release)
	<-done
	if len(sentToAgent(f)) != before+1 || it.TodoForward == nil {
		t.Fatal("expected exactly one delivery")
	}
}

func TestForwardLostReply(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	it := auditItem(s)
	seen := map[string]bool{}
	calls := 0
	f.answerNode(DeviceSessionSend, func(machine string, raw json.RawMessage) (any, error) {
		var p struct {
			ID      string `json:"client_msg_id"`
			Session string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" || p.Session != "sec00001" {
			t.Errorf("invalid dispatch: %+v", p)
		}
		calls++
		seen[p.ID] = true
		if calls == 1 {
			return nil, context.DeadlineExceeded
		}
		return map[string]bool{"ok": true}, nil
	})
	s.forwardInboxToTodos(t.Context())
	feed, err := s.todoFeed(t.Context(), task.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	visible := false
	for _, row := range feed {
		if row.Kind == feedRouted && strings.Contains(string(row.Body), it.ID) && strings.Contains(string(row.Body), todoForwardUncertain) {
			visible = true
		}
	}
	if !visible {
		t.Fatal("missing pending task feed entry")
	}
	s.forwardInboxToTodos(t.Context())
	if calls != 2 || len(seen) != 1 || it.TodoForward == nil || it.TodoForward.Status != TodoForwardSent || hasFallbackDelivery(s, f, "conv1", it.ID) {
		t.Fatalf("lost reply: calls=%d, keys=%d", calls, len(seen))
	}
}

func TestForwardLegacyCursor(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	it := auditItem(s)
	old := inboxTodoForwardRecord{InboxItemID: it.ID, TodoID: task.ID, Last: it.Last, Status: TodoForwardSent}
	if err := s.store().PutSetting(t.Context(), inboxTodoForwardLedgerKey, map[string]inboxTodoForwardRecord{inboxTodoForwardKey(it.ID, task.ID): old}); err != nil {
		t.Fatal(err)
	}
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	if len(sentToAgent(f)) != before {
		t.Fatal("legacy receipt ignored")
	}
	s.inbox.Hold()
	it.Last = "head-b"
	s.inbox.Release()
	s.forwardInboxToTodos(t.Context())
	if len(sentToAgent(f)) != before+1 || it.TodoForward == nil || it.TodoForward.Last != "head-b" {
		t.Fatal("new head suppressed")
	}
}

func TestForwardDefiniteRefusal(t *testing.T) {
	s, f, _, _ := prForwardHub(t, nil)
	it := auditItem(s)
	f.mu.Lock()
	f.failSend = errors.New("rejected by node")
	f.mu.Unlock()
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	if len(sentToAgent(f)) != before || it.TodoForward == nil || it.TodoForward.Status != TodoForwardFallback || !hasFallbackDelivery(s, f, "conv1", it.ID) {
		t.Fatalf("refused event did not reach supervisor: %+v", it.TodoForward)
	}
}

func TestForwardChangedHead(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	old := auditItem(s)
	old.Kind, old.Last, old.Connector.HeadOID = "review_conflict", "head-a", "head-a"
	s.todos.mu.Lock()
	s.todos.todos[task.ID].PRStatus = &TodoPRStatus{URL: auditPR, HeadOID: "head-b", Conflicts: true, CheckedAt: old.UpdatedAt.Add(time.Minute)}
	s.todos.mu.Unlock()
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	if len(sentToAgent(f)) != before || old.TodoForward != nil {
		t.Fatal("superseded conflict forwarded")
	}
	fresh := *old
	fresh.ID, fresh.Last, fresh.Connector = "github:new-head", "head-b", &InboxConnector{URL: auditPR, HeadOID: "head-b"}
	putItems(s, &fresh)
	s.forwardInboxToTodos(t.Context())
	if len(sentToAgent(f)) != before+1 || fresh.TodoForward == nil || old.TodoForward != nil {
		t.Fatal("current conflict not delivered exactly once")
	}
}

func TestForwardLegacyPending(t *testing.T) {
	s, f, _, task := prForwardHub(t, nil)
	it := auditItem(s)
	key := inboxTodoForwardKey(it.ID, task.ID)
	rec := inboxTodoForwardRecord{InboxItemID: it.ID, TodoID: task.ID, Last: it.Last, Status: todoForwardUncertain, MachineID: "box", SessionID: "sec00001", ClientMsgID: "old-client-id"}
	if err := s.store().PutSetting(t.Context(), inboxTodoForwardLedgerKey, map[string]inboxTodoForwardRecord{key: rec}); err != nil {
		t.Fatal(err)
	}
	before := len(sentToAgent(f))
	s.forwardInboxToTodos(t.Context())
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.agentSent) != before+1 || f.agentSent[before]["client_msg_id"] != rec.ClientMsgID {
		t.Fatal("legacy pending delivery changed its identity")
	}
}
