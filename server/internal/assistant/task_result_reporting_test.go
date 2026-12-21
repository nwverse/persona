//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const resultFixtureText = "The requested checks passed."

func takeReportingTurn(t *testing.T, s *Service, f *fakeHub, todo Todo, turn string, rev int64) taskTurn {
	t.Helper()
	items := turnPage(turn, resultFixtureText, true)
	f.setItems(items...)
	row := turnRow(proto.StatusDone, rev, resultFixtureText)
	nodeListed(s, f, row)
	end, ok := turnEndOf(items)
	if !ok {
		t.Fatal("missing the completed turn")
	}
	work := workMark(s, todo.ID)
	if work.IsZero() {
		work = time.Now()
	}
	e, _ := s.takeTurn(t.Context(), todo, row, items, end, true, work, turnDone)
	return e
}

func TestTaskResultReportsAfterPassiveViewing(t *testing.T) {
	for _, state := range []string{"still viewing", "left after reading"} {
		t.Run(state, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			for range 3 {
				setTaskViewer(t, s, "box", "s1", true)
				s.markSeen(t.Context(), "box", "s1")
				setTaskViewer(t, s, "box", "s1", false)
			}
			if state == "still viewing" {
				setTaskViewer(t, s, "box", "s1", true)
			}
			e := takeReportingTurn(t, s, f, todo, "first-result", 10)
			if !s.resumeTurn(t.Context(), todo, e) {
				t.Fatal("passive viewing stopped recovery from reporting completed work")
			}
			waitFor(t, "the parent to receive the result", func() bool { return len(f.notices()) == 1 })
			if len(f.notices()) != 1 || todoNow(s, todo.ID).DoneAt != nil || len(f.retires()) != 0 {
				t.Fatalf("parent notices=%d, Agent retirements=%d, done=%v", len(f.notices()), len(f.retires()), todoNow(s, todo.ID).DoneAt)
			}
		})
	}
}

func TestTaskResultPassiveEventsDoNotExtendOwnerInputProtection(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	ref := SessionRef{MachineID: "box", SessionID: "s1"}
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, ref)
	spokenAt := clock.Now()
	var hold *taskCloseHoldError
	if ok, err := s.autoDoneTodo(ctx, todo.ID, "Completed", time.Time{}); ok || !errors.As(err, &hold) {
		t.Fatalf("owner message must protect close: %v, %v", ok, err)
	}
	retire, release := s.retirementContext(ctx, ref.MachineID, ref.SessionID)
	if !errors.Is(retire.Err(), context.Canceled) {
		t.Errorf("owner message must protect retirement: %v", retire.Err())
	}
	release()

	clock.advance(taskUserIdle - time.Minute)
	setTaskViewer(t, s, "box", "s1", true)
	s.markSeen(ctx, "box", "s1")
	seen := s.seenAt("box", "s1")
	clock.advance(time.Second)
	setTaskViewer(t, s, "box", "s1", false)
	if seen.IsZero() || s.seenAt("box", "s1") != seen {
		t.Fatal("leaving changed the read receipt")
	}
	if err := s.taskCloseActivityError(ctx, todo, spokenAt.Add(taskUserIdle-time.Second)); err == nil {
		t.Fatal("owner protection expired early")
	}
	clock.advance(time.Minute - time.Second)
	if err := s.taskCloseActivityError(ctx, todo, clock.Now()); err != nil {
		t.Errorf("read or leave extended owner protection: %v", err)
	}
	if retire, release := s.retirementContext(ctx, "box", "s1"); retire.Err() != nil {
		release()
		t.Errorf("read or leave kept retirement protected: %v", retire.Err())
	} else {
		release()
	}
	if len(f.retires()) != 0 {
		t.Fatal("checking retirement eligibility stopped an Agent")
	}
}

func TestTaskResultVerdictSurvivesHoldAndRestart(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	ctx := t.Context()
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "held-result", 10)
	s.autoFinishTask(todo, e.Work, true)
	if got, _ := s.turnOf(ctx, todo.ID); got.Judged == nil || got.Judged.Check.Verdict != verdictDone {
		t.Fatal("the result was held without storing its successful verdict")
	}
	wait := readTestResult(t, s, todo.ID)
	if wait.State != "waiting" || !wait.CanSend || wait.ID == "" || len(f.notices()) != 0 {
		t.Fatalf("held result: %+v, notices=%d", wait, len(f.notices()))
	}
	stopSupervisionTimers(s)
	next, nextHub := restartedOn(t, database)
	next.taskActivity.now = clock.Now
	items, row := turnPage("held-result", resultFixtureText, true), turnRow(proto.StatusDone, 10, resultFixtureText)
	nextHub.setItems(items...)
	nodeListed(next, nextHub, row)
	if err := next.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readTestResult(t, next, todo.ID); got != wait {
		t.Fatalf("restart changed the held result: got %+v, want %+v", got, wait)
	}
	clock.advance(taskUserIdle + time.Second)
	sweeps(t, next, todo.ID, 2)
	waitFor(t, "delivery after restart", func() bool { return len(nextHub.notices()) == 1 })
	if got := countTurns(t, next, todo.ID, f, nextHub); got.judgments != 1 || got.messages != 1 {
		t.Fatalf("expiry after restart: %+v, want one judge call and one parent delivery", got)
	}
	next.taskWorking(ctx, "box", "s1", startRow{})
	if got := readTestResult(t, next, todo.ID); got.ID != "" {
		t.Fatalf("new work kept the previous result eligible: %+v", got)
	}
	e = takeReportingTurn(t, next, nextHub, todoNow(next, todo.ID), "new-result", 20)
	nextHub.mu.Lock()
	nextHub.judge = `{"verdict":"done","reason":"The follow-up is ready."}`
	nextHub.mu.Unlock()
	next.autoFinishTask(todoNow(next, todo.ID), e.Work, true)
	if got := countTurns(t, next, todo.ID, f, nextHub); got.judgments != 2 {
		t.Fatalf("new turn reused an old verdict: %+v", got)
	}
}

func TestTaskResultManualAndAutomaticSendDeliverOnce(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "held-result", 10)
	s.autoFinishTask(todo, e.Work, true)
	result := readTestResult(t, s, todo.ID)
	if result.ID == "" {
		t.Error("the current held result has no send action")
	}
	if rec := postTestResult(s, todo.ID, "previous-result"); rec.Code != http.StatusConflict {
		t.Errorf("stale result send: %d %s", rec.Code, rec.Body.String())
	}
	clock.advance(taskUserIdle)
	saved, _ := s.turnOf(ctx, todo.ID)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		s.resumeTurn(ctx, todo, saved)
	})
	wg.Go(func() {
		<-start
		rec := postTestResult(s, todo.ID, result.ID)
		if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
			t.Errorf("send result now: %d %s", rec.Code, rec.Body.String())
		}
	})
	close(start)
	wg.Wait()
	waitFor(t, "confirmed parent delivery", func() bool { return readTestResult(t, s, todo.ID).State == "delivered" })
	sweeps(t, s, todo.ID, 3)
	s.sendDigest(ctx)
	got := countTurns(t, s, todo.ID, f)
	if got.judgments != 1 || got.messages != 1 || len(f.retires()) != 0 {
		t.Fatalf("overlapping requests: %+v, retirements=%d", got, len(f.retires()))
	}
	if result := readTestResult(t, s, todo.ID); result.State != "delivered" || result.CanSend {
		t.Fatalf("expected a delivered result without a send action: %+v", result)
	}
}

func TestTaskResultSendNowKeepsCloseProtectionAndCanRetry(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "send-now", 10)
	s.autoFinishTask(todo, e.Work, true)
	result := readTestResult(t, s, todo.ID)
	if result.State != "waiting" || !result.CanSend {
		t.Fatalf("the current result should be held: %+v", result)
	}
	f.mu.Lock()
	f.failAssistant = &rpc.Error{Code: "unheard_of", Message: "The parent refused this send"}
	f.mu.Unlock()
	if rec := postTestResult(s, todo.ID, result.ID); rec.Code != http.StatusAccepted {
		t.Fatalf("send before expiry: %d %s", rec.Code, rec.Body.String())
	}
	waitFor(t, "a retryable refusal", func() bool { return readTestResult(t, s, todo.ID).State == "retryable" })
	if retry := readTestResult(t, s, todo.ID); !retry.CanSend || retry.ID != result.ID {
		t.Fatalf("the refused send lost its retry: %+v", retry)
	}
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	if rec := postTestResult(s, todo.ID, result.ID); rec.Code != http.StatusAccepted {
		t.Fatalf("retry before expiry: %d %s", rec.Code, rec.Body.String())
	}
	waitFor(t, "the parent to confirm the retried report", func() bool { return readTestResult(t, s, todo.ID).State == "delivered" })
	if ok, err := s.autoDoneTodo(ctx, todo.ID, "Checked", e.Work); ok || err == nil || len(f.retires()) != 0 {
		t.Fatalf("sending bypassed close or retirement protection: closed=%v err=%v retirements=%d", ok, err, len(f.retires()))
	}
	if got := countTurns(t, s, todo.ID, f); got.judgments != 1 || got.messages != 1 {
		t.Fatalf("retry should use the same judgment and produce one delivery: %+v", got)
	}
	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
		"todo_id": todo.ID, "verdict": reviewAccepted, "user_check": true,
		"checks": completeReviewChecks(todo),
	}); err != nil {
		t.Fatalf("personal verification could not keep the child available: %v", err)
	}
	todo = todoNow(s, todo.ID)
	if todo.DoneAt != nil || todo.Supervision.State != reviewUserCheck || len(f.retires()) != 0 {
		t.Fatalf("personal verification closed or retired the Agent: %+v", todo)
	}
}

func resultModelRefusal() *rpc.Error {
	return &rpc.Error{Code: proto.CodeOrchestratorOverrideUnsupported, Message: "model mismatch",
		Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
}

func TestTaskResultOrdinaryReviewModelRefusal(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	f.mu.Lock()
	f.failAssistant = resultModelRefusal()
	f.mu.Unlock()
	e := takeReportingTurn(t, s, f, todo, "ordinary-result", 10)
	s.autoFinishTask(todo, e.Work, true)
	waitFor(t, "a retryable model conflict", func() bool {
		return readTestResult(t, s, todo.ID).State == taskResultRetryable
	})
	result := readTestResult(t, s, todo.ID)
	if !result.CanSend || result.ID == "" || !strings.Contains(result.Reason, "Antigravity") {
		t.Fatalf("missing model conflict recovery: %+v", result)
	}
	before := todoNow(s, todo.ID).Supervision
	original := superviseSignal{Todo: todo.ID, Kind: sigReview, Key: reviewKey(before)}
	if current, err := s.taskResultSignalCurrent(t.Context(), original); current || err != nil {
		t.Fatalf("stale relay after recording refusal: current=%v err=%v", current, err)
	}
	s.recordTaskResultOutcome(t.Context(), []superviseSignal{original}, taskResultRetryable, "conv1")
	if got := readTestResult(t, s, todo.ID); got != result {
		t.Fatalf("repeated refusal changed the pending result: %+v", got)
	}
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	for range 2 {
		if rec := postTestResult(s, todo.ID, result.ID); rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
			t.Fatalf("retry after changing models: %d %s", rec.Code, rec.Body.String())
		}
	}
	waitFor(t, "the parent to receive the result", func() bool {
		return readTestResult(t, s, todo.ID).State == taskResultDelivered
	})
	if got := countTurns(t, s, todo.ID, f); got.judgments != 1 || got.messages != 1 {
		t.Fatalf("retry repeated the result or the judgment: %+v", got)
	}
	after := todoNow(s, todo.ID)
	if after.DoneAt != nil || len(f.retires()) != 0 || after.Supervision.State != reviewPending ||
		after.Supervision.Round != before.Round || !after.Supervision.PendingSince.Equal(*before.PendingSince) {
		t.Fatalf("retry changed the pending review: %+v", after.Supervision)
	}
}

func TestTaskResultModelRefusalPreservesUncertainty(t *testing.T) {
	for _, prior := range []string{"attempt", "doubt", "queued", "no evidence"} {
		t.Run(prior, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			stopSupervisionTimers(s)
			e := takeReportingTurn(t, s, f, todo, "ordinary-result", 10)
			s.autoFinishTask(todo, e.Work, true)
			g := superviseSignal{Todo: todo.ID, Kind: sigReview, Key: reviewKey(todoNow(s, todo.ID).Supervision)}
			msg := digestRelayMsg([]superviseSignal{g}, time.Now())
			err := resultModelRefusal()
			switch prior {
			case "attempt":
				msg.TriedAt = msg.At
			case "doubt":
				msg.DoubtedAt = msg.At
			case "queued":
				msg.DeliveryQueued = true
			case "no evidence":
				err.Data = nil
			}
			if !s.refusedDirect(t.Context(), "server", "conv1", msg, err) {
				t.Fatal("permanent refusal was not handled")
			}
			report := readTestResult(t, s, todo.ID)
			if report.State != taskResultUnconfirmed || report.CanSend || report.Reason != "" {
				t.Fatalf("an uncertain send offered retry: %+v", report)
			}
		})
	}
}

// Fail only the turn ledger write that records the refusal. The relay store
// remains available so the restarted manager can finish that write.
type resultRefusalWriteFailure struct{ *db.DB }

func (st resultRefusalWriteFailure) PutSetting(ctx context.Context, key string, value any) error {
	if turns, ok := value.(taskTurnsDoc); ok && key == taskTurnsKey {
		for _, e := range turns.Turns {
			if d := e.deferredAction(); d != nil && d.OrchestratorConflict {
				return errors.New("turn ledger write failed")
			}
		}
	}
	return st.DB.PutSetting(ctx, key, value)
}

func TestTaskResultModelRefusalRecoversWriteAfterRestart(t *testing.T) {
	for _, mode := range []string{"direct", "queued"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			database := taskRecoveryDatabase(t)
			s, f, todo := newSupervisedServiceOn(t, resultRefusalWriteFailure{database})
			f.mu.Lock()
			f.failAssistant = resultModelRefusal()
			f.mu.Unlock()
			parent := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			if mode == "queued" {
				working := parent
				working.Status = proto.StatusWorking
				f.setSessions("server", working)
			}
			e := takeReportingTurn(t, s, f, todo, "ordinary-result", 10)
			s.autoFinishTask(todo, e.Work, true)
			if mode == "queued" {
				waitFor(t, "queued review", func() bool { return s.queuedFor("conv1") == 1 })
				f.setSessions("server", parent)
				s.drainRelays("server", []proto.Session{parent})
			}
			waitFor(t, "durable refusal receipt", func() bool {
				var state relayState
				_, err := database.Setting(ctx, relayKey, &state)
				q := state.Queue["conv1"]
				return err == nil && len(q) == 1 && q[0].ReviewRefusal == taskResultRetryable && !drainingNow(s, "conv1")
			})
			stopSupervisionTimers(s)
			stopRelayTimer(s, "conv1")
			if mode == "queued" {
				// A concurrent withdrawal or timeout sweep cannot erase the
				// refusal or restore the original text as a fresh delivery.
				var state relayState
				if _, err := database.Setting(ctx, relayKey, &state); err != nil {
					t.Fatal(err)
				}
				msg := &state.Queue["conv1"][0]
				msg.Withdrawn, msg.ConfirmFails = true, supervisionConfirmRetryLimit
				if _, stale, keep := s.recheckQueuedDigestAt(ctx, "conv1", *msg, true, nil); stale || !keep {
					t.Fatal("the timeout sweep discarded a pending refusal")
				}
				if err := database.PutSetting(ctx, relayKey, state); err != nil {
					t.Fatal(err)
				}
			}
			next, hub := restartedOn(t, database)
			hub.setItems(turnPage("ordinary-result", resultFixtureText, true)...)
			nodeListed(next, hub, turnRow(proto.StatusDone, 10, resultFixtureText))
			next.drainRelays("server", []proto.Session{parent})
			waitFor(t, "the ledger receipt to replace the queued refusal", func() bool {
				return next.queuedFor("conv1") == 0 && readTestResult(t, next, todo.ID).State == taskResultRetryable
			})
			sweeps(t, next, todo.ID, 2)
			result := readTestResult(t, next, todo.ID)
			if !result.CanSend || result.ID == "" || len(hub.notices()) != 0 {
				t.Fatalf("restart sent a refused result: %+v notices=%d", result, len(hub.notices()))
			}
			next.taskWorking(ctx, "box", "s1", startRow{})
			if rec := postTestResult(next, todo.ID, result.ID); rec.Code != http.StatusConflict {
				t.Fatalf("retry after new work: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestTaskResultFromPriorRunCannotBeSent(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	ctx := t.Context()
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "prior-run", 10)
	s.autoFinishTask(todo, e.Work, true)
	result := readTestResult(t, s, todo.ID)
	if result.ID == "" {
		t.Fatal("missing result for the first run")
	}
	run, err := database.ReadTodoRun(ctx, todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.QueueTodoRun(ctx, todo.ID, true, &run); err != nil {
		t.Fatal(err)
	}
	if got := readTestResult(t, s, todo.ID); got.ID != "" {
		t.Fatalf("a changed run still offers the previous result: %+v", got)
	}
	if rec := postTestResult(s, todo.ID, result.ID); rec.Code != http.StatusConflict {
		t.Fatalf("a previous run's send: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMainBackgroundHoldsTurnExemptsTaskResultDigest(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.MainBackgroundHoldsTurn = new(true) })
	clock := &fakeClock{now: time.Now()}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	e := takeReportingTurn(t, s, f, todo, "held-result", 10)
	s.autoFinishTask(todo, e.Work, true)
	res := readTestResult(t, s, todo.ID)
	if res.State != taskResultWaiting || res.ID == "" {
		t.Fatalf("held result = %+v, want waiting with id", res)
	}
	if rec := postTestResult(s, todo.ID, res.ID); rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("send result now: %d %s", rec.Code, rec.Body.String())
	}
	waitFor(t, "confirmed task-result delivery", func() bool { return readTestResult(t, s, todo.ID).State == taskResultDelivered })
	if len(laterFor(s, "conv1")) != 0 || len(f.notices()) != 1 {
		t.Fatalf("later=%d notices=%d, want 0 and 1", len(laterFor(s, "conv1")), len(f.notices()))
	}
}

type testResultReport struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Reason  string `json:"reason"`
	CanSend bool   `json:"can_send"`
}

func readTestResult(t *testing.T, s *Service, id string) testResultReport {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/todos/"+id, nil))
	var body struct {
		Todo struct {
			Result testResultReport `json:"result_report"`
		} `json:"todo"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("get todo: %d %s", rec.Code, rec.Body.String())
	}
	return body.Todo.Result
}

func postTestResult(s *Service, id, resultID string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	raw, _ := json.Marshal(map[string]string{"result_id": resultID})
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/send-result", strings.NewReader(string(raw))))
	return rec
}
