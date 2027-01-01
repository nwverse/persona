package assistant

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWithIdleProcessRejectsReplacedGeneration(t *testing.T) {
	var o Owner
	const testThread = "thread"
	old := NewProcess(agentexec.ProcessStart{ID: testThread, Agent: "codex"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	o.Register(testThread, "", old)

	var commits int
	commit := func() { commits++ }

	// The same generation commits once.
	if !o.withIdleProcess(testThread, old, commit) {
		t.Fatal("idle owning process rejected")
	}
	if commits != 1 {
		t.Fatalf("commits = %d, want 1", commits)
	}

	// A replacement under the same id makes the held pointer stale: no second commit.
	replacement := NewProcess(agentexec.ProcessStart{ID: testThread, Agent: "codex"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	o.Register(testThread, "", replacement)
	if o.withIdleProcess(testThread, old, commit) {
		t.Fatal("replaced generation still committed")
	}
	if commits != 1 {
		t.Fatalf("commit ran %d times after replacement, want 1", commits)
	}
}

// sealsFirst is the records with a seal placed right before a restore's commit.
type sealsFirst struct {
	*record.Store
	seal func()
}

func (s sealsFirst) RestoreSegment(id string, epoch int64) bool {
	s.seal()
	return s.Store.RestoreSegment(id, epoch)
}

// A newer epoch seals the segment after a restore's last look and before its commit: the restore is refused and the
// seal stands.
func TestASealOvertakesARestore(t *testing.T) {
	const id = "session-a1"
	rows := recordtest.New(map[string]recordtest.Row{id: {Launcher: "claude", SegmentRetired: true, RetiredAtEpoch: 4}})
	_, err := NewSegments(new(sessionassistant.Sessions), new(Owner), NewRecoveries(), nil).Restore(t.Context(), sealsFirst{rows, func() { rows.SealSegment(id, 5) }}, id, 4)
	if refused, ok := errors.AsType[*rpc.Error](err); !ok || refused.Code != "conversation_retired" {
		t.Fatalf("stale restore = %v, want conversation_retired", err)
	}
	if st, _ := recordtest.Get(rows, id); !st.SegmentRetired || st.MinSegmentEpoch != 5 || st.RetiredAtEpoch != 4 {
		t.Fatalf("the restore undid the seal: %+v", st)
	}
}

type segmentQueue struct {
	row proto.Session
}

func (q *segmentQueue) SegmentRuntime(string) W122SegmentRuntimeState {
	return NewW122SegmentRuntimeState(q.row, false, false, func() (string, bool) { return proto.StatusIdle, true })
}
func (*segmentQueue) SegmentPending(string) (bool, bool)            { return false, false }
func (*segmentQueue) RefreshSegmentTasks(context.Context, *Process) {}
func (*segmentQueue) SegmentRetired(context.Context, string)        {}

func TestSegmentWaitsForHiddenInput(t *testing.T) {
	const id = "runtime-conversation"
	rows := recordtest.New(map[string]recordtest.Row{id: {Launcher: "runtime"}})
	q := &segmentQueue{row: proto.Session{SessionID: id, Status: proto.StatusIdle}}
	ops := NewSegments(new(sessionassistant.Sessions), new(Owner), NewRecoveries(), q)
	turns := ops.Turns(rows, func(string) bool { return true })

	// A supervisor message still belongs to the segment even when the visible queue is empty.
	q.row.SetQueuedInternal(1)
	if _, state := W122SegmentTurn(turns, id); state.Reason() != W122InterruptBusy() {
		t.Errorf("interrupt with hidden input = %v, want busy", state.Reason())
	}
	_, err := ops.Retire(t.Context(), rows, id, 1, 0)
	if refused, ok := errors.AsType[*rpc.Error](err); !ok || refused.Code != W122InterruptCodeBusy {
		t.Fatalf("retire with hidden input = %v, want busy", err)
	}
	if row, _ := recordtest.Get(rows, id); row.SegmentRetired {
		t.Fatal("retired the segment before the hidden input drained")
	}

	q.row.SetQueuedInternal(0)
	if _, state := W122SegmentTurn(turns, id); state.Reason().Refused() || state.Status() != proto.StatusIdle {
		t.Fatalf("drained turn = %v, %v", state.Status(), state.Reason())
	}
	if _, err := ops.Retire(t.Context(), rows, id, 1, 0); err != nil {
		t.Fatalf("retire after drain: %v", err)
	}
}
