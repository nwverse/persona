//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery/deliverytest"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func askRyokanDecision(t *testing.T, s *Service, f *fakeHub, id string) {
	t.Helper()
	waitsForReview(t, s, f, id, "Three ryokan fit the dates.")
	reviewTask(t, s, id, ryokanDecision())
}

func recordedDecisionFixture(t *testing.T) (*Service, *fakeHub, Todo, *db.DB, acceptAsk) {
	t.Helper()
	database := todoTestDB(t)
	s, f, todo := newDecisionAnswerServiceOn(t, database)
	askRyokanDecision(t, s, f, todo.ID)
	a := askOf(s, todo.ID)
	if a == nil {
		t.Fatal("no decision ask")
	}
	return s, f, todo, database, *a
}

func assertDecisionRecorded(t *testing.T, s *Service, database *db.DB, todoID string, a acceptAsk) {
	t.Helper()
	deliverytest.CheckDecisionRows(t, database, todoID, decisionReceiptKey(a.AskedAt))
	if got := askOf(s, todoID); got == nil || got.AcceptedAt.IsZero() || got.Answer == nil {
		t.Fatalf("ask receipt not settled: %+v", got)
	}
	if state := todoNow(s, todoID).Supervision.State; state == reviewNeedsUser {
		t.Fatalf("supervision still needs_user")
	}
	if listedAsk(t, s, todoID) != nil {
		t.Fatal("answered ask still listed")
	}
}

func TestRecordedDecisionRetryKeepsOriginalChoice(t *testing.T) {
	_, f, todo, database, a := recordedDecisionFixture(t)
	key := decisionReceiptKey(a.AskedAt)
	row := db.TodoDecisionRow{ID: "dec_first", TodoID: todo.ID, AskID: key, Question: a.Reason,
		Choice: a.Recommend, Source: db.DecisionManual, SourceMessage: key, CreatedAt: decisionNow()}
	if ok, err := database.InsertTodoDecision(t.Context(), row); err != nil || !ok {
		t.Fatalf("decision fixture: %v, %v", ok, err)
	}
	s := newServiceOn(t, f, database)
	s.replayPendingDecisionAnswers(t.Context(), 0)
	for _, body := range []string{`{"option":"Kaede"}`, `{"text":"Choose another hotel"}`} {
		rec := answerTodoAsk(s, todo.ID, key, body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "answer_recorded") || len(sentToAgent(f)) != 0 || askOf(s, todo.ID).Answer != nil {
			t.Fatalf("conflicting reply: HTTP %d, sends %q", rec.Code, sentToAgent(f))
		}
	}
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("matching retry: %d %s", rec.Code, rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	got, sends := askOf(s, todo.ID).Answer, sentToAgent(f)
	if got.Choice != row.Choice || got.Answer != row.Choice || len(sends) != 1 || sends[0] != got.RelayText || !strings.Contains(sends[0], row.Choice) {
		t.Fatalf("receipt %+v, sends %q", got, sends)
	}
}

func TestRecordedDecisionDeliverySuccess(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if got := askOf(s, todo.ID).Answer; got.Delivery != decisionAnswerSent || got.FeedItemID == "" {
		t.Fatalf("delivery receipt: %+v", got)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("agent sends: %d, want 1", sends)
	}
}

func TestRecordedDecisionUnknownKeepsReceiptAndRetryIsIdempotent(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	failSends(f, context.DeadlineExceeded)
	rec := answerAsk(s, todo.ID, map[string]string{})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("unknown accept: %d %s", rec.Code, rec.Body)
	}
	var reply map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply["delivered"] != "pending" {
		t.Fatalf("pending reply: %s", rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if got := askOf(s, todo.ID).Answer; got.Delivery != decisionAnswerPending {
		t.Fatalf("delivery receipt: %+v", got)
	}

	if facts := s.rolePipelineTaskFacts(t.Context(), todo, time.Now()); !facts.Waiting {
		t.Fatalf("unconfirmed answer allowed working-event resume: %+v", facts)
	}
	// A repeated click returns the same durable receipt and never inserts a second decision or starts another send.
	before := len(sentToAgent(f))
	again := answerAsk(s, todo.ID, map[string]string{})
	if again.Code != http.StatusAccepted {
		t.Fatalf("repeat accept: %d %s", again.Code, again.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if sends := len(sentToAgent(f)); sends != before {
		t.Fatalf("repeat caused a send: %d -> %d", before, sends)
	}

	failSends(f, nil)
	f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
	})
	f.mu.Lock()
	f.hello.TodoAnswerDelivery = true // the hub settles the receipts of the writes answered pending (#25289)
	f.mu.Unlock()
	s.scheduleDecisionAnswer(todo.ID, a.AskedAt)
	waitFor(t, "recorded decision delivery", func() bool {
		got := askOf(s, todo.ID)
		return got != nil && got.Answer != nil && got.Answer.Delivery == decisionAnswerSent
	})
	waitFor(t, "the hub told how the answer went", func() bool { return len(answerDeliveriesTold(f)) > 0 })
	want := assistantwire.TodoAnswerDelivery{Ref: decisionAnswerSendKey(todo.ID, a.AskedAt), Delivered: "yes"}
	for _, told := range answerDeliveriesTold(f) {
		if told != want {
			t.Fatalf("told the hub %+v, want %+v", told, want)
		}
	}
	if sends := len(sentToAgent(f)); sends != before+1 {
		t.Fatalf("retry sends: %d -> %d", before, sends)
	}
	third := answerAsk(s, todo.ID, map[string]string{})
	if third.Code != http.StatusOK {
		t.Fatalf("sent replay: %d %s", third.Code, third.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
}

func TestRecordedStoppedDecisionRestartHandsBackOnce(t *testing.T) {
	deliverytest.CheckHandbackRestart(t, todoTestDB, waitFor, func(t *testing.T, database *db.DB, st Store, stop proto.StopCause) deliverytest.Handback {
		s, f, todo := newDecisionAnswerServiceOn(t, st)
		askRyokanDecision(t, s, f, todo.ID)
		a, link := askOf(s, todo.ID), todo.Agents[0]
		s.stopSuperviseTimers()
		if stop != "" {
			worker := stoppedBoxAgent(link.SessionID)
			worker.Capabilities.StopCause = stop
			f.setSessions(link.MachineID, worker)
		} else {
			agentAtWork(f, todo)
		}
		return deliverytest.Handback{Task: todo.ID, Machine: link.MachineID, Session: link.SessionID, AskedAt: a.AskedAt, Choice: a.Recommend,
			OnNode: func(method string, reply deliverytest.NodeReply) { f.answerNode(method, reply) },
			Accept: func() *httptest.ResponseRecorder { return answerAsk(s, todo.ID, map[string]string{}) },
			AskAgain: func() bool {
				return s.askConclusion(t.Context(), todoNow(s, todo.ID), conclusionInput{Outcome: outcomeDecide, Note: "Another decision"})
			},
			Pending: func() bool {
				return slices.ContainsFunc(pendingFor(s, todo.ID), func(g superviseSignal) bool { return g.Handoff })
			},
			Restart: func() {
				agentAtWork(f, todo) // the original worker is now available but must not receive the answer
				s = newServiceOn(t, f, database)
				s.stopSuperviseTimers()
				setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
				if _, err := s.acceptAskLocked(todo.ID); err != nil {
					t.Fatal(err)
				}
			},
			Replay:  func() { s.replayPendingDecisionAnswers(t.Context(), 0) },
			Wake:    func() { wakeRound(s) },
			Receipt: func() *decisionAnswerReceipt { return askOf(s, todo.ID).Answer },
			Sent:    func() []map[string]any { return assistantSendsTo(f, "conv1") },
		}
	})
}

func TestRecordedDecisionRecoveryAfterRestart(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	failSends(f, context.DeadlineExceeded)
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusAccepted {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	failSends(f, nil)
	f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
	})
	restarted := newServiceOn(t, f, database)
	restarted.replayPendingDecisionAnswers(context.Background(), 2*decisionSweepEvery)
	waitFor(t, "restarted decision delivery", func() bool {
		got := askOf(restarted, todo.ID)
		return got != nil && got.Answer != nil && got.Answer.Delivery == decisionAnswerSent
	})
	assertDecisionRecorded(t, restarted, database, todo.ID, a)
	if told := answerDeliveriesTold(f); len(told) != 0 { // a hub whose hello does not take it is told nothing
		t.Fatalf("told an older hub %+v", told)
	}
}

func TestRolePipelineDeliveredDecisionResumesAfterHubRetellWindow(t *testing.T) {
	s, f, todo, database, ask := recordedDecisionFixture(t)
	enablePipeline(t, s, nil)
	p := saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "Continue the work"}})
	link := todo.Agents[0]
	f.setSessions(link.MachineID, proto.Session{MachineID: link.MachineID, SessionID: link.SessionID,
		Agent: "claude", Cwd: "/code/app", State: proto.StateWorking, Status: proto.StatusWorking})
	now := time.Now().UTC()
	rolepipeline.BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: assistantwire.RolePipelineMachineID(link.MachineID),
		SessionID: assistantwire.RolePipelineSessionID(link.SessionID)}, now)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
	if _, err := s.saveRolePipeline(t.Context(), p, p.Revision, now); err != nil {
		t.Fatal(err)
	}
	if err := s.userDecided(t.Context(), todo.ID, ask.AskedAt); err != nil {
		t.Fatal(err)
	}
	// The previous manager wrote the receipt and stopped before resuming.
	// This receipt is deliberately older than the Hub retell window.
	ask.AcceptedAt = now.Add(time.Second)
	ask.Answer = &decisionAnswerReceipt{Choice: ask.Recommend, Answer: ask.Recommend,
		Delivery: decisionAnswerSent, PipelineResumePending: true, UpdatedAt: now.Add(-48 * time.Hour)}
	if err := database.PutSetting(t.Context(), acceptanceKey, map[string]*acceptAsk{todo.ID: &ask}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.hello.TodoAnswerDelivery = true
	f.mu.Unlock()
	restarted := newServiceOn(t, f, database)
	setCollaborationRoles(t, restarted, true)
	before := len(sentToAgent(f))
	restarted.replayPendingDecisionAnswers(t.Context(), 0)
	got := mustRolePipeline(t, restarted, todo.ID)
	if got.State != assistantwire.RolePipelineRunning || len(sentToAgent(f)) != before || len(answerDeliveriesTold(f)) != 0 {
		t.Fatalf("restart failed to resume the confirmed answer without resending: %+v", got)
	}
	if a := askOf(restarted, todo.ID); a == nil || a.Answer == nil || a.Answer.PipelineResumePending {
		t.Fatalf("confirmed resume remained pending: %+v", a)
	}
}

// answerDeliveriesTold is what f was told of recorded answers' deliveries (todo.answer_delivery), in order.
func answerDeliveriesTold(f *fakeHub) []assistantwire.TodoAnswerDelivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []assistantwire.TodoAnswerDelivery
	for _, e := range f.told {
		var d assistantwire.TodoAnswerDelivery
		if e.event == assistantwire.EventTodoAnswerDelivery && json.Unmarshal(e.params, &d) == nil {
			out = append(out, d)
		}
	}
	return out
}

func TestRecordedFreeTextRecoveryStaysADirectOwnerMessage(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	text := "Use the smaller rollout and watch the error budget"
	round := viewRound(t, s, todo.ID, askDecisionPrefix)
	raw, _ := json.Marshal(map[string]string{"text": text})
	failSends(f, errors.New("temporary network break"))
	rec := answerTodoAsk(s, todo.ID, askDecisionPrefix+round, string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("record text: %d %s", rec.Code, rec.Body)
	}
	intent := askOf(s, todo.ID).Answer
	if intent == nil || intent.Answer != "" || intent.Delivery != decisionAnswerPending || intent.ProbeID == "" {
		t.Fatalf("free-text receipt: %+v", intent)
	}
	failSends(f, nil)
	// A network break alone cannot authorize a retry. Require both the echo
	// and the guarded send to use the exact original recipient and key.
	var methods []string
	for _, method := range []string{proto.MethodSessionEchoStatus, proto.MethodSessionSendUnseen} {
		f.answerNode(method, func(machine string, raw json.RawMessage) (any, error) {
			var p proto.SessionEchoParams
			if json.Unmarshal(raw, &p) != nil || machine != intent.ProbeMachine || string(p.SessionID) != intent.ProbeSession || string(p.ClientMsgID) != intent.ProbeID {
				return nil, errors.New("different decision recipient or key")
			}
			methods = append(methods, method)
			if method == proto.MethodSessionEchoStatus {
				return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
			}
			return proto.SessionSendReceipt{OK: true}, nil
		})
	}
	if err := s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(methods, []string{proto.MethodSessionEchoStatus, proto.MethodSessionSendUnseen}) {
		t.Fatalf("unexpected free-text recovery: %v", methods)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	feedBody, rawBody := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
	if feedBody.Text != text || feedBody.Relay != "" || feedBody.Answer != "" {
		t.Fatalf("retry changed the owner's words into a relay: %+v", feedBody)
	}
	if _, found := rawBody["relay"]; found {
		t.Fatalf("direct retry feed has relay marker: %v", rawBody)
	}
}

func TestRecordedRecoverySkipsASendAlreadyInFlight(t *testing.T) {
	s, f, todo, _, _ := recordedDecisionFixture(t)
	inFlight := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.beforeSend = func() {
		close(inFlight)
		<-release
	}
	f.mu.Unlock()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- answerAsk(s, todo.ID, map[string]string{}) }()
	<-inFlight
	// The periodic sweep must not be able to claim this round while its first send is still blocked.
	key := decisionAnswerSendKey(todo.ID, askOf(s, todo.ID).AskedAt)
	if s.beginDecisionAnswerSend(key) {
		s.endDecisionAnswerSend(key)
		close(release)
		t.Fatal("recovery could claim a round whose initial send is still in flight")
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusOK {
		t.Fatalf("first send: %d %s", rec.Code, rec.Body)
	}
}

// A refusal by the Agent's computer that typed nothing is answered as that refusal, the answer kept (recorded), on the
// first answer and on its replay: never as pending, which the hub would tell the app as on its way (#25289).
func TestBlockedAsksRouteAnswerIsARecordedRefusal(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	failSends(f, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"})
	asked := ownAsk{todo: todo.ID, kind: assistantwire.OwnerAskKindDecision, round: a.AskedAt.Format(timeKeyLayout)}
	for attempt := 0; attempt < 2; attempt++ {
		out := assistantwire.TodoAskAnswered{}
		err := s.answerDecision(context.Background(), asked, assistantwire.TodoAskAnswer{Option: "Ryokan Hanami"}, &out)
		if !errors.As(err, new(recordedRefusal)) || out.Delivered != "" {
			t.Fatalf("answer %d: %v, delivered %q; want a recorded refusal", attempt+1, err, out.Delivered)
		}
		rec := httptest.NewRecorder()
		s.writeAnswerError(rec, httptest.NewRequest("POST", "/", nil), todo.ID, err)
		var reply map[string]any
		if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || rec.Code != http.StatusLocked || reply["code"] != "dialog_open" ||
			reply["delivered"] != "none" || reply["recorded"] != true {
			t.Fatalf("answer %d: %d %s", attempt+1, rec.Code, rec.Body)
		}
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerBlocked {
		t.Fatalf("the answer is not kept: %+v", got)
	}
}

func TestRecordedDecisionConfirmedWriteNeverRedelivers(t *testing.T) {
	st := &writeFailStore{DB: todoTestDB(t)}
	s, f, todo := newDecisionAnswerServiceOn(t, overrideDB(st.DB, st))
	askRyokanDecision(t, s, f, todo.ID)
	a := askOf(s, todo.ID)
	st.failRouted.Store(true)
	rec := answerTodoAsk(s, todo.ID, askDecisionPrefix+a.AskedAt.Format(timeKeyLayout), `{"text":"Ryokan Hanami, please"}`)
	var out assistantwire.TodoAskAnswered
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Delivered != "" {
		t.Fatalf("confirmed write: %d %s", rec.Code, rec.Body)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerSent || got.NeedsReconcile {
		t.Fatalf("confirmed write left pending/reconcile: %+v", got)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("initial sends = %d, want 1", sends)
	}
	st.failRouted.Store(false)
	f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
	})
	if err := s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt); err != nil {
		t.Fatal(err)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("recovery resent confirmed answer: %d sends", sends)
	}
	s.waitWorkEvents()
}

// releaseTodoAgent releases the one agent link task id has: taskAgents then resolves none of its agents, while the
// stored link stays in t.Agents (a released link is kept, the task's history).
func releaseTodoAgent(t *testing.T, s *Service, id string) {
	t.Helper()
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	cur, ok := s.todos.todos[id]
	if !ok || len(cur.Agents) != 1 {
		t.Fatalf("task %s's links: %+v", id, cur)
	}
	released := time.Now()
	cur.Agents[0].ReleasedAt = &released
	delete(s.todos.activeBySession, [2]string{cur.Agents[0].MachineID, cur.Agents[0].SessionID})
}

// A receipt may have reached the Agent and needs reconciling before another send. Its task's only agent was released
// meanwhile: t.Agents still names it, taskAgents no longer lists it. The echo then asked that released agent's
// session with the empty list its guard had just approved, and the index past the end of pickTaskAgent took the whole
// manager process down — a background goroutine, no recover (#27079). With no agent left to ask there is no answer
// either way, so the receipt stays pending, never a claim of delivery.
func TestRecordedDecisionEchoWithoutALiveAgentKeepsTheReceiptPending(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	// An answer whose transport result is in doubt: it may have reached the Agent, so it must reconcile first.
	failSends(f, &rpc.Error{Code: devicewire.CodeDeadline, Message: "the node did not answer in time"})
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusAccepted {
		t.Fatalf("uncertain accept: %d %s", rec.Code, rec.Body)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerPending || !got.NeedsReconcile {
		t.Fatalf("receipt after an uncertain send: %+v", got)
	}
	sent := len(sentToAgent(f))

	releaseTodoAgent(t, s, todo.ID)
	if agents := s.taskAgents(context.Background(), todoNow(s, todo.ID)); len(agents) != 0 {
		t.Fatalf("the released agent is still resolved: %+v", agents)
	}
	if err := s.deliverRecordedDecision(context.Background(), todo.ID, a.AskedAt); err != nil {
		t.Fatalf("delivery with no agent to ask: %v", err)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery != decisionAnswerPending || !got.NeedsReconcile {
		t.Fatalf("receipt after an unanswerable echo: %+v", got)
	}
	if got := len(sentToAgent(f)); got != sent {
		t.Fatalf("an unanswerable echo sent the answer anyway: %d -> %d sends", sent, got)
	}
}

type interruptedDecisionResume struct {
	database *db.DB
	fail     string
	cut      atomic.Bool
	key      proto.ResumeIdempotencyKey
}

func (st *interruptedDecisionResume) PutAcceptanceSettings(ctx context.Context, asks, outside any) error {
	for _, a := range asks.(map[string]*acceptAsk) {
		if a == nil || a.Answer == nil {
			continue
		}
		if st.fail == "before-rpc" && a.Answer.Resume.Key != "" && a.Answer.Resume.Submitted && !a.Answer.Resume.Ready && st.cut.CompareAndSwap(false, true) {
			st.key = a.Answer.Resume.Key
			if err := st.database.PutAcceptanceSettings(ctx, asks, outside); err != nil {
				return err
			}
			return errors.New("interrupted after persisting the wake and before sending it")
		}
		if a.Answer.Resume.Ready &&
			(st.fail == "wake" || st.fail == "queue" && a.Answer.ProbePhase == proto.SessionDeliveryQueued) && st.cut.CompareAndSwap(false, true) {
			return errors.New("interrupted before saving the resume or queue receipt")
		}
	}
	return st.database.PutAcceptanceSettings(ctx, asks, outside)
}

func TestRecordedStoppedDecisionConfirmsDeliveryAfterRestart(t *testing.T) {
	for _, mode := range []string{"plain", "compacted", "with-goal"} {
		for _, fault := range []string{"none", "queue", "wake", "before-rpc", "lost-reply"} {
			t.Run(mode+"/"+fault, func(t *testing.T) { testStoppedDecisionWake(t, mode, fault, false) })
		}
	}
	t.Run("alias/wake", func(t *testing.T) { testStoppedDecisionWake(t, "plain", "wake", true) })
}

func testStoppedDecisionWake(t *testing.T, mode, fault string, alias bool) {
	t.Helper()
	ctx, database := t.Context(), todoTestDB(t)
	store := &interruptedDecisionResume{database: database, fail: fault}
	s, f, todo := newDecisionAnswerServiceOn(t, overrideDB(database, store))
	askRyokanDecision(t, s, f, todo.ID)
	enablePipeline(t, s, nil)
	p := saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "Continue the work"}})
	link := todo.Agents[0]
	now := time.Now().UTC()
	rolepipeline.BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: assistantwire.RolePipelineMachineID(link.MachineID), SessionID: assistantwire.RolePipelineSessionID(link.SessionID)}, now)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
	if _, err := s.saveRolePipeline(ctx, p, p.Revision, now); err != nil {
		t.Fatal(err)
	}
	stopped := stoppedBoxAgent(link.SessionID)
	if mode == "compacted" {
		stopped.ContextWindow, stopped.ContextTokens = 200000, 190000
	} else if mode == "with-goal" {
		stopped.Agent = "codex"
		stopped.Goal = &proto.GoalInfo{Objective: "Complete the rollout", Status: proto.GoalActive}
	}
	if alias {
		stopped.SessionID = "188d8b74-0e65-4660-8392-be7c5d414db4"
		stopped.SetAliases([]string{link.SessionID})
	}
	f.setSessions(link.MachineID, stopped)
	live := boxAgent(stopped.SessionID)
	live.Agent, live.Goal = stopped.Agent, stopped.Goal
	live.SetAliases(stopped.Aliases())
	live.Status, live.State = proto.StatusWorking, proto.StateWorking
	nodeDir := t.TempDir()
	var wakes, wakeCalls, sends, echoes atomic.Int32
	var seen atomic.Bool
	var original atomic.Pointer[string]
	var wakeKey atomic.Pointer[string]
	f.answerNodeLoopback(devicewire.MethodResumeSessionOnce, func(machine string, raw json.RawMessage) (any, error) {
		var in map[string]any
		if json.Unmarshal(raw, &in) != nil || machine != link.MachineID || in["resume_session_id"] != live.SessionID || in["resume_key"] == nil || in["prompt"] != nil || in["client_msg_id"] != nil || in["idempotency_key"] != nil {
			t.Errorf("wake must only resume the original session: %s %s", machine, raw)
		}
		key, _ := in["resume_key"].(string)
		wakeKey.CompareAndSwap(nil, &key)
		if key == "" || *wakeKey.Load() != key || fault == "before-rpc" && string(store.key) != key {
			t.Errorf("wake reused a different key: %q, first %q, stored %q", key, *wakeKey.Load(), store.key)
		}
		attempt := wakeCalls.Add(1)
		out, err := (&startreceipt.Store{}).Resume(ctx, nodeDir, raw, func(json.RawMessage) (any, error) {
			wakes.Add(1)
			return map[string]any{"session": live}, nil
		})
		if err == nil && fault == "lost-reply" && attempt == 1 {
			return nil, context.DeadlineExceeded // keep the list stale and require exact node receipt replay
		}
		if err == nil {
			f.setSessions(link.MachineID, live)
		}
		return out, err
	})
	f.answerNode(DeviceSessionSend, func(machine string, raw json.RawMessage) (any, error) {
		var in struct {
			proto.SessionEchoParams
			Compact bool `json:"compact_if_full"`
		}
		if json.Unmarshal(raw, &in) != nil || machine != link.MachineID || string(in.SessionID) != live.SessionID || in.ClientMsgID == "" || wakes.Load() != 1 || in.Compact != (mode != "plain") {
			t.Errorf("answer must follow the original wake under its own key: %s %s", machine, raw)
		}
		key := string(in.ClientMsgID)
		original.CompareAndSwap(nil, &key)
		sends.Add(1)
		return proto.SessionSendReceipt{OK: true, Queued: true, Compacted: in.Compact}, nil
	})
	f.answerNode(proto.MethodSessionSendUnseen, func(string, json.RawMessage) (any, error) {
		t.Error("a device-owned answer was resent")
		sends.Add(1)
		return nil, errors.New("unexpected guarded send")
	})
	f.answerNode(proto.MethodSessionEchoStatus, func(machine string, raw json.RawMessage) (any, error) {
		var in proto.SessionEchoParams
		if key := original.Load(); json.Unmarshal(raw, &in) != nil || key == nil || string(in.ClientMsgID) != *key || machine != link.MachineID || string(in.SessionID) != live.SessionID {
			t.Errorf("echo must use the exact original answer key: %s %s", machine, raw)
		}
		echoes.Add(1)
		if seen.Load() {
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		}
		return proto.SessionEchoStatus{State: proto.EchoUnknown}, nil
	})
	wantCut := fault == "before-rpc" || fault == "wake" || fault == "queue"
	wantUnsent := fault == "before-rpc" || fault == "lost-reply" || fault == "wake"
	if out := answerAsk(s, todo.ID, map[string]string{}); out.Code != http.StatusAccepted || (wakes.Load() == 0) != (fault == "before-rpc") || wakes.Load() > 1 || store.cut.Load() != wantCut || (sends.Load() == 0) != wantUnsent {
		t.Fatalf("first attempt: HTTP %d %s, wakes=%d sends=%d cut=%v", out.Code, out.Body, wakes.Load(), sends.Load(), store.cut.Load())
	}
	restarted := newServiceOn(t, f, database)
	setCollaborationRoles(t, restarted, true)
	if alias {
		other := live
		other.SessionID = "a2b3ecc0-39e7-4b55-99f4-63505a7b4cd5"
		for _, rows := range [][]proto.Session{{live, other}, {other}} {
			f.setSessions(link.MachineID, rows...)
			if out := answerAsk(restarted, todo.ID, map[string]string{}); out.Code != http.StatusAccepted || sends.Load() != 0 || wakeCalls.Load() != 1 || mustRolePipeline(t, restarted, todo.ID).State != assistantwire.RolePipelineNeedsUser {
				t.Fatalf("ambiguous or rebound alias caused an effect: HTTP %d %s, wakes=%d sends=%d", out.Code, out.Body, wakeCalls.Load(), sends.Load())
			}
		}
		f.setSessions(link.MachineID, live)
	}
	for range 2 {
		out := answerAsk(restarted, todo.ID, map[string]string{})
		if out.Code != http.StatusAccepted || wakes.Load() != 1 || sends.Load() != 1 || mustRolePipeline(t, restarted, todo.ID).State != assistantwire.RolePipelineNeedsUser {
			t.Fatalf("pending replay: HTTP %d %s, wakes=%d sends=%d", out.Code, out.Body, wakes.Load(), sends.Load())
		}
	}
	seen.Store(true)
	for range 2 {
		if out := answerAsk(restarted, todo.ID, map[string]string{}); out.Code != http.StatusOK {
			t.Fatalf("confirmed replay: HTTP %d %s", out.Code, out.Body)
		}
	}
	wantCalls := int32(1)
	if fault == "lost-reply" {
		wantCalls = 2
	}
	if r := askOf(restarted, todo.ID).Answer; r == nil || r.Delivery != decisionAnswerSent || r.PipelineResumePending || wakes.Load() != 1 || wakeCalls.Load() != wantCalls || sends.Load() != 1 || echoes.Load() < 2 || mustRolePipeline(t, restarted, todo.ID).State != assistantwire.RolePipelineRunning {
		t.Fatalf("confirmation did not settle one delivery: %+v, wakes=%d sends=%d echoes=%d", r, wakes.Load(), sends.Load(), echoes.Load())
	}
}

func TestRecordedFreeTextDecisionResumeRefusalDoesNotStartSuccessor(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	sid := todo.Agents[0].SessionID
	f.setSessions("box", stoppedBoxAgent(sid))
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		var in map[string]any
		if json.Unmarshal(raw, &in) != nil || in["resume_session_id"] != sid || in["prompt"] != nil {
			t.Errorf("another session was started: %s", raw)
		}
		return nil, &rpc.Error{Code: "resume_not_allowed", Message: "the original session cannot be opened"}
	})
	before, sends := len(startCalls(f)), len(sentToAgent(f))
	out := answerTodoAsk(s, todo.ID, decisionReceiptKey(a.AskedAt), `{"text":"Use the smaller rollout"}`)
	got := askOf(s, todo.ID).Answer
	if out.Code != http.StatusOK || got == nil || got.Delivery != decisionAnswerNone || len(startCalls(f)) != before+1 || len(sentToAgent(f)) != sends || len(todoNow(s, todo.ID).Agents) != 1 {
		t.Fatalf("refused text did not hand back without starting a successor: HTTP %d %s, receipt=%+v, starts=%v", out.Code, out.Body, got, startCalls(f)[before:])
	}
}
