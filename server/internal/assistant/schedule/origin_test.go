package schedule

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOriginSessionsGroupsByRef(t *testing.T) {
	runs := []ScheduleRun{
		{RefID: "t1", OriginSessionID: "lead"},
		{RefID: "t1", OriginSessionID: "lead"},
		{RefID: "t2", OriginSessionID: "fresh-9"},
		{RefID: "t3"},
	}
	got := OriginSessions(runs)
	if len(got["t1"]) != 2 || got["t1"][0] != "lead" {
		t.Fatalf("t1 origins = %v", got["t1"])
	}
	if len(got["t2"]) != 1 || got["t2"][0] != "fresh-9" {
		t.Fatalf("t2 origins = %v", got["t2"])
	}
	if _, ok := got["t3"]; ok {
		t.Fatalf("empty origin must be omitted: %v", got["t3"])
	}
}

// A conversation is a task's own when the task ran in it: its current run, or a run in the history, unless some
// task sends into that conversation (the user's). The current run's task wins over an older run's.
func TestOwnConversationsLeaveOutTheUsers(t *testing.T) {
	tasks := []Task{
		{ID: "t1", RunSessionID: "run-now"},
		{ID: "t2", SessionID: "users-chat"},
		{ID: "t3"},
	}
	runs := []ScheduleRun{
		{RefID: "t1", SessionID: "run-old"},
		{RefID: "t2", SessionID: "users-chat"},
		{RefID: "t9", SessionID: "run-now"},
		{RefID: "t3"},
	}
	got := ownConversations(tasks, runs)
	want := map[string]string{"run-now": "t1", "run-old": "t1"}
	if len(got) != len(want) || got["run-now"] != "t1" || got["run-old"] != "t1" {
		t.Fatalf("own conversations = %v, want %v", got, want)
	}
	if got := ownConversations(nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("no tasks: %v, want an empty map", got)
	}
}

func TestRunsScheduledTaskStartWindowLifecycle(t *testing.T) {
	ctx := t.Context()
	baseNow := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	curNow := baseNow

	c := newServiceOnST(t, newFakeHubST().withMachine(), newSettingsFaultStore())
	c.sched.now = func() time.Time { return curNow }
	task1 := Task{ID: "t1", Title: "Daily", Prompt: "Check status", Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true}
	task2 := Task{ID: "t2", Title: "Other", Prompt: "Other check", Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true}
	setTasks(c, task1, task2)

	// Empty session is never recognized even when tasks have empty RunSessionID.
	if c.RunsScheduledTask(ctx, "") {
		t.Fatal("empty session must not be recognized as a scheduled task")
	}

	// Recognized after noteStartRound before RunSessionID is saved.
	c.noteStartRound("mac", "start-1", task1, baseNow, task1, runOrdinary)
	if !c.RunsScheduledTask(ctx, "start-1") {
		t.Fatal("newly started conversation was not recognized before bind")
	}

	// Saving an unrelated edit while starting does not clear the in-flight ownStart mark.
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	edited := slices.Clone(sc.Tasks)
	edited[1].Title = "Other renamed"
	if err := c.SaveLocked(sc, edited); err != nil {
		sc.Mu.Unlock()
		t.Fatal(err)
	}
	sc.Mu.Unlock()
	if !c.RunsScheduledTask(ctx, "start-1") {
		t.Fatal("unrelated save cleared in-flight start recognition")
	}

	// Still recognized after bind via RunSessionID, and ownStart is cleared while the round itself stays live.
	c.AdoptConversation(task1.ID, false, "mac", "start-1", "claude")
	if !c.RunsScheduledTask(ctx, "start-1") {
		t.Fatal("bound conversation was not recognized after AdoptConversation")
	}
	if _, live := c.LiveRound("mac", "start-1", curNow); !live {
		t.Fatal("LiveRound lost round after AdoptConversation")
	}

	// Switching to a new conversation stops recognizing the old one even while the old round is still within RoundTTL.
	c.noteStartRound("mac", "start-2", task1, baseNow.Add(time.Minute), task1, runOrdinary)
	if !c.RunsScheduledTask(ctx, "start-2") {
		t.Fatal("replacement conversation was not recognized before bind")
	}
	c.AdoptConversation(task1.ID, false, "mac", "start-2", "claude")
	if !c.RunsScheduledTask(ctx, "start-2") {
		t.Fatal("replacement conversation was not recognized after bind")
	}
	if c.RunsScheduledTask(ctx, "start-1") {
		t.Fatal("previous conversation remained recognized after task switched to a new conversation")
	}

	// Forgetting the bound conversation stops recognizing it even while its round is still within RoundTTL.
	if _, ok, err := c.ForgetConversation(ctx, task1.ID); err != nil || !ok {
		t.Fatalf("ForgetConversation = (%v, %v)", ok, err)
	}
	if c.RunsScheduledTask(ctx, "start-2") {
		t.Fatal("forgotten conversation remained recognized via stale start round")
	}

	// An unbound start round expires after RoundTTL.
	c.noteStartRound("mac", "expiring", task1, curNow, task1, runOrdinary)
	curNow = baseNow.Add(RoundTTL)
	if !c.RunsScheduledTask(ctx, "expiring") {
		t.Fatal("start round at exact RoundTTL boundary should still be recognized")
	}
	curNow = baseNow.Add(RoundTTL + time.Second)
	if c.RunsScheduledTask(ctx, "expiring") {
		t.Fatal("expired start round remained recognized past RoundTTL")
	}

	// Unproven start rejected by releaseUnprovenRunsLocked must not remain recognized.
	curNow = baseNow
	trusted := Task{ID: "t3", Title: "Trusted", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true}.WithOwnerConfigTrust()
	setTasks(c, trusted)
	c.noteStartRound("mac", "unproven-1", trusted, curNow, trusted, runUnproven)
	if !c.RunsScheduledTask(ctx, "unproven-1") {
		t.Fatal("pre-bind unproven start was not recognized before AdoptConversation")
	}
	c.AdoptConversation(trusted.ID, false, "mac", "unproven-1", "claude")
	if got, _ := taskByID(c, trusted.ID); got.RunSessionID != "" {
		t.Fatalf("unproven conversation should not bind: RunSessionID = %q", got.RunSessionID)
	}
	if c.RunsScheduledTask(ctx, "unproven-1") {
		t.Fatal("conversation rejected by releaseUnprovenRunsLocked remained recognized")
	}

	// HandoverSnapshot/HandoverRestore does not carry ownStart; after restart RunSessionID is authoritative.
	c.noteStartRound("mac", "handover-pending", trusted, curNow, trusted, runOrdinary)
	ver, payload, err := c.HandoverSnapshot(ctx)
	if err != nil {
		t.Fatalf("HandoverSnapshot: %v", err)
	}
	dst := newServiceOnST(t, newFakeHubST().withMachine(), newSettingsFaultStore())
	dst.sched.now = func() time.Time { return curNow }
	setTasks(dst, trusted)
	if err := dst.HandoverRestore(ctx, ver, payload); err != nil {
		t.Fatalf("HandoverRestore: %v", err)
	}
	if dst.RunsScheduledTask(ctx, "handover-pending") {
		t.Fatal("handover-restored round must not carry ownStart without RunSessionID")
	}
}

func TestRunsScheduledTaskIgnoresNoteRoundOnUserOrMainChat(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	owner := ownerItem("u1", proto.KindText, "c-words")
	host := &anchorReadHost{}
	host.page.Items = []proto.Item{owner}
	host.sent = map[string]string{owner.ClientMsgID: owner.Text}

	c := New(host)
	c.userOpenedFn = host.UserOpened
	c.humanSentHasFn = host.HumanSentHas
	c.humanSentFirstFn = host.HumanSentFirst
	c.sched.Loaded = true
	c.sched.now = func() time.Time { return now }
	c.sched.Tasks = []Task{{ID: "patrol", MachineID: "box", SessionID: "main"}}

	// Scheduled message delivered into main or an existing user chat via NoteRound / noteRunRound must never
	// classify that conversation as a scheduled task's own conversation.
	c.NoteRound("box", "main", "patrol", "", now)
	c.noteRunRound("box", "user-chat", "patrol", "", "run_1", now)
	if c.RunsScheduledTask(ctx, "main") {
		t.Fatal("main conversation receiving NoteRound was misclassified as a scheduled task")
	}
	if c.RunsScheduledTask(ctx, "user-chat") {
		t.Fatal("user conversation receiving noteRunRound was misclassified as a scheduled task")
	}
	if scheduled, err := c.scheduledSession(ctx, "main"); err != nil || scheduled {
		t.Fatalf("scheduledSession(main) = (%v, %v), want (false, nil)", scheduled, err)
	}

	// Once a task starts its own new conversation via noteStartRound, scheduledSession recognizes it directly and
	// InteractiveConnectorTurn rejects it without reading the transcript.
	readsBefore := host.reads
	c.noteStartRound("box", "task-start-1", Task{ID: "patrol"}, now, Task{ID: "patrol"}, runOrdinary)
	if scheduled, err := c.scheduledSession(ctx, "task-start-1"); err != nil || !scheduled {
		t.Fatalf("scheduledSession(task-start-1) = (%v, %v), want (true, nil)", scheduled, err)
	}
	if c.InteractiveConnectorTurn(ctx, "box", "task-start-1") {
		t.Fatal("InteractiveConnectorTurn trusted a pre-bind newly started scheduled conversation")
	}
	if host.reads != readsBefore {
		t.Fatalf("InteractiveConnectorTurn performed %d transcript reads for pre-bind scheduled session, want 0", host.reads-readsBefore)
	}
}

type startWindowNode struct {
	*proofNode
	startErr error
	sendErr  error
}

func (w *startWindowNode) StartTaskConversation(ctx context.Context, task Task, text string, ex TaskExecution, newID string) (proto.Session, error) {
	if w.startErr != nil {
		if w.starting != nil {
			w.starting(newID, text != "")
		}
		return proto.Session{}, w.startErr
	}
	return w.proofNode.StartTaskConversation(ctx, task, text, ex, newID)
}

func (w *startWindowNode) Call(ctx context.Context, machine, method string, params, out any) error {
	if method == assistantwire.DeviceAssistantSend && w.sendErr != nil {
		p, _ := params.(map[string]any)
		session, _ := p["session_id"].(string)
		if w.starting != nil {
			w.starting(session, true)
		}
		return w.sendErr
	}
	return w.proofNode.Call(ctx, machine, method, params, out)
}

func TestRunsScheduledTaskRealStartPaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher string
	}{
		{name: "claude_preassigned_uuid", launcher: "gateway-a"},
		{name: "codex_empty_thread_then_send", launcher: "gateway-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proofTest(t, tc.launcher, func(t *testing.T, h *proofNode) {
				ctx := context.Background()
				var sawPreBind bool
				var preBindSession string
				h.starting = func(session string, reads bool) {
					if !reads {
						return
					}
					if h.task(t).RunSessionID != "" {
						t.Fatalf("RunSessionID already bound during start: %q", h.task(t).RunSessionID)
					}
					preBindSession = session
					sawPreBind = h.c.RunsScheduledTask(ctx, session)
				}

				first := h.run(t, false)
				if !sawPreBind || preBindSession != first {
					t.Fatalf("pre-bind RunsScheduledTask(%q) = %v (preBindSession=%q), want true", first, sawPreBind, preBindSession)
				}
				if got := h.task(t).RunSessionID; got != first {
					t.Fatalf("RunSessionID after bind = %q, want %q", got, first)
				}
				if !h.c.RunsScheduledTask(ctx, first) {
					t.Fatalf("post-bind RunsScheduledTask(%q) = false, want true", first)
				}

				// Switch the task to a new conversation while the first round is still within RoundTTL (before EndRound
				// runs via settle): mark the first session idle and enable FreshEachRun so RunTask opens a second chat.
				sess, _ := h.base.Session(ctx, "mac", first)
				sess.Status, sess.State = proto.StatusDone, proto.StateIdle
				h.base.SetSessions("mac", sess)
				h.edit(t, func(x *Task) { x.FreshEachRun = true })

				sawPreBind, preBindSession = false, ""
				h.starting = func(session string, reads bool) {
					if !reads {
						return
					}
					if h.task(t).RunSessionID != first {
						t.Fatalf("RunSessionID during second start = %q, want %q", h.task(t).RunSessionID, first)
					}
					preBindSession = session
					sawPreBind = h.c.RunsScheduledTask(ctx, session)
				}
				second := h.run(t, false)
				if second == first {
					t.Fatalf("FreshEachRun reused first conversation %q", first)
				}
				if !sawPreBind || preBindSession != second {
					t.Fatalf("second pre-bind RunsScheduledTask(%q) = %v, want true", second, sawPreBind)
				}
				if !h.c.RunsScheduledTask(ctx, second) {
					t.Fatalf("second post-bind RunsScheduledTask(%q) = false, want true", second)
				}
				if h.c.RunsScheduledTask(ctx, first) {
					t.Fatalf("old conversation %q remained recognized after switching to %q", first, second)
				}
				h.settle(second)
			})
		})
	}

	t.Run("claude_start_failure_cleans_up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer synctest.Wait()
			defer cancel()

			h := newProofNode(t, ctx, "gateway-a")
			w := &startWindowNode{proofNode: h, startErr: errors.New("node start refused")}
			h.c = NewWithFeatures(w, nil, nil, w.PushRoutine, WithTestPorts(), w.wiredOptions())
			h.c.lastTurnFn = w.LastTurnItems

			var attempted string
			var sawDuringStart bool
			h.starting = func(session string, _ bool) {
				attempted = session
				sawDuringStart = h.c.RunsScheduledTask(ctx, session)
			}
			now := time.Now().UTC()
			if _, err := h.c.RunTask(h.task(t), now, now, false, false); err == nil {
				t.Fatal("RunTask succeeded, want start failure")
			}
			if attempted == "" || !sawDuringStart {
				t.Fatalf("during failed start: attempted=%q sawDuringStart=%v", attempted, sawDuringStart)
			}
			if h.c.RunsScheduledTask(ctx, attempted) {
				t.Fatalf("failed start session %q remained recognized after failure", attempted)
			}
			if got := h.task(t).RunSessionID; got != "" {
				t.Fatalf("RunSessionID after failed start = %q, want empty", got)
			}
		})
	})

	t.Run("codex_send_failure_cleans_up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer synctest.Wait()
			defer cancel()

			h := newProofNode(t, ctx, "gateway-b")
			w := &startWindowNode{proofNode: h, sendErr: errors.New("resume send refused")}
			h.c = NewWithFeatures(w, nil, nil, w.PushRoutine, WithTestPorts(), w.wiredOptions())
			h.c.lastTurnFn = w.LastTurnItems

			var attempted string
			var sawDuringSend bool
			h.starting = func(session string, reads bool) {
				if !reads {
					return
				}
				attempted = session
				sawDuringSend = h.c.RunsScheduledTask(ctx, session)
			}
			now := time.Now().UTC()
			if _, err := h.c.RunTask(h.task(t), now, now, false, false); err == nil {
				t.Fatal("RunTask succeeded, want send failure")
			}
			if attempted == "" || !sawDuringSend {
				t.Fatalf("during failed send: attempted=%q sawDuringSend=%v", attempted, sawDuringSend)
			}
			if h.c.RunsScheduledTask(ctx, attempted) {
				t.Fatalf("failed send session %q remained recognized after failure", attempted)
			}
			if got := h.task(t).RunSessionID; got != "" {
				t.Fatalf("RunSessionID after failed send = %q, want empty", got)
			}
		})
	})

	t.Run("source_main_chat_delivery_not_misclassified", func(t *testing.T) {
		proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
			ctx := context.Background()
			h.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "main-chat", Assistant: true, Launcher: "gateway-a", Agent: "claude"})
			h.edit(t, func(x *Task) {
				x.Repeat = RepeatOnce
				x.Push = PushEvery
				x.MachineID = "mac"
				x.SessionID = "main-chat"
			})
			var sawDuringSend bool
			var called bool
			h.starting = func(session string, reads bool) {
				if !reads {
					return
				}
				called = true
				sawDuringSend = h.c.RunsScheduledTask(ctx, session)
			}
			got := h.run(t, false)
			if !called || got != "main-chat" {
				t.Fatalf("expected run into main-chat, got=%q called=%v", got, called)
			}
			if sawDuringSend {
				t.Fatal("main-chat was misclassified as scheduled task during scheduled delivery")
			}
			if h.c.RunsScheduledTask(ctx, "main-chat") {
				t.Fatal("main-chat was misclassified as scheduled task after scheduled delivery")
			}
			h.settle("main-chat")
		})
	})
}
