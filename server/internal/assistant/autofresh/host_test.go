package autofresh

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, the owner's roles and each conversation's
// machine a test gives it, and no switch book, history, models or compaction behind it.
type fakeHost struct {
	*platformtest.FakeBase
	roles    Roles
	machines map[string]string // TargetMachine's answers; a conversation not here answers ""
}

func (fakeHost) ConversationSwitchBusy(string, string, proto.Session) bool { return false }

func (fakeHost) Convswitch() *convswitch.Component { return nil }

func (fakeHost) ExecutionNow(string, proto.Session, *db.LogicalConversation) models.ConversationExecution {
	return models.ConversationExecution{}
}

func (fakeHost) HasPendingMainInteraction(string, string) bool { return false }

func (fakeHost) HistoryTimeout() time.Duration { return time.Second }

func (fakeHost) IsGuest(context.Context, string, string) bool { return false }

func (fakeHost) IsStopping() bool { return false }

func (fakeHost) IsZeroTurnPreparedSegment(context.Context, *db.LogicalConversation, conversationlog.Segment) bool {
	return false
}

func (fakeHost) LogicalHistory() *logicalhistory.Component { return nil }

func (fakeHost) MainAutoCompact() *maincompact.Book { return &maincompact.Book{} }

func (fakeHost) MeetingTurnNow(string, string) bool { return false }

func (fakeHost) Models() *models.Component { return nil }

func (fakeHost) Policy() segmentrotate.Policy { return segmentrotate.Policy{} }

func (fakeHost) QueuedFor(string) int { return 0 }

func (h fakeHost) Roles(context.Context) Roles { return h.roles }

func (fakeHost) Rotates(context.Context, string, string) bool { return false }

func (fakeHost) SegmentsEnabled(context.Context) bool { return true }

func (h fakeHost) TargetMachine(_ context.Context, sid string) string { return h.machines[sid] }

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"). The fake's
// store switches no logical conversation, so a sweep is not ready to run on it.
func TestNewTakesNoService(t *testing.T) {
	c := New(fakeHost{FakeBase: platformtest.NewBase(t)})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	if c.Ready(t.Context()) {
		t.Fatal("a store that switches no logical conversation must leave the sweep not ready")
	}
	if got := c.LastSegment(t.Context(), &db.LogicalConversation{}); got != 0 {
		t.Fatalf("a store without the switch receipts must show no last rotation, got %d", got)
	}
}

// Targets are the conversations the policy names (the main conversation and the leaders, once each), each on the
// machine the Host answers, and a conversation whose machine is "" (an outside or ended direction) is left out.
func TestTargetsAreThePolicysConversationsOnTheirMachines(t *testing.T) {
	c := New(fakeHost{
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

// A restarted manager reads the cooldown from the settled automatic batches it saved: a rotation that switched holds
// the conversation for the policy's cooldown, and a batch that has not settled holds nothing.
func TestPersistedCooldownReadsSettledAutomaticBatches(t *testing.T) {
	now := time.Now().UTC()
	policy := segmentrotate.NewPolicy(true, segmentrotate.DefaultIdleMinutes, segmentrotate.DefaultMinCompactions,
		segmentrotate.DefaultMaxItems, segmentrotate.DefaultCooldownMinutes, segmentrotate.DefaultFailureCooldownMinutes, true, true)
	batch := func(settled bool) convswitch.ConversationSwitchState {
		return convswitch.ConversationSwitchState{Batches: []convswitch.ConversationSwitchBatch{{
			CreatedAt: now.Add(-10 * time.Minute),
			Items:     []convswitch.ConversationSwitchItem{{Machine: "mac", ConversationID: "main", Outcome: convswitch.Switched}},
			AutoFresh: &convswitch.ConversationSwitchAutoFresh{Settled: settled},
		}}}
	}
	if !autoFreshPersistedCoolingDown(batch(true), "mac", "main", now, policy) {
		t.Fatal("a rotation settled ten minutes ago must still cool down")
	}
	if autoFreshPersistedCoolingDown(batch(true), "mac", "main", now.Add(2*time.Hour), policy) {
		t.Fatal("the cooldown must end after the policy's minutes")
	}
	if autoFreshPersistedCoolingDown(batch(true), "mac", "other", now, policy) {
		t.Fatal("another conversation's rotation must not hold this one")
	}
	if autoFreshPersistedCoolingDown(batch(false), "mac", "main", now, policy) {
		t.Fatal("a batch that has not settled must hold nothing")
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
