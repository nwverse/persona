package autofresh

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autocompact"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeHost struct {
	store                                    *recoveryStore
	switches                                 *convswitch.Component
	models                                   *models.Component
	policy                                   segmentrotate.Policy
	stopping                                 atomic.Bool
	guest, meeting, question, busy, prepared bool
	attempts                                 []convswitch.LogicalSwitchRequest
	beforeDispatch                           func()
	*platformtest.FakeBase
	history  *logicalhistory.Component
	roles    Roles
	machines map[string]string // TargetMachine's answers; a conversation not here answers ""
	rotates  map[string]bool   // Rotates' answers by machine+"/"+sid; a conversation not here answers false
}

func (h *fakeHost) Policy() segmentrotate.Policy { return h.policy }

func (h *fakeHost) Roles(context.Context) Roles { return h.roles }

func (h *fakeHost) Rotates(_ context.Context, machine string, sid string) bool {
	return h.rotates[machine+"/"+sid]
}

func (h *fakeHost) TargetMachine(_ context.Context, sid string) string { return h.machines[sid] }

func (h *fakeHost) component() *Component {
	c := New(h, WithCollaborators(
		func() *convswitch.Component { return h.switches },
		func() *logicalhistory.Component { return h.history },
		func() *models.Component { return h.models },
		&maincompact.Book{},
		nil,
		nil,
		nil,
		nil,
		&h.stopping,
		func() time.Duration { return time.Second },
	))
	c.guestHook = func(context.Context, string, string) bool { return h.guest }
	c.meetingHook = func(string, string) bool { return h.meeting }
	c.questionHook = func(string, string) bool { return h.question }
	c.busyHook = func(string, string, proto.Session) bool { return h.busy }
	c.preparedHook = func(context.Context, *db.LogicalConversation, logwire.Segment) bool { return h.prepared }
	c.queuedHook = func(string) int { return 0 }
	return c
}

// Without a logical switch store the component cannot run a sweep or read a receipt.
func TestNewTakesNoService(t *testing.T) {
	c := New(&fakeHost{FakeBase: platformtest.NewBase(t)})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if c.Ready(t.Context()) {
		t.Fatal("a store that switches no logical conversation must leave the sweep not ready")
	}
	if got, ok := c.LastSegment(t.Context(), &db.LogicalConversation{}); ok {
		t.Fatalf("a store without the switch receipts must show no last rotation, got %+v", got)
	}
}

// receiptStore is the fake's store with the switch receipts: the ordinal or error it answers, and what each read
// asked.
type receiptStore struct {
	*platformtest.MemStore
	ordinal int
	err     error
	asked   []string
}

func (r *receiptStore) LastAutoFreshSegment(_ context.Context, machine, sid string, floor, active int, operations []string) (int, error) {
	r.asked = append(r.asked, fmt.Sprintf("%s/%s floor %d active %d operations %v", machine, sid, floor, active, operations))
	return r.ordinal, r.err
}

func segment(ordinal int, state string) logwire.Segment {
	return logwire.Segment{Ordinal: ordinal, Offset: ordinal * 100, State: state}
}

// The last rotation's receipt (the logical switch view's last_auto_fresh_segment) is read from the switch receipts
// only for a conversation the settings rotate whose active segment lies past its clear floor and past the first; the
// read gets the conversation, its floor and its active ordinal, and a read that fails shows no rotation without
// falling back to the batches the switch book saved.
func TestLastSegmentReadsTheReceiptsOfARotatedConversation(t *testing.T) {
	conversation := func(floor, active int) *db.LogicalConversation {
		return &db.LogicalConversation{MachineID: "mac", SessionID: "main", ClearFloorOrdinal: floor,
			Segments: []logwire.Segment{segment(active-1, "retired"), segment(active, "active")}}
	}
	for _, tc := range []struct {
		name    string
		rotates bool
		c       *db.LogicalConversation
		err     error
		want    int
		asked   []string
	}{
		{name: "confirmed rotation followed by a manual switch", rotates: true, c: conversation(1, 4), want: 3,
			asked: []string{"mac/main floor 1 active 4 operations []"}},
		{name: "rotation is the active segment", rotates: true, c: conversation(1, 3), want: 3,
			asked: []string{"mac/main floor 1 active 3 operations []"}},
		{name: "not rotated by the settings", c: conversation(1, 4)},
		{name: "first segment", rotates: true, c: conversation(0, 1)},
		{name: "at the clear floor", rotates: true, c: conversation(4, 4)},
		{name: "no active segment", rotates: true, c: &db.LogicalConversation{MachineID: "mac", SessionID: "main",
			Segments: []logwire.Segment{segment(3, "retired")}}},
		{name: "receipts unreadable", rotates: true, c: conversation(1, 4), err: errors.New("receipts down"),
			asked: []string{"mac/main floor 1 active 4 operations []"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			store := &receiptStore{MemStore: base.MemStore(), ordinal: 3, err: tc.err}
			if tc.err != nil {
				store.ordinal = 0
			}
			base.SetStore(store)
			c := New(&fakeHost{FakeBase: base, rotates: map[string]bool{"mac/main": tc.rotates}})
			if got, ok := c.LastSegment(t.Context(), tc.c); ok != (tc.want > 0) || got.Ordinal != tc.want || got.Offset != tc.want*100 {
				t.Fatalf("last segment %d at %d (found %v), want %d at %d", got.Ordinal, got.Offset, ok, tc.want, tc.want*100)
			}
			if !slices.Equal(store.asked, tc.asked) {
				t.Fatalf("receipt reads %q, want %q", store.asked, tc.asked)
			}
		})
	}
}

// Targets are the conversations the policy names (the main conversation and the leaders, once each), each on the
// machine the Host answers, and a conversation whose machine is "" (an outside or ended direction) is left out.
func TestTargetsAreThePolicysConversationsOnTheirMachines(t *testing.T) {
	c := New(&fakeHost{
		FakeBase: platformtest.NewBase(t),
		roles:    NewRoles("main", "mac", []string{"lead-a", "lead-ended", "lead-b", "lead-a"}),
		machines: map[string]string{"main": "mac", "lead-a": "box", "lead-b": "box"},
	})
	policy := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, true, true)
	want := []segmentrotate.Ref{segmentrotate.NewRef("mac", "main"), segmentrotate.NewRef("box", "lead-a"), segmentrotate.NewRef("box", "lead-b")}
	if got := c.Targets(t.Context(), policy); !slices.Equal(got, want) {
		t.Fatalf("targets %v, want %v", got, want)
	}
	leadersOnly := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, false, true)
	if got := c.Targets(t.Context(), leadersOnly); !slices.Equal(got, want[1:]) {
		t.Fatalf("targets without the main conversation %v, want %v", got, want[1:])
	}
}

// The main conversation is the owner's only on the machine its route runs on, as the root's isMainSession says.
func TestRolesIsMainNeedsTheRouteMachine(t *testing.T) {
	r := NewRoles("main", "mac", []string{"lead-a"})
	for _, tc := range []struct {
		machine, sid string
		want         bool
	}{
		{"mac", "main", true},
		{"box", "main", false},
		{"mac", "lead-a", false},
		{"", "main", false},
	} {
		if got := r.isMain(tc.machine, tc.sid); got != tc.want {
			t.Errorf("isMain(%q, %q) = %v, want %v", tc.machine, tc.sid, got, tc.want)
		}
	}
	if NewRoles("", "mac", nil).isMain("mac", "") {
		t.Error("no main conversation is no conversation's")
	}
}

func TestPersistedCooldownReadsSettledAutomaticBatches(t *testing.T) {
	now := time.Now()
	batch := convswitch.ConversationSwitchBatch{CreatedAt: now.Add(-10 * time.Minute), AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true},
		Items: []convswitch.ConversationSwitchItem{{Machine: "mac", ConversationID: "main", Outcome: convswitch.Switched}}}
	state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{batch}}
	cooling := func(id string, at time.Time) bool {
		return autoFreshPersistedCoolingDown(state, "mac", id, at, segmentrotate.Policy{}, nil)
	}
	if !cooling("main", now) || cooling("main", now.Add(2*time.Hour)) || cooling("other", now) {
		t.Fatal("incorrect legacy cooldown")
	}
	batch.AutoFresh.Settled = false
	if cooling("main", now) {
		t.Fatal("unsettled rotation armed cooldown")
	}
}

// Pruning drops only the automatic batches that settled, with every item settled, longer ago than the batches are
// kept; the owner's own batches stay.
func TestPruneDropsOnlyOldSettledAutomaticBatches(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-segmentrotate.BatchKeep - time.Hour)
	switched := []convswitch.ConversationSwitchItem{{Outcome: convswitch.Switched}}
	state := convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{
		{ID: "old-settled", CreatedAt: old, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "old-unsettled", CreatedAt: old, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{}},
		{ID: "old-running", CreatedAt: old, Items: []convswitch.ConversationSwitchItem{{Outcome: convswitch.Switching}},
			AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "recent-settled", CreatedAt: now, Items: switched, AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: true}},
		{ID: "old-owners", CreatedAt: old, Items: switched},
	}}
	if !pruneAutoFreshSegments(&state, now) {
		t.Fatal("pruning an old settled batch must report a change")
	}
	var ids []string
	for _, b := range state.Batches {
		ids = append(ids, b.ID)
	}
	if want := []string{"old-unsettled", "old-running", "recent-settled", "old-owners"}; !slices.Equal(ids, want) {
		t.Fatalf("batches left %v, want %v", ids, want)
	}
	if pruneAutoFreshSegments(&state, now) {
		t.Fatal("nothing left to prune must report no change")
	}
}

// Nil collaborators must fail closed without panicking so an unwired or partially wired Component can never admit a
// rotation, probe live history, or crash on background sweeps.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	base := platformtest.NewBase(t)
	store := &recoveryStore{MemStore: base.MemStore()}
	base.SetStore(store)
	row := failedSession(now.Add(-time.Hour), invalidArgument)
	row.Compaction = nil
	base.SetSessions("box", row)

	policy := segmentrotate.NewPolicy(true, 10, 0, 100, 60, 30, true, false)
	h := &fakeHost{
		FakeBase: base,
		store:    store,
		policy:   policy,
		roles:    NewRoles("chat", "box", nil),
		machines: map[string]string{"chat": "box"},
		rotates:  map[string]bool{"box/chat": true},
	}
	ref := segmentrotate.NewRef("box", "chat")
	seg := segmentrotate.NewActiveSegment(ref, 0, now)
	conv := &db.LogicalConversation{
		MachineID: "box", SessionID: "chat", Epoch: 2,
		Segments: []logwire.Segment{segment(1, "retired"), segment(2, "active")},
	}

	for name, c := range map[string]*Component{
		"no options": New(h),
		"nil getters": New(h, WithCollaborators(
			func() *convswitch.Component { return nil },
			func() *logicalhistory.Component { return nil },
			func() *models.Component { return nil },
			nil,
			func() *autocompact.Component { return nil },
			func() *relay.Ledger { return nil },
			func() *meetingbook.Hooks { return nil },
			func() *meetingbook.Port { return nil },
			nil,
			func() time.Duration { return 0 },
		)),
	} {
		t.Run(name, func(t *testing.T) {
			if c.Ready(ctx) {
				t.Fatal("Ready must fail closed without convswitch")
			}
			if _, ok := c.Eligible(ctx, ref, now, policy); ok {
				t.Fatal("Eligible must fail closed with nil collaborators")
			}
			if _, _, ok := c.ProbeMetrics(ctx, seg, policy); ok {
				t.Fatal("ProbeMetrics must fail closed without logicalhistory")
			}
			if c.StartRotation(ctx, ref, now, policy, segmentrotate.NewTrigger(seg, 0, 100)) {
				t.Fatal("StartRotation must fail closed without convswitch")
			}
			if c.Valid(ctx, convswitch.ConversationSwitchState{}, convswitch.ConversationSwitchItem{Machine: "box", ConversationID: "chat"}, convswitch.ConversationSwitchAutoFresh{}) {
				t.Fatal("Valid must fail closed without convswitch")
			}
			var st convswitch.ConversationSwitchState
			if c.Settle(ctx, &st, now) {
				t.Fatal("Settle must report no change without convswitch")
			}
			c.Committed(convswitch.ConversationSwitchBatch{})
			c.ObserveCompactions("box", []proto.Session{failedSession(now, invalidArgument)})
			c.recoverCompaction(ref, now)
			if _, ok := c.LastSegment(ctx, conv); ok {
				t.Fatal("LastSegment must return false without convswitch")
			}
			if !c.conversationSwitchBusy("box", "chat", row) {
				t.Fatal("conversationSwitchBusy must fail closed (true) without logicalhistory")
			}
			if !c.isZeroTurnPreparedSegment(ctx, conv, segment(2, "active")) {
				t.Fatal("isZeroTurnPreparedSegment must fail closed (true) without logicalhistory")
			}
			if !c.isGuest(ctx, "box", "chat") {
				t.Fatal("isGuest must fail closed (true) without guest book")
			}
			if !c.meetingTurnNow("box", "chat") {
				t.Fatal("meetingTurnNow must fail closed (true) without meeting hooks")
			}
			if !c.hasPendingMainInteraction("box", "chat") {
				t.Fatal("hasPendingMainInteraction must fail closed (true) without autocompact")
			}
			if c.queuedFor("chat") <= 0 {
				t.Fatal("queuedFor must fail closed (>0) without relay ledger")
			}
			if !c.launcherUnusable(ctx, "box", "claude") {
				t.Fatal("launcherUnusable must fail closed (true) without models")
			}
			if c.historyTimeout() != defaultHistoryTimeout {
				t.Fatalf("historyTimeout = %v, want %v", c.historyTimeout(), defaultHistoryTimeout)
			}
		})
	}

	// A missing mainAutoCompact book must also fail closed on the main conversation even when every other gate allows it.
	mainOnlyNil := h.component()
	mainOnlyNil.mainAutoCompact = nil
	if _, ok := mainOnlyNil.Eligible(ctx, ref, now, policy); ok {
		t.Fatal("Eligible must fail closed for the main conversation when mainAutoCompact is nil")
	}
}
