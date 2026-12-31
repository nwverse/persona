//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// backlogFixture is a busy supervisor and n tasks it supervises, the first raised first.
func backlogFixture(t *testing.T, n int) (*Service, *fakeHub, []Todo) {
	t.Helper()
	return backlogFixtureOn(t, nil, n)
}

func backlogFixtureOn(t *testing.T, st Store, n int) (*Service, *fakeHub, []Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	tasks := make([]Todo, n)
	for i := range tasks {
		task, err := s.createTodo(t.Context(), fmt.Sprintf("Backlog example %03d.", i), "Check the example", "conv1", "")
		requireSupervisionOK(t, err)
		requireSupervisionOK(t, s.superviseTodo(t.Context(), task.ID, "conv1", []string{"Verified"}, 0))
		tasks[i] = task
	}
	return s, f, tasks
}

// deliverBacklog hands signals to the supervisor as one gather does.
func deliverBacklog(t *testing.T, s *Service, signals ...supervisequeue.Signal) {
	t.Helper()
	keepPending(s, signals...)
	failSupervisionIf(t, !s.deliverDigest(t.Context(), s.settings(t.Context()), "conv1", signals, "", time.Now(), time.Time{}), "the digest was not taken")
}

func toldTasks(tasks []Todo, notice string) (told []int) {
	for i, task := range tasks {
		if strings.Contains(notice, task.ID) {
			told = append(told, i)
		}
	}
	return told
}

func span(from, to int) (list []int) {
	for i := from; i < to; i++ {
		list = append(list, i)
	}
	return list
}

func TestBacklogOfOneRoundWaitsAsOneRound(t *testing.T) {
	s, f, tasks := backlogFixture(t, 20)
	at := time.Now().UTC().Add(-time.Hour)
	for pass := range 5 { // 100 signals for 20 tasks, over five gathers while one round runs
		var signals []supervisequeue.Signal
		for i, task := range tasks {
			raised := at.Add(time.Duration(pass*len(tasks)+i) * time.Second)
			g := supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportProgress, Key: raised.Format(time.RFC3339Nano), At: raised, Detail: fmt.Sprintf("Step %d of task %d", pass, i)}
			switch pass {
			case 1:
				g.Kind, g.Report, g.Detail = supervisequeue.SigInterrupted, "", "Capacity unavailable"
			case 2:
				g.Report, g.Detail = supervisequeue.UpReportQuestion, fmt.Sprintf("First question of task %d", i)
			case 3:
				g.Report, g.Detail = supervisequeue.UpReportQuestion, fmt.Sprintf("Second question of task %d", i)
			}
			signals = append(signals, g)
		}
		deliverBacklog(t, s, signals...)
	}
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 1, "%d rounds wait, want 1", s.relays.QueueCount("conv1"))
	drainQueuedDigest(t, s, f)
	notices := f.noticesTo("conv1")
	failSupervisionIf(t, len(notices) != 1 || s.relays.QueueCount("conv1") != 0, "%d rounds went out and %d wait, want 1 and 0", len(notices), s.relays.QueueCount("conv1"))
	failSupervisionIf(t, strings.Count(notices[0], "Backlog example") != len(tasks), "the round lists %d tasks, want %d", strings.Count(notices[0], "Backlog example"), len(tasks))
	for i := range tasks {
		for _, question := range []string{"First", "Second"} {
			failSupervisionIf(t, !strings.Contains(notices[0], fmt.Sprintf("%s question of task %d\n", question, i)), "the %s question of task %d is lost", question, i)
		}
	}
}

func TestLargeBacklogGoesOutInBoundedRounds(t *testing.T) {
	const n = 2*supervisequeue.RoundTasks + 5
	s, f, tasks := backlogFixture(t, n)
	at := time.Now().UTC().Add(-time.Hour)
	var signals []supervisequeue.Signal
	for i, task := range slices.Backward(tasks) { // the newest first, so that the order is not the list's
		raised := at.Add(time.Duration(i) * time.Second)
		signals = append(signals, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: raised, Detail: "Capacity unavailable"},
			supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigUnjudged, Key: "unjudged", At: raised.Add(time.Minute), Detail: "Needs review"})
	}
	deliverBacklog(t, s, signals...)
	want := [][]int{span(0, supervisequeue.RoundTasks), span(supervisequeue.RoundTasks, 2*supervisequeue.RoundTasks), span(2*supervisequeue.RoundTasks, n)}
	for round, tasksOf := range want {
		drainQueuedDigest(t, s, f)
		notices := f.noticesTo("conv1")
		failSupervisionIf(t, len(notices) != round+1, "%d rounds went out, want %d", len(notices), round+1)
		got := toldTasks(tasks, notices[round])
		failSupervisionIf(t, !slices.Equal(got, tasksOf), "round %d tells %v, want %v", round, got, tasksOf)
		failSupervisionIf(t, strings.Count(notices[round], "signal="+supervisequeue.SigUnjudged) != len(tasksOf), "round %d split a task's signals", round)
		waiting := min(1, len(want)-1-round)
		failSupervisionIf(t, s.relays.QueueCount("conv1") != waiting, "%d rounds wait after round %d, want %d", s.relays.QueueCount("conv1"), round, waiting)
	}
}

// What is raised meanwhile joins the rest that waits, and a task done meanwhile leaves it.
func TestRestOfABacklogFollowsItsTasks(t *testing.T) {
	const n = supervisequeue.RoundTasks + 2
	s, f, tasks := backlogFixture(t, n+1)
	at := time.Now().UTC().Add(-time.Hour)
	interrupted := func(i int) supervisequeue.Signal {
		return supervisequeue.Signal{Todo: tasks[i].ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: at.Add(time.Duration(i) * time.Second), Detail: "Capacity unavailable"}
	}
	var signals []supervisequeue.Signal
	for i := range n {
		signals = append(signals, interrupted(i))
	}
	deliverBacklog(t, s, signals...)
	drainQueuedDigest(t, s, f)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	closeTodo(t, s, tasks[n-1].ID)
	deliverBacklog(t, s, interrupted(n))
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 1, "%d rounds wait, want 1", s.relays.QueueCount("conv1"))
	drainQueuedDigest(t, s, f)
	notices := f.noticesTo("conv1")
	failSupervisionIf(t, len(notices) != 2, "%d rounds went out, want 2", len(notices))
	got := toldTasks(tasks, notices[1])
	failSupervisionIf(t, !slices.Equal(got, []int{n - 2, n}), "the second round tells %v, want %v", got, []int{n - 2, n})
}

// A send nobody confirmed is tried again as it was, whatever the bound is: its receiver may have all of it.
func TestUncertainLargeRoundIsNotSplit(t *testing.T) {
	const n = supervisequeue.RoundTasks + 3
	s, f, tasks := backlogFixture(t, n)
	var signals []supervisequeue.Signal
	for _, task := range tasks {
		signals = append(signals, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", Detail: "Capacity unavailable"})
	}
	deliverBacklog(t, s, signals...)
	editRelay(t, s, func(rs *savedRelay) {
		rs.Queue["conv1"][0].TriedAt = time.Now().Add(-time.Second)
		rs.Queue["conv1"][0].Looks = relay.LookLimit - 1
	})
	before := queuedRelays(s, "conv1")[0]
	tries := relayTries(f, "conv1")
	drainQueuedDigest(t, s, f)
	notices := f.noticesTo("conv1")
	failSupervisionIf(t, len(notices) != 1 || !slices.Equal(toldTasks(tasks, notices[0]), span(0, n)), "the retry tells %q", notices)
	failSupervisionIf(t, !slices.Equal(triesOf(f, tries), []string{relay.MessageID("conv1", before)}), "the retry has another delivery id")
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 0, "%d rounds wait, want 0", s.relays.QueueCount("conv1"))
}

// An idle supervisor gets no more at once than one that was busy.
func TestLargeGatherToAnIdleSupervisorIsBounded(t *testing.T) {
	const n = supervisequeue.RoundTasks + 4
	s, f, tasks := backlogFixture(t, n)
	at := time.Now().UTC().Add(-time.Hour)
	var signals []supervisequeue.Signal
	for i, task := range tasks {
		signals = append(signals, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: at.Add(time.Duration(i) * time.Second), Detail: "Capacity unavailable"})
	}
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	deliverBacklog(t, s, signals...)
	waitFor(t, "the first round", func() bool { return len(f.noticesTo("conv1")) == 1 && !drainingNow(s, "conv1") })
	got := toldTasks(tasks, f.noticesTo("conv1")[0])
	failSupervisionIf(t, !slices.Equal(got, span(0, supervisequeue.RoundTasks)), "the first round tells %v", got)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
	waitFor(t, "the rest to queue behind the running round", func() bool { s.sendDigest(t.Context()); return s.relays.QueueCount("conv1") == 1 })
	drainQueuedDigest(t, s, f)
	got = toldTasks(tasks, f.noticesTo("conv1")[1])
	failSupervisionIf(t, !slices.Equal(got, span(supervisequeue.RoundTasks, n)), "the second round tells %v", got)
}

// A receiver that cannot open the rest of a long message gets less of it, never a cut one: what is cut would count as told.
func TestLongRoundIsSplitRatherThanCut(t *testing.T) {
	const n = supervisequeue.RoundTasks
	s, f, tasks := backlogFixture(t, n)
	at := time.Now().UTC().Add(-time.Hour)
	var signals []supervisequeue.Signal
	for i, task := range tasks {
		signals = append(signals, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: at.Add(time.Duration(i) * time.Second), Detail: strings.Repeat("Capacity unavailable. ", 60)})
	}
	deliverBacklog(t, s, signals...)
	var told []int
	for round := 1; len(told) < n; round++ {
		drainQueuedDigest(t, s, f)
		notices := f.noticesTo("conv1")
		failSupervisionIf(t, len(notices) != round, "%d rounds went out, want %d, after telling %v", len(notices), round, told)
		failSupervisionIf(t, strings.HasSuffix(strings.TrimSpace(notices[round-1]), "…"), "round %d is cut", round)
		told = append(told, toldTasks(tasks, notices[round-1])...)
	}
	failSupervisionIf(t, !slices.Equal(told, span(0, n)) || s.relays.QueueCount("conv1") != 0, "told %v, %d wait", told, s.relays.QueueCount("conv1"))
}

// The rest of a round is saved with it: a manager that stops right after the first one goes on with the second, once.
func TestRestOfABacklogOutlivesTheManager(t *testing.T) {
	const n = supervisequeue.RoundTasks + 3
	ctx := t.Context()
	database, err := db.Open(ctx, newMigratedDatabase(t, db.AllSets), db.AllSets)
	requireSupervisionOK(t, err)
	defer database.Close()
	s, f, tasks := backlogFixtureOn(t, database, n)
	var signals []supervisequeue.Signal
	at := time.Now().UTC().Add(-time.Hour)
	for i, task := range tasks {
		signals = append(signals, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: at.Add(time.Duration(i) * time.Second), Detail: "Capacity unavailable"})
	}
	deliverBacklog(t, s, signals...)
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, !slices.Equal(toldTasks(tasks, f.noticesTo("conv1")[0]), span(0, supervisequeue.RoundTasks)), "the first round is not the oldest tasks")

	again, hub := newQuietServiceOn(t, database)
	again.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	drainQueuedDigest(t, again, hub)
	drainQueuedDigest(t, again, hub)
	notices := hub.noticesTo("conv1")
	failSupervisionIf(t, len(notices) != 1 || !slices.Equal(toldTasks(tasks, notices[0]), span(supervisequeue.RoundTasks, n)), "after the restart: %q", notices)
	failSupervisionIf(t, again.relays.QueueCount("conv1") != 0, "%d rounds wait, want 0", again.relays.QueueCount("conv1"))
}

// A task in the rest that gets another supervisor is told there, and nowhere else.
func TestRestOfABacklogFollowsItsSupervisor(t *testing.T) {
	const n = supervisequeue.RoundTasks + 2
	s, f, tasks := backlogFixture(t, n)
	at := time.Now().UTC().Add(-time.Hour)
	var signals []supervisequeue.Signal
	for i, task := range tasks {
		signals = append(signals, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: at.Add(time.Duration(i) * time.Second), Detail: "Capacity unavailable"})
	}
	deliverBacklog(t, s, signals...)
	drainQueuedDigest(t, s, f)
	f.mu.Lock()
	f.known["conv2"] = true
	f.mu.Unlock()
	side := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	_, _, err := s.updateSupervision(t.Context(), tasks[n-1].ID, func(v *Supervision) bool { v.Supervisor = "conv2"; return true })
	requireSupervisionOK(t, err)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", idle, side)
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the second round", func() bool { return len(f.noticesTo("conv1")) == 2 && !drainingNow(s, "conv1") })
	s.drainRelays("server", []proto.Session{side})
	waitFor(t, "the moved task", func() bool { return len(f.noticesTo("conv2")) == 1 && !drainingNow(s, "conv2") })
	failSupervisionIf(t, !slices.Equal(toldTasks(tasks, f.noticesTo("conv1")[1]), []int{n - 2}), "the old supervisor was told %v", toldTasks(tasks, f.noticesTo("conv1")[1]))
	failSupervisionIf(t, !slices.Equal(toldTasks(tasks, f.noticesTo("conv2")[0]), []int{n - 1}), "the new supervisor was told %v", toldTasks(tasks, f.noticesTo("conv2")[0]))
}

// A message with a delivery of its own to account for keeps it; what is raised behind it still waits as one round.
func TestBacklogBehindATrackedDeliveryIsOneRound(t *testing.T) {
	s, _, tasks := backlogFixture(t, 4)
	tracked := supervisequeue.Signal{Todo: tasks[0].ID, Kind: supervisequeue.SigInterrupted, Key: "tracked", Detail: "Capacity unavailable", TaskResultID: "result-1"}
	s.queueRelay("conv1", digestRelayMsg([]supervisequeue.Signal{tracked}, time.Now()))
	before := queuedRelays(s, "conv1")[0]
	for _, task := range tasks[1:] {
		deliverBacklog(t, s, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: time.Now().UTC(), Detail: "Capacity unavailable"})
	}
	queued := queuedRelays(s, "conv1")
	failSupervisionIf(t, len(queued) != 2 || queued[0].Signals != before.Signals, "%d messages wait, want the tracked one and one round", len(queued))
	failSupervisionIf(t, !slices.Equal(toldTasks(tasks, queued[1].Text), []int{1, 2, 3}), "the round tells %v", toldTasks(tasks, queued[1].Text))
}

// A signal with a delivery of its own keeps the whole message from being split as it leaves the queue, so the gather
// that brings it is bounded before: the supervisor hears of every task, and the delivery is still accounted for once.
func TestBacklogWithATrackedSignalIsBounded(t *testing.T) {
	const n = 2*supervisequeue.RoundTasks + 5
	s, f, tasks := backlogFixtureOn(t, newCASTestStore(), n)
	at := time.Now().UTC().Add(-time.Hour)
	var signals []supervisequeue.Signal
	for i, task := range tasks {
		signals = append(signals, supervisequeue.Signal{Todo: task.ID, Kind: supervisequeue.SigInterrupted, Key: "cut-off", At: at.Add(time.Duration(i) * time.Second), Detail: strings.Repeat("Capacity unavailable. ", 20)})
	}
	key := todoruntime.NewKey(tasks[3].ID, "cut-off", todoruntime.PRStatusWake())
	box, ok := s.todoOutbox()
	failSupervisionIf(t, !ok, "no delivery outbox")
	_, _, err := box.Enqueue(t.Context(), key, "example wake")
	requireSupervisionOK(t, err)
	signals[3].Deliveries = []todoruntime.Key{key}
	deliverBacklog(t, s, signals...)
	setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
	var told []int
	for round := 1; len(told) < n && round <= n; round++ {
		waitFor(t, "a round to wait", func() bool { s.sendDigest(t.Context()); return s.relays.QueueCount("conv1") > 0 })
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
		drainQueuedDigest(t, s, f)
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
		notices := f.noticesTo("conv1")
		failSupervisionIf(t, len(notices) != round, "%d rounds went out, want %d, after telling %v", len(notices), round, told)
		failSupervisionIf(t, strings.HasSuffix(strings.TrimSpace(notices[round-1]), "…"), "round %d is cut", round)
		told = append(told, toldTasks(tasks, notices[round-1])...)
	}
	slices.Sort(told)
	failSupervisionIf(t, !slices.Equal(told, span(0, n)), "told %v", told)
	e, _, err := box.Lookup(t.Context(), key)
	failSupervisionIf(t, err != nil || e.State() != todoruntime.Acked(), "the delivery is not accounted for: %v", err)
}
