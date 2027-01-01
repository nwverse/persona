package convswitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedSwitches is one conversation whose current work the test ends.
type queuedSwitches struct {
	*statefulSingleSwitch
	mu          sync.Mutex
	busy        bool
	model       string // what it runs on now
	revision    int64
	inspected   func() // between a pass's read of the book and its start
	withheld    []string
	withholdErr error
	away        bool
	pickedAt    time.Time
	cancelling  func() // as a cancel of a started switch arrives
	inspectErr  error
	asked       func() bool // the computer's answer to whether the turn is over
}

func (s *queuedSwitches) AtRest(context.Context, string, string) bool {
	return s.asked == nil || s.asked()
}

func (s *queuedSwitches) Inspect(ctx context.Context, k OperationKey, row proto.Session) (SwitchSnapshot, error) {
	snap, err := s.statefulSingleSwitch.Inspect(ctx, k, row)
	s.mu.Lock()
	if s.inspectErr != nil {
		defer s.mu.Unlock()
		return SwitchSnapshot{}, s.inspectErr
	}
	snap.execution.Model, snap.pick = s.model, db.PickVersion{Revision: s.revision}
	if snap.pending.id == "" { // as the store: a pick's time is only read while no switch is under way
		snap.pickedAt = s.pickedAt
	}
	hook := s.inspected
	s.inspected = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return snap, err
}

func (s *queuedSwitches) Begin(ctx context.Context, m, id string, req LogicalSwitchRequest) (Receipt, error) {
	s.mu.Lock()
	busy := s.busy
	s.mu.Unlock()
	if busy {
		return Receipt{}, db.ErrConversationSwitchBusy
	}
	return s.statefulSingleSwitch.Begin(ctx, m, id, req)
}

func (s *queuedSwitches) Apply(ctx context.Context, q ConditionalSwitch) (Receipt, error) {
	m, id, _, _ := q.Operation().Address()
	if q.Level(models.ExecDecl{}) != models.SwitchHandoff {
		return Receipt{}, errors.New("a confirmed connection must be a handoff")
	}
	if s.away {
		return Receipt{}, errAway
	}
	if now, err := s.Inspect(ctx, q.Operation(), proto.Session{}); err != nil {
		return Receipt{}, err
	} else if err := q.Check(ctx, queuedModels{}, now); err != nil {
		return Receipt{}, err
	}
	return s.Begin(ctx, m, id, q.Handoff())
}

func (s *queuedSwitches) CancelBeforeActivation(ctx context.Context, k OperationKey, reason string) (Receipt, error) {
	if hook := s.cancelling; hook != nil {
		s.cancelling = nil
		hook()
	}
	return s.statefulSingleSwitch.CancelBeforeActivation(ctx, k, reason)
}

func (s *queuedSwitches) Withhold(_ context.Context, _ OperationKey, _ LogicalSwitchRequest, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.withholdErr != nil {
		return s.withholdErr
	}
	s.withheld = append(s.withheld, reason)
	return nil
}

type queuedModels struct{ chatModels }

func (queuedModels) SameExecutionNow(_ context.Context, a, b models.ConversationExecution) bool {
	return a == b
}

type queuedHost struct{ chatHost }

func (queuedHost) Models() SwitchModels    { return queuedModels{} }
func (queuedHost) LinkDown(err error) bool { return errors.Is(err, errAway) }

var errAway = errors.New("out of reach")

func queuedFixture(t *testing.T) (*Component, *queuedSwitches) {
	t.Helper()
	base := platformtest.NewBase(t)
	base.SetSessions("server", proto.Session{SessionID: "one", Assistant: true, Status: proto.StatusIdle})
	s := &queuedSwitches{statefulSingleSwitch: newStatefulSingleSwitch(), busy: true, model: "old"}
	return New(queuedHost{chatHost{fakeHost{base}, s}}), s
}

func ask(operation string) LogicalSwitchRequest {
	return LogicalSwitchRequest{OperationID: operation, ExpectedEpoch: 1, MachineID: "server", Launcher: "other", Model: "new"}
}

func queueOne(t *testing.T, c *Component, operation string) {
	t.Helper()
	if r, err := c.Queue(t.Context(), "server", "one", ask(operation)); err != nil || r.phase != phaseQueued {
		t.Fatalf("queue %s: %+v %v", operation, r, err)
	}
}

func shown(t *testing.T, c *Component) string {
	t.Helper()
	v, err := c.QueuedSwitch(t.Context(), "server", "one", 1)
	if err != nil {
		t.Fatal(err)
	}
	if v == nil {
		return ""
	}
	return v.OperationID + " " + v.Phase
}

// A cancel, or a later choice, that is saved after a pass read the book wins over the start that pass was about to make.
func TestQueuedSwitchChangedDuringAPass(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*testing.T, *Component)
		begun  int
	}{
		"cancelled": {func(t *testing.T, c *Component) {
			if err := c.endQueued(t.Context(), "op-1", codeCancelled, cancelledReason); err != nil {
				t.Fatal(err)
			}
		}, 0},
		"replaced": {func(t *testing.T, c *Component) {
			if err := c.endQueued(t.Context(), "op-1", codeReplaced, replacedReason); err != nil {
				t.Fatal(err)
			}
		}, 0},
		"unchanged": {func(*testing.T, *Component) {}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			c, s := queuedFixture(t)
			queueOne(t, c, "op-1")
			s.busy = false
			s.inspected = func() { tc.change(t, c) }
			if _, err := c.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(s.begins) != tc.begun || len(s.withheld) != 0 {
				t.Fatalf("began %d, want %d; withheld %v", len(s.begins), tc.begun, s.withheld)
			}
		})
	}
}

// Messages stay held while a failure's cleanup cannot be saved, and the failure is only shown once it is.
func TestQueuedSwitchFailureHoldsUntilMessagesAreSetAside(t *testing.T) {
	c, s := queuedFixture(t)
	queueOne(t, c, "op-1")
	kept := noted(t, c, "m1")
	s.busy, s.epoch, s.withholdErr = false, 2, errors.New("database is away") // the conversation moved on another way
	for range 2 {
		if _, err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if held, err := c.HoldsInput(t.Context(), "server", "one"); err != nil || !held || shown(t, c) != "op-1 queued" {
			t.Fatalf("released early: %v %v, shown %q", held, err, shown(t, c))
		}
	}
	s.withholdErr = nil
	if _, err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	failed, err := c.FailedFor(t.Context(), "server", "one", kept)
	held, _ := c.HoldsInput(t.Context(), "server", "one")
	if err != nil || !failed || held || len(s.withheld) != 1 || s.withheld[0] == "" || shown(t, c) != "op-1 failed" {
		t.Fatalf("failure: %t %v held %t withheld %v shown %q", failed, err, held, s.withheld, shown(t, c))
	}
	if v, err := c.QueuedSwitch(t.Context(), "server", "one", 3); err != nil || v != nil {
		t.Fatalf("a later epoch still shows it: %+v %v", v, err)
	}
	if r, err := c.CancelQueued(t.Context(), "one", "op-1"); err != nil || r.phase != phaseCancelled || shown(t, c) != "" {
		t.Fatalf("dismiss: %+v %v, shown %q", r, err, shown(t, c))
	}
}

// A model picked on the current connection after the switch was queued is the person's last choice.
func TestQueuedSwitchGivesWayToALaterPick(t *testing.T) {
	c, s := queuedFixture(t)
	queueOne(t, c, "op-1")
	s.revision++ // a permission mode changed: no other connection was chosen
	if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != "op-1 queued" {
		t.Fatalf("shown %q %v", shown(t, c), err)
	}
	s.model = "picked later"
	s.revision++
	if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != "" {
		t.Fatalf("shown %q %v", shown(t, c), err)
	}
	if len(s.begins) != 0 || len(s.withheld) != 0 {
		t.Fatalf("began %v, withheld %v", s.begins, s.withheld)
	}
}

// Whatever two devices do at once, one switch waits, and only the last one saved starts.
func TestQueuedSwitchConcurrentChoices(t *testing.T) {
	c, s := queuedFixture(t)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() { _, _ = c.Queue(t.Context(), "server", "one", ask(fmt.Sprint("op-", i))) })
		wg.Go(func() { _, _ = c.CancelQueued(t.Context(), "one", fmt.Sprint("op-", i)) })
	}
	wg.Wait()
	queueOne(t, c, "last")
	state, _, err := c.Load(t.Context())
	waiting := 0
	for _, b := range state.Batches {
		if !ItemsSettled(b.Items) {
			waiting++
		}
	}
	if err != nil || waiting != 1 || shown(t, c) != "last queued" {
		t.Fatalf("%d wait, shown %q: %+v %v", waiting, shown(t, c), state, err)
	}
	s.busy = false
	for range 3 {
		if _, err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.begins) != 1 || s.begins[0].OperationID != "last" {
		t.Fatalf("began %+v", s.begins)
	}
	if held, err := c.HoldsInput(t.Context(), "server", "one"); err != nil || !held {
		t.Fatalf("messages went ahead of a preparing switch: %t %v", held, err)
	}
	s.active.Phase = "active"
	s.history["last"] = Receipt{id: "last", epoch: 1, phase: "active"}
	if held, err := c.HoldsInput(t.Context(), "server", "one"); err != nil || held {
		t.Fatalf("messages still held after activation: %t %v", held, err)
	}
	if _, err := c.CancelQueued(t.Context(), "one", "last"); !errors.Is(err, ErrQueuedSwitchDone) {
		t.Fatalf("cancel after activation: %v", err)
	}
}

// A choice made while the one before is being prepared takes its place, also when that one activated just then.
func TestQueuedSwitchReplacesOneThatStarted(t *testing.T) {
	for _, when := range []string{"never", "as the choice is saved", "as the cancel arrives"} {
		t.Run("activated "+when, func(t *testing.T) {
			activated := when != "never"
			c, s := queuedFixture(t)
			s.pickedAt = time.Now()
			queueOne(t, c, "op-1")
			s.busy = false
			if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != "op-1 switching" {
				t.Fatalf("shown %q %v", shown(t, c), err)
			}
			activate := func() {
				s.active.Phase, s.history["op-1"], s.epoch = "active", Receipt{id: "op-1", epoch: 1, phase: "active"}, 2
				s.revision++
			}
			if when == "as the choice is saved" {
				s.inspected = activate
			} else if activated {
				s.cancelling = activate
			}
			if _, err := c.Queue(t.Context(), "server", "one", ask("op-2")); err != nil {
				t.Fatal(err)
			}
			if held, err := c.HoldsInput(t.Context(), "server", "one"); err != nil || !held || len(s.withheld) != 0 {
				t.Fatalf("held %t %v, withheld %v", held, err, s.withheld)
			}
			if _, err := c.Refresh(t.Context()); err != nil { // the pass the choice woke
				t.Fatal(err)
			}
			for range 2 {
				if _, err := c.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if s.active != nil && s.active.OperationID == "op-1" {
					s.active = nil // its connection was never used, so the next switch settles it
				}
			}
			if _, err := c.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !activated && s.history["op-1"].phase != "rejected" {
				t.Fatalf("op-1 %+v", s.history["op-1"])
			}
			if last := s.begins[len(s.begins)-1]; last.OperationID != "op-2" || last.ExpectedEpoch != s.epoch || s.active == nil || s.active.OperationID != "op-2" || len(s.withheld) != 0 {
				t.Fatalf("began %+v at epoch %d", s.begins, s.epoch)
			}
			if _, err := c.CancelQueued(t.Context(), "one", "op-1"); !errors.Is(err, ErrQueuedSwitchReplaced) {
				t.Fatalf("cancel of the replaced one: %v", err)
			}
		})
	}
}

// A pass that read the book before the later choice does not settle the conversation on the earlier one.
func TestQueuedSwitchStalePassLeavesTheReplacedOneOpen(t *testing.T) {
	for _, replaced := range []bool{true, false} {
		t.Run(fmt.Sprint("replaced ", replaced), func(t *testing.T) {
			c, s := queuedFixture(t)
			queueOne(t, c, "op-1")
			s.busy = false
			stale, err := c.Refresh(t.Context())
			if err != nil || shown(t, c) != "op-1 switching" {
				t.Fatalf("shown %q %v", shown(t, c), err)
			}
			if replaced {
				s.cancelling = func() {
					s.active.Phase, s.history["op-1"], s.epoch = "active", Receipt{id: "op-1", epoch: 1, phase: "active"}, 2
				}
				if _, err := c.Queue(t.Context(), "server", "one", ask("op-2")); err != nil {
					t.Fatal(err)
				}
			} else {
				s.active.Phase, s.history["op-1"], s.epoch = "active", Receipt{id: "op-1", epoch: 1, phase: "active"}, 2
			}
			accepts := &acceptCount{ConversationSwitch: s}
			batch := &stale.Batches[0]
			c.runConversationSwitchItem(t.Context(), accepts, &stale, batch, &batch.Items[0])
			if want := map[bool]int{true: 0, false: 1}[replaced]; accepts.n != want {
				t.Fatalf("accepted %d times, want %d", accepts.n, want)
			}
		})
	}
}

type acceptCount struct {
	ConversationSwitch
	n int
}

func (a *acceptCount) AcceptIdle(context.Context, OperationKey) (Receipt, error) {
	a.n++
	return Receipt{}, nil
}

// The person gives up on a switch whose computer is slow to answer, and switches directly.
func TestDirectSwitchReplacesOneBeingStarted(t *testing.T) {
	c, _ := queuedFixture(t)
	queueOne(t, c, "op-1")
	if !c.conversationSwitches.tryStart("op-1") { // a pass that waits for the computer
		t.Fatal("guard taken")
	}
	c.replaceQueued(t.Context(), "server", "one", "direct")
	if held, err := c.HoldsInput(t.Context(), "server", "one"); err != nil || held || shown(t, c) != "" {
		t.Fatalf("still held %t %v, shown %q", held, err, shown(t, c))
	}
}

// A failure found by a slow pass does not set aside the messages of what the person chose meanwhile.
func TestQueuedSwitchLateFailure(t *testing.T) {
	c, s := queuedFixture(t)
	queueOne(t, c, "op-1")
	s.busy, s.epoch = false, 2
	s.inspected = func() {
		if err := c.endQueued(t.Context(), "op-1", codeCancelled, cancelledReason); err != nil {
			t.Error(err)
		}
	}
	if _, err := c.Refresh(t.Context()); err != nil || len(s.withheld) != 0 {
		t.Fatalf("withheld %v %v", s.withheld, err)
	}
}

// impatient gives a computer out of reach no more time in this test.
func impatient(t *testing.T) {
	old := queuedPatience
	queuedPatience = 0
	t.Cleanup(func() { queuedPatience = old })
}

// A switch that began can be cancelled until its connection takes over, and its messages are free again.
func TestQueuedSwitchCancelledWhilePreparing(t *testing.T) {
	c, s := queuedFixture(t)
	queueOne(t, c, "op-1")
	s.busy = false
	if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != "op-1 switching" {
		t.Fatalf("shown %q %v", shown(t, c), err)
	}
	if r, err := c.CancelQueued(t.Context(), "one", "op-1"); err != nil || r.phase != phaseCancelled || s.history["op-1"].phase != "rejected" {
		t.Fatalf("%+v %v, operation %+v", r, err, s.history["op-1"])
	}
	if held, err := c.HoldsInput(t.Context(), "server", "one"); err != nil || held || len(s.withheld) != 0 {
		t.Fatalf("held %t %v, withheld %v", held, err, s.withheld)
	}
}

// Two short outages with work between them are not one long one.
func TestQueuedSwitchPatienceStartsAgain(t *testing.T) {
	c, s := queuedFixture(t)
	queueOne(t, c, "op-1")
	pass := func(busy, away bool) string {
		t.Helper()
		s.busy, s.away = busy, away
		if _, err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		v, _ := c.QueuedSwitch(t.Context(), "server", "one", 1)
		return v.Phase + " " + v.Error
	}
	if got := pass(false, true); got == "queued " {
		t.Fatal("the outage is not shown")
	}
	if got := pass(true, false); got != "queued " {
		t.Fatalf("still says %q", got)
	}
	impatient(t)
	if got := pass(false, true); got == "queued " || got[:6] != "queued" {
		t.Fatalf("a new outage ended it at once: %q", got)
	}
}

// Asking again for a switch that ran already is no new choice.
func TestDirectSwitchReplayKeepsTheQueuedOne(t *testing.T) {
	saved, _ := json.Marshal(LogicalSwitchRequest{OperationID: "direct", ExpectedEpoch: 1, MachineID: "server", Launcher: "x"})
	p := LogicalSwitchRequest{OperationID: "direct", ExpectedEpoch: 1, MachineID: "server", Launcher: "x", Owner: true}
	if r, err := p.Replay(&db.ConversationSwitch{OperationID: "direct", Phase: "accepted", Request: saved}); err != nil || r.epoch != 0 {
		t.Fatalf("a replay looks like a new switch: %+v %v", r, err)
	}
	fresh := LogicalSwitchRequest{OperationID: "seg", ExpectedEpoch: 1, FreshSegment: true, Carry: assistantwire.SegmentCarryNone}
	saved, _ = json.Marshal(fresh)
	fresh.Owner = true
	if r, err := fresh.ReplayNewSegment(&db.ConversationSwitch{OperationID: "seg", Phase: "active", Request: saved}); err != nil || r.phase != "active" {
		t.Fatalf("a new segment cannot be asked for again: %+v %v", r, err)
	}
}

// A computer out of reach is tried for a while; the notice says so meanwhile, and the messages stay held.
func TestQueuedSwitchWaitsForAComputer(t *testing.T) {
	for _, returns := range []bool{true, false} {
		c, s := queuedFixture(t)
		queueOne(t, c, "op-1")
		s.busy, s.away = false, true
		for range 2 {
			if _, err := c.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if v, err := c.QueuedSwitch(t.Context(), "server", "one", 1); err != nil || v == nil || v.Phase != phaseQueued || v.Error == "" || len(s.withheld) != 0 {
			t.Fatalf("while away: %+v %v, withheld %v", v, err, s.withheld)
		}
		want := "op-1 failed"
		if returns {
			s.away, want = false, "op-1 switching"
		} else {
			impatient(t)
		}
		if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != want {
			t.Fatalf("returns=%t: shown %q %v", returns, shown(t, c), err)
		}
		if v, _ := c.QueuedSwitch(t.Context(), "server", "one", 1); (v.Error == "") != returns {
			t.Fatalf("returns=%t: %+v", returns, v)
		}
	}
}

// An automatic batch that meets a person's waiting choice hears busy, not a verdict on its target.
func TestQueuedSwitchMakesOtherBatchesWait(t *testing.T) {
	c, _ := queuedFixture(t)
	queueOne(t, c, "op-1")
	state, _, err := c.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	item := c.PlanItem(t.Context(), state, nil, "server", "one", models.ConversationExecution{Launcher: "backup"}, false, nil,
		func(context.Context, string, string) (proto.Session, error) {
			return proto.Session{SessionID: "one", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, nil
		})
	if item.Outcome != Refused || item.Code != assistantwire.CodeConversationBusy || shown(t, c) != "op-1 queued" {
		t.Fatalf("%+v, shown %q", item, shown(t, c))
	}
}

func TestQueuedSwitchIgnoresOtherConversations(t *testing.T) {
	c, _ := queuedFixture(t)
	queueOne(t, c, "op-1")
	for _, ref := range []assistantwire.SessionRef{{MachineID: "server", SessionID: "two"}, {MachineID: "elsewhere", SessionID: "one"}} {
		if held, err := c.HoldsInput(t.Context(), ref.MachineID, ref.SessionID); err != nil || held {
			t.Errorf("%v is held %t %v", ref, held, err)
		}
	}
	if _, err := c.CancelQueued(t.Context(), "two", "op-1"); !errors.Is(err, ErrQueuedSwitchUnknown) {
		t.Errorf("another conversation cancelled it: %v", err)
	}
}

// A row its computer did not send says nothing about the turn.
func TestReportedRow(t *testing.T) {
	for _, tc := range []struct {
		row   proto.Session
		known bool
		want  bool
	}{
		{proto.Session{Status: proto.StatusIdle}, true, true},
		{proto.Session{Status: proto.StatusWorking}, true, true},
		{proto.Session{Status: proto.StatusIdle}, false, false},
		{proto.Session{Status: proto.StatusUnknown}, true, false},
		{proto.Session{}, true, false},
		{proto.Session{Status: proto.StatusOffline, LogicalPlaceholder: true}, true, false},
	} {
		if got := reported(tc.row, tc.known); got != tc.want {
			t.Errorf("%+v known=%t: %t", tc.row.Status, tc.known, got)
		}
	}
}

func TestHoldKeepRoundTrip(t *testing.T) {
	raw := json.RawMessage(`{"method":"assistant.send","params":{"text":"a < b","n":12345678901234567890}}`)
	hold := Hold{operation: "op-1", seq: 3}
	kept, err := hold.Keep(raw, nil)
	if err != nil || KeptForSwitch(kept) != hold || KeptForSwitch(raw) != (Hold{}) || KeptForSwitch(json.RawMessage(`{"after_switch":7}`)).operation == "" {
		t.Fatalf("%s %v", kept, err)
	}
	var doc struct {
		Params struct {
			Text string
			N    json.Number
		}
	}
	if err := json.Unmarshal(kept, &doc); err != nil || doc.Params.Text != "a < b" || doc.Params.N != "12345678901234567890" {
		t.Fatalf("the message changed: %+v %v", doc, err)
	}
	if same, err := (Hold{}).Keep(raw, nil); err != nil || string(same) != string(raw) {
		t.Fatalf("%s %v", same, err)
	}
}

// A message whose send read the waiting switch before it failed can reach the queue at any time after that. What the
// person did since decides nothing about it: not the notice put away, nor a later choice, however that one ended.
func TestQueuedSwitchFailureOutlivesItsNotice(t *testing.T) {
	refresh := func(t *testing.T, c *Component) {
		t.Helper()
		if _, err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	cancel := func(t *testing.T, c *Component, operation string) {
		t.Helper()
		if _, err := c.CancelQueued(t.Context(), "one", operation); err != nil {
			t.Fatal(err)
		}
	}
	// again queues operation in the epoch the conversation is in, and gives the hold of a message sent then.
	again := func(t *testing.T, c *Component, s *queuedSwitches, operation string) Hold {
		t.Helper()
		s.mu.Lock()
		s.busy = true
		s.mu.Unlock()
		p := ask(operation)
		p.ExpectedEpoch = s.epoch
		if r, err := c.Queue(t.Context(), "server", "one", p); err != nil || r.phase != phaseQueued {
			t.Fatalf("queue %s: %+v %v", operation, r, err)
		}
		hold := noted(t, c, "m-"+operation)
		if hold.operation != operation {
			t.Fatalf("hold %+v", hold)
		}
		return hold
	}
	for name, tc := range map[string]struct {
		since func(t *testing.T, c *Component, s *queuedSwitches) []Hold // what the person did, with the holds that go in
	}{
		"nothing since":  {func(*testing.T, *Component, *queuedSwitches) []Hold { return nil }},
		"put away":       {func(t *testing.T, c *Component, _ *queuedSwitches) []Hold { cancel(t, c, "op-1"); return nil }},
		"queued another": {func(t *testing.T, c *Component, s *queuedSwitches) []Hold { return []Hold{again(t, c, s, "op-2")} }},
		"put away and cancelled another": {func(t *testing.T, c *Component, s *queuedSwitches) []Hold {
			cancel(t, c, "op-1")
			hold := again(t, c, s, "op-2")
			cancel(t, c, "op-2")
			return []Hold{hold}
		}},
		"put away and chosen until its record is gone": {func(t *testing.T, c *Component, s *queuedSwitches) []Hold {
			cancel(t, c, "op-1")
			var holds []Hold
			for i := range maxEnded + 3 {
				holds = append(holds, again(t, c, s, fmt.Sprint("op-", i+2)))
			}
			cancel(t, c, fmt.Sprint("op-", maxEnded+4))
			if state, _, err := c.Load(t.Context()); err != nil {
				t.Fatal(err)
			} else if _, old := state.userQueued(byOperation("one", "op-1")); old != nil || len(state.Batches) != maxEnded+1 {
				t.Fatalf("%d records, the failed one among them: %t", len(state.Batches), old != nil)
			}
			return holds
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c, s := queuedFixture(t)
			first := again(t, c, s, "op-0")
			late := again(t, c, s, "op-1") // the last choice: what waited for op-0 follows it
			s.mu.Lock()
			s.busy = false
			s.mu.Unlock()
			s.epoch++ // the conversation moved on another way, so op-1 fails
			refresh(t, c)
			if shown(t, c) != "op-1 failed" {
				t.Fatalf("shown %q", shown(t, c))
			}
			fine := tc.since(t, c, s)
			for _, c := range []*Component{c, New(c.host)} { // and after a restart
				for _, hold := range []Hold{first, late, {operation: "lost"}, {operation: "later", seq: 99}} {
					if failed, err := c.FailedFor(t.Context(), "server", "one", hold); err != nil || !failed {
						t.Errorf("%+v would go in by itself: %v", hold, err)
					}
				}
				for _, hold := range append(fine, Hold{}) {
					if failed, err := c.FailedFor(t.Context(), "server", "one", hold); err != nil || failed {
						t.Errorf("%+v is kept from going in: %v", hold, err)
					}
				}
				state, _, err := c.Load(t.Context())
				if err != nil || len(state.Batches) > maxEnded+1 {
					t.Errorf("the book keeps %d records: %v", len(state.Batches), err)
				}
			}
		})
	}
}

// The new connection refused its first message, so the conversation is back at a later epoch, and that cannot be read for
// a moment. The failure is saved once it can: with the earlier epoch no app would show it. A conversation that is gone
// does not keep it waiting. A send of before is held back all the same, also after a restart, and a send of now is not.
func TestQueuedSwitchFailureUnseen(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		waits  bool
		epochs []int64 // those the apps show the failure at
	}{
		"for a moment":             {errors.New("the database is away"), true, []int64{1, 3}},
		"the conversation is gone": {db.ErrConversationDeleted, false, []int64{1}},
	} {
		t.Run(name, func(t *testing.T) {
			c, s := queuedFixture(t)
			queueOne(t, c, "op-1")
			s.busy = false
			if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != "op-1 switching" {
				t.Fatalf("shown %q %v", shown(t, c), err)
			}
			before := noted(t, c, "before")
			s.mu.Lock()
			s.inspectErr = tc.err
			s.mu.Unlock()
			s.statefulSingleSwitch.mu.Lock()
			s.history["op-1"], s.active, s.epoch = Receipt{id: "op-1", epoch: 1, phase: "rejected", reason: "refused"}, nil, 3
			s.statefulSingleSwitch.mu.Unlock()
			if tc.waits {
				for range 2 {
					if _, err := c.Refresh(t.Context()); err != nil || shown(t, c) != "op-1 switching" || !heldFor(t, c, "server", "one", "before") || len(s.withheld) != 0 {
						t.Fatalf("settled with an epoch nobody read: %q %v", shown(t, c), err)
					}
				}
				s.mu.Lock()
				s.inspectErr = nil
				s.mu.Unlock()
			}
			if _, err := c.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, epoch := range tc.epochs {
				if v, err := c.QueuedSwitch(t.Context(), "server", "one", epoch); err != nil || v == nil || v.Phase != phaseFailed || v.Error == "" {
					t.Fatalf("at epoch %d the failure is not shown: %+v %v", epoch, v, err)
				}
			}
			if _, err := c.CancelQueued(t.Context(), "one", "op-1"); err != nil {
				t.Fatal(err)
			}
			for _, c := range []*Component{c, New(c.host)} {
				if again := noted(t, c, "before"); again != before || !heldFor(t, c, "server", "one", "before") {
					t.Errorf("a send of before would go in: %+v, noted first %+v", again, before)
				}
				if now := noted(t, c, "now"); now != (Hold{}) || heldFor(t, c, "server", "one", "now") {
					t.Errorf("a send of now is held back: %+v", now)
				}
			}
		})
	}
}

// An earlier request comes once more, from an app that missed the answer. It is no new choice: what was chosen after it
// stands, whatever became of it.
func TestQueuedSwitchOldRequestAgain(t *testing.T) {
	for name, before := range map[string]func(*testing.T, *Component, *queuedSwitches){
		"cancelled": func(t *testing.T, c *Component, _ *queuedSwitches) {
			if _, err := c.CancelQueued(t.Context(), "one", "op-0"); err != nil {
				t.Fatal(err)
			}
		},
		"failed": func(t *testing.T, c *Component, s *queuedSwitches) {
			s.asked = func() bool { return true }
			failQueued(t, c, s, "op-0")
			s.busy, s.epoch = true, 1
		},
		"replaced": func(*testing.T, *Component, *queuedSwitches) {},
	} {
		t.Run(name, func(t *testing.T) {
			c, s := queuedFixture(t)
			queueOne(t, c, "op-0")
			before(t, c, s)
			for i := 1; i <= maxEnded; i++ {
				operation := fmt.Sprint("op-", i)
				queueOne(t, c, operation)
				if r, err := c.Queue(t.Context(), "server", "one", ask("op-0")); err != nil || r.id != "op-0" || r.phase != "rejected" || shown(t, c) != operation+" queued" {
					t.Fatalf("after %d more choices: %+v %v, shown %q", i, r, err, shown(t, c))
				}
			}
		})
	}
}

// The row says that the turn is over, and the computer that it is not, or nothing. Nothing begins, and while it is asked a
// cancel and a later choice go through at once.
func TestQueuedSwitchWhileTheComputerIsAsked(t *testing.T) {
	for name, tc := range map[string]struct {
		meanwhile func(*testing.T, *Component)
		rests     bool
		shown     string
		begun     int
	}{
		"it still runs":   {func(*testing.T, *Component) {}, false, "op-1 queued", 0},
		"it is over":      {func(*testing.T, *Component) {}, true, "op-1 switching", 1},
		"cancelled":       {func(t *testing.T, c *Component) { cancelNow(t, c, "op-1") }, true, "", 0},
		"another choice":  {func(t *testing.T, c *Component) { queueOne(t, c, "op-2") }, true, "op-2 queued", 0},
		"another pass":    {func(t *testing.T, c *Component) { _, _ = c.Refresh(t.Context()) }, true, "op-1 switching", 1},
		"a direct switch": {func(t *testing.T, c *Component) { c.replaceQueued(t.Context(), "server", "one", "direct") }, true, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, s := queuedFixture(t)
			queueOne(t, c, "op-1")
			s.busy = false
			asks := 0
			s.asked = func() bool {
				if asks++; asks == 1 {
					tc.meanwhile(t, c)
				}
				return tc.rests
			}
			if _, err := c.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if asks == 0 || len(s.begins) != tc.begun || shown(t, c) != tc.shown || len(s.withheld) != 0 {
				t.Fatalf("asked %d times, began %d, shown %q, withheld %v", asks, len(s.begins), shown(t, c), s.withheld)
			}
			if !c.conversationSwitches.tryStart("op-1") {
				t.Fatal("the pass left its guard")
			}
		})
	}
}

func cancelNow(t *testing.T, c *Component, operation string) {
	t.Helper()
	if r, err := c.CancelQueued(t.Context(), "one", operation); err != nil || r.phase != phaseCancelled {
		t.Fatalf("cancel: %+v %v", r, err)
	}
}

// Asked to queue on a row that says idle, the manager asks the computer before it switches at once.
func TestQueueOfAChatThatOnlyLooksIdle(t *testing.T) {
	for _, rests := range []bool{false, true} {
		c, s := queuedFixture(t)
		s.busy, s.asked = false, func() bool { return rests }
		r, err := c.Queue(t.Context(), "server", "one", ask("op-1"))
		if err != nil || (r.phase == phaseQueued) == rests || len(s.begins) != map[bool]int{true: 1}[rests] {
			t.Fatalf("rests=%t: %+v %v, began %d", rests, r, err, len(s.begins))
		}
	}
}
