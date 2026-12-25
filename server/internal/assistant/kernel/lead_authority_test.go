package kernel

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TestAuthorizeDirectionView pins the live-seat boundary: only the current lead conversation (or the bound external
// Agent seat on its machine) passes, and the authoritative tenure is returned verbatim.
func TestAuthorizeDirectionView(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	sameMachine := func(a, b string) bool { return a != "" && b != "" && a == b }

	native := modapi.WorkspaceDirection{ID: "conv-lead", TenureID: "tenure-native"}
	external := modapi.WorkspaceDirection{
		ID: "dir-external", TenureID: "tenure-external",
		MachineID: "mac-1", SessionID: "agent-seat-1",
	}

	cases := []struct {
		name        string
		view        modapi.WorkspaceDirection
		call        modapi.ToolCall
		sameMachine func(string, string) bool
		wantTenure  modapi.WorkspaceTenureID
		wantErr     bool
	}{
		{
			name:        "current native lead session",
			view:        native,
			call:        modapi.ToolCall{Session: "conv-lead"},
			sameMachine: sameMachine,
			wantTenure:  "tenure-native",
		},
		{
			name:        "native lead with matching machine",
			view:        modapi.WorkspaceDirection{ID: "conv-lead", TenureID: "tenure-native", MachineID: "mac-1"},
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "conv-lead"},
			sameMachine: sameMachine, wantTenure: "tenure-native",
		},
		{
			name:        "former lead session after handover",
			view:        native,
			call:        modapi.ToolCall{Session: "conv-old-lead"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "another direction's session",
			view:        native,
			call:        modapi.ToolCall{Session: "conv-other"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "empty calling session",
			view:        native,
			call:        modapi.ToolCall{},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name: "ended direction",
			view: func() modapi.WorkspaceDirection {
				v := native
				v.EndedAt = now
				return v
			}(),
			call:        modapi.ToolCall{Session: "conv-lead"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "direction without an authoritative seat tenure",
			view:        modapi.WorkspaceDirection{ID: "conv-legacy"},
			call:        modapi.ToolCall{Session: "conv-legacy"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "current external Agent seat on its machine",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "agent-seat-1"},
			sameMachine: sameMachine, wantTenure: "tenure-external",
		},
		{
			name:        "external direction called by another session",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "agent-seat-2"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "external seat called from another machine",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-2"), Session: "agent-seat-1"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "external seat call missing machine",
			view:        external,
			call:        modapi.ToolCall{Session: "agent-seat-1"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "host machine check unavailable",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "agent-seat-1"},
			sameMachine: nil, wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AuthorizeDirectionView(tc.view, tc.call, tc.sameMachine)
			if tc.wantErr {
				if err != modapi.ErrWorkspaceLeadUnauthorized {
					t.Fatalf("err = %v, want %v", err, modapi.ErrWorkspaceLeadUnauthorized)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantTenure {
				t.Fatalf("tenure = %q, want %q", got, tc.wantTenure)
			}
		})
	}
}
