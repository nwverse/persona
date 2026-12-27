package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func nodeEventHold(s *Service) func() {
	start := make(chan struct{})
	end := make(chan struct{})
	s.inOrder(func() {
		close(start)
		<-end
	})
	<-start
	return func() { close(end) }
}

func nodeEventFence(t *testing.T, s *Service) {
	t.Helper()
	s.logicalHistory().WaitSessionLists()
	done := make(chan struct{})
	go func() {
		s.inOrder(func() { close(done) })
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ordered fleet queue stalled")
	}
}

type nodeEventSlowStore struct {
	*logicalIndexTestStore
	entered chan struct{}
	release chan struct{}
}

func (st *nodeEventSlowStore) LogicalConversations(ctx context.Context) ([]db.LogicalConversation, error) {
	select {
	case st.entered <- struct{}{}:
	default:
	}
	<-st.release
	return st.logicalIndexTestStore.LogicalConversations(ctx)
}

func nodeEventSlowFleet(t *testing.T) (*fleetTest, *nodeEventSlowStore) {
	t.Helper()
	backend := &logicalExecutionMemStore{convs: []db.LogicalConversation{{
		MachineID: "mac", SessionID: "logical", Epoch: 2, Revision: 8,
		Segments: []logwire.Segment{{
			ID: "seg-1", Ordinal: 1, MachineID: "mac", SessionID: "segment", State: "active",
		}},
	}}}
	st := &nodeEventSlowStore{
		logicalIndexTestStore: &logicalIndexTestStore{fleetMem: newFleetMem(), logicalConversationStore: backend},
		entered:               make(chan struct{}, 1), release: make(chan struct{}),
	}
	f, d := newFakeHub(), newFleetDevs()
	d.add("mac", "Mac")
	s := New(Options{Hub: f, Store: func() Store { return st }, Devices: d, Logf: func(string, ...any) {}})
	ft := &fleetTest{t: t, s: s, d: d, f: f, st: st.fleetMem}
	return ft, st
}

// TestNodeEventProjectionCallbackDoesNotBlockFullQueue keeps the producer path alive while the projection callback is
// already running. It fills the queue and proves the callback can enqueue follow-up work without a self-send deadlock.
func TestNodeEventProjectionCallbackDoesNotBlockFullQueue(t *testing.T) {
	ft, st := nodeEventSlowFleet(t)
	s := ft.s
	ft.sessions("mac", proto.Session{SessionID: "x", Status: proto.StatusWorking})
	select {
	case <-st.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("projection did not start")
	}

	q := s.fleet.q.ch
	for i := 0; i < cap(q); i++ {
		s.inOrder(func() {})
	}
	if len(q) != cap(q) {
		t.Fatalf("queue depth=%d, want %d", len(q), cap(q))
	}
	close(st.release)
	nodeEventFence(t, s)
}

// TestNodeEventProjectionKeepsTurnBoundary proves working and done lists queued while one projection is blocked are
// still processed as two turn edges. The parent coalesced waiting lists and lost the working generation.
func TestNodeEventProjectionKeepsTurnBoundary(t *testing.T) {
	for _, burst := range []bool{false, true} {
		ft, _ := newLogicalIndexFleet(t, false)
		s := ft.s
		row := proto.Session{SessionID: "x", Status: proto.StatusIdle, Rev: 1}
		s.fleetKeepPrevious("mac", []proto.Session{row})

		end := nodeEventHold(s)
		row.Rev++
		row.Status = proto.StatusWorking
		ft.sessions("mac", row)
		if !burst {
			end()
			nodeEventFence(t, s)
		}

		row.Rev++
		row.Status = proto.StatusDone
		ft.sessions("mac", row)
		if burst {
			end()
		}
		nodeEventFence(t, s)

		got := s.fleetPrevious("mac")["x"]
		gen, tracked := donealert.TurnGen(s.turnsBook(), "mac/x")
		if got.Status != proto.StatusDone || got.Rev != 3 || !tracked || gen != 2 {
			t.Fatalf("burst=%v row=%+v tracked=%v generation=%d, want done rev3 gen2", burst, got, tracked, gen)
		}
	}
}

// TestNodeEventProjectionKeepsApprovalTurnState proves the working/done pair still advances clarification flow and
// leaves the accepted approval answered instead of dropping the turn boundary.
func TestNodeEventProjectionKeepsApprovalTurnState(t *testing.T) {
	ft, _ := newLogicalIndexFleet(t, false)
	s := ft.s
	ix := permission("node-event-approval")
	a := &approvaldurable.Prepared{
		Caller:       t.Context(),
		Clarified:    true,
		Paused:       true,
		PauseStarted: time.Now(),
		Remaining:    time.Hour,
		QuestionSeq:  1,
		AcceptedSeq:  1,
	}
	s.fleet.interactions = map[string]*pending{ix.ID: {ix: ix, prepared: a}}

	row := proto.Session{SessionID: ix.SessionID, Assistant: true, Status: proto.StatusDone, Rev: 1}
	s.fleetKeepPrevious("mac", []proto.Session{row})

	end := nodeEventHold(s)
	row.Status = proto.StatusWorking
	row.Rev++
	ft.sessions("mac", row)
	row.Status = proto.StatusDone
	row.Rev++
	ft.sessions("mac", row)
	end()
	nodeEventFence(t, s)
	nodeEventFence(t, s)

	paused, accepted, answered, _ := preparedPauseState(ft, ix.ID)
	deadline, hasDeadline := clarifyFlow.NudgeDeadline(clarifyPortFor(s), ix)
	s.fleet.mu.Lock()
	a.StopTimersLocked()
	s.fleet.mu.Unlock()
	if paused || accepted != 1 || answered != 1 || !hasDeadline || deadline.IsZero() {
		t.Fatalf("paused=%v accepted=%d answered=%d deadline=%v(%v), want resumed answered approval with nudge",
			paused, accepted, answered, deadline, hasDeadline)
	}
}

// TestNodeEventOldConnectionListDoesNotStampNewConnection proves a queued list captured before reconnect is rejected
// when it runs after the connection generation changed.
func TestNodeEventOldConnectionListDoesNotStampNewConnection(t *testing.T) {
	ft, _ := newLogicalIndexFleet(t, false)
	s := ft.s
	row := proto.Session{SessionID: "x", Status: proto.StatusWorking, Rev: 1}
	ft.sessions("mac", row)
	nodeEventFence(t, s)

	end := nodeEventHold(s)
	row.Rev++
	ft.sessions("mac", row)

	ft.d.mu.Lock()
	n := ft.d.machines["mac"]
	n.unlisted = true
	n.connected = time.Unix(1000, 0)
	ft.d.mu.Unlock()
	end()
	nodeEventFence(t, s)

	if got := s.fleetPreviousConn("mac"); !got.IsZero() {
		t.Fatalf("old connection list stamped new connection at %v", got)
	}

	ft.d.mu.Lock()
	n.unlisted = false
	ft.d.mu.Unlock()
	row.Status = proto.StatusDone
	ft.sessions("mac", row)
	nodeEventFence(t, s)

	status := s.fleetPrevious("mac")["x"].Status
	_, ended := s.turnsBook().EndedAt("mac/x")
	if status != proto.StatusUnknown || ended {
		t.Fatalf("first stop on new connection status=%s ended=%v, want unknown and not ended", status, ended)
	}
}

// TestNodeEventOldDoneDoesNotSettleLaterSendWait proves settlement uses the event's arrival time, not projection
// execution time. A done list queued before a later send registration must not settle that new wait.
func TestNodeEventOldDoneDoesNotSettleLaterSendWait(t *testing.T) {
	ft, _ := newLogicalIndexFleet(t, false)
	s := ft.s
	s.stopSuperviseTimers()
	ft.d.mu.Lock()
	ft.d.machines["mac"].connected = time.Now().Add(-time.Hour)
	ft.d.mu.Unlock()

	row := agentSendWakeSession("x", "Worker")
	row.Status = proto.StatusWorking
	ft.sessions("mac", row)
	nodeEventFence(t, s)
	nodeEventFence(t, s)

	end := nodeEventHold(s)
	row.Status = proto.StatusDone
	row.Rev = 2
	row.UpdatedAt = time.Now().Add(-time.Second)
	ft.sessions("mac", row)
	s.trackAgentSendReplyWait(t.Context(), "sender", "mac", row, time.Now(), "new-input")
	end()
	nodeEventFence(t, s)
	nodeEventFence(t, s)

	if early := pendingAgentSendWakes(s); len(early) != 0 {
		t.Fatalf("old done settled a wait registered after arrival: %d wakes", len(early))
	}

	row.Status = proto.StatusWorking
	row.Rev = 3
	ft.sessions("mac", row)
	nodeEventFence(t, s)
	nodeEventFence(t, s)

	row.Status = proto.StatusDone
	row.Rev = 4
	row.UpdatedAt = time.Now()
	ft.sessions("mac", row)
	nodeEventFence(t, s)
	nodeEventFence(t, s)

	last := pendingAgentSendWakes(s)
	if len(last) != 1 {
		t.Fatalf("wakes after the new turn = %d, want 1", len(last))
	}
	if _, valid := s.agentSendReplyStillValid(last[0], false); !valid {
		t.Fatal("the new turn's reply wake is not valid")
	}
}
