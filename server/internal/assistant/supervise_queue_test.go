//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQueuedLeaderDecisionFreshness(t *testing.T) {
	s, f, task := newSupervisedService(t)
	waitsForReview(t, s, f, task.ID, "Choose a rollout")
	reviewTask(t, s, task.ID, rolloutDecision())
	settleService(t, s)
	before := len(f.noticesTo("conv1"))
	decision := supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigEscalated, To: "conv1", DecisionAskedAt: askOf(s, task.ID).AskedAt}
	stuck := supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigLeaderStuck, To: "conv1", Key: "stuck"}
	msg := digestRelayMsg([]supervisequeue.Signal{decision, stuck}, time.Now())
	failSupervisionIf(t, s.queueRelay("conv1", msg) != 1, "decision did not enter the queue")
	acceptancetest.Edit(s.accept, task.ID, func(a *acceptance.Ask) { a.AcceptedAt = time.Now() })
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 0, "completed decision still queued")
	got := f.noticesTo("conv1")[before:]
	failSupervisionIf(t, len(got) != 1 || !strings.Contains(got[0], "signal=leader_stuck") || strings.Contains(got[0], "signal=escalated"), "expected only the stuck leader to wake Main: %q", got)
}

func TestQueuedRoutineSignalsStayQuietWhenTaskWaitsForUser(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Waiting for owner", "Still active")
	if _, _, err := s.updateSupervision(t.Context(), tasks[0].ID, func(v *Supervision) bool {
		v.State = todobook.ReviewNeedsUser
		return true
	}); err != nil {
		t.Fatal(err)
	}
	drainQueuedDigest(t, s, f)
	got := strings.Join(f.noticesTo("conv1"), "\n")
	failSupervisionIf(t, strings.Contains(got, "Waiting for owner") || !strings.Contains(got, "Still active"), "queued digest did not follow the current task states: %s", got)
}

func TestQueuedDigestDropsAcceptedTasks(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example")
	closeTodo(t, s, tasks[0].ID)
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.relays.QueueCount("conv1") != 0, "obsolete digest sent or retained: sends=%q queue=%d", f.notices(), s.relays.QueueCount("conv1"))
}

func TestReportWakeAfterReview(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, report string
		fresh, mergeLateOld   bool
		wantReport            bool
	}{
		{name: "accepted old report", verdict: todobook.ReviewAccepted, report: supervisequeue.UpReportDone},
		{name: "parked old report", verdict: todobook.ReviewParked, report: supervisequeue.UpReportDone},
		{name: "parked old blocked status", verdict: todobook.ReviewParked, report: supervisequeue.UpReportBlocked},
		{name: "parked blocking question", verdict: todobook.ReviewParked, report: supervisequeue.UpReportQuestion, wantReport: true},
		{name: "parked new report", verdict: todobook.ReviewParked, report: supervisequeue.UpReportDone, fresh: true, wantReport: true},
		{name: "parked new report followed by an older one", verdict: todobook.ReviewParked, report: supervisequeue.UpReportDone, fresh: true, mergeLateOld: true, wantReport: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			s.stopSuperviseTimers()
			setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
			ctx := t.Context()
			todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
			requireSupervisionOK(t, err)
			requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "conv1", nil, 0))
			at := time.Now().UTC().Add(-time.Minute)
			s.signal(supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigAgentSendReplies, Key: "reply", At: at, To: "conv1", Detail: "The Agent replied"})
			s.sendDigest(ctx)
			notices := f.noticesTo("conv1")
			failSupervisionIf(t, len(notices) != 1 || !strings.Contains(notices[0], "signal="+supervisequeue.SigAgentSendReplies), "expected the reply in the first batch: %q", notices)
			review := map[string]any{"todo_id": todo.ID, "verdict": tc.verdict}
			if tc.verdict == todobook.ReviewParked {
				review = waitingPark()
				review["todo_id"] = todo.ID
			}
			_, err = runJSON(t, s, "conv1", "task_review", review)
			requireSupervisionOK(t, err)
			old := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigReport, Report: tc.report, Key: at.Format(time.RFC3339Nano), At: at, Detail: "Earlier Agent report"}
			wantDetail := old.Detail
			if tc.fresh {
				fresh := old
				fresh.At = time.Now().UTC()
				fresh.Key = fresh.At.Format(time.RFC3339Nano)
				fresh.Detail = "New verification evidence from the Agent"
				s.signal(fresh)
				wantDetail = fresh.Detail
			}
			if !tc.fresh || tc.mergeLateOld {
				s.signal(old)
			}
			s.sendDigest(ctx)
			got := f.noticesTo("conv1")
			if tc.wantReport {
				failSupervisionIf(t, len(got) != 2 || !strings.Contains(got[1], "signal="+supervisequeue.SigReport) || !strings.Contains(got[1], wantDetail), "expected a second batch with the actionable report: %q", got)
			} else if len(got) != 1 {
				t.Fatalf("stale report woke the supervisor: %q", got)
			}
		})
	}
}

func TestQueuedReportRecheckedAfterParking(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	ctx := t.Context()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "conv1", nil, 0))
	at := time.Now().UTC().Add(-time.Minute)
	g := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportDone, Key: at.Format(time.RFC3339Nano), At: at, Detail: "Earlier Agent report"}
	s.signal(g)
	s.sendDigest(ctx)
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 1, "the busy supervisor did not queue the report")
	review := waitingPark()
	review["todo_id"] = todo.ID
	_, err = runJSON(t, s, "conv1", "task_review", review)
	requireSupervisionOK(t, err)
	drainQueuedDigest(t, s, f)
	if got := f.noticesTo("conv1"); len(got) != 0 || s.relays.QueueCount("conv1") != 0 {
		t.Fatalf("old report remained actionable after parking: sends=%q queue=%d", got, s.relays.QueueCount("conv1"))
	}
}

func TestQueuedDigestOnlySendsActionableTasks(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example", "Actionable example")
	closeTodo(t, s, tasks[0].ID)
	drainQueuedDigest(t, s, f)
	notices := f.notices()
	failSupervisionIf(t, len(notices) != 1 || strings.Contains(notices[0], "Accepted example") || !strings.Contains(notices[0], "Actionable example"), "mixed digest: %q", notices)
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 0, "delivered digest remains queued")
}

func TestQueuedDigestRechecksAfterRestart(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example")
	closeTodo(t, s, tasks[0].ID)
	rs := relayNow(t, s)
	raw, err := json.Marshal(rs)
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, json.Unmarshal(raw, &rs))
	s.supervise.mu.Lock()
	s.supervise.queued = nil
	s.supervise.mu.Unlock()
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.relays.QueueCount("conv1") != 0, "reloaded obsolete digest: %q", f.notices())
}

func TestQueuedDigestUsesCurrentSupervisor(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Reassigned example")
	s.todos.mu.Lock()
	s.todos.todos[tasks[0].ID].Supervision.Supervisor = "conv2"
	s.todos.mu.Unlock()
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.relays.QueueCount("conv1") != 0 || s.relays.QueueCount("conv2") != 1, "wrong routing: sends=%q old=%d new=%d", f.notices(), s.relays.QueueCount("conv1"), s.relays.QueueCount("conv2"))
	idle := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", idle)
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "new supervisor received digest", func() bool { return s.relays.QueueCount("conv2") == 0 })
	f.mu.Lock()
	defer f.mu.Unlock()
	failSupervisionIf(t, len(f.sends) != 1 || f.sends[0]["session_id"] != "conv2", "send targets: %+v", f.sends)
}

// A failing read is unknown, not evidence that the pending tasks disappeared. Its other store calls go to an in-memory
// Store, never a nil one: the service's background work keeps calling the store it is given.
type unreadableDigestTasks struct {
	Store
	todoStore
}

func (unreadableDigestTasks) ListTodos(context.Context) ([]db.TodoRow, error) {
	return nil, errors.New("synthetic unavailable tasks")
}

// Setting fails too: the settings in effect are the last good ones (settingsLastGood), as with any unreadable store. The
// drain reads them for the switch for automatic supervision messages.
func (unreadableDigestTasks) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("synthetic unavailable settings")
}

func TestQueuedDigestKeepsUnreadableTasks(t *testing.T) {
	s, f, _ := queuedDigestFixture(t, "Recoverable example")
	oldStore := s.storeAccessor()
	mem := &memStore{}
	s.setStore(func() Store { return unreadableDigestTasks{Store: mem} })
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	// The relay book is already loaded; the task read is the only failed dependency.
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.relays.QueueCount("conv1") != 1, "unknown task state sent or dropped")
	s.setStore(oldStore)
	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.mu.Unlock()
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 1 || s.relays.QueueCount("conv1") != 0, "pending work did not recover")
}

func TestQueuedDigestKeepsFailedCheckpoint(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example", "Recoverable example")
	closeTodo(t, s, tasks[0].ID)
	st := &memStore{}
	st.FailPuts(errors.New("synthetic checkpoint failure"))
	oldStore := s.storeAccessor()
	s.setStore(func() Store { return st })
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.relays.QueueCount("conv1") != 1, "failed checkpoint sent or lost work")
	s.setStore(oldStore)
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 1 || strings.Contains(f.notices()[0], "Accepted example"), "checkpoint recovery failed")
}

func TestQueuedDigestKeepsFollowingOwnerMessage(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example")
	closeTodo(t, s, tasks[0].ID)
	s.queueRelay("conv1", relay.Message{From: "owner", Tool: relay.AskAnswerTool, Text: "Keep this answer", At: time.Now(), Owner: true})
	drainQueuedDigest(t, s, f)
	waitFor(t, "following owner message", func() bool { return len(f.notices()) == 1 })
	// The owner answer can rank ahead of the digest; drain its next idle turn too.
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 0, "obsolete digest remains after next idle turn")
	failSupervisionIf(t, !strings.Contains(f.notices()[0], "Keep this answer") || strings.Contains(f.notices()[0], "Accepted example"), "following message: %q", f.notices())
}

func TestQueuedDigestPersistsAcrossServiceRestart(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, newMigratedDatabase(t, db.AllSets), db.AllSets)
	requireSupervisionOK(t, err)
	defer database.Close()
	s, f := newQuietServiceOn(t, database)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	busy := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	f.setSessions("server", busy)
	task, err := s.createTodo(ctx, "Persisted example", "Verify restart", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, task.ID, "conv1", []string{"Verified"}, 0)
	signals := []supervisequeue.Signal{{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", Detail: "Capacity unavailable"}, {Todo: task.ID, Kind: supervisequeue.SigUnjudged, Key: "review", Detail: "Needs review"}}
	keepPending(s, signals...)
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", signals, "", time.Now(), time.Time{}), "not queued")
	done := true
	_, readErr := database.UpdateTodo(ctx, task.ID, nil, nil, &done, time.Now())
	requireSupervisionOK(t, readErr)
	again, hub := newQuietServiceOn(t, database)
	again.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	drainQueuedDigest(t, again, hub)
	failSupervisionIf(t, len(hub.notices()) != 0 || again.relays.QueueCount("conv1") != 0, "persisted accepted task sent or retained")
	var saved savedRelay
	_, writeErr := database.Setting(ctx, relayStateKey, &saved)
	requireSupervisionOK(t, writeErr)
	failSupervisionIf(t, len(saved.Queue["conv1"]) != 0, "obsolete queue still on disk")
}

func TestQueuedDigestUncertainDeliveryKeepsIdentity(t *testing.T) {
	for _, landed := range []bool{false, true} {
		t.Run(fmt.Sprint(landed), func(t *testing.T) {
			s, f, tasks := queuedDigestFixture(t, "Accepted example", "Actionable example")
			editRelay(t, s, func(rs *savedRelay) {
				msg := rs.Queue["conv1"][0]
				msg.TriedAt = time.Now().Add(-time.Second)
				msg.Looks = relay.LookLimit - 1
				rs.Queue["conv1"][0] = msg
			})
			msg := queuedRelays(s, "conv1")[0]
			if landed {
				f.setItems(append(f.items, proto.Item{Role: "user", Kind: proto.KindText, Text: msg.Text, TS: time.Now()})...)
			}
			closeTodo(t, s, tasks[0].ID)
			drainQueuedDigest(t, s, f)
			failSupervisionIf(t, len(f.notices()) != 0, "uncertain send repeated under a new identity")
			if landed {
				failSupervisionIf(t, s.relays.QueueCount("conv1") != 0, "confirmed old delivery remains queued")
			} else {
				rs := relayNow(t, s)
				q := rs.Queue["conv1"]
				failSupervisionIf(t, len(q) != 1 || q[0].Looks != relay.LookLimit || q[0].LookAfter.IsZero(), "want an uncertain payload after the final check, got %+v", q)
				got := q[0]
				got.Looks, got.LookAfter = msg.Looks, msg.LookAfter
				failSupervisionIf(t, got != msg, "uncertain payload changed")
			}
		})
	}
}

func TestQueuedDigestDoesNotRememberDrainedSignals(t *testing.T) {
	s, f, _ := queuedDigestFixture(t, "Reviewed example")
	markSending(t, s, "conv1")
	failSupervisionIf(t, len(s.queuedDigestSignals("conv1")) != 0, "signals on their way could go into a later digest too")
	unmarkSending(s, "conv1")
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(s.queuedDigestSignals("conv1")) != 0, "already delivered signals could be merged into a later digest")
}

func TestLegacyQueuedDigestDoesNotHoldRelayWhileWaitingForSupervise(t *testing.T) {
	s, _ := newQuietService(t)
	legacy := supervisequeue.Signal{Todo: "legacy-todo", Kind: supervisequeue.SigIdle, Key: "legacy-idle", Detail: "legacy text"}
	s.supervise.mu.Lock()
	s.supervise.queued = map[string][]supervisequeue.Signal{"conv1": {legacy}}
	s.supervise.mu.Unlock()
	editRelay(t, s, func(rs *savedRelay) {
		rs.Queue = (map[string][]relay.Message{"conv1": {{Tool: relay.SuperviseTool, Text: "legacy digest"}}})
	})

	// The legacy fallback may wait for the supervision book, but it must not hold the relay lock meanwhile: a signal
	// holding that book needs the relay lock for its durable outbox write, so the reverse order deadlocks both paths.
	s.supervise.mu.Lock()
	result := make(chan []supervisequeue.Signal, 1)
	go func() { result <- s.queuedDigestSignals("conv1") }()
	waitForSuperviseMutex(t, "queuedDigestSignals", &s.supervise.mu)
	relayAvailable := make(chan struct{})
	go func() {
		close(relayAvailable)
	}()
	available := false
	select {
	case <-relayAvailable:
		available = true
	case <-time.After(500 * time.Millisecond):
	}
	s.supervise.mu.Unlock()
	if !available {
		<-relayAvailable // let the deadlocked fixture unwind before failing the test
		<-result
		t.Fatal("legacy queued digest holds relays.mu while waiting for supervise.mu")
	}
	merged := <-result
	failSupervisionIf(t, len(merged) != 1 || merged[0].Key != legacy.Key, "legacy queued signals = %+v, want %q", merged, legacy.Key)
}

func TestQueuedDigestRefreshKeepsPersistedDeliveryID(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example", "Actionable example")
	rs := relayNow(t, s)
	original := rs.Queue["conv1"][0]
	closeTodo(t, s, tasks[0].ID)
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = errors.New("synthetic definite refusal")
	f.mu.Unlock()
	drainQueuedDigest(t, s, f)
	rs = relayNow(t, s)
	raw, err := json.Marshal(rs)
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, json.Unmarshal(raw, &rs))
	refreshed := rs.Queue["conv1"][0]
	failSupervisionIf(t, refreshed.Text == original.Text || relay.MessageID("conv1", refreshed) != relay.MessageID("conv1", original), "refresh changed the persisted once-only delivery identity")
	deliveryIDs := triesOf(f, tries)
	failSupervisionIf(t, len(deliveryIDs) != 1 || deliveryIDs[0] != relay.MessageID("conv1", original), "delivery ids: %q", deliveryIDs)
}

// Two tasks go to another supervisor, who was told of the first one there already and has nothing waiting any more. What
// goes there now is the second one alone, and the old message leaves; one that was tried leaves once all of it was told.
func TestQueuedDigestMovesPastWhatADrainedTargetHas(t *testing.T) {
	for _, tried := range []bool{false, true} {
		t.Run(map[bool]string{false: "half of it", true: "all of a message that was tried"}[tried], func(t *testing.T) {
			s, f, tasks := queuedDigestFixture(t, "First example", "Second example")
			ctx := t.Context()
			head := queuedRelays(s, "conv1")[0]
			if tried {
				editRelay(t, s, func(rs *savedRelay) { rs.Queue["conv1"][0].TriedAt = time.Now().UTC() })
				head = queuedRelays(s, "conv1")[0]
			}
			all, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](head.Signals)
			told := slices.DeleteFunc(slices.Clone(all), func(g supervisequeue.Signal) bool { return !tried && g.Todo != tasks[0].ID })
			side := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			f.mu.Lock()
			f.known["conv2"] = true
			f.mu.Unlock()
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}, side)
			s.queueRelay("conv2", relay.Message{From: relay.SuperviseTool, Tool: relay.SuperviseTool, Text: "told there", At: time.Now().UTC(), Signals: supervisequeue.EncodeSignals(told)})
			for _, task := range tasks {
				_, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool { v.Supervisor = "conv2"; return true })
				requireSupervisionOK(t, err)
			}
			drainRelayTest(t, s, side)
			failSupervisionIf(t, s.relays.QueueCount("conv2") != 0 || f.sentTo("conv2") != 1, "%d wait and %d were sent, want 0 and 1", s.relays.QueueCount("conv2"), f.sentTo("conv2"))
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
				proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})

			_, stale, keep := s.recheckQueuedDigest(ctx, "conv1", head)
			failSupervisionIf(t, !stale || keep || s.relays.QueueCount("conv1") != 0, "stale %v, kept %v, %d wait: the message is looked at again for ever", stale, keep, s.relays.QueueCount("conv1"))
			var moved []string
			for _, msg := range queuedRelays(s, "conv2") {
				signals, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
				for _, g := range signals {
					moved = append(moved, g.Todo)
				}
			}
			want := []string{tasks[1].ID, tasks[1].ID}
			if tried {
				want = nil
			}
			failSupervisionIf(t, !slices.Equal(moved, want), "signals of %q went to the other supervisor, want %q", moved, want)
		})
	}
}
