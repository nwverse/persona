package permconfirm_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestSessionUnresolvedApproval(t *testing.T) {
	ix := proto.Interaction{MachineID: "m1", SessionID: "s1"}
	for _, tc := range []struct {
		name    string
		session proto.Session
		pending []proto.Interaction
		want    bool
	}{
		{"idle no pending", proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusIdle}, nil, false},
		{"blocked at an ordinary terminal dialog", proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusBlocked}, nil, false},
		{"blocked with zero reported interactions", proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusBlocked, PendingInteractions: 0}, nil, false},
		{"reported pending count", proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusIdle, PendingInteractions: 1}, nil, true},
		{"matching pending interaction", proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusIdle}, []proto.Interaction{ix}, true},
		{"other session's interaction", proto.Session{MachineID: "m1", SessionID: "s1"}, []proto.Interaction{{MachineID: "m1", SessionID: "other"}}, false},
		{"other machine's interaction", proto.Session{MachineID: "m1", SessionID: "s1"}, []proto.Interaction{{MachineID: "m2", SessionID: "s1"}}, false},
		{"blocked status does not override a real card", proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusBlocked}, []proto.Interaction{ix}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := permconfirm.SessionUnresolvedApproval(tc.session, tc.pending); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// The gate depends only on real pending work: neither StatusBlocked nor any other status name counts on its own.
func TestRapidSessionUnresolvedApprovalInvariant(t *testing.T) {
	statuses := []string{"", proto.StatusIdle, proto.StatusWorking, proto.StatusBlocked, proto.StatusOffline, proto.StatusDone}
	rapid.Check(t, func(t *rapid.T) {
		status := rapid.OneOf(rapid.SampledFrom(statuses), rapid.String()).Draw(t, "status")
		count := rapid.IntRange(0, 3).Draw(t, "pending_count")
		includeMatch := rapid.Bool().Draw(t, "include_match")
		var pending []proto.Interaction
		if includeMatch {
			pending = append(pending, proto.Interaction{MachineID: "m1", SessionID: "s1"})
		}
		session := proto.Session{MachineID: "m1", SessionID: "s1", Status: status, PendingInteractions: count}
		want := count > 0 || includeMatch
		if got := permconfirm.SessionUnresolvedApproval(session, pending); got != want {
			t.Fatalf("status=%q count=%d match=%v got=%v want=%v", status, count, includeMatch, got, want)
		}
	})
}

func TestSessionBlockedAwaitingCard(t *testing.T) {
	blocked := proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusBlocked}
	if !permconfirm.SessionBlockedAwaitingCard(blocked, nil) {
		t.Fatal("automatic path must keep the blocked-status race guard")
	}
	idle := proto.Session{MachineID: "m1", SessionID: "s1", Status: proto.StatusIdle}
	if permconfirm.SessionBlockedAwaitingCard(idle, nil) {
		t.Fatal("idle session must not await a card")
	}
}
