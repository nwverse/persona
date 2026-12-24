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
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery/deliverytest"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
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
	deliverytest.CheckUnknownAnswer(t, waitFor, deliverytest.UnknownAnswer{
		Key:      decisionAnswerSendKey(todo.ID, a.AskedAt),
		Fail:     func(err error) { failSends(f, err) },
		Accept:   func() *httptest.ResponseRecorder { return answerAsk(s, todo.ID, map[string]string{}) },
		Recorded: func() { assertDecisionRecorded(t, s, database, todo.ID, a) },
		Receipt:  func() *decisionAnswerReceipt { return askOf(s, todo.ID).Answer },
		Waiting:  func() bool { return s.rolePipelineTaskFacts(t.Context(), todo, time.Now()).Waiting },
		Sends:    func() int { return len(sentToAgent(f)) },
		Retry: func() {
			f.answerNode(proto.MethodSessionEchoStatus, deliverytest.DecisionUnseen)
			f.mu.Lock()
			f.hello.TodoAnswerDelivery = true
			f.mu.Unlock()
			s.scheduleDecisionAnswer(todo.ID, a.AskedAt)
		},
		Told: func() []assistantwire.TodoAnswerDelivery { return answerDeliveriesTold(f) },
	})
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
	f.answerNode(proto.MethodSessionEchoStatus, deliverytest.DecisionUnseen)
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
	link := todo.Agents[0]
	f.setSessions(link.MachineID, proto.Session{MachineID: link.MachineID, SessionID: link.SessionID,
		Agent: "claude", Cwd: "/code/app", State: proto.StateWorking, Status: proto.StatusWorking})
	blockDecisionPipeline(t, s, todo, link.MachineID, link.SessionID)
	now := time.Now().UTC()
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
	f.answerNode(proto.MethodSessionEchoStatus, deliverytest.DecisionUnseen)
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

func blockDecisionPipeline(t *testing.T, s *Service, todo Todo, machine, session string) {
	t.Helper()
	enablePipeline(t, s, nil)
	p := saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "Continue the work"}})
	now := time.Now().UTC()
	rolepipeline.BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: assistantwire.RolePipelineMachineID(machine), SessionID: assistantwire.RolePipelineSessionID(session)}, now)
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
	if _, err := s.saveRolePipeline(t.Context(), p, p.Revision, now); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmedDecisionSettlesLocallyAfterRestart(t *testing.T) {
	deliverytest.CheckLocalSettlement(t, todoTestDB, func(t *testing.T, database *db.DB, st Store) deliverytest.Settlement {
		s, f, todo := newDecisionAnswerServiceOn(t, st)
		askRyokanDecision(t, s, f, todo.ID)
		a, link := askOf(s, todo.ID), todo.Agents[0]
		agentAtWork(f, todo)
		blockDecisionPipeline(t, s, todo, link.MachineID, link.SessionID)
		return deliverytest.Settlement{Task: todo.ID, Machine: link.MachineID, Session: link.SessionID, Asked: a.AskedAt,
			OnNode: func(method string, reply deliverytest.NodeReply) { f.answerNode(method, reply) },
			Accept: func() *httptest.ResponseRecorder { return answerAsk(s, todo.ID, map[string]string{}) },
			List: func(rows ...proto.Session) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.sessions[link.MachineID] = slices.Clone(rows)
				f.sessionsFail[link.MachineID] = 0
				if len(rows) == 0 {
					f.sessionsFail[link.MachineID] = 100 // Stay offline until the original worker returns.
				}
			},
			Restart: func() {
				s = newServiceOn(t, f, database)
				setCollaborationRoles(t, s, true)
				if err := s.ensureTodosLoaded(t.Context()); err != nil {
					t.Fatal(err)
				}
			},
			Settle: func() {
				var calls []DeviceCall
				ctx := context.WithValue(t.Context(), deviceCallsForTest{}, &calls)
				err := s.deliverRecordedDecision(ctx, todo.ID, a.AskedAt)
				f.mu.Lock()
				defer f.mu.Unlock()
				if err != nil || len(calls) != 0 {
					t.Fatalf("local settlement: %v, node calls: %v", err, calls)
				}
			},
			Resume:  func() { s.replayPendingDecisionAnswers(t.Context(), 0) },
			Blocked: func() bool { return mustRolePipeline(t, s, todo.ID).State == assistantwire.RolePipelineNeedsUser },
		}
	})
}

type interruptedDecisionResume struct {
	database *db.DB
	deliverytest.WakeFault
}

func (st *interruptedDecisionResume) PutAcceptanceSettings(ctx context.Context, asks, outside any) error {
	return deliverytest.PutWakeSettings(&st.WakeFault, asks.(map[string]*acceptAsk), func(a *acceptAsk) *decisionAnswerReceipt { return a.Answer },
		func() error { return st.database.PutAcceptanceSettings(ctx, asks, outside) })
}
func (st *interruptedDecisionResume) ReleaseTodoAgent(ctx context.Context, todoID, mid, sid string, at time.Time) error {
	return deliverytest.ReleaseWithFault(&st.WakeFault, func() error { return st.database.ReleaseTodoAgent(ctx, todoID, mid, sid, at) })
}

func TestRecordedStoppedDecisionConfirmsDeliveryAfterRestart(t *testing.T) {
	for _, mode := range []string{"plain", "compacted", "with-goal"} {
		for _, fault := range []string{"none", "queue", "wake", "before-rpc", "lost-reply"} {
			t.Run(mode+"/"+fault, func(t *testing.T) { testStoppedDecisionWake(t, mode, fault, false) })
		}
	}
	t.Run("alias/wake", func(t *testing.T) { testStoppedDecisionWake(t, "plain", "wake", true) })
}

func answerCodeBody(s *Service, id string) (int, string) {
	out := answerAsk(s, id, map[string]string{})
	return out.Code, out.Body.String()
}
func TestRecordedDecisionAGYIdentityAcrossRestart(t *testing.T) {
	deliverytest.CheckAGYDecisionIdentity(t, func(t *testing.T, pane string) deliverytest.AGYDecisionFixture {
		database := todoTestDB(t)
		store := &interruptedDecisionResume{database: database, WakeFault: deliverytest.WakeFault{Mode: "wake"}}
		s, f := newQuietServiceTimed(t, overrideDB(database, store), superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
		todo := onBoxTask(t, s, pane, "conv1", false, "The change is reviewed")
		_, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool { v.State = reviewPending; return true })
		mustDo(t, err)
		reviewTask(t, s, todo.ID, ryokanDecision())
		blockDecisionPipeline(t, s, todo, "box", pane)
		setLink := func(t *testing.T, id, session string, add bool) {
			if add {
				mustDo(t, s.linkTodoAgent(t.Context(), id, "box", session, todo.Title, "/code/example", "agy"))
			} else if a, ok := ownerAnswerLink(todoNow(s, id), proto.Session{MachineID: "box", SessionID: session}); ok {
				mustDo(t, s.releaseStoppedAgents(t.Context(), id, []TodoAgent{a}))
			} else {
				t.Fatalf("no link to release for %s", session)
			}
		}
		return deliverytest.AGYDecisionFixture{
			OnNode: func(m string, fn func(string, json.RawMessage) (any, error)) { f.answerNode(m, fn) },
			OnWake: func(fn func(string, json.RawMessage) (any, error)) {
				f.answerNodeLoopback(devicewire.MethodResumeSessionOnce, fn)
			},
			List:    func(rows ...proto.Session) { f.setSessions("box", rows...) },
			Answer:  func() (int, string) { return answerCodeBody(s, todo.ID) },
			Receipt: func() *decisionAnswerReceipt { return askOf(s, todo.ID).Answer },
			Blocked: func() bool { return mustRolePipeline(t, s, todo.ID).State == assistantwire.RolePipelineNeedsUser },
			Restart: func() {
				store.Mode = "none"
				s = newServiceOn(t, f, overrideDB(database, store))
				setCollaborationRoles(t, s, true)
			},
			Fault: &store.WakeFault,
			SupervisorAnswer: func(t *testing.T) {
				deliveredSupervisorChoice(t, s, supervisorRef(), askOf(s, todo.ID).Options[1].Label, "agy-pending-answer")
			},
			SetLink: func(t *testing.T, session string, add bool) { setLink(t, todo.ID, session, add) },
			LinkState: func(session string) (time.Time, bool) {
				a, ok := ownerAnswerLink(todoNow(s, todo.ID), proto.Session{MachineID: "box", SessionID: session})
				return a.LinkedAt, ok && a.active()
			},
			RollbackLink: func(session string, at time.Time) { s.rollbackResumeTodo(t.Context(), todo.ID, "box", session, at) },
			ServeHTTP:    s.ServeHTTP,
			TodoID:       todo.ID,
			OtherTask:    func(t *testing.T) string { return mustCreateTodo(t, t.Context(), s, "Other task", "").ID },
			SetTaskLink:  setLink,
			ClaimTaskLink: func(t *testing.T, id, sid string) {
				s.todos.writing.Lock()
				err := s.writeTodoAgentMembership(t.Context(), id, "box", sid, todo.Title, "/code/example", "agy", "", "manual", "", todoAgentLinkMode{})
				s.todos.writing.Unlock()
				mustDo(t, err)
			},
			StaleRelinkAttempt: func(t *testing.T, _ string, stopped proto.Session, mutate func()) error {
				stale := todoNow(s, todo.ID)
				mutate()
				_, _, err := s.resumeForOwnerAnswer(t.Context(), stale, stopped, "answer", nil, &ownerDecisionAnswer{})
				return err
			},
			SupervisorMessages: func() []string { wakeRound(s); drainQueuedDigest(t, s, f); return idleDigestSends(f, "conv1") },
			Retry:              func() error { return s.deliverRecordedDecision(t.Context(), todo.ID, askOf(s, todo.ID).AskedAt) },
			Sweep:              func() { s.replayPendingDecisionAnswers(t.Context(), 0) },
		}
	})
}
func testStoppedDecisionWake(t *testing.T, mode, fault string, alias bool) {
	t.Helper()
	database := todoTestDB(t)
	store := &interruptedDecisionResume{database: database, WakeFault: deliverytest.WakeFault{Mode: fault}}
	s, f, todo := newDecisionAnswerServiceOn(t, overrideDB(database, store))
	askRyokanDecision(t, s, f, todo.ID)
	link := todo.Agents[0]
	blockDecisionPipeline(t, s, todo, link.MachineID, link.SessionID)
	stopped := deliverytest.StoppedWakeSession(stoppedBoxAgent(link.SessionID), mode, alias)
	f.setSessions(link.MachineID, stopped)
	live := boxAgent(stopped.SessionID)
	live.Agent, live.Goal, live.Status, live.State = stopped.Agent, stopped.Goal, proto.StatusWorking, proto.StateWorking
	live.SetAliases(stopped.Aliases())
	wire := deliverytest.InstallWakeNode(t, link.MachineID, live, mode != "plain", fault, func() string { return string(store.Key) },
		func(fn func(string, json.RawMessage) (any, error)) {
			f.answerNodeLoopback(devicewire.MethodResumeSessionOnce, fn)
		},
		func(m string, fn func(string, json.RawMessage) (any, error)) { f.answerNode(m, fn) },
		func(row proto.Session) { f.setSessions(link.MachineID, row) })
	deliverytest.CheckStoppedWakeRestart(t, mode, fault, alias, live, wire, deliverytest.StoppedWakeFixture{
		Answer:  func() (int, string) { return answerCodeBody(s, todo.ID) },
		State:   func() assistantwire.RolePipelineState { return mustRolePipeline(t, s, todo.ID).State },
		Receipt: func() *decisionAnswerReceipt { return askOf(s, todo.ID).Answer },
		Restart: func() { s = newServiceOn(t, f, database); setCollaborationRoles(t, s, true) },
		List:    func(rows ...proto.Session) { f.setSessions(link.MachineID, rows...) },
		Cut:     store.Cut.Load,
	})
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

func TestRolePipelineSeatReplayKeepsSomedayUntilExplicitHandoff(t *testing.T) {
	ctx := t.Context()
	database := todoTestDB(t)
	s, _ := newQuietServiceTimed(t, database, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
	todo := mustCreateTodo(t, ctx, s, "Example task", "")
	until := time.Now().UTC().Truncate(time.Microsecond).Add(24 * time.Hour)
	_, err := s.setTodoSomeday(ctx, todo.ID, &until)
	mustDo(t, err)
	enablePipeline(t, s, nil)
	p := saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "Continue the work"}})
	host := &roleLinkHost{personalHost: personalHost{s, todo}}
	seat := assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "role-worker", At: until.Add(-25 * time.Hour)}
	for range 2 {
		mustDo(t, host.LinkSeat(ctx, seat, func(c *assistantwire.RolePipeline) bool { return c != nil && c.CreatedAt.Equal(p.CreatedAt) }))
		row, err := database.GetTodo(ctx, todo.ID)
		links, linkErr := database.ListAllTodoAgents(ctx)
		if cur := todoNow(s, todo.ID); err != nil || linkErr != nil || row.SomedayUntil == nil || !row.SomedayUntil.Equal(until) ||
			cur.SomedayUntil == nil || !cur.SomedayUntil.Equal(until) || len(links) != 1 || !links[0].LinkedAt.Equal(seat.At) {
			t.Fatalf("seat replay changed the fixed link or Someday: row=%+v links=%+v errors=%v %v", row, links, err, linkErr)
		}
	}
	_, err = s.TodoLink(ctx, TodoLinkParams{TodoID: todo.ID, MachineID: "box", SessionID: "explicit-handoff"})
	mustDo(t, err)
	row, err := database.GetTodo(ctx, todo.ID)
	if cur := todoNow(s, todo.ID); err != nil || row.SomedayUntil != nil || cur.SomedayUntil != nil || len(cur.Agents) != 2 {
		t.Fatalf("explicit handoff failed to clear Someday with the new link: row=%+v links=%+v err=%v", row, cur.Agents, err)
	}
}
