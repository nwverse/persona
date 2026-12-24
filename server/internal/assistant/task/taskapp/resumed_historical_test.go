package taskapp

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestStaleHistoricalPeerReleasedForResumedRecovery documents why an older linked session that is stale-unknown or
// stopped/history-only must not pin supervision.resumed_at once a newer current agent is settled. Genuinely active
// older links stay blocking (fail-closed).
func TestStaleHistoricalPeerReleasedForResumedRecovery(t *testing.T) {
	now := time.Now().UTC()
	oldAt := now.Add(-2 * time.Hour)
	newAt := now.Add(-time.Minute)
	agentAt := func(i int) (string, string, bool, time.Time) {
		switch i {
		case 0:
			return "box", "old-hist", true, oldAt
		case 1:
			return "box", "current", true, newAt
		}
		return "", "", false, time.Time{}
	}
	cases := []struct {
		name     string
		oldRow   proto.Session
		wantGone bool
	}{
		{
			name:     "stale unknown old row released",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: oldAt},
			wantGone: true,
		},
		{
			name:     "archived unknown old row released after a later archive update",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: now},
			wantGone: true,
		},
		{
			name:     "recent unarchived unknown old row stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "archived working old row stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusWorking, State: proto.StateWorking, Archived: true, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "archived unknown old row with a pending question stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, PendingInteractions: 1, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "archived unknown old row with queued input stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, Queued: []string{"next"}, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "offline history old row released",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusOffline, State: proto.StateOffline, SourceKind: "codex_history", UpdatedAt: oldAt},
			wantGone: true,
		},
		{
			name:     "active working old row stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusWorking, State: proto.StateWorking, PaneID: "%1", UpdatedAt: now},
			wantGone: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current := proto.Session{MachineID: "box", SessionID: "current", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now}
			gone := SupersededAgents(2, agentAt, []proto.Session{tc.oldRow, current})
			if got := gone[[2]string{"box", "old-hist"}]; got != tc.wantGone {
				t.Fatalf("old-hist gone=%v, want %v (gone=%v)", got, tc.wantGone, gone)
			}
		})
	}
}

func TestArchivedHistoricalPeerDoesNotHoldSettlement(t *testing.T) {
	now := time.Now().UTC()
	oldAt := now.Add(-2 * time.Hour)
	newAt := now.Add(-time.Minute)
	for _, tc := range []struct {
		name        string
		oldRow      proto.Session
		wantSettled bool
	}{
		{
			name: "archived unknown previous session",
			oldRow: proto.Session{
				MachineID: "box", SessionID: "old-hist", Title: "Previous worker",
				Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: now,
			},
			wantSettled: true,
		},
		{
			name: "unarchived unknown previous session",
			oldRow: proto.Session{
				MachineID: "box", SessionID: "old-hist", Title: "Previous worker",
				Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: now,
			},
			wantSettled: false,
		},
		{
			name: "archived working previous session",
			oldRow: proto.Session{
				MachineID: "box", SessionID: "old-hist", Title: "Previous worker",
				Status: proto.StatusWorking, State: proto.StateWorking, Archived: true, UpdatedAt: now,
			},
			wantSettled: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := proto.Session{
				MachineID: "box", SessionID: "current", Title: "Current worker",
				Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now,
			}
			rows := []proto.Session{tc.oldRow, current}
			linkedAt := []time.Time{oldAt, newAt}
			link := func(i int) (string, string, bool, time.Time) {
				return "box", rows[i].SessionID, true, linkedAt[i]
			}
			gone := SupersededAgents(len(rows), link, rows)
			settledIn := func(_ []proto.Session, c proto.Session) bool {
				return AgentSettled(c, c.SessionID == "current", now, false)
			}
			if got := TaskAgentsSettledCurrent(len(rows), func(i int) (string, string, bool) {
				m, sid, active, _ := link(i)
				return m, sid, active
			}, rows, gone, settledIn); got != tc.wantSettled {
				t.Fatalf("TaskAgentsSettledCurrent = %v, want %v (gone=%v)", got, tc.wantSettled, gone)
			}
			active := make([]int, 0, len(rows))
			for i := range rows {
				if !gone[[2]string{"box", rows[i].SessionID}] {
					active = append(active, i)
				}
			}
			holders := FormatTaskSettleHolders(len(active), func(i int) (string, string, string) {
				c := rows[active[i]]
				return c.MachineID, c.SessionID, c.Title
			}, CurrentTaskAgents(rows, gone), nil, nil, settledIn)
			if tc.wantSettled && holders != "" {
				t.Fatalf("settlement is still held by %q", holders)
			}
			if !tc.wantSettled && !strings.Contains(holders, "Previous worker") {
				t.Fatalf("active previous session must keep holding settlement, got %q", holders)
			}
			reviewErr := ResumedReviewError("task", rows, CurrentTaskAgents(rows, gone), nil, len(active),
				func(i int) (string, string, string, bool) {
					c := rows[active[i]]
					return c.MachineID, c.SessionID, c.Title, false
				},
				func(c proto.Session) (bool, bool, bool) { return settledIn(nil, c), false, false })
			if reviewErr == nil {
				t.Fatal("ResumedReviewError must keep its refusal detail")
			}
			if tc.wantSettled && strings.Contains(reviewErr.Error(), "Previous worker") {
				t.Fatalf("refusal still names the archived predecessor: %v", reviewErr)
			}
			if !tc.wantSettled && !strings.Contains(reviewErr.Error(), "Previous worker") {
				t.Fatalf("refusal must name the unsafe predecessor: %v", reviewErr)
			}
		})
	}
}

func TestSingleUnarchivedUnknownRemainsASettleHolder(t *testing.T) {
	row := proto.Session{
		MachineID: "box", SessionID: "only", Title: "Only worker",
		Status: proto.StatusUnknown, State: proto.StateUnknown,
	}
	gone := SupersededAgents(1, func(int) (string, string, bool, time.Time) {
		return "box", "only", true, time.Now().UTC()
	}, []proto.Session{row})
	if len(gone) != 0 {
		t.Fatalf("a lone unknown row must not be superseded: %v", gone)
	}
	if AgentSettled(row, false, time.Time{}, false) {
		t.Fatal("a lone unarchived unknown row must not settle")
	}
	holders := FormatTaskSettleHolders(1, func(int) (string, string, string) {
		return "box", "only", row.Title
	}, []proto.Session{row}, nil, nil, func(_ []proto.Session, c proto.Session) bool {
		return AgentSettled(c, false, time.Time{}, false)
	})
	if !strings.Contains(holders, "Only worker") || !strings.Contains(holders, "(unknown)") {
		t.Fatalf("unknown row must remain visible as the settle holder, got %q", holders)
	}
}
