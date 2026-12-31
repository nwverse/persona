package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type taskTestConn struct {
	mu             sync.Mutex
	owner          Owner
	policy         execpolicy.PolicyStore
	resident       *Resident
	state          *record.Store
	hub            map[string]recordtest.Row
	recoveryClosed bool
	notifyCount    int
}

func newTaskTestConn(t *testing.T, res *Resident) *taskTestConn {
	t.Helper()
	hub := map[string]recordtest.Row{}
	c := &taskTestConn{
		resident: res,
		hub:      hub,
	}
	c.state = recordtest.New(nil)
	recordtest.OnSave(c.state, func(id string, v recordtest.Row) {
		c.mu.Lock()
		c.hub[id] = v
		c.mu.Unlock()
	})
	return c
}

func (c *taskTestConn) AssistantLog(string, ...any) {}

func (c *taskTestConn) seat() Seat {
	return NewSeat(c.resident, c, &c.owner, &c.policy)
}

func (c *taskTestConn) ownerOf(p *Process) *taskTestConn {
	if on, ok := p.Connection().(*taskTestConn); ok && on != nil {
		return on
	}
	return c
}

func (c *taskTestConn) commitTasks(p *Process, change TaskChange) {
	for here := false; !here; {
		o := c.ownerOf(p)
		here = o.state.CommitProcessTasks(p.ID(), func(recorded bool) (recordwire.AssistantLaunch, []string, bool, bool) {
			o.mu.Lock()
			tasks, save, applied := o.seat().ChangeTasks(p, change, recorded, o.recoveryClosed)
			o.mu.Unlock()
			return LaunchOf(p, p.ID()), tasks, save, applied
		})
	}
}

func (c *taskTestConn) commitRead(p *Process, revision uint64, tasks []string, err error) {
	read := NewTaskListRead(revision, tasks, err)
	c.ownerOf(p).commitTasks(p, TasksObserved(read))
	_, changed := read.Outcome()
	if changed {
		o := c.ownerOf(p)
		o.mu.Lock()
		o.notifyCount++
		o.mu.Unlock()
	}
}

func (c *taskTestConn) clearTasks(id string) {
	c.mu.Lock()
	p := c.owner.Session(id)
	c.mu.Unlock()
	c.state.SetAssistantTasks(LaunchOf(p, id), nil)
}

func (c *taskTestConn) handOver() {
	c.mu.Lock()
	c.recoveryClosed = true
	c.seat().HandOver()
	c.mu.Unlock()
}

func (c *taskTestConn) takeOver() []*Process {
	c.mu.Lock()
	defer c.mu.Unlock()
	adopted, _ := c.seat().TakeOver()
	return adopted
}

func (c *taskTestConn) takeStoppedTasks() (stopped []recordwire.AssistantLaunch) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.recoveryClosed {
		return nil
	}
	for id, p := range c.seat().TakeStopped() {
		stopped = append(stopped, LaunchOf(p, id))
	}
	return stopped
}

func (c *taskTestConn) hubRow(id string) (recordtest.Row, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.hub[id]
	return r, ok
}

type taskWireSink struct {
	mu    sync.Mutex
	onReq func([]byte) error
}

func (s *taskWireSink) Write(b []byte) (int, error) {
	s.mu.Lock()
	fn := s.onReq
	s.mu.Unlock()
	if fn != nil {
		if err := fn(slices.Clone(b)); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func (s *taskWireSink) Close() error { return nil }

func installCodexTaskProc(t *testing.T, c *taskTestConn, id string, initial []string) (*Process, *CodexConn, <-chan agentexec.CodexMessage) {
	t.Helper()
	requests := make(chan agentexec.CodexMessage, 8)
	sink := &taskWireSink{}
	p := newProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "codex", Launcher: "codex", Cwd: "/home/u/.persona/assistant", Stdin: sink})
	p.WatchedOn(nil, nil, false)
	if len(initial) > 0 {
		p.mu.Lock()
		p.tasks = slices.Clone(initial)
		p.mu.Unlock()
	}
	c.mu.Lock()
	c.seat().Publish(p)
	c.mu.Unlock()
	conn := NewCodexConn(p, agentexec.CodexLink{Key: "codex-" + id, Thread: id}, nil)
	sink.mu.Lock()
	sink.onReq = func(frame []byte) error {
		var m agentexec.CodexMessage
		if err := json.Unmarshal(frame, &m); err != nil {
			return err
		}
		// Answer #50739 initial queue projection checks cleanly without polluting the background-terminal channel.
		if m.Method == "thread/queue/list" {
			go conn.Receive(agentexec.CodexMessage{ID: m.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
			return nil
		}
		requests <- m
		return nil
	}
	sink.mu.Unlock()
	recordtest.Put(c.state, id, recordtest.Row{Launcher: "codex", Cwd: "/home/u/.persona/assistant", Tasks: slices.Clone(initial)})
	return p, conn, requests
}

func nextReq(t *testing.T, ch <-chan agentexec.CodexMessage, method string) agentexec.CodexMessage {
	t.Helper()
	select {
	case m := <-ch:
		if m.Method != method {
			t.Fatalf("request method = %q, want %q", m.Method, method)
		}
		return m
	case <-time.After(3 * time.Second):
		t.Fatalf("no %s request", method)
		return agentexec.CodexMessage{}
	}
}

func awaitSyncDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Codex task sync did not finish")
	}
}

func assertInventory(t *testing.T, c *taskTestConn, p *Process, want []string, observed bool, revision uint64) {
	t.Helper()
	p.mu.Lock()
	gotTasks, gotObs, gotRev := slices.Clone(p.tasks), p.tasksObserved, p.tasksRevision
	p.mu.Unlock()
	if !slices.Equal(gotTasks, want) || gotObs != observed || gotRev != revision {
		t.Fatalf("proc tasks=%v observed=%v rev=%d, want tasks=%v observed=%v rev=%d", gotTasks, gotObs, gotRev, want, observed, revision)
	}
	st, _ := recordtest.Get(c.state, p.ID())
	hub, _ := c.hubRow(p.ID())
	if !slices.Equal(st.Tasks, want) || !slices.Equal(hub.Tasks, want) {
		t.Fatalf("record=%v hub=%v, want %v", st.Tasks, hub.Tasks, want)
	}
}

func TestCodexTaskSyncTimeoutReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTaskTestConn(t, nil)
		p, conn, requests := installCodexTaskProc(t, c, "thread-1", []string{"watch CI"})
		defer close(p.exitCh)

		started := time.Now()
		done := ScheduleTaskSync(p, true, c.commitRead)
		nextReq(t, requests, "thread/backgroundTerminals/list")
		select {
		case <-done:
		case <-time.After(TaskSyncTimeout + time.Second):
			t.Fatal("an unanswered list left task sync blocked")
		}
		if elapsed := time.Since(started); elapsed != TaskSyncTimeout {
			t.Fatalf("task sync finished after %s, want %s", elapsed, TaskSyncTimeout)
		}
		assertInventory(t, c, p, []string{"watch CI"}, false, 1)
		p.mu.Lock()
		inFlight := p.tasksSyncDone != nil
		p.mu.Unlock()
		if inFlight {
			t.Fatal("timed out list left a worker registered")
		}

		done = ScheduleTaskSync(p, true, c.commitRead)
		list := nextReq(t, requests, "thread/backgroundTerminals/list")
		conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
		awaitSyncDone(t, done)
		assertInventory(t, c, p, nil, true, 2)
	})
}

func waitForGoroutine(t *testing.T, status, frame string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		for block := range strings.SplitSeq(string(buf[:n]), "\n\n") {
			if strings.Contains(block, status) && strings.Contains(block, frame) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for goroutine %s at %s", status, frame)
		}
		<-tick.C
	}
}

func TestModeWritePreservesConcurrentCodexTasks(t *testing.T) {
	c := newTaskTestConn(t, nil)
	p, _, _ := installCodexTaskProc(t, c, "thread-mode", []string{"watch CI"})
	want := []string{"terminal observed while changing modes"}
	writing, release, written, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(written)
		c.state.CommitProcessTasks(p.ID(), func(bool) (recordwire.AssistantLaunch, []string, bool, bool) {
			close(writing)
			<-release
			return LaunchOf(p, p.ID()), want, true, true
		})
	}()
	<-writing
	go func() {
		c.state.SaveModes(p.ID(), "", "plan", "high", "", true, false)
		close(done)
	}()
	waitForGoroutine(t, "sync.Mutex.Lock", "record.(*Store).SaveModes")
	close(release)
	<-written
	<-done
	st, exists := recordtest.Get(c.state, p.ID())
	saved, persisted := c.hubRow(p.ID())
	if !exists || !persisted {
		t.Fatal("mode write lost the session record")
	}
	for _, row := range []recordtest.Row{st, saved} {
		if !slices.Equal(row.Tasks, want) || row.AppMode != "plan" || !row.AppModeExplicit || row.AppEffort != "high" {
			t.Fatalf("concurrent mode and task writes did not merge: %+v", row)
		}
	}
}

func TestTheRecordKeepsTheListTheProcessTookLast(t *testing.T) {
	c := newTaskTestConn(t, nil)
	p, _, _ := installCodexTaskProc(t, c, "thread-order", []string{"watch CI"})
	for round := range 500 {
		var reports sync.WaitGroup
		for _, raw := range []string{`[]`, `[{"description":"watch CI"}]`, `[{"description":"build"}]`} {
			reports.Go(func() {
				s := NewTaskSnapshot(json.RawMessage(raw))
				c.commitTasks(p, TasksObserved(s))
			})
		}
		reports.Wait()
		p.mu.Lock()
		got := slices.Clone(p.tasks)
		p.mu.Unlock()
		st, _ := recordtest.Get(c.state, p.ID())
		hub, _ := c.hubRow(p.ID())
		if !slices.Equal(st.Tasks, got) || !slices.Equal(hub.Tasks, got) {
			t.Fatalf("round %d: proc=%v record=%v hub=%v", round, got, st.Tasks, hub.Tasks)
		}
	}
}

func TestCodexTaskSyncCannotReviveCleanedTasks(t *testing.T) {
	for _, name := range []string{"late list", "late error", "while clean pending"} {
		t.Run(name, func(t *testing.T) {
			c := newTaskTestConn(t, nil)
			p, conn, requests := installCodexTaskProc(t, c, "thread-clean", []string{"watch CI"})
			syncDone := ScheduleTaskSync(p, true, c.commitRead)
			list := nextReq(t, requests, "thread/backgroundTerminals/list")
			cleaned := make(chan error, 1)
			go func() { cleaned <- conn.CleanBackgroundTerminals(t.Context()) }()
			clean := nextReq(t, requests, "thread/backgroundTerminals/clean")
			if name == "while clean pending" {
				conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
				awaitSyncDone(t, syncDone)
				assertInventory(t, c, p, []string{"watch CI"}, false, 1)

				syncDone = ScheduleTaskSync(p, true, c.commitRead)
				duringClean := nextReq(t, requests, "thread/backgroundTerminals/list")
				conn.Receive(agentexec.CodexMessage{ID: duringClean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
				awaitSyncDone(t, syncDone)
				assertInventory(t, c, p, []string{"watch CI"}, false, 1)
			}
			conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
			if err := <-cleaned; err != nil {
				t.Fatal(err)
			}
			assertInventory(t, c, p, []string{"watch CI"}, false, 2)
			if name != "while clean pending" {
				reply := agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"stale inventory"}]}`))}
				if name == "late error" {
					reply.Error = &nodeproto.CodexError{Code: -32000, Message: "old inventory request failed"}
				}
				conn.Receive(reply)
				awaitSyncDone(t, syncDone)
				assertInventory(t, c, p, []string{"watch CI"}, false, 2)
			}
			syncDone = ScheduleTaskSync(p, true, c.commitRead)
			list = nextReq(t, requests, "thread/backgroundTerminals/list")
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
			awaitSyncDone(t, syncDone)
			assertInventory(t, c, p, nil, true, 3)
		})
	}
}

func TestCodexStopCannotReviveForgottenTasks(t *testing.T) {
	c := newTaskTestConn(t, nil)
	p, conn, requests := installCodexTaskProc(t, c, "thread-stop", []string{"watch CI"})
	syncDone := ScheduleTaskSync(p, true, c.commitRead)
	list := nextReq(t, requests, "thread/backgroundTerminals/list")
	stopped := make(chan error, 1)
	go func() {
		_, err := StopLocalProcessTasks(
			t.Context(), p,
			func() {},
			func() { c.clearTasks(p.ID()) },
			func(*Process) int { return 0 },
			func() {},
		)
		stopped <- err
	}()
	clean := nextReq(t, requests, "thread/backgroundTerminals/clean")
	conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	c.commitTasks(p, TurnInterrupted(false))
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"stale inventory"}]}`))})
	awaitSyncDone(t, syncDone)
	assertInventory(t, c, p, nil, false, 3)
}

func TestCodexSyncTasksReportsObservedNonemptyInventory(t *testing.T) {
	c := newTaskTestConn(t, nil)
	p, conn, requests := installCodexTaskProc(t, c, "thread-nonempty", []string{"watch CI"})
	synced := make(chan bool, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() { synced <- SyncTasks(ctx, p, c.commitRead) }()
	list := nextReq(t, requests, "thread/backgroundTerminals/list")
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"watch another run"}]}`))})
	if !<-synced {
		t.Fatal("SyncTasks rejected a fresh nonempty inventory")
	}
	assertInventory(t, c, p, []string{"后台命令：watch another run"}, true, 1)
}

func TestCodexTaskSyncFollowsKeeperOwnerAndAdoption(t *testing.T) {
	for _, timing := range []string{"during handover gap", "after adoption", "in-flight adoption"} {
		t.Run(timing, func(t *testing.T) {
			res := NewResident(NewRecoveries(), NewWarmPool())
			first := newTaskTestConn(t, res)
			next := newTaskTestConn(t, res)
			p, conn, requests := installCodexTaskProc(t, first, "thread-keep", []string{"watch CI"})
			row, _ := first.hubRow(p.ID())
			recordtest.Put(next.state, p.ID(), row)

			done := ScheduleTaskSync(p, true, first.commitRead)
			list := nextReq(t, requests, "thread/backgroundTerminals/list")
			reply := agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"new CI command"}]}`))}
			want := []string{"后台命令：new CI command"}

			first.handOver()
			if timing == "during handover gap" {
				conn.Receive(reply)
				awaitSyncDone(t, done)
				tasks, revision, err := p.ObservedTasks()
				if err != nil || revision != 1 || !slices.Equal(tasks, want) {
					t.Fatalf("keeper did not accept list: %v rev=%d err=%v", tasks, revision, err)
				}
			}
			var release func()
			if timing == "in-flight adoption" {
				release = recordtest.HoldWrites(first.state)
				defer release()
				conn.Receive(reply)
				waitForGoroutine(t, "sync.Mutex.Lock", "assistant.(*taskTestConn).commitTasks(")
			}

			adopted := next.takeOver()
			if len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("adopted %v, want original process", adopted)
			}
			next.commitTasks(p, TasksTakenOver(next))
			refreshDone := ScheduleTaskSync(p, false, next.commitRead)
			if release != nil {
				release()
			}
			if timing == "after adoption" {
				conn.Receive(reply)
			}
			refresh := nextReq(t, requests, "thread/backgroundTerminals/list")
			if timing == "during handover gap" || timing == "in-flight adoption" {
				assertInventory(t, next, p, want, true, 1)
				conn.Receive(agentexec.CodexMessage{ID: refresh.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "refresh unavailable"}})
				awaitSyncDone(t, refreshDone)
				assertInventory(t, next, p, want, false, 2)
			} else {
				reply.ID = refresh.ID
				conn.Receive(reply)
				awaitSyncDone(t, refreshDone)
				assertInventory(t, next, p, want, true, 2)
			}
			oldRow, _ := first.hubRow(p.ID())
			if !slices.Equal(oldRow.Tasks, []string{"watch CI"}) {
				t.Fatalf("task reply wrote to old owner: %v", oldRow.Tasks)
			}
		})
	}
}

func TestCodexFailedStopFollowsExactKeeperProcess(t *testing.T) {
	for _, timing := range []string{"kept", "adopted", "replaced after adoption"} {
		t.Run(timing, func(t *testing.T) {
			res := NewResident(NewRecoveries(), NewWarmPool())
			old := newTaskTestConn(t, res)
			next := newTaskTestConn(t, res)
			p, conn, requests := installCodexTaskProc(t, old, "thread-failstop", []string{"watch CI"})
			oldRow, _ := old.hubRow(p.ID())
			stopped := make(chan error, 1)
			go func() {
				p.StopsTasks()
				err := p.Codex().CleanBackgroundTerminals(t.Context())
				if err != nil {
					p.Stop()
				}
				old.commitTasks(p, TurnInterrupted(err != nil))
				stopped <- nil
			}()
			clean := nextReq(t, requests, "thread/backgroundTerminals/clean")
			old.handOver()

			var replacement *Process
			if timing != "kept" {
				recordtest.Put(next.state, p.ID(), oldRow)
				adopted := next.takeOver()
				if len(adopted) != 1 || adopted[0] != p {
					t.Fatalf("adopted %v, want original process", adopted)
				}
				if timing == "replaced after adoption" {
					replacement = newProcess(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID())})
					next.mu.Lock()
					next.owner.Register(p.ID(), "", replacement)
					next.seat().Keep(replacement)
					next.mu.Unlock()
					recordtest.Edit(next.state, p.ID(), func(st *recordtest.Row) bool { st.Tasks = []string{"replacement task"}; return true })
				}
			}
			conn.Receive(agentexec.CodexMessage{ID: clean.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "cleanup refused"}})
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}
			if timing == "kept" {
				if adopted := next.takeOver(); len(adopted) != 0 {
					t.Fatalf("failed Stop left keeper able to adopt %v", adopted)
				}
				recordtest.Load(next.state, map[string]recordtest.Row{p.ID(): oldRow})
				next.state.ClearStoppedTasks(next.takeStoppedTasks)
			}
			if !p.Stopped() || next.owner.Session(p.ID()) != replacement {
				t.Fatal("failed Stop did not stop and detach exact process")
			}
			var want []string
			if replacement != nil {
				want = []string{"replacement task"}
			}
			st, exists := recordtest.Get(next.state, p.ID())
			hub, persisted := next.hubRow(p.ID())
			if !exists || !persisted || !slices.Equal(st.Tasks, want) || !slices.Equal(hub.Tasks, want) {
				t.Fatalf("failed Stop ledger: state=%v hub=%v, want %v", st.Tasks, hub.Tasks, want)
			}
		})
	}
}

func TestTaskWritesFollowTheProcessOwner(t *testing.T) {
	const threadID = "019a0000-2000-7000-8000-333333333399"
	check := func(tb rapid.TB, w codexapptest.TaskOwner, steps []codexapptest.TaskStep) {
		var conns []*taskTestConn
		var procs []*Process
		var res *Resident
		if !w.Standalone {
			res = NewResident(NewRecoveries(), NewWarmPool())
		}
		answers := make(chan string, 1)
		cur := func() *taskTestConn { return conns[len(conns)-1] }
		w.Check(tb, codexapptest.TaskNodes{
			Connect: func() {
				c := newTaskTestConn(t, res)
				rec := recordtest.Row{Launcher: "claude", Cwd: "/home/u/.persona/assistant"}
				if len(conns) > 0 {
					rec, _ = recordtest.Get(cur().state, threadID)
				}
				recordtest.Put(c.state, threadID, rec)
				conns = append(conns, c)
				if res != nil {
					for _, p := range c.takeOver() {
						if p.Codex() != nil {
							ScheduleTaskSync(p, false, c.commitRead)
						}
						c.commitTasks(p, TasksTakenOver(c))
					}
				}
			},
			Leave: func() { cur().handOver() },
			Start: func() {
				sink := &taskWireSink{}
				p := newProcess(agentexec.ProcessStart{ID: threadID, Agent: map[bool]string{true: "codex", false: "claude"}[w.Codex], Stdin: sink})
				p.WatchedOn(nil, nil, false)
				if w.Codex {
					cur().seat().Connects(p)
					conn := NewCodexConn(p, agentexec.CodexLink{Key: fmt.Sprint("codex-", len(procs)), Thread: threadID}, nil)
					sink.mu.Lock()
					sink.onReq = func(request []byte) error {
						var m agentexec.CodexMessage
						if json.Unmarshal(request, &m) != nil || len(answers) == 0 {
							return errors.New("unexpected codex read")
						}
						go conn.Receive(agentexec.CodexMessage{ID: m.ID, Result: agentexec.CodexPayload(json.RawMessage(<-answers))})
						return nil
					}
					sink.mu.Unlock()
				}
				cur().mu.Lock()
				cur().seat().Publish(p)
				cur().mu.Unlock()
				procs = append(procs, p)
			},
			LetGo: func() {
				cur().mu.Lock()
				p := cur().owner.Take(threadID)
				cur().seat().Forget(p, false)
				cur().mu.Unlock()
			},
			Clear: func() { cur().clearTasks(threadID) },
			Report: func(process int, line string) <-chan struct{} {
				p := procs[process]
				if w.Codex {
					answers <- line
					return ScheduleTaskSync(p, true, cur().commitRead)
				}
				done := make(chan struct{})
				first := conns[0]
				go func() {
					defer close(done)
					var ev struct {
						Subtype string          `json:"subtype"`
						Tasks   json.RawMessage `json:"tasks"`
					}
					_ = json.Unmarshal([]byte(line), &ev)
					if ev.Subtype == "task_started" || ev.Subtype == "task_updated" || ev.Subtype == "task_notification" {
						first.commitTasks(p, TasksObserved(NewTaskEvent(ev.Subtype, []byte(line))))
						return
					}
					s := NewTaskSnapshot(ev.Tasks)
					first.commitTasks(p, TasksObserved(s))
				}()
				return done
			},
			Hold:  func() func() { return recordtest.HoldWrites(cur().state) },
			Held:  func() { waitForGoroutine(t, "sync.Mutex.Lock", "assistant.(*taskTestConn).commitTasks(") },
			Await: func(done <-chan struct{}) { awaitSyncDone(t, done) },
			Tasks: func(process int) []string {
				p := procs[process]
				p.mu.Lock()
				reading := p.tasksSyncDone
				p.mu.Unlock()
				if reading != nil {
					awaitSyncDone(t, reading)
				}
				p.mu.Lock()
				defer p.mu.Unlock()
				return slices.Clone(p.tasks)
			},
			Record: func(connection int) (here, hub []string) {
				st, _ := recordtest.Get(conns[connection].state, threadID)
				h, _ := conns[connection].hubRow(threadID)
				return st.Tasks, h.Tasks
			},
		}, steps)
	}
	for _, w := range []codexapptest.TaskOwner{{}, {Standalone: true}, {Codex: true}, {Codex: true, Standalone: true}} {
		t.Run(fmt.Sprintf("codex=%t standalone=%t", w.Codex, w.Standalone), func(t *testing.T) {
			for name, steps := range w.Examples() {
				t.Run(name, func(t *testing.T) { check(t, w, steps) })
			}
			steps := rapid.SliceOfN(rapid.SampledFrom(w.Steps()), 1, 10)
			t.Run("any order", func(t *testing.T) {
				rapid.Check(t, func(rt *rapid.T) { check(rt, w, steps.Draw(rt, "steps")) })
			})
		})
	}
}

func TestAssistantBackgroundTasksReapOmittedListAndMetadata(t *testing.T) {
	c := newTaskTestConn(t, nil)
	const id = "11111111-2222-3333-4444-555555555555"
	cwd := identity.AssistantDir(t.TempDir())
	p := newProcess(agentexec.ProcessStart{ID: id, Cwd: cwd, Launcher: "claude"})
	c.mu.Lock()
	c.seat().Publish(p)
	c.mu.Unlock()
	recordtest.Put(c.state, id, recordtest.Row{Launcher: "claude", Cwd: cwd})

	s := NewTaskSnapshot(json.RawMessage(`[{"task_id":"b1","task_type":"local_bash","description":"Sleep 23 minutes"}]`))
	c.commitTasks(p, TasksObserved(s))
	if st, _ := recordtest.Get(c.state, id); len(st.Tasks) != 1 || st.Tasks[0] != "Sleep 23 minutes" {
		t.Fatalf("remembered tasks %v", st.Tasks)
	}
	if p.Reapable(time.Now().Add(IdleTimeout + time.Minute)) {
		t.Fatal("idle process with background task was reaped")
	}
	if !p.Reapable(time.Now().Add(TaskMaxIdle + time.Minute)) {
		t.Fatal("process idle past TaskMaxIdle should be reapable")
	}
	// Omitted/malformed event list must not erase active work or mark empty observed.
	bad := NewTaskSnapshot(nil)
	c.commitTasks(p, TasksObserved(bad))
	if _, _, err := p.ObservedTasks(); err == nil {
		t.Fatal("omitted event list became observed empty")
	}
	p.mu.Lock()
	kept := slices.Clone(p.tasks)
	p.mu.Unlock()
	if len(kept) != 1 {
		t.Fatalf("omitted event list erased active work: %v", kept)
	}
	// Empty list clears tasks and restores idle reapability.
	empty := NewTaskSnapshot(json.RawMessage(`[]`))
	c.commitTasks(p, TasksObserved(empty))
	if !p.Reapable(time.Now().Add(IdleTimeout + time.Minute)) {
		t.Fatal("finished tasks still prevented reaping")
	}
	if st, _ := recordtest.Get(c.state, id); len(st.Tasks) != 0 {
		t.Fatalf("finished tasks still remembered: %v", st.Tasks)
	}

	// CommitTasks fills missing launch metadata from process.
	c2 := newTaskTestConn(t, nil)
	p2 := newProcess(agentexec.ProcessStart{ID: "conv-1", Cwd: cwd, Launcher: "codex"})
	p2.mu.Lock()
	p2.tasks = []string{"watch a build"}
	p2.mu.Unlock()
	c2.mu.Lock()
	c2.seat().Publish(p2)
	c2.mu.Unlock()
	recordtest.Put(c2.state, "conv-1", recordtest.Row{Tasks: []string{"watch a build"}})
	c2.commitTasks(p2, TasksTakenOver(c2))
	if row, _ := c2.hubRow("conv-1"); row.Cwd != cwd || row.Launcher != "codex" || !slices.Equal(row.Tasks, []string{"watch a build"}) {
		t.Fatalf("missing launch metadata not restored: %+v", row)
	}
}

func TestCodexDetachForRestartInventoryEvidence(t *testing.T) {
	// Covers DetachForRestart checks for new turn, obsolete empty revision, unobserved, sync in flight, replacement, and valid empty revision.
	c := newTaskTestConn(t, nil)
	p, conn, requests := installCodexTaskProc(t, c, "thread-detach", nil)

	// New turn entered blocks ordinary detach even when inventory is empty.
	c.commitRead(p, 0, []string{}, nil)
	_, rev, err := p.ObservedTasks()
	if err != nil {
		t.Fatal(err)
	}
	conn.mu.Lock()
	conn.turnID = "new-turn"
	conn.mu.Unlock()
	if c.owner.DetachForRestart(p, &rev, false) || c.owner.Session(p.ID()) != p {
		t.Fatal("ordinary detach succeeded while a turn was active")
	}
	conn.mu.Lock()
	conn.turnID = ""
	conn.mu.Unlock()

	// New empty revision invalidates prior revision token.
	c.commitRead(p, rev, []string{}, nil)
	if c.owner.DetachForRestart(p, &rev, false) || c.owner.Session(p.ID()) != p {
		t.Fatal("detach accepted obsolete empty revision")
	}
	rev++

	// Sync in flight blocks detach even with matching revision.
	done := ScheduleTaskSync(p, true, c.commitRead)
	list := nextReq(t, requests, "thread/backgroundTerminals/list")
	if c.owner.DetachForRestart(p, &rev, true) {
		t.Fatal("detach succeeded while sync was in flight")
	}
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
	awaitSyncDone(t, done)

	// Unobserved inventory blocks detach.
	p.InvalidateUpdateTasks()
	_, badRev, _ := p.ObservedTasks()
	if c.owner.DetachForRestart(p, &badRev, true) {
		t.Fatal("detach succeeded with unobserved inventory")
	}

	// Fresh explicitly empty revision detaches cleanly.
	c.commitRead(p, badRev, []string{}, nil)
	_, freshRev, err := p.ObservedTasks()
	if err != nil {
		t.Fatal(err)
	}
	if !c.owner.DetachForRestart(p, &freshRev, false) || c.owner.Session(p.ID()) != nil {
		t.Fatal("detach rejected matching explicitly empty idle process")
	}
}

func TestStopLocalProcessTasksAgyStopAndRuntimeRefusal(t *testing.T) {
	ctx := i18n.With(context.Background(), i18n.En)

	// Context propagation for stopped background tasks.
	withTasks := WithStoppedBackgroundTasks(ctx, []string{"make test"})
	if got := StoppedBackgroundTasksFrom(withTasks); !slices.Equal(got, []string{"make test"}) {
		t.Fatalf("StoppedBackgroundTasksFrom = %v", got)
	}
	if StoppedBackgroundTasksFrom(WithStoppedBackgroundTasks(ctx, nil)) != nil {
		t.Fatal("empty stopped tasks should not attach value")
	}

	// Busy process is refused by StopLocalProcessTasks.
	busyProc := newProcess(agentexec.ProcessStart{ID: "s-busy"})
	busyProc.HoldTurn()
	if _, err := StopLocalProcessTasks(ctx, busyProc, func() {}, func() {}, func(*Process) int { return 0 }, func() {}); err == nil {
		t.Fatal("busy process stop should be refused")
	}

	// Idle process with background tasks stops cleanly and returns task names.
	idleProc := newProcess(agentexec.ProcessStart{ID: "s-idle"})
	idleProc.Observe(NewTaskSnapshot(json.RawMessage(`[{"task_id":"t1","task_type":"shell","description":"watch build"}]`)), true, false)
	var canceled, forgotten, waited, notified bool
	names, err := StopLocalProcessTasks(
		ctx, idleProc,
		func() { canceled = true },
		func() { forgotten = true },
		func(*Process) int { waited = true; return 0 },
		func() { notified = true },
	)
	if err != nil || !canceled || !forgotten || !waited || !notified || !slices.Equal(names, []string{"watch build"}) {
		t.Fatalf("StopLocalProcessTasks = (%v, %v) flags=%v/%v/%v/%v", names, err, canceled, forgotten, waited, notified)
	}

	// StopAgyBackgroundTasks refuses active foreground turn and forwards stop_background for idle background work.
	row := proto.Session{
		SessionID:  "agy-1",
		Status:     proto.StatusDone,
		Background: []proto.BackgroundTask{{ID: "t1", Kind: proto.BackgroundTaskKindShell, Description: "make check"}},
	}
	if _, err := StopAgyBackgroundTasks(ctx, "agy-1", proto.Session{Status: proto.StatusWorking}, true, func(context.Context, json.RawMessage) error {
		t.Fatal("sendNow called while foreground turn active")
		return nil
	}); err == nil {
		t.Fatal("expected busy refusal while agy foreground turn active")
	}
	var sentParams string
	agyNames, err := StopAgyBackgroundTasks(ctx, "agy-1", row, false, func(_ context.Context, raw json.RawMessage) error {
		sentParams = string(raw)
		return nil
	})
	if err != nil || !strings.Contains(sentParams, `"stop_background":true`) || !slices.Equal(agyNames, []string{"make check"}) {
		t.Fatalf("StopAgyBackgroundTasks = (%v, %v) params=%s", agyNames, err, sentParams)
	}

	// RuntimeBackgroundRefusal decorates background-held busy errors and leaves other errors intact.
	other := errors.New("plain error")
	if got := RuntimeBackgroundRefusal(ctx, other, row.Background); got != other {
		t.Fatalf("non-busy error altered: %v", got)
	}
	bgErr := &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy", Data: json.RawMessage(`{"reason":"background_tasks"}`)}
	decorated := RuntimeBackgroundRefusal(ctx, bgErr, row.Background)
	if decorated == nil || !strings.Contains(decorated.Error(), "make check") {
		t.Fatalf("RuntimeBackgroundRefusal = %v", decorated)
	}

	// RunningSubagentSet collects only matching IDs.
	set := RunningSubagentSet([]string{"a", "b"}, func(id string) bool { return id == "b" })
	if len(set) != 1 || !set["b"] {
		t.Fatalf("RunningSubagentSet = %v", set)
	}
}
