package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type logicalUpdatedAtStore struct {
	*fleetMem
	convs []db.LogicalConversation
}

func (m *logicalUpdatedAtStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	for i := range m.convs {
		c := m.convs[i]
		if c.MachineID == machine && c.SessionID == session {
			return &c, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				return &c, nil
			}
		}
	}
	return nil, nil
}

func (m *logicalUpdatedAtStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	out := make([]db.LogicalConversation, len(m.convs))
	copy(out, m.convs)
	return out, nil
}

func (m *logicalUpdatedAtStore) AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error {
	return nil
}
func (m *logicalUpdatedAtStore) AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return nil, nil, nil
}
func (m *logicalUpdatedAtStore) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Time{}, nil
}
func (m *logicalUpdatedAtStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}
func (m *logicalUpdatedAtStore) CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error) {
	return nil, nil
}
func (m *logicalUpdatedAtStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}
func (m *logicalUpdatedAtStore) PrepareConversationSegment(context.Context, string, string, string, conversationlog.Segment, db.SegmentRoute, int) error {
	return nil
}
func (m *logicalUpdatedAtStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}
func (m *logicalUpdatedAtStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}
func (m *logicalUpdatedAtStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}
func (m *logicalUpdatedAtStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}
func (m *logicalUpdatedAtStore) ConversationSegmentClosed(context.Context, string) error {
	return nil
}
func (m *logicalUpdatedAtStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}
func (m *logicalUpdatedAtStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}
func (m *logicalUpdatedAtStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}
func (m *logicalUpdatedAtStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

var _ logicalConversationStore = (*logicalUpdatedAtStore)(nil)

// Offline logical placeholders inherit the conversation's persisted last-activity timestamp instead of Go's zero
// time, stay offline (never unread), and fall back to a real SeenAt when persisted activity is absent.
func TestLogicalPlaceholderUsesPersistedUpdatedAtAndSeenAtFallback(t *testing.T) {
	persistedAt := time.Date(2026, 12, 4, 12, 59, 29, 0, time.UTC)
	liveAt := time.Date(2026, 12, 6, 10, 10, 0, 0, time.UTC)
	seenAt := time.Date(2026, 12, 5, 16, 2, 34, 0, time.UTC)
	epochZero := time.Unix(0, 0).UTC()

	st := &logicalUpdatedAtStore{
		fleetMem: newFleetMem(),
		convs: []db.LogicalConversation{
			{
				MachineID: "removed-source",
				SessionID: "chat-persisted",
				Epoch:     2,
				UpdatedAt: persistedAt,
				Segments: []conversationlog.Segment{
					{ID: "seg-1", Ordinal: 1, MachineID: "removed-source", SessionID: "chat-persisted", State: "retired"},
					{ID: "seg-2", Ordinal: 2, MachineID: "target-box", SessionID: "phys-offline", State: "active"},
				},
			},
			{
				MachineID: "removed-source",
				SessionID: "chat-live",
				Epoch:     2,
				UpdatedAt: persistedAt,
				Segments: []conversationlog.Segment{
					{ID: "seg-3", Ordinal: 1, MachineID: "removed-source", SessionID: "chat-live", State: "retired"},
					{ID: "seg-4", Ordinal: 2, MachineID: "target-box", SessionID: "phys-live", State: "active"},
				},
			},
			{
				MachineID: "removed-source",
				SessionID: "chat-seen-only",
				Epoch:     2,
				Segments: []conversationlog.Segment{
					{ID: "seg-5", Ordinal: 1, MachineID: "removed-source", SessionID: "chat-seen-only", State: "retired"},
					{ID: "seg-6", Ordinal: 2, MachineID: "target-box", SessionID: "phys-seen-only", State: "active"},
				},
			},
			{
				MachineID: "removed-source",
				SessionID: "chat-epoch-seen",
				Epoch:     2,
				Segments: []conversationlog.Segment{
					{ID: "seg-7", Ordinal: 1, MachineID: "removed-source", SessionID: "chat-epoch-seen", State: "retired"},
					{ID: "seg-8", Ordinal: 2, MachineID: "target-box", SessionID: "phys-epoch-seen", State: "active"},
				},
			},
		},
	}

	phys := newFleetDevs()
	phys.add("target-box", "Target Box")
	phys.setSessions("target-box", []proto.Session{
		{MachineID: "target-box", SessionID: "phys-live", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, UpdatedAt: liveAt},
	})

	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }, Logf: testLogf(t), Devices: phys})
	s.logicalChanged()
	s.fleet.mu.Lock()
	if s.fleet.seen == nil {
		s.fleet.seen = map[[2]string]time.Time{}
	}
	s.fleet.seen[[2]string{"removed-source", "chat-seen-only"}] = seenAt
	s.fleet.seen[[2]string{"removed-source", "chat-epoch-seen"}] = epochZero
	s.fleet.mu.Unlock()

	list, ok := s.devs.Sessions("removed-source")
	if !ok {
		t.Fatal("expected Sessions(removed-source) to be known")
	}
	decorated := s.decorateInventory("removed-source", list, true)
	byID := map[string]proto.Session{}
	for _, row := range decorated {
		byID[row.SessionID] = row
	}

	if got := byID["chat-persisted"]; !got.UpdatedAt.Equal(persistedAt) || got.State != proto.StateOffline {
		t.Fatalf("chat-persisted: updated_at=%v state=%q, want %v / offline", got.UpdatedAt, got.State, persistedAt)
	}
	if got := byID["chat-live"]; !got.UpdatedAt.Equal(liveAt) {
		t.Fatalf("chat-live: updated_at=%v, want live %v", got.UpdatedAt, liveAt)
	}
	if got := byID["chat-seen-only"]; !got.UpdatedAt.Equal(seenAt) || got.State != proto.StateOffline {
		t.Fatalf("chat-seen-only: updated_at=%v state=%q, want seen fallback %v / offline", got.UpdatedAt, got.State, seenAt)
	}
	if got := byID["chat-epoch-seen"]; !got.UpdatedAt.IsZero() {
		t.Fatalf("chat-epoch-seen: updated_at=%v, want zero (epoch sentinel must not leak)", got.UpdatedAt)
	}
}
