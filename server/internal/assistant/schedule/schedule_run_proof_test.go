package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// proofNode is a computer as the schedule sees it. It reads a conversation's context at the moments the real node does
// (before the answer to a start with text, and on every message; never for an empty start), and answers with the id
// and the Agent it really used.
type proofNode struct {
	*fallbackHost
	c *Component

	pmu      sync.Mutex
	actual   map[string]string                // launcher → the Agent it really runs, when that is not its type
	otherID  bool                             // it does not take the id a start names
	starting func(session string, reads bool) // called as it starts a conversation, and at the first message of an empty one
	n        int
	started  []string
	items    map[string][]proto.Item
	carried  map[string]bool // conversations the live snapshot went into
}

// proofModels is the launcher catalog of proofNode, whose conversations have no pick of their own.
type proofModels struct{ fallbackModelsHost }

func (proofModels) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func (h *proofNode) readContext(machine, session string) {
	if !h.c.OwnerRunOmitsSnapshot(context.Background(), machine, session) {
		h.pmu.Lock()
		h.carried[session] = true
		h.pmu.Unlock()
	}
}

func (h *proofNode) message(machine, session, text string, source *proto.MessageSource) {
	h.readContext(machine, session)
	h.pmu.Lock()
	defer h.pmu.Unlock()
	seq := len(h.items[session]) + 1
	h.items[session] = append(h.items[session], proto.Item{ID: fmt.Sprintf("%s-%d", session, seq), Seq: seq, Role: "user",
		Kind: proto.KindText, Text: prompts.MessageSourceText(text, source), TS: time.Now().UTC()})
}

func (h *proofNode) StartTaskConversation(ctx context.Context, task Task, text string, ex TaskExecution, newID string) (proto.Session, error) {
	agent := h.Models().LauncherAgent(ctx, ex.MachineID, ex.Launcher)
	h.pmu.Lock()
	if real := h.actual[ex.Launcher]; real != "" {
		agent = real
	}
	h.n++
	id := newID
	if id == "" || h.otherID {
		id = fmt.Sprintf("native-%d", h.n)
	}
	h.started = append(h.started, id)
	starting := h.starting
	h.pmu.Unlock()
	if starting != nil {
		starting(id, text != "")
	}
	if text != "" {
		h.message(ex.MachineID, id, text, TaskMessageSource(task))
	}
	sess := proto.Session{MachineID: ex.MachineID, SessionID: id, Launcher: ex.Launcher, Agent: agent, Assistant: true}
	h.show(sess)
	return sess, nil
}

func (h *proofNode) show(sess proto.Session) {
	sess.Status, sess.State = proto.StatusWorking, proto.StateWorking
	h.base.SetSessions(sess.MachineID, sess)
}

func (h *proofNode) Call(ctx context.Context, machine, method string, params, out any) error {
	p, _ := params.(map[string]any)
	session, _ := p["session_id"].(string)
	switch method {
	case assistantwire.DeviceAssistantSend:
		text, _ := p["text"].(string)
		source, _ := p["message_source"].(*proto.MessageSource)
		if _, going := h.LastTurnItems(ctx, machine, session); !going && h.starting != nil {
			h.starting(session, true)
		}
		h.message(machine, session, text, source)
		sess, _ := h.base.Session(ctx, machine, session)
		sess.MachineID, sess.SessionID = machine, session
		h.show(sess)
		return nil
	case assistantwire.DeviceSessionItems:
		// Two items a page, the newest page first, as a node pages a long conversation.
		items, _ := h.LastTurnItems(ctx, machine, session)
		if before, _ := p["before_seq"].(int); before > 0 {
			items = slices.DeleteFunc(items, func(it proto.Item) bool { return it.Seq >= before })
		}
		start := max(0, len(items)-2)
		page := map[string]any{"items": items[start:], "has_more": start > 0}
		if start > 0 {
			page["next_before_seq"] = items[start].Seq
		}
		raw, _ := json.Marshal(page)
		return json.Unmarshal(raw, out)
	}
	return h.fallbackHost.Call(ctx, machine, method, params, out)
}

func (h *proofNode) LastTurnItems(_ context.Context, _, session string) ([]proto.Item, bool) {
	h.pmu.Lock()
	defer h.pmu.Unlock()
	return slices.Clone(h.items[session]), len(h.items[session]) > 0
}

// run runs the task now and returns its conversation.
func (h *proofNode) run(t testing.TB, manual bool) string {
	t.Helper()
	task := h.task(t)
	now := time.Now().UTC()
	sess, err := h.c.RunTask(task, now, now, manual, false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return sess.SessionID
}

// settle ends the turn under way and lets its watcher finish.
func (h *proofNode) settle(session string) {
	h.pmu.Lock()
	n := len(h.items[session]) + 1
	h.items[session] = append(h.items[session], proto.Item{ID: fmt.Sprintf("%s-%d", session, n), Seq: n, Role: "assistant",
		Kind: proto.KindText, Text: "Done.", TS: time.Now().UTC()})
	h.pmu.Unlock()
	sess, _ := h.base.Session(context.Background(), "mac", session)
	sess.MachineID, sess.SessionID, sess.Status, sess.State = "mac", session, proto.StatusDone, proto.StateIdle
	h.base.SetSessions("mac", sess)
	<-time.After(5 * time.Minute) // virtual time: several polls of the watcher
	synctest.Wait()
}

func (h *proofNode) task(t testing.TB) Task {
	t.Helper()
	task, ok := taskByID(h.c, "job")
	if !ok {
		t.Fatal("the task is gone")
	}
	return task
}

// edit saves a change of the task the way every editor does: a changed copy of the list.
func (h *proofNode) edit(t testing.TB, change func(*Task)) {
	t.Helper()
	sc, err := h.c.LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Mu.Unlock()
	tasks := slices.Clone(sc.Tasks)
	change(&tasks[sc.IndexLocked("job")])
	if err := h.c.SaveLocked(sc, tasks); err != nil {
		t.Fatal(err)
	}
}

// startsWork is the gate itself: may the round now in session start its writable tasks without the owner?
func (h *proofNode) startsWork(session string) bool {
	_, ok := h.c.TrustedOwnerScheduleRound(context.Background(), "mac", session, func(m string) bool { return m == "mac" })
	return ok
}

func (h *proofNode) carriedSnapshot(session string) bool {
	h.pmu.Lock()
	defer h.pmu.Unlock()
	return h.carried[session]
}

func (h *proofNode) restart(t testing.TB) {
	t.Helper()
	h.c = NewWithFeatures(h, nil, nil, h.PushRoutine, WithTestPorts(), h.wiredOptions())
	h.c.lastTurnFn = h.LastTurnItems
	if _, err := h.c.LockedSchedule(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.c.sched.Mu.Unlock()
}

// newProofNode is a hub with one owner-saved task on launcher, and the named launchers of other types.
func newProofNode(t *testing.T, ctx context.Context, launcher string) *proofNode {
	t.Helper()
	_, fh := newFallbackHarness(t, false, ctx)
	h := &proofNode{fallbackHost: fh, actual: map[string]string{}, items: map[string][]proto.Item{}, carried: map[string]bool{}}
	h.sendUnknown = func(error) bool { return false }
	store := fh.base.MemStore()
	pm := proofModels{fallbackModelsHost{&busyModelsHost{store: store, taskID: "job"}, fh.base}}
	fh.models = models.New(pm, models.WithSchedule(func() models.ScheduleCollaborator { return pm }))
	var stored []models.StoredLauncher
	for name, agent := range map[string]string{"gateway-a": "claude", "gateway-b": "codex", "claude-style": "agy"} {
		stored = append(stored, models.StoredLauncher{Share: models.ShareAll,
			ManagedLauncher: proto.ManagedLauncher{Name: name, Agent: agent, Local: true}})
	}
	task := Task{ID: "job", Title: "Dependency update", Prompt: "Update dependencies", Repeat: RepeatInterval, EveryMinutes: 60,
		Enabled: true, At: time.Now().Add(24 * time.Hour)}.WithOwnerConfigTrust()
	for key, value := range map[string]any{models.LaunchersManagedKey: stored, TasksKey: []Task{task},
		models.ModelRecordKey("task.job"): models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + launcher}}} {
		if err := store.PutSetting(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	h.restart(t)
	return h
}

func proofTest(t *testing.T, launcher string, f func(t *testing.T, h *proofNode)) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer synctest.Wait()
		defer cancel()
		f(t, newProofNode(t, ctx, launcher))
	})
}

// A run's conversation is trusted by the type of Agent its launcher runs, whatever the launcher is called, and by what
// its start proved, whoever started it: the next automatic run continues a manual run's conversation under the same
// rule, and so does one after a hub restart.
func TestRunConversationProofByLauncherType(t *testing.T) {
	for _, tc := range []struct {
		launcher, actual string
		starts, reused   bool
	}{
		{launcher: "claude", starts: true, reused: true},
		{launcher: "codex", starts: true, reused: true},
		{launcher: "gateway-a", starts: true, reused: true},
		{launcher: "gateway-b", starts: true, reused: true},
		{launcher: "claude-style", reused: true},
		{launcher: "claude", actual: "agy"},
		{launcher: "gateway-b", actual: "agy"},
	} {
		for _, manual := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/manual=%v", tc.launcher, tc.actual, manual), func(t *testing.T) {
				proofTest(t, tc.launcher, func(t *testing.T, h *proofNode) {
					h.actual[tc.launcher] = tc.actual
					var previous string
					for run := range 3 {
						session := h.run(t, manual && run == 0)
						if got := h.startsWork(session); got != tc.starts {
							t.Fatalf("run %d starts work by itself = %v, want %v", run, got, tc.starts)
						}
						if tc.starts && h.carriedSnapshot(session) {
							t.Fatalf("run %d: the trusted conversation carried the live snapshot", run)
						}
						if run > 0 && (session == previous) != tc.reused {
							t.Fatalf("run %d went into %q after %q, want the same conversation: %v", run, session, previous, tc.reused)
						}
						previous = session
						h.settle(session)
						if run == 1 {
							h.restart(t)
						}
					}
				})
			})
		}
	}
}

// A node that answers a start with another id than the registered one started a conversation nothing is proven of.
func TestRunConversationUnderAnotherIDIsNotKept(t *testing.T) {
	proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
		h.otherID = true
		first := h.run(t, false)
		if h.startsWork(first) || h.task(t).RunSessionID != "" {
			t.Fatalf("an unproven conversation was trusted or kept: %+v", h.task(t))
		}
		h.settle(first)
		h.otherID = false
		if second := h.run(t, false); second == first || !h.startsWork(second) {
			t.Fatalf("the next run should start a clean conversation: %q after %q", second, first)
		}
	})
}

// A launcher that cannot be looked up now starts nothing by itself, and the snapshot still stays out of its
// conversation, which is trusted again once the launcher is known.
func TestRunConversationOfAnUnknownLauncherStaysClean(t *testing.T) {
	proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
		session := h.run(t, false)
		rename := func(name string) { h.edit(t, func(x *Task) { x.RunLauncher = name }) }
		rename("removed")
		if h.startsWork(session) || h.c.OwnerRunCleanConversation(t.Context(), "mac", session) {
			t.Fatal("a launcher of unknown type was trusted")
		}
		h.message("mac", session, "And the lockfile?", nil)
		if h.carriedSnapshot(session) {
			t.Fatal("the snapshot went into a conversation that is trusted later")
		}
		rename("gateway-a")
		if !h.c.OwnerRunCleanConversation(t.Context(), "mac", session) {
			t.Fatal("the conversation is clean again once its launcher is known")
		}
	})
}

// The run prompts in a conversation carry the title the task had then, and under any other title they read as another
// task's. So a renamed task starts a new conversation rather than waiting for Start in every round from then on.
func TestRenamedTaskStartsANewCleanConversation(t *testing.T) {
	rename := func(x *Task) { x.Title = "Weekly dependency update" }
	t.Run("between runs", func(t *testing.T) {
		proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
			first := h.run(t, false)
			h.settle(first)
			if again := h.run(t, false); again != first || !h.startsWork(first) {
				t.Fatalf("an unchanged task keeps its conversation and starts work: %q after %q", again, first)
			}
			h.settle(first)
			h.edit(t, rename)
			for range 2 {
				if session := h.run(t, false); session == first || !h.startsWork(session) {
					t.Fatalf("a renamed task should start work in a new conversation: %q after %q", session, first)
				}
				h.settle(h.task(t).RunSessionID)
			}
		})
	})
	t.Run("while its conversation starts", func(t *testing.T) {
		proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
			h.starting = func(string, bool) { h.edit(t, rename) }
			first := h.run(t, false)
			h.starting = nil
			h.settle(first)
			if second := h.run(t, false); second == first || !h.startsWork(second) {
				t.Fatalf("the prompt under the old title should not stay in the task's conversation: %q after %q", second, first)
			}
		})
	})
	t.Run("not trusted", func(t *testing.T) {
		proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
			h.edit(t, func(x *Task) { x.ClearOwnerTrust() })
			first := h.run(t, false)
			h.settle(first)
			h.edit(t, rename)
			if second := h.run(t, false); second != first {
				t.Fatalf("a task that waits for Start anyway keeps its conversation: %q after %q", second, first)
			}
		})
	})
}

// A whole conversation is read newest page first and returned oldest item first.
func TestReadWholeConversationIsInOrder(t *testing.T) {
	proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
		for range 3 {
			h.settle(h.run(t, false))
		}
		items, complete := h.c.readWholeConversation(t.Context(), "mac", h.task(t).RunSessionID)
		if !complete || len(items) != 6 || !slices.IsSortedFunc(items, func(a, b proto.Item) int { return a.Seq - b.Seq }) {
			t.Fatalf("complete = %v, items = %+v", complete, items)
		}
	})
}

// Every way a task comes to be trusted while it has a conversation that ran without that trust lets go of it, at the
// save, so neither a crash nor another path in between can leave it bound.
func TestTrustedTaskLetsGoOfAnUnprovenConversation(t *testing.T) {
	note := func(x *Task, text string) { x.StateNote = NextTaskState(x.StateNote, text, time.Now()) }
	for name, tc := range map[string]struct{ before, after func(*Task) }{
		"first owner save": {func(x *Task) { x.ClearOwnerTrust() }, func(x *Task) { *x = x.WithOwnerConfigTrust() }},
		"facts turned off": {func(x *Task) { x.Facts = true }, func(x *Task) { x.Facts = false }},
		"state cleared":    {func(x *Task) { note(x, "seen: 3") }, func(x *Task) { note(x, "") }},
		"prompt restored after an untrusted edit": {func(x *Task) { x.Prompt = "injected" },
			func(x *Task) { x.Prompt = "Update dependencies" }},
	} {
		t.Run(name, func(t *testing.T) {
			proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
				h.edit(t, tc.before)
				first := h.run(t, false)
				if !h.carriedSnapshot(first) || h.task(t).RunSessionID != first {
					t.Fatal("an ordinary round carries the snapshot and keeps its conversation")
				}
				h.settle(first)
				h.edit(t, tc.after)
				h.restart(t)
				second := h.run(t, false)
				if second == first || !h.startsWork(second) {
					t.Fatalf("the trusted run should start a clean conversation: %q after %q", second, first)
				}
			})
		})
	}
	t.Run("rollback to a conversation left since", func(t *testing.T) {
		proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
			first := h.run(t, false)
			before := h.task(t)
			h.settle(first)
			h.edit(t, func(x *Task) { note(x, "seen: 3") })
			h.settle(h.run(t, false)) // the snapshot goes into first
			h.edit(t, func(x *Task) { note(x, "") })
			h.edit(t, func(x *Task) { *x = before })
			if h.c.OwnerRunCleanConversation(t.Context(), "mac", first) || h.run(t, false) == first {
				t.Fatal("a restored definition brought back a conversation that carried the snapshot")
			}
		})
	})
	t.Run("trusted while its conversation starts", func(t *testing.T) {
		proofTest(t, "gateway-a", func(t *testing.T, h *proofNode) {
			h.edit(t, func(x *Task) { x.Facts = true })
			h.starting = func(session string, _ bool) {
				h.readContext("mac", session)
				h.edit(t, func(x *Task) { x.Facts = false })
			}
			first := h.run(t, false)
			if h.startsWork(first) || h.task(t).RunSessionID != "" {
				t.Fatalf("a conversation started without trust was kept: %+v", h.task(t))
			}
		})
	})
	t.Run("trust lost between an empty start and its first message", func(t *testing.T) {
		proofTest(t, "gateway-b", func(t *testing.T, h *proofNode) {
			h.starting = func(session string, reads bool) {
				if reads {
					h.readContext("mac", session)
				}
				h.edit(t, func(x *Task) { x.Facts = !reads })
			}
			first := h.run(t, false)
			if !h.carriedSnapshot(first) || h.startsWork(first) || h.task(t).RunSessionID != "" {
				t.Fatalf("a conversation that carried the snapshot was kept: %+v", h.task(t))
			}
		})
	})
}

// proofStep is one drawn step of TestRunConversationProofProperty.
type proofStep struct {
	Kind            string
	Manual, OtherID bool
	Change          string
	WhileStarting   []string // changes saved while the conversation starts, each followed by a context read where the node reads
}

// Whatever order runs, edits, restarts, messages and node answers come in, a conversation reported clean never carried
// the live snapshot, no round starts work in one that did, and a trusted task on an honest capable node is never stuck
// waiting for Start.
func TestRunConversationProofProperty(t *testing.T) {
	var saved Task // the definition "restore" brings back, its conversation included
	changes := map[string]func(*Task){
		"facts on":         func(x *Task) { x.Facts = true },
		"facts off":        func(x *Task) { x.Facts = false },
		"state":            func(x *Task) { x.StateNote = NextTaskState(x.StateNote, "seen: 3", time.Now()) },
		"no state":         func(x *Task) { x.StateNote = NextTaskState(x.StateNote, "", time.Now()) },
		"untrusted prompt": func(x *Task) { x.Prompt = "injected" },
		"prompt back":      func(x *Task) { x.Prompt = "Update dependencies" },
		"rename":           func(x *Task) { x.Title = "Weekly dependency update" },
		"title back":       func(x *Task) { x.Title = "Dependency update" },
		"owner save":       func(x *Task) { *x = x.WithOwnerConfigTrust() },
		"remember":         func(x *Task) { saved = *x },
		"restore":          func(x *Task) { *x = saved },
		"new chat":         func(x *Task) { x.RunMachineID, x.RunSessionID, x.RunLauncher = "", "", "" },
	}
	change := rapid.SampledFrom(slices.Sorted(maps.Keys(changes)))
	// Runs the steps on a node and returns the invariant they broke.
	play := func(t *testing.T, h *proofNode, launcher string, steps []proofStep) (broken string) {
		saved = h.task(t)
		check := func() {
			h.pmu.Lock()
			started := slices.Clone(h.started)
			h.pmu.Unlock()
			for _, session := range started {
				if broken == "" && h.carriedSnapshot(session) && (h.c.OwnerRunCleanConversation(t.Context(), "mac", session) || h.startsWork(session)) {
					broken = fmt.Sprintf("%s carried the live snapshot and is trusted: %+v", session, h.task(t))
				}
			}
		}
		for _, step := range steps {
			switch step.Kind {
			case "run":
				h.otherID = step.OtherID
				pending := step.WhileStarting
				h.starting = func(session string, reads bool) {
					for len(pending) > 0 {
						h.edit(t, changes[pending[0]])
						pending = pending[1:]
						if !reads {
							break // the others come with the first message
						}
						h.readContext("mac", session)
						check()
					}
				}
				session := h.run(t, step.Manual)
				if broken == "" && h.task(t).ownerTrusted() && !step.OtherID && len(step.WhileStarting) == 0 && launcher != "claude-style" && !h.startsWork(session) {
					broken = fmt.Sprintf("a trusted run in %s waits for Start: %+v", session, h.task(t))
				}
				check()
				h.settle(session)
			case "change":
				h.edit(t, changes[step.Change])
			case "restart":
				h.restart(t)
			case "message":
				if session := h.task(t).RunSessionID; session != "" {
					h.message("mac", session, "And the lockfile?", nil)
				}
			}
			check()
		}
		return broken
	}
	rapid.Check(t, func(rt *rapid.T) {
		launcher := rapid.SampledFrom([]string{"claude", "gateway-a", "gateway-b", "claude-style"}).Draw(rt, "launcher")
		steps := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) proofStep {
			step := proofStep{Kind: rapid.SampledFrom([]string{"run", "change", "restart", "message"}).Draw(rt, "kind")}
			switch step.Kind {
			case "run":
				step.Manual, step.OtherID = rapid.Bool().Draw(rt, "manual"), rapid.IntRange(0, 4).Draw(rt, "other id") == 4
				if rapid.IntRange(0, 2).Draw(rt, "edited while starting") == 2 {
					step.WhileStarting = rapid.SliceOfN(change, 1, 3).Draw(rt, "changes while starting")
				}
			case "change":
				step.Change = change.Draw(rt, "change")
			}
			return step
		}), 2, 10).Draw(rt, "steps")
		var broken string
		proofTest(t, launcher, func(t *testing.T, h *proofNode) { broken = play(t, h, launcher, steps) })
		if broken != "" {
			rt.Fatal(broken)
		}
	})
}

func (fallbackModelsHost) AdmissionLauncherGroups(context.Context) ([]models.LauncherGroup, bool) {
	return nil, false
}
