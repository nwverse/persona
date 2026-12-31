//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// orcaChatPredecessor is an Orca chat as the node's bridge lists it: a runtime's session with no terminal that
// advertises session.close, on computer "mac", for a continuation that moves its to-do to "box".
const orcaChatPredecessor = "0f4e2c1a-9b7d-4e3f-8a6b-2d1c0e9f8a7b"

func orcaChatRow(status string, archived bool) proto.Session {
	closeable := true
	return proto.Session{
		SessionID: orcaChatPredecessor, Agent: "claude", Host: proto.EngineOrca, SourceKind: proto.SourceRuntime,
		SourceInstanceID: proto.EngineOrca, Status: status, Archived: archived, Cwd: "/w/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Close: &closeable},
	}
}

// crossComputerContinuation is a to-do whose Agent is row on "mac", with its brief, and the computer "box" the
// continuation moves it to.
func crossComputerContinuation(t *testing.T, row proto.Session) (*threadEnv, briefs.TaskBrief) {
	t.Helper()
	e := newThreadEnv(t, nil)
	e.sessions("mac", row)
	putTodo(e.s, Todo{ID: "todo_orca", Title: "Orca chat task", Origin: "m1",
		Agents: []TodoAgent{{MachineID: "mac", SessionID: row.SessionID, Agent: row.Agent}}})
	brief, err := e.s.ensureTaskBrief(context.Background(), todoNow(e.s, "todo_orca"))
	if err != nil {
		t.Fatal(err)
	}
	return e, brief
}

// predecessorLinked reports whether the to-do still has its Orca chat as an active Agent.
func predecessorLinked(e *threadEnv) bool {
	for _, a := range todoNow(e.s, "todo_orca").Agents {
		if a.MachineID == "mac" && a.SessionID == orcaChatPredecessor {
			return a.Active()
		}
	}
	return false
}

func continuationFailed(res string, err error, want string) bool {
	return strings.Contains(res, want) || err != nil && strings.Contains(err.Error(), want)
}

// #12475: a continuation that moves a to-do to another computer closes an Orca runtime predecessor through its
// advertised session.close, never terminal-only session.stop, whatever status its row last reported: interrupted,
// offline and archived are the runtime's cached words, not proof that its Agent stopped. The replacement starts on
// the target computer on the same to-do with the same brief once the close is confirmed.
func TestContinuationClosesRuntimePredecessorWhateverItsCachedStatus(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   string
		archived bool
	}{
		{"working", proto.StatusWorking, false},
		{"idle", proto.StatusIdle, false},
		{"interrupted", proto.StatusInterrupted, false},
		{"offline", proto.StatusOffline, false},
		{"archived", proto.StatusIdle, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, brief := crossComputerContinuation(t, orcaChatRow(tc.status, tc.archived))
			var stops, closes atomic.Int32
			e.f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) {
				stops.Add(1)
				return nil, &rpc.Error{Code: "no_terminal", Message: "this session belongs to another tool"}
			})
			e.f.answerNode("session.close", func(machine string, raw json.RawMessage) (any, error) {
				if machine != "mac" || !strings.Contains(string(raw), orcaChatPredecessor) {
					t.Errorf("session.close went to %s %s", machine, raw)
				}
				closes.Add(1)
				return map[string]any{"ok": true}, nil
			})

			res, err := runContinues(t, e, "todo_orca", "")
			if err != nil || strings.Contains(res, "dispatch failed") {
				t.Fatalf("continuation failed: %q %v", res, err)
			}
			old := waitForReplacementAgent(t, e, "todo_orca", orcaChatPredecessor)
			if old.ReleasedAt == nil || old.DismissedAt != nil {
				t.Fatalf("predecessor not released into history: %+v", old)
			}
			if closes.Load() != 1 || stops.Load() != 0 {
				t.Fatalf("close=%d stop=%d, want one confirmed close and no terminal stop", closes.Load(), stops.Load())
			}
			if todoCount(e.s) != 1 || len(e.f.started()) != 1 {
				t.Fatalf("continuation split or duplicated: todos=%d starts=%d", todoCount(e.s), len(e.f.started()))
			}
			for _, a := range todoNow(e.s, "todo_orca").Agents {
				if a.Active() && a.MachineID != "box" {
					t.Fatalf("replacement not on the target computer: %+v", a)
				}
			}
			if kept, ok := e.s.tbriefs.OfTodo(e.s, "todo_orca"); !ok || kept.ID != brief.ID {
				t.Fatalf("continuation replaced the brief: %+v", kept)
			}
		})
	}
}

// A close the runtime cannot confirm keeps the predecessor on its to-do and starts nothing: an error, an answer
// without its ok receipt, or a computer the hub lists but cannot reach. Retrying once the close is confirmed starts
// exactly one replacement on the original to-do and brief.
func TestContinuationKeepsRuntimePredecessorUntilCloseConfirmed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		answer func() (any, error)
		want   string
	}{
		{"no_receipt", proto.StatusWorking, func() (any, error) { return map[string]any{}, nil }, taskapp.ErrStopUnconfirmed.Error()},
		{"ok_false", proto.StatusIdle, func() (any, error) { return map[string]any{"ok": false}, nil }, taskapp.ErrStopUnconfirmed.Error()},
		{"runtime_away", proto.StatusOffline, func() (any, error) {
			return nil, &rpc.Error{Code: "runtime_away", Message: "the Orca runtime is disconnected"}
		}, "the Orca runtime is disconnected"},
		{"outcome_unknown", proto.StatusInterrupted, func() (any, error) {
			return nil, &rpc.Error{Code: "agent_session_operation_unknown", Message: "Orca did not say whether it closed"}
		}, "Orca did not say whether it closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, brief := crossComputerContinuation(t, orcaChatRow(tc.status, false))
			var confirmed atomic.Bool
			var closes atomic.Int32
			e.f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) {
				t.Error("terminal stop sent to a runtime session")
				return nil, &rpc.Error{Code: "no_terminal", Message: "this session belongs to another tool"}
			})
			e.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
				closes.Add(1)
				if confirmed.Load() {
					return map[string]any{"ok": true}, nil
				}
				return tc.answer()
			})

			res, err := runContinues(t, e, "todo_orca", "")
			if !continuationFailed(res, err, tc.want) {
				t.Fatalf("unconfirmed close reported as: %q %v", res, err)
			}
			if len(e.f.started()) != 0 || !predecessorLinked(e) {
				t.Fatalf("unconfirmed close released the predecessor or started a replacement: starts=%d agents=%+v",
					len(e.f.started()), todoNow(e.s, "todo_orca").Agents)
			}

			confirmed.Store(true)
			res, err = runContinues(t, e, "todo_orca", "")
			if err != nil || strings.Contains(res, "dispatch failed") {
				t.Fatalf("retry after a confirmed close failed: %q %v", res, err)
			}
			if old := waitForReplacementAgent(t, e, "todo_orca", orcaChatPredecessor); old.ReleasedAt == nil {
				t.Fatalf("predecessor not released after the confirmed close: %+v", old)
			}
			if closes.Load() != 2 || todoCount(e.s) != 1 || len(e.f.started()) != 1 {
				t.Fatalf("retry: closes=%d todos=%d starts=%d, want 2, 1 and 1", closes.Load(), todoCount(e.s), len(e.f.started()))
			}
			if kept, ok := e.s.tbriefs.OfTodo(e.s, "todo_orca"); !ok || kept.ID != brief.ID {
				t.Fatalf("retry replaced the brief: %+v", kept)
			}
		})
	}

	t.Run("unreachable_computer", func(t *testing.T) {
		e, _ := crossComputerContinuation(t, orcaChatRow(proto.StatusInterrupted, false))
		e.f.devices = []Device{
			{ID: "server", Name: "server", Online: true, Reachable: true},
			{ID: "mac", Name: "mac", Online: true, Reachable: false},
			{ID: "box", Name: "box", Online: true, Reachable: true},
		}
		var closes atomic.Int32
		e.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
			closes.Add(1)
			return map[string]any{"ok": true}, nil
		})
		stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todoNow(e.s, "todo_orca"))
		if err == nil || !strings.Contains(err.Error(), "its computer is unavailable") || len(stopped) != 0 {
			t.Fatalf("unreachable computer: stopped=%+v err=%v", stopped, err)
		}
		if closes.Load() != 0 || !predecessorLinked(e) {
			t.Fatalf("unreachable computer: closes=%d linked=%v", closes.Load(), predecessorLinked(e))
		}
	})
}

// A terminal predecessor keeps session.stop, and its receipt is required too: stopped false (it had already stopped)
// is a confirmation, an answer without stopped is not.
func TestContinuationTerminalStopNeedsItsReceipt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  map[string]any
		release bool
	}{
		{"stopped", map[string]any{"stopped": true}, true},
		{"already_stopped", map[string]any{"stopped": false}, true},
		{"no_receipt", map[string]any{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := crossComputerContinuation(t, proto.Session{SessionID: "pane-agent", Agent: "claude", PaneID: "%7",
				Status: proto.StatusWorking, Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Terminal: true}})
			var closes atomic.Int32
			e.f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) { return tc.answer, nil })
			e.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
				closes.Add(1)
				return map[string]any{"ok": true}, nil
			})
			stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todoNow(e.s, "todo_orca"))
			if closes.Load() != 0 {
				t.Fatal("a terminal predecessor was closed")
			}
			if tc.release != (err == nil && len(stopped) == 1) {
				t.Fatalf("stopped=%+v err=%v, want release=%v", stopped, err, tc.release)
			}
			if !tc.release && !errors.Is(err, taskapp.ErrStopUnconfirmed) {
				t.Fatalf("missing receipt reported as %v", err)
			}
		})
	}
}

// The continuation reads the session list without the to-do's locks. A link that moves the Agent to another to-do in
// that window is seen before the close, and nothing is stopped: the close never quits another task's Agent.
func TestContinuationRechecksOwnershipBeforeClose(t *testing.T) {
	e, _ := crossComputerContinuation(t, orcaChatRow(proto.StatusWorking, false))
	putTodo(e.s, Todo{ID: "todo_other", Title: "Other task", Origin: "m1"})
	var closes atomic.Int32
	e.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
		closes.Add(1)
		return map[string]any{"ok": true}, nil
	})
	var armed atomic.Bool
	armed.Store(true)
	e.f.beforeNodeCall(DeviceSessionsList, func(ctx context.Context, p DeviceCall) error {
		if p.Device == "mac" && armed.CompareAndSwap(true, false) {
			if err := e.s.linkTodoAgent(ctx, "todo_other", "mac", orcaChatPredecessor, "Other task", "/w/app", "claude"); err != nil {
				t.Errorf("concurrent relink: %v", err)
			}
		}
		return nil
	})
	stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todoNow(e.s, "todo_orca"))
	if armed.Load() {
		t.Fatal("the session list was never read")
	}
	if closes.Load() != 0 {
		t.Fatal("closed an Agent that now works for another to-do")
	}
	if err == nil && len(stopped) == 1 {
		// The recheck saw the move as this to-do's stale link (stopContinuedTaskAgents' other-owner case): it may let
		// the stale link go, but only because another to-do owns the session now.
		if owner := e.s.ActiveTodoOf("mac", orcaChatPredecessor); owner != "todo_other" {
			t.Fatalf("released without the new owner: %q", owner)
		}
		return
	}
	if err == nil {
		t.Fatalf("stopped=%+v with no error", stopped)
	}
	if owner := e.s.ActiveTodoOf("mac", orcaChatPredecessor); owner != "todo_other" {
		t.Fatalf("relink lost: owner %q", owner)
	}
}

// While the close is in flight the session's membership is held: neither a link by hand nor an automatic one (here
// a spawned session's, to a to-do whose predecessor sits on a closed to-do, so no open to-do owns it) can rebind it,
// and the hold ends with the close, success or not.
func TestContinuationHoldsMembershipWhileClosing(t *testing.T) {
	for _, closeOK := range []bool{true, false} {
		name := "close_confirmed"
		if !closeOK {
			name = "close_refused"
		}
		t.Run(name, func(t *testing.T) {
			e, _ := crossComputerContinuation(t, orcaChatRow(proto.StatusWorking, false))
			done := time.Now().UTC().Add(-time.Minute)
			cur := todoNow(e.s, "todo_orca")
			cur.DoneAt = &done // a closed to-do, continued: no open to-do owns its Agent's session
			putTodo(e.s, cur)
			putTodo(e.s, Todo{ID: "todo_other", Title: "Other task", Origin: "m1"})
			var during atomic.Bool
			e.f.beforeNodeCall("session.close", func(ctx context.Context, p DeviceCall) error {
				during.Store(true)
				if err := e.s.linkTodoAgent(ctx, "todo_other", "mac", orcaChatPredecessor, "Other", "/w/app", "claude"); !errors.Is(err, errHandoffAgentHeld) {
					t.Errorf("link by hand during the close: %v, want the handoff hold", err)
				}
				spawned := orcaChatRow(proto.StatusWorking, false)
				spawned.SpawnFrom = "todo_other@mac/parent"
				e.s.autoLinkTodos("mac", []proto.Session{spawned}, ctx)
				if owner := e.s.ActiveTodoOf("mac", orcaChatPredecessor); owner == "todo_other" {
					t.Error("automatic link rebound the session during its close")
				}
				return nil
			})
			e.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
				if closeOK {
					return map[string]any{"ok": true}, nil
				}
				return nil, &rpc.Error{Code: "runtime_away", Message: "the Orca runtime is disconnected"}
			})
			_, err := e.s.stopContinuedTaskAgents(context.Background(), todoNow(e.s, "todo_orca"))
			if !during.Load() {
				t.Fatal("no close was sent")
			}
			if closeOK != (err == nil) {
				t.Fatalf("close ok=%v, err=%v", closeOK, err)
			}
			if err := e.s.linkTodoAgent(context.Background(), "todo_other", "mac", orcaChatPredecessor, "Other", "/w/app", "claude"); err != nil {
				t.Fatalf("hold outlived the close: %v", err)
			}
		})
	}
}

// holdHandoffAgent takes the hold only for this to-do's current, active link of a session no other open to-do owns,
// once at a time.
func TestHoldHandoffAgent(t *testing.T) {
	e, _ := crossComputerContinuation(t, orcaChatRow(proto.StatusWorking, false))
	a := todoNow(e.s, "todo_orca").Agents[0]

	release, err := e.s.todos.holdHandoffAgent("todo_orca", a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.todos.holdHandoffAgent("todo_orca", a); err == nil {
		t.Fatal("a second continuation held the same session")
	}
	release()
	if release, err = e.s.todos.holdHandoffAgent("todo_orca", a); err != nil {
		t.Fatalf("hold not released: %v", err)
	}
	release()

	stale := a
	stale.LinkedAt = a.LinkedAt.Add(-time.Hour)
	if _, err := e.s.todos.holdHandoffAgent("todo_orca", stale); err == nil {
		t.Fatal("held a link the to-do no longer has")
	}
	putTodo(e.s, Todo{ID: "todo_other", Title: "Other task", Origin: "m1"})
	mustDo(t, e.s.linkTodoAgent(context.Background(), "todo_other", "mac", orcaChatPredecessor, "Other", "/w/app", "claude"))
	if _, err := e.s.todos.holdHandoffAgent("todo_orca", a); err == nil {
		t.Fatal("held a session another to-do owns now")
	}
}
