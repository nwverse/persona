package agystop_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agystop"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestDecide_BackgroundHeldWorking is the deterministic node-adapter
// regression for #32423: a Working row whose only hold is a background
// projection and with no active foreground driving call is allowed to forward
// stop_background. The ambiguous Working row (background tasks but no positive
// held projection) stays fail-closed, matching the pinned root test.
func TestDecide_BackgroundHeldWorking(t *testing.T) {
	tests := []struct {
		name       string
		row        proto.Session
		turnActive bool
		wantAllow  bool
	}{
		{
			name: "background_waiting_working_not_turn_active_allows",
			row: proto.Session{
				Status:            proto.StatusWorking,
				BackgroundWaiting: true,
			},
			wantAllow: true,
		},
		{
			name: "background_working_working_allows",
			row: proto.Session{
				Status:            proto.StatusWorking,
				BackgroundWorking: true,
				BackgroundWaiting: false,
			},
			wantAllow: true,
		},
		{
			name: "background_held_but_foreground_turn_active_denies",
			row: proto.Session{
				Status:            proto.StatusWorking,
				BackgroundWaiting: true,
			},
			turnActive: true,
			wantAllow:  false,
		},
		{
			name: "ambiguous_working_without_held_projection_denies",
			row: proto.Session{
				Status: proto.StatusWorking,
			},
			wantAllow: false,
		},
		{
			name: "blocked_approval_always_denies_even_if_background_held",
			row: proto.Session{
				Status:            proto.StatusBlocked,
				BackgroundWaiting: true,
			},
			wantAllow: false,
		},
		{
			name: "pending_interactions_denies",
			row: proto.Session{
				Status:              proto.StatusWorking,
				BackgroundWorking:   true,
				PendingInteractions: 1,
			},
			wantAllow: false,
		},
		{
			name:      "done_allows",
			row:       proto.Session{Status: proto.StatusDone},
			wantAllow: true,
		},
		{
			name:      "idle_allows",
			row:       proto.Session{Status: proto.StatusIdle},
			wantAllow: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := agystop.Decide(tc.row, tc.turnActive)
			if d.Allow != tc.wantAllow {
				t.Fatalf("Decide allow=%v reason=%q, want allow=%v", d.Allow, d.Reason, tc.wantAllow)
			}
			if agystop.Allow(tc.row, tc.turnActive) != tc.wantAllow {
				t.Fatalf("Allow mismatch for %s", tc.name)
			}
		})
	}
}
