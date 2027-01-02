//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Every signal has one custody class (#22427): work handed back and decisions go at once, notices wait.
func TestSupervisionSignalCustodyClasses(t *testing.T) {
	of := func(kinds ...string) (out []supervisequeue.Signal) {
		for _, k := range kinds {
			out = append(out, supervisequeue.Signal{Kind: k})
		}
		return out
	}
	for want, signals := range map[custody.Class][]supervisequeue.Signal{
		custody.ClassReturn(): append(of(supervisequeue.SigReview, supervisequeue.SigIdle, supervisequeue.SigUnjudged, supervisequeue.SigAllStopped, supervisequeue.SigTimedOut, supervisequeue.SigInterrupted, supervisequeue.SigFailed,
			supervisequeue.SigStarted, supervisequeue.SigOrphaned, supervisequeue.SigRecovered, supervisequeue.SigAgentSendReplies, supervisequeue.SigHandoffResult, supervisequeue.SigPRMerged, supervisequeue.SigParentCloseout, supervisequeue.SigCoveredByDone, supervisequeue.SigPREvent),
			supervisequeue.Signal{Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportDone}, supervisequeue.Signal{Kind: supervisequeue.SigIdle, Handoff: true}, supervisequeue.Signal{Kind: supervisequeue.SigCoveredByDone, CoveredByDone: &db.CoveredByDoneSignal{Outcome: "done"}},
			supervisequeue.Signal{Kind: supervisequeue.SigInbox, Report: supervisequeue.InboxForwardFailure, Inbox: &prompts.SuperviseInbox{}}),
		custody.ClassDecision(): append(of(supervisequeue.SigNeedsYou, supervisequeue.SigAsk, supervisequeue.SigEscalated, supervisequeue.SigDecide, supervisequeue.SigDecisionReply, supervisequeue.SigParkDecided,
			supervisequeue.SigOwnerCannot, supervisequeue.SigRecheck, supervisequeue.SigUndecidable, supervisequeue.SigParkedDue, supervisequeue.SigStuck, supervisequeue.SigTodoReady, supervisequeue.SigPRConflict, supervisequeue.SigEstimateDue,
			supervisequeue.SigBlockersUnblocked, supervisequeue.SigMergeTrainTurn, supervisequeue.SigWriteConflict, bgjob.Alert, bgjob.Escalated, bgjob.Completed), supervisequeue.Signal{Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion},
			supervisequeue.Signal{Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportBlocked}, supervisequeue.Signal{Kind: supervisequeue.SigStalled, Report: supervisequeue.UpReportBlocked},
			supervisequeue.Signal{Kind: supervisequeue.SigCheck, Report: supervisequeue.CheckDecidedReport}),
		custody.ClassNotice(): append(of(supervisequeue.SigStalled, supervisequeue.SigNoProgress, supervisequeue.SigLoopNoop, supervisequeue.SigDraftPR, supervisequeue.SigParkedSummary, supervisequeue.SigInbox),
			supervisequeue.Signal{Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportProgress}, supervisequeue.Signal{Kind: supervisequeue.SigUnjudged, JudgeDown: true},
			supervisequeue.Signal{Kind: supervisequeue.SigCheck, Report: checkNoProgressReport}, supervisequeue.Signal{Kind: supervisequeue.SigCoveredByDone, CoveredByDone: &db.CoveredByDoneSignal{HealthReason: "long_park"}}),
	} {
		for _, g := range signals {
			if relay.SignalClass(g) != want || relay.SignalClass(g).AtOnce() == (want == custody.ClassNotice()) {
				t.Errorf("%s/%s: not its class (immediate %v)", g.Kind, g.Report, relay.SignalClass(g).AtOnce())
			}
		}
	}
}

// #22427: the cooldown a routine notice started holds no done report or stop after it; they take the notice along.
func TestReturnedCustodyBypassesTheRoutineCooldown(t *testing.T) {
	told := time.Date(2026, 12, 3, 22, 49, 55, 0, time.UTC)
	now := told.Add(time.Minute)
	for _, returned := range []supervisequeue.Signal{
		{Todo: "todo_done", Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportDone, Key: "done-1", At: now},
		{Todo: "todo_done", Kind: supervisequeue.SigReview, Key: "review-1", At: now},
		{Todo: "todo_done", Kind: supervisequeue.SigIdle, Key: "idle-1", At: now},
	} {
		s := withKnowledge(&Service{})
		s.supervise.init()
		s.toldRecipient("lead", told)
		held := supervisequeue.Signal{Todo: "todo_other", Kind: supervisequeue.SigNoProgress, Key: "np-1", At: told.Add(30 * time.Second)}
		if order := s.gateDigestBatchesForPolicy(t.Context(), []string{"lead"}, map[string][]supervisequeue.Signal{"lead": {held}}, now, (supervisionDigestPolicy{}), 10*time.Minute); len(order) != 0 {
			t.Fatalf("a notice inside the cooldown was not held: %v", order)
		}
		groups := map[string][]supervisequeue.Signal{"lead": {returned}}
		order := s.gateDigestBatchesForPolicy(t.Context(), []string{"lead"}, groups, now, supervisionDigestPolicy{}, 10*time.Minute)
		if !slices.Equal(order, []string{"lead"}) || len(groups["lead"]) != 2 || len(s.supervise.pending) != 0 {
			t.Fatalf("%s/%s was held by the routine cooldown: order=%v groups=%v pending=%v", returned.Kind, returned.Report, order, groups["lead"], s.supervise.pending)
		}
	}
}

func TestStartedSignalBypassesRoutineCooldownAfterFailedStart(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 22, 46, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.supervise.init()
	// Simulate an immediate supervisequeue.SigFailed delivered 34s earlier, setting told[recipient].
	s.toldRecipient("main", now.Add(-34*time.Second))
	groups := map[string][]supervisequeue.Signal{
		"main": {{Todo: "todo_retry", Kind: supervisequeue.SigStarted, Key: "started-1", At: now}},
	}
	order := s.gateDigestBatchesForPolicy(t.Context(), []string{"main"}, groups, now, supervisionDigestPolicy{}, 10*time.Minute)
	if !slices.Equal(order, []string{"main"}) || len(groups["main"]) != 1 || len(s.supervise.pending) != 0 {
		t.Fatalf("supervisequeue.SigStarted was held by 10m routine cooldown: order=%v groups=%v pending=%v", order, groups, s.supervise.pending)
	}
}

func TestDigestWaitWithBatchDefaultMatchesLegacy(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	p := shortSuperviseTimings
	cases := [][]supervisequeue.Signal{
		nil,
		{{Kind: supervisequeue.SigReview, At: now}},
		{{Kind: supervisequeue.SigNeedsYou, At: now.Add(-time.Minute)}},
		{{Kind: supervisequeue.SigFailed, At: now}, {Kind: supervisequeue.SigStalled, At: now.Add(-time.Second)}},
	}
	for _, last := range []time.Time{{}, now.Add(-time.Hour), now} {
		for _, pending := range cases {
			want, wantOK := digestWait(now, last, pending, p)
			got, gotOK := digestWaitWithBatch(now, last, pending, p, 0)
			if got != want || gotOK != wantOK {
				t.Errorf("last=%v pending=%v: got (%v, %v), legacy (%v, %v)", last, pending, got, gotOK, want, wantOK)
			}
		}
	}
}

func TestSupervisionBatchAnchorsFirstRoutineSignal(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.supervise.init()
	first := supervisequeue.Signal{Todo: "first", Kind: supervisequeue.SigStalled, Key: "one", At: now.Add(-2 * time.Minute)}
	second := supervisequeue.Signal{Todo: "second", Kind: supervisequeue.SigNoProgress, Key: "two", At: now.Add(-time.Minute)}
	groups := map[string][]supervisequeue.Signal{"recipient": {first, second}}
	if order := s.gateDigestBatchesForPolicy(t.Context(), []string{"recipient"}, groups, now, supervisequeue.NewDigestPolicy(false, 45*time.Minute, 0, 0), 0); len(order) != 0 {
		t.Fatalf("routine batch released early: %v", order)
	}
	want := first.At.Add(45 * time.Minute)
	if got := s.supervise.batch["recipient"]; !got.Equal(want) {
		t.Fatalf("deadline = %v, want first signal anchor %v", got, want)
	}
	if len(s.supervise.pending) != 2 {
		t.Fatalf("held %d signals, want 2", len(s.supervise.pending))
	}
	for _, g := range s.supervise.pending {
		if g.BatchTo != "recipient" || !g.BatchUntil.Equal(want) {
			t.Errorf("held signal lost its recipient deadline: %+v", g)
		}
	}
}

func TestSupervisionBatchRecipientsHaveIndependentDeadlines(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.supervise.init()
	s.supervise.batch["due"] = now.Add(-time.Second)
	s.supervise.batch["later"] = now.Add(time.Hour)
	groups := map[string][]supervisequeue.Signal{
		"due":   {{Todo: "due-task", Kind: supervisequeue.SigStalled, Key: "due", At: now.Add(-time.Hour)}},
		"later": {{Todo: "later-task", Kind: supervisequeue.SigStalled, Key: "later", At: now.Add(-time.Hour)}},
	}
	order := s.gateDigestBatchesForPolicy(t.Context(), []string{"due", "later"}, groups, now, supervisequeue.NewDigestPolicy(false, time.Hour, 0, 0), 0)
	failSupervisionIf(t, !slices.Equal(order, []string{"due"}), "released recipients = %v, want only due", order)
	if len(groups["due"]) != 1 || len(s.supervise.pending) != 1 {
		t.Fatalf("wrong release/hold: groups=%v pending=%v", groups, s.supervise.pending)
	}
	held := s.supervise.pending["later-task|"+supervisequeue.SigStalled]
	failSupervisionIf(t, held.BatchTo != "later" || !held.BatchUntil.Equal(now.Add(time.Hour)), "the other recipient's deadline changed: %+v", held)
}

func TestSupervisionBatchImmediateReleasesWholeRecipientDigest(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	shortSupervise(t, s)
	setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(60) })
	routine := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigStalled, Key: "routine-batch", Detail: "routine detail", Minutes: 50}
	s.queueSignal(routine)
	waitFor(t, "the routine signal to be held", func() bool {
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		return !s.supervise.pending[routine.ID()].BatchUntil.IsZero()
	})
	requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 0, "routine signal was not batched: %d sends")
	s.queueSignal(supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigFailed, Key: "immediate-failed", Detail: "start failed"})
	waitFor(t, "the mixed immediate digest", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
	send := lastSendTo(f, "conv1")
	text, _ := send["text"].(string)
	for _, want := range []string{"signal=" + supervisequeue.SigStalled, "signal=" + supervisequeue.SigFailed, "routine detail", "start failed"} {
		if !strings.Contains(text, want) {
			t.Errorf("mixed digest lacks %q:\n%s", want, text)
		}
	}
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	if len(s.supervise.pending) != 0 || !s.supervise.batch["conv1"].IsZero() {
		t.Fatalf("released recipient still has batch state: pending=%v batch=%v", s.supervise.pending, s.supervise.batch)
	}
}

func TestSupervisionBatchImmediateRescreensReleasedIdleWake(t *testing.T) {
	for _, tc := range []struct {
		name     string
		next     time.Duration
		stop     bool
		needsYou bool
		wantIdle bool
	}{
		{name: "future wakeup suppresses idle"},
		{name: "future wakeup suppresses idle beside needs you", needsYou: true},
		{name: "expired wakeup still sends idle", next: -time.Minute, wantIdle: true},
		{name: "stop true still sends idle", stop: true, wantIdle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			superviseTimed(t, s, heldSuperviseTimings())
			sid := todo.Agents[0].SessionID
			now := time.Now()
			sess := proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
				State: proto.StateUnread, LastText: "synthetic turn complete", UpdatedAt: now.Add(-time.Minute)}
			f.setSessions("box", sess)
			idle := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-wake", Detail: "synthetic idle", At: now.Add(-time.Minute)}
			s.queueSignal(idle)
			waitFor(t, "the idle signal to be pending", func() bool {
				s.supervise.mu.Lock()
				defer s.supervise.mu.Unlock()
				_, ok := s.supervise.pending[idle.ID()]
				return ok
			})
			requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 0, "idle signal went out while gathering: %d sends")

			// The wake is scheduled after the idle was gathered, before the digest that carries it goes.
			sess.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
			if tc.next != 0 {
				sess.Loop.NextAt = now.Add(tc.next)
			}
			if tc.stop {
				meta := transcript.Meta{Loop: sess.Loop}
				transcript.ParseLine(1, []byte(`{"type":"assistant","timestamp":"2026-11-22T10:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"wake-stop","name":"ScheduleWakeup","input":{"stop":true}}]}}`), &meta)
				sess.Loop = meta.Loop
			}
			immediate := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion,
				Key: "question", Detail: "synthetic question", At: now}
			if tc.needsYou {
				sess.State = proto.StateNeedsYou
				sess.PendingInteractions = 1
				immediate.Kind, immediate.Report = supervisequeue.SigNeedsYou, ""
				immediate.Key, immediate.Detail = "needs-you", "synthetic answer needed"
			}
			f.setSessions("box", sess)
			s.queueSignal(immediate)
			rearmDigest(s)
			waitFor(t, "the immediate digest", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
			text, _ := lastSendTo(f, "conv1")["text"].(string)
			if !strings.Contains(text, "signal="+immediate.Kind) && !strings.Contains(text, "+"+immediate.Kind) { // a report joins its turn's stop (joinTurnReports)
				t.Fatalf("immediate signal was not delivered: %s", text)
			}
			if got := strings.Contains(text, "signal="+supervisequeue.SigIdle); got != tc.wantIdle {
				t.Fatalf("idle delivered = %v, want %v: %s", got, tc.wantIdle, text)
			}
			if !tc.wantIdle {
				s.supervise.digestMu.Lock() // a digest rescreening the released idle holds it out of pending until it ends
				s.supervise.mu.Lock()
				deferred, ok := s.supervise.pending[idle.ID()]
				s.supervise.mu.Unlock()
				s.supervise.digestMu.Unlock()
				failSupervisionIf(t, !ok || deferred.BatchTo != "" || !deferred.BatchUntil.IsZero(), "deferred idle retained its released batch: pending=%v signal=%+v", ok, deferred)
			}
		})
	}
	t.Run("queued drain rechecks future wake", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		shortSupervise(t, s)
		sid := todo.Agents[0].SessionID
		now := time.Now()
		f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
			State: proto.StateUnread, LastText: "synthetic turn complete", UpdatedAt: now.Add(-time.Minute),
			Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}})
		idle := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-wake", Detail: "synthetic idle", At: now.Add(-time.Minute)}
		msg := relay.Message{From: relay.SuperviseTool, Tool: relay.SuperviseTool, Text: "synthetic supervision", Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{idle}), At: now}
		if n, err := s.queueRelayDurable("conv1", msg); err != nil || n != 1 {
			t.Fatalf("queue synthetic supervision: n=%d err=%v", n, err)
		}
		rs := relayNow(t, s)
		queued := rs.Queue["conv1"][0]
		s.supervise.mu.Lock()
		s.supervise.init()
		s.supervise.mu.Unlock()

		_, stale, keep := s.recheckQueuedDigest(context.Background(), "conv1", queued)
		failSupervisionIf(t, keep || !stale, "future-wakeup idle remained in the drained digest: stale=%v keep=%v", stale, keep)
		s.supervise.mu.Lock()
		_, deferred := s.supervise.pending[idle.ID()]
		s.supervise.mu.Unlock()
		failSupervisionIf(t, !deferred, "the queued future-wakeup idle was not restored for rescreening")
	})
}

func TestSupervisionBatchRealRecipientsDoNotHoldEachOther(t *testing.T) {
	supervisedBubble(t, func(t *testing.T, s *Service, f *fakeHub, todo todobook.Todo) { // the background recipient's own deadline passes on the bubble's clock
		s.noBackground = false // as newBackgroundService
		f.mu.Lock()
		f.made = 100
		f.mu.Unlock()
		shortSupervise(t, s)
		bg := withBackgroundBG1(t, s, f)
		setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(1) })
		now := time.Now()
		wakeRound(s,
			supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigStalled, Key: "main-due", To: "conv1", At: now.Add(-2 * time.Minute), Minutes: 50},
			supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigUnjudged, JudgeDown: true, Key: "background-later", Detail: "the judge is down", To: bg, At: now.Add(-58 * time.Second)},
		)
		requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 1, "due main recipient got %d messages, want 1")
		requireSupervisionEqual(t, len(assistantSendsTo(f, bg)), 0, "the other recipient's deadline was released early: %d messages")
		waitFor(t, "the background recipient's own deadline", func() bool { return len(assistantSendsTo(f, bg)) == 1 })
		requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 1, "the background batch woke the main recipient again: %d messages")
	})
}

func TestSupervisionBatchDueDigestsUseExistingBusyQueue(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	shortSupervise(t, s)
	bg := withBackgroundBG1(t, s, f)
	setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(1) })
	listRound(f, bg, proto.StatusWorking, false)
	wakeRound(s, supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigStalled, Key: "batch-one", To: bg, At: time.Now().Add(-2 * time.Minute), Minutes: 50})
	wakeRound(s, supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigUnjudged, JudgeDown: true, Key: "batch-two", Detail: "the judge is down", To: bg, At: time.Now().Add(-2 * time.Minute)})
	if n := s.relays.QueueCount(bg); n != 1 || len(assistantSendsTo(f, bg)) != 0 {
		t.Fatalf("two due batches made %d queued messages and %d sends; want one queued, no sends", n, len(assistantSendsTo(f, bg)))
	}
	s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
	waitFor(t, "the one merged supervision round", func() bool { return len(assistantSendsTo(f, bg)) == 1 })
	settleService(t, s)
	send := lastSendTo(f, bg)
	text, _ := send["text"].(string)
	for _, want := range []string{"signal=" + supervisequeue.SigStalled, "signal=" + supervisequeue.SigUnjudged} {
		if !strings.Contains(text, want) {
			t.Errorf("merged queued digest lacks %q:\n%s", want, text)
		}
	}
	requireSupervisionEqual(t, len(assistantSendsTo(f, bg)), 1, "busy recipient received %d wakeups, want exactly 1")
}

func TestSupervisionBatchIntervalValidation(t *testing.T) {
	for _, test := range []struct {
		minutes int
		want    time.Duration
	}{{0, 0}, {45, 45 * time.Minute}, {1440, 1440 * time.Minute}, {-1, 0}, {1441, 0}} {
		v := Settings{SupervisionBatchMinutes: &test.minutes}
		if got := time.Duration(supervisionBatchMinutesOf(v)) * time.Minute; got != test.want {
			t.Errorf("%d minutes: got %v, want %v", test.minutes, got, test.want)
		}
	}
	requireSupervisionEqual(t, supervisionBatchMinutesOf(Settings{}), 0, "unset default = %d, want 0")
}
