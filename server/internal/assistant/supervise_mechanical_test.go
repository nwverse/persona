//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func setMechanicalTodo(s *Service, todo todobook.Todo) {
	copy := todobook.CopyTodo(&todo)
	putTodoAt(s, todo.ID, copy)
}

func TestMechanicalSignalTable(t *testing.T) {
	putWake := func(s *Service, c *proto.Session, turnAt, wakeAt time.Time) {
		s.putWork(context.Background(), db.SessionWork{MachineID: c.MachineID, SessionID: c.SessionID, TurnAt: turnAt, WakeAt: &wakeAt,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, WakeAt: wakeAt}})
	}
	for _, tc := range []struct {
		name         string
		setup        func(*testing.T, *Service, *fakeHub, *todobook.Todo, *proto.Session, time.Time)
		wantDelivery string
	}{
		{name: "open upstream review stays for supervisor"},
		{name: "merged and passing advances delivery without acceptance", setup: func(_ *testing.T, _ *Service, f *fakeHub, todo *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, todo.PRURL, "MERGED", "passing", true, true, true, []any{})
		}, wantDelivery: stages.DeliveryMerged},
		{name: "merged delivery gate stays for supervisor", setup: func(_ *testing.T, _ *Service, f *fakeHub, todo *todobook.Todo, _ *proto.Session, _ time.Time) {
			todo.Delivery.State = stages.DeliveryMerged
			mechanicalPR(f, todo.PRURL, "MERGED", "passing", true, true, true, []any{})
		}},
		{name: "current future wake defers", setup: func(t *testing.T, s *Service, _ *fakeHub, _ *todobook.Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt, now.Add(time.Hour))
		}},
		{name: "native scheduled wake defers with triage wake disabled", setup: func(_ *testing.T, s *Service, f *fakeHub, todo *todobook.Todo, c *proto.Session, now time.Time) {
			todo.Delivery = nil
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
			f.setSessions("box", *c)
			s.work.mu.Lock()
			s.work.switches = &TriageSwitches{Enabled: true, Wake: false}
			s.work.mu.Unlock()
		}},
		{name: "expired wake does not defer", setup: func(t *testing.T, s *Service, _ *fakeHub, todo *todobook.Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt, now.Add(-time.Minute))
			todo.Delivery = nil
		}},
		{name: "stale wake does not defer", setup: func(t *testing.T, s *Service, _ *fakeHub, todo *todobook.Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt.Add(-time.Hour), now.Add(time.Hour))
			todo.Delivery = nil
		}},
		{name: "wake disabled does not defer", setup: func(t *testing.T, s *Service, _ *fakeHub, todo *todobook.Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt, now.Add(time.Hour))
			s.work.mu.Lock()
			s.work.switches = &TriageSwitches{Enabled: true, Wake: false}
			s.work.mu.Unlock()
			todo.Delivery = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, c, now := mechanicalFixture(t)
			if tc.setup != nil {
				tc.setup(t, s, f, &todo, &c, now)
			}
			setMechanicalTodo(s, todo)
			g := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Machine: c.MachineID, Session: c.SessionID, Key: "turn-1"}
			handled, retry := s.mechanicalSignal(context.Background(), g, now)
			got := todoNow(s, todo.ID)
			wantRetry := tc.name == "current future wake defers" || tc.name == "native scheduled wake defers with triage wake disabled"
			failSupervisionIf(t, handled || !retry.IsZero() && !wantRetry, "mechanical signal was handled or unexpectedly retried: handled=%v retry=%v todo=%+v", handled, retry, got)
			if got.Supervision.State != todo.Supervision.State || len(got.Supervision.Reviews) != len(todo.Supervision.Reviews) || got.DoneAt != nil {
				t.Fatalf("mechanical path fabricated a park or changed review state: before=%+v after=%+v", todo.Supervision, got)
			}
			failSupervisionIf(t, tc.wantDelivery != "" && (got.Delivery == nil || got.Delivery.State != tc.wantDelivery || got.DoneAt != nil || got.Supervision.State != ""), "delivery transition accepted/failed: %+v", got)
			failSupervisionIf(t, (tc.name == "current future wake defers" || tc.name == "native scheduled wake defers with triage wake disabled") && (retry.IsZero() || handled || got.Supervision.State != ""), "future wake not deferred: handled=%v retry=%v todo=%+v", handled, retry, got)
			if tc.wantDelivery == "" && tc.name != "current future wake defers" && tc.name != "native scheduled wake defers with triage wake disabled" && got.Supervision.State != "" {
				t.Fatalf("unexpected parking: %+v", got.Supervision)
			}
			if len(f.asked) != 0 {
				t.Fatalf("mechanical path called model %d times", len(f.asked))
			}
		})
	}
}

func TestMechanicalSignalFailsOpen(t *testing.T) {
	cases := []struct {
		name   string
		signal supervisequeue.Signal
		mutate func(*testing.T, *Service, *fakeHub, *todobook.Todo, *proto.Session, time.Time)
	}{
		{"review signal", supervisequeue.Signal{Kind: supervisequeue.SigReview}, nil}, {"failed signal", supervisequeue.Signal{Kind: supervisequeue.SigFailed}, nil},
		{"needs you", supervisequeue.Signal{Kind: supervisequeue.SigNeedsYou}, nil}, {"interrupted", supervisequeue.Signal{Kind: supervisequeue.SigInterrupted}, nil},
		{"all agents stopped needs judgment", supervisequeue.Signal{Kind: supervisequeue.SigAllStopped}, nil},
		{"owner ended parking with a decision", supervisequeue.Signal{Kind: supervisequeue.SigParkDecided}, nil},
		{"unjudged", supervisequeue.Signal{Kind: supervisequeue.SigUnjudged}, nil}, {"question report", supervisequeue.Signal{Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportQuestion}, nil},
		{"rework", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, _ *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			t.Supervision.State = todobook.ReviewRework
		}},
		{"pending review", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, _ *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			t.Supervision.State = todobook.ReviewPending
		}},
		{"owner wait", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, _ *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			t.Supervision.Waits = &todobook.OwnerWait{Reason: "choose"}
		}},
		{"durable same-turn user wait without interaction", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(t *testing.T, s *Service, _ *fakeHub, _ *todobook.Todo, c *proto.Session, now time.Time) {
			s.putWork(context.Background(), db.SessionWork{MachineID: c.MachineID, SessionID: c.SessionID, TurnAt: c.UpdatedAt,
				Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Wait: "answer needed"}})
		}},
		{"expired native wake does not defer", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, todo *todobook.Todo, c *proto.Session, now time.Time) {
			todo.Delivery = nil
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(-time.Minute)}
			f.setSessions("box", *c)
		}},
		{"active agent", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *todobook.Todo, c *proto.Session, _ time.Time) {
			c.Status, c.State = proto.StatusWorking, proto.StateWorking
			f.setSessions("box", *c)
		}},
		{"pending interaction", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *todobook.Todo, c *proto.Session, _ time.Time) {
			c.PendingInteractions = 1
			f.setSessions("box", *c)
		}},
		{"queued input", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *todobook.Todo, c *proto.Session, _ time.Time) {
			c.Queued = []string{"next"}
			f.setSessions("box", *c)
		}},
		{"turn error", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *todobook.Todo, c *proto.Session, _ time.Time) {
			c.TurnError = "failed"
			f.setSessions("box", *c)
		}},
		{"PR unknown", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *todobook.Todo, _ *proto.Session, _ time.Time) {
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return map[string]any{"pr": nil}, nil })
		}},
		{"PR closed", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "CLOSED", "passing", true, true, true, nil)
		}},
		{"PR conflict status", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "pr_conflict", "pending", true, true, true, nil)
		}},
		{"URL mismatch", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, "https://github.com/example/repo/pull/13", "OPEN", "pending", true, true, true, nil)
		}},
		{"draft", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, s *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "pending", true, true, true, nil)
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "draft": true, "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"conflict", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "mergeable": "CONFLICTING", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"dirty merge state", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "mergeable": "MERGEABLE", "merge_state": "DIRTY", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"unknown mergeability", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "mergeable": "UNKNOWN", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"failing checks", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "failing", true, true, true, nil)
		}},
		{"incomplete checks", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "pending", false, true, true, nil)
		}},
		{"new review after delivery", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, now time.Time) {
			at := now
			at = t.Delivery.At.Add(time.Minute)
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "last_review_at": at, "threads": []any{}})
		}},
		{"delivery predates stopped turn", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, c *proto.Session, _ time.Time) {
			t.Delivery.At = c.UpdatedAt.Add(-time.Minute)
			mechanicalPR(f, t.PRURL, "OPEN", "pending", true, true, true, nil)
		}},
		{"unresolved thread", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "pending", true, true, true, []any{map[string]any{"body": "please fix"}})
		}},
		{"missing completeness marker", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *todobook.Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "checks_complete": true, "reviews_complete": true, "threads": []any{}})
		}},
		{"PR read error", supervisequeue.Signal{Kind: supervisequeue.SigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *todobook.Todo, _ *proto.Session, _ time.Time) {
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return nil, errors.New("read failed") })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, c, now := mechanicalFixture(t)
			if tc.mutate != nil {
				tc.mutate(t, s, f, &todo, &c, now)
			}
			setMechanicalTodo(s, todo)
			g := tc.signal
			g.Todo = todo.ID
			g.Key = "turn-1"
			g.Machine, g.Session = c.MachineID, c.SessionID
			handled, retry := s.mechanicalSignal(context.Background(), g, now)
			got := todoNow(s, todo.ID)
			failSupervisionIf(t, handled || !retry.IsZero() || got.Supervision.State != todo.Supervision.State || got.DoneAt != nil, "not fail-open: handled=%v retry=%v todo=%+v", handled, retry, got)
		})
	}
}

func mechanicalPR(f *fakeHub, url, state, checks string, checksOK, reviewsOK, threadsOK bool, threads []any) {
	mechanicalPRSet(f, map[string]any{"url": url, "state": state, "head_oid": "head-1", "mergeable": "MERGEABLE", "checks_state": checks,
		"checks_complete": checksOK, "reviews_complete": reviewsOK, "threads_complete": threadsOK, "threads": threads})
}

func mechanicalPRSet(f *fakeHub, pr map[string]any) {
	f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return map[string]any{"pr": pr}, nil })
}

func TestScreenMechanicalSignalsKeepsMixedInboxAndIdle(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	list := []supervisequeue.Signal{{Todo: todo.ID, Kind: supervisequeue.SigInbox, Key: "new-comment", Machine: "box", Session: c.SessionID},
		{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}}
	got := s.screenMechanicalSignals(context.Background(), list, now, now.Add(-time.Minute))
	if len(got) != 2 || got[0].Kind != supervisequeue.SigInbox || got[1].Kind != supervisequeue.SigIdle || todoNow(s, todo.ID).Supervision.State != "" {
		t.Fatalf("mixed actionable inbox allowed mechanical parking: signals=%+v todo=%+v", got, todoNow(s, todo.ID))
	}
	for _, call := range f.calls {
		if call.Method == "git.pr" {
			t.Fatalf("screen inspected PR despite actionable sibling: calls=%+v", f.calls)
		}
	}
}

func TestScreenMechanicalSignalsDefersIdleWithReportSiblingAndWake(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	todo.Delivery = nil
	c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(4 * time.Minute)}
	f.setSessions("box", c)
	setMechanicalTodo(s, todo)
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.mu.Unlock()
	idle := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}
	report := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigReport, Key: "report-1", Machine: "box", Session: c.SessionID}

	got := s.screenMechanicalSignals(context.Background(), []supervisequeue.Signal{report, idle}, now, now.Add(-time.Minute))
	failSupervisionIf(t, len(got) != 1 || got[0].Kind != supervisequeue.SigReport, "a live wakeup did not defer the report's idle sibling: %+v", got)
	for _, call := range f.calls {
		if call.Method == "git.pr" {
			t.Fatalf("wake-only screening inspected the PR: calls=%+v", f.calls)
		}
	}
	requireSupervisionEqual(t, todoNow(s, todo.ID).Supervision.State, "", "wake-only screening changed supervision state to %q")
	// Put back, it is not due again at once (the digest would spin on it), nor when the watch raises it again.
	for _, raise := range []bool{false, true} {
		if raise {
			s.signalReplacing(nil, idle)
		}
		g, ok := pendingSuperviseSignal(s, todo.ID, supervisequeue.SigIdle)
		plain, _ := digestWait(now, time.Time{}, []supervisequeue.Signal{g}, superviseTimings{}) // each scheduler branch, and the due filter
		policy, _ := digestWaitForPolicy(now, []supervisequeue.Signal{g}, superviseTimings{})
		batch, _ := digestWaitWithBatchEnabled(now, time.Time{}, []supervisequeue.Signal{g}, superviseTimings{}, time.Minute, false)
		if !ok || min(plain, policy, batch) < supervisequeue.HoldMin || !g.NotBeforePending(now) {
			t.Fatalf("raised again=%v: due in %s, %s (digest policy), %s (batch), want held for at least %s", raise, plain, policy, batch, supervisequeue.HoldMin)
		}
	}
}

func TestScreenMechanicalSignalsDeferredIdleLeavesDigestBatch(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	shortSupervise(t, s)
	setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(45) })
	sid := todo.Agents[0].SessionID
	now := time.Now()
	sess := proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateUnread, LastText: "waiting for the scheduled wakeup", UpdatedAt: now.Add(-time.Minute),
		Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(10 * time.Minute)}}
	other := todobook.Todo{ID: "todo-other", Title: "other work", Agents: []todobook.TodoAgent{{MachineID: "box", SessionID: "other-session", Source: "leader"}},
		Supervision: &todobook.Supervision{Supervisor: "conv1", DoneWhen: []string{"finished"}, UpdatedAt: now.Add(-time.Hour)}}
	setMechanicalTodo(s, other)
	f.setSessions("box", sess, proto.Session{SessionID: "other-session", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now})
	idle := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-wake", Detail: "waiting for the scheduled wakeup",
		At: now.Add(-50 * time.Minute), BatchTo: "conv1", BatchUntil: now.Add(-time.Second)}
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.batch["conv1"] = now.Add(-time.Second)
	s.supervise.mu.Unlock()

	before := len(assistantSendsTo(f, "conv1"))
	wakeRound(s, idle, supervisequeue.Signal{Todo: other.ID, Kind: supervisequeue.SigInterrupted, Key: "other-1", At: now.Add(-50 * time.Minute)})
	text := strings.Join(f.noticesTo("conv1")[before:], "\n")
	failSupervisionIf(t, strings.Contains(text, todo.ID+"，signal=idle"), "batch release reclaimed the deferred idle: %s", text)
	failSupervisionIf(t, !strings.Contains(text, "signal=interrupted"), "the other to-do did not release the digest control: %s", text)
	deferred, ok := pendingSuperviseSignal(s, todo.ID, supervisequeue.SigIdle)
	failSupervisionIf(t, !ok || deferred.BatchTo != "" || !deferred.BatchUntil.IsZero(), "deferred idle retained its batch: pending=%v signal=%+v", ok, deferred)
}

func TestScreenMechanicalSignalsDefersIdleDuringWakeupTurn(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	todo.Delivery = nil
	c.Status, c.State = proto.StatusWorking, proto.StateWorking
	c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(-5 * time.Second)}
	f.setSessions("box", c)
	setMechanicalTodo(s, todo)
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.mu.Unlock()
	idle := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}

	got := s.screenMechanicalSignals(context.Background(), []supervisequeue.Signal{idle}, now, now.Add(-time.Minute))
	failSupervisionIf(t, len(got) != 0, "the previous stop's idle was released during its wakeup turn: %+v", got)
	g, deferred := pendingSuperviseSignal(s, todo.ID, supervisequeue.SigIdle)
	if wait, _ := digestWait(now, time.Time{}, []supervisequeue.Signal{g}, superviseTimings{}); !deferred || wait < supervisequeue.HoldMin {
		t.Fatalf("the wakeup turn's stale idle was not held for rescreening: pending=%v due in %s", deferred, wait)
	}
}

func TestPRConflictIsNeverMechanicalWithoutAgents(t *testing.T) {
	for _, supervisor := range []string{"main", "direction", "background"} {
		t.Run(supervisor, func(t *testing.T) {
			s, f, todo, _, now := mechanicalFixture(t)
			todo.Agents = nil
			todo.Supervision.Supervisor = supervisor
			setMechanicalTodo(s, todo)
			g := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigPRConflict, Key: todo.PRURL + "@head-1"}
			if handled, retry := s.mechanicalSignal(context.Background(), g, now); handled || !retry.IsZero() {
				t.Fatalf("actionable conflict was suppressed: handled=%v, retry=%v", handled, retry)
			}
			if got := s.screenMechanicalSignals(context.Background(), []supervisequeue.Signal{g}, now, time.Time{}); len(got) != 1 || got[0].Kind != supervisequeue.SigPRConflict {
				t.Fatalf("responsible supervisor lost the conflict: %+v", got)
			}
			failSupervisionIf(t, len(f.asked) != 0 || todoNow(s, todo.ID).Supervision.State != "", "screening changed the task or called a model instead of forwarding the signal")
		})
	}
}

func TestSendDigestRoutesOpenReviewForSupervision(t *testing.T) {
	s, f, todo, c, _ := mechanicalFixture(t)
	shortSupervise(t, s)
	s.noBackground = false
	f.hello.Assistant.MachineID = "server"
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	f.known["conv1"] = true
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID, v.MainMachineID = "conv1", "server", "server" })
	wakeRound(s, supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-1", Machine: c.MachineID, Session: c.SessionID})
	if got := todoNow(s, todo.ID); got.Supervision.State != "" || len(got.Supervision.Reviews) != 0 || got.DoneAt != nil {
		t.Fatalf("digest fabricated a park or closed the task: %+v", got)
	}
	if bg := s.settings(context.Background()).BackgroundSupervisor; bg != "" || len(conversationStarts(f)) != 0 {
		t.Fatalf("new work started a legacy background supervisor: %q", bg)
	}
	if notices := f.noticesTo("conv1"); len(notices) != 1 || !strings.Contains(notices[0], "signal=idle") {
		t.Fatalf("open review did not reach main supervision alone: %q", notices)
	}
	if len(f.asked) != 0 {
		t.Fatalf("mechanical screening called a model instead of routing the signal: %d", len(f.asked))
	}
}

func TestMechanicalDeliveryPersistenceFailureFailsOpen(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	old := *todo.Delivery
	failSupervisionIf(t, !s.setTaskDelivery(context.Background(), todo.ID, old), "could not seed persisted delivery")
	st := s.store().(*memStore)
	st.FailPuts(errors.New("disk unavailable"))
	mechanicalPR(f, todo.PRURL, "MERGED", "passing", true, true, true, []any{})
	setMechanicalTodo(s, todo)
	handled, retry := s.mechanicalSignal(context.Background(), supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}, now)
	got := todoNow(s, todo.ID)
	failSupervisionIf(t, handled || !retry.IsZero() || got.Delivery == nil || *got.Delivery != old || got.Supervision.State != "", "failed delivery persistence was consumed: handled=%v retry=%v todo=%+v", handled, retry, got)
}

func TestSupervisionIdleShell(t *testing.T) {
	supervisedBubble(t, func(t *testing.T, s *Service, f *fakeHub, todo todobook.Todo) {
		setSettings(t, s, func(v *Settings) { v.AutoSupervisionMode = supervisionModeOutcomes })
		todo.Supervision.State, todo.Supervision.Round = todobook.ReviewRework, 1
		setMechanicalTodo(s, todo)
		c := reviewWorker(proto.StatusDone)
		c.State = proto.StateUnread
		c.Background = []proto.BackgroundTask{{ID: "job", Kind: proto.BackgroundTaskKindShell, StartedAt: time.Now().Add(-15 * time.Minute)}}
		c.BackgroundStalledSince = proto.UnixTime32Of(time.Now().Add(-12 * time.Minute))
		wake := func(text string) {
			c.LastText, c.UpdatedAt = text, time.Now()
			f.setSessions("box", c)
			s.superviseJudged(t.Context(), todo, c.UpdatedAt, turns.TaskDoneCheck{Verdict: verdictNotDone, Reason: text}, nil)
			time.Sleep(time.Second) // sleep-ok: advance the virtual digest clock
		}
		wake("first")
		time.Sleep(148 * time.Second) // sleep-ok: simulated incident interval
		wake("second")
		time.Sleep(149 * time.Second) // sleep-ok: simulated incident interval
		wake("third")
		if n := len(assistantSendsTo(f, "conv1")); n != 1 {
			t.Errorf("same stalled job sent %d wakes, want 1", n)
		}
		c.BackgroundStalledSince = 0
		c.BackgroundWorking, c.BackgroundWaiting, c.State = true, true, proto.StateWorking
		wake("waiting")
		if n := len(assistantSendsTo(f, "conv1")); n != 1 {
			t.Errorf("live wait brought wakes to %d, want 1", n)
		}
		idle, ok := pendingSuperviseSignal(s, todo.ID, supervisequeue.SigIdle)
		for _, kind := range []string{supervisequeue.SigFailed, supervisequeue.SigReview, supervisequeue.SigNeedsYou, supervisequeue.SigDecide, supervisequeue.SigTimedOut, supervisequeue.SigStuck, supervisequeue.SigInterrupted} {
			kept, held := s.partitionFinalWakeSignals(t.Context(), []supervisequeue.Signal{idle, {Todo: todo.ID, Kind: kind}}, time.Now(), "drain")
			failSupervisionIf(t, !ok || len(kept) != 1 || kept[0].Kind != kind || len(held) != 1 || held[0].Kind != supervisequeue.SigIdle, "lost %s or released waiting idle", kind)
		}
		c.Background, c.BackgroundWorking, c.BackgroundWaiting, c.State = nil, false, false, proto.StateUnread
		wake("third")
		if n := len(assistantSendsTo(f, "conv1")); n != 2 {
			t.Errorf("real stop brought wakes to %d, want 2", n)
		}
	})
}

// What signalAgain asks of a signal it holds back is what raising that signal would do, and asking leaves the turn
// ledger, the outbox and what was told as they were. The watch's source names the kinds: a new one is looked at here first.
func TestAskingAnswersWhatRaisingDoes(t *testing.T) {
	s, _, todo := newSupervisedServiceOn(t, planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}})
	stopSupervisionTimers(s)
	s.tasks.turns.Lookup(t.Context(), todo.ID) // reads the ledger, which a turn's signal is written to
	todo.Supervision.Waits = &todobook.OwnerWait{At: time.Now()}
	kinds := map[string]string{"supervisequeue.SigStalled": supervisequeue.SigStalled, "supervisequeue.SigForegroundStalled": supervisequeue.SigForegroundStalled, "supervisequeue.SigNoProgress": supervisequeue.SigNoProgress, "supervisequeue.SigOrphaned": supervisequeue.SigOrphaned,
		"supervisequeue.SigEstimateDue": supervisequeue.SigEstimateDue, "supervisequeue.SigNeedsYou": supervisequeue.SigNeedsYou, "supervisequeue.SigReview": supervisequeue.SigReview, "supervisequeue.SigTimedOut": supervisequeue.SigTimedOut, "supervisequeue.SigAllStopped": supervisequeue.SigAllStopped}
	src, err := os.ReadFile("supervise_signals.go")
	mustDo(t, err)
	_, watch, _ := strings.Cut(string(src), "\nfunc watchSignals(")
	watch, _, _ = strings.Cut(watch, "\n}\n")
	for _, name := range regexp.MustCompile(`\bsig[A-Z]\w+`).FindAllString(watch, -1) {
		failSupervisionIf(t, kinds[name] == "", "watchSignals names %s, which this test does not know", name)
	}
	b, stretch := &s.supervise, rapid.SampledFrom([]string{"", "before", "now"})
	reporters := rapid.SampledFrom([]map[string]reporter{{}, {todo.Origin: {StoppedAt: &todo.CreatedAt}}})
	state := func() string {
		raw, err := json.Marshal([]any{ledgerDocForTest(t, s), b.pending, b.sent, b.taken, storedSupervisePending(t, s)})
		mustDo(t, err)
		return string(raw)
	}
	for _, kind := range kinds {
		g := supervisequeue.Signal{Todo: todo.ID, Kind: kind, Key: "now", Session: "s1"}
		if !routineSupervisionSuppressed(s.relays.Timings(), todo, g, time.Now()) {
			continue // raised, never held back
		}
		rapid.Check(t, func(r *rapid.T) {
			setSettings(t, s, func(v *Settings) { v.AutoSupervisionMode = rapid.SampledFrom(supervisionModes).Draw(r, "mode") })
			s.reporters.loaded, s.reporters.m = true, reporters.Draw(r, "stopped")
			b.init()
			b.sent, b.taken = map[string]string{g.ID(): stretch.Draw(r, "told")}, map[string]string{g.ID(): stretch.Draw(r, "being told")}
			b.pending = map[string]supervisequeue.Signal{g.ID(): {Todo: todo.ID, Kind: kind, Key: rapid.SampledFrom([]string{"", "before"}).Draw(r, "in the outbox")}}
			before, ask := state(), g
			ask.AskOnly = true
			answer := s.signalReplacing(nil, ask)
			after := state()
			s.signalReplacing(nil, g)
			if added := b.pending[g.ID()].Key == "now"; answer != added || after != before {
				r.Fatalf("%s: asked %v, raised and added %v; asking changed\n%s\nto\n%s", kind, answer, added, before, after)
			}
		})
	}
}

// The queue marks a cue it takes as told. Whatever became of the task since, that changes nothing for the queue's own copy.
func TestAQueuedEstimateCueIsJudgedAsBeforeItsMark(t *testing.T) {
	s, _, todo, brief := startEstimateTask(t, nil, map[string]any{"expect_minutes": 30})
	key, told := estimateDueKey(brief), brief
	told.EstimateDueToldAt = &todo.CreatedAt
	failSupervisionIf(t, !s.estimateDueCurrent(todo, told, key, true), "the queue's own copy is dropped")
	rapid.Check(t, func(r *rapid.T) {
		task, b, v, key := todo, brief, *todo.Supervision, rapid.SampledFrom([]string{key, "of another estimate", ""}).Draw(r, "key")
		task.Supervision, v.State = &v, rapid.SampledFrom([]string{"", todobook.ReviewPending, todobook.ReviewNeedsUser, todobook.ReviewParked, todobook.ReviewUserCheck}).Draw(r, "state")
		task.DoneAt, b.EstimateSourceNow = rapid.SampledFrom([]*time.Time{nil, &todo.CreatedAt}).Draw(r, "done"), rapid.SampledFrom([]string{brief.EstimateSourceNow, "learned"}).Draw(r, "source")
		before := s.estimateDueCurrent(task, b, key, false)
		b.EstimateDueToldAt = &todo.CreatedAt
		if own, other := s.estimateDueCurrent(task, b, key, true), s.estimateDueCurrent(task, b, key, false); own != before || other {
			r.Fatalf("before the mark %v, after it the queue's copy %v, any other %v", before, own, other)
		}
	})
}
