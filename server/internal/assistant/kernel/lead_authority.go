package kernel

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/modapi"
)

// workspaceConfig preserves the manager's project proposals when adding lead verification.
type workspaceConfig interface {
	modapi.WorkspaceConfigPort
	modapi.WorkspaceDirectionProjectProposer
}

// leadAuthority adds live direction-lead seat verification to the workspace config port a module receives.
type leadAuthority struct {
	workspaceConfig
	sameMachine func(a, b string) bool
}

// NewWorkspaceLeadAuthority wraps config with modapi.WorkspaceLeadAuthority while keeping its full port method set.
func NewWorkspaceLeadAuthority(config workspaceConfig, sameMachine func(a, b string) bool) modapi.WorkspaceConfigPort {
	return &leadAuthority{workspaceConfig: config, sameMachine: sameMachine}
}

// AuthorizeDirectionLead loads the authoritative direction view and checks the calling session against its current
// live seat, returning that view.
func (a *leadAuthority) AuthorizeDirectionLead(ctx context.Context, call modapi.ToolCall, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	view, err := a.Direction(ctx, id)
	if err != nil {
		return modapi.WorkspaceDirection{}, err
	}
	return AuthorizeDirectionView(view, call, a.sameMachine)
}

// AuthorizeDirectionView is the pure seat/tenure predicate over an already authoritative direction view. A missing
// seat, an ended direction, an empty caller session, a former or other-direction session or a machine mismatch fails
// with modapi.ErrWorkspaceLeadUnauthorized.
func AuthorizeDirectionView(view modapi.WorkspaceDirection, call modapi.ToolCall, sameMachine func(a, b string) bool) (modapi.WorkspaceDirection, error) {
	if call.Session == "" {
		return modapi.WorkspaceDirection{}, modapi.ErrWorkspaceLeadUnauthorized
	}
	if !view.EndedAt.IsZero() || view.TenureID == "" {
		return modapi.WorkspaceDirection{}, modapi.ErrWorkspaceLeadUnauthorized
	}
	// An external coding Agent occupies the seat through its own machine/session binding, a conversation as the lead.
	// The direction's id proves nothing: it can be spelled like a conversation that handed the direction over.
	if seat := cmp.Or(string(view.SessionID), string(view.Lead)); string(call.Session) != seat {
		return modapi.WorkspaceDirection{}, modapi.ErrWorkspaceLeadUnauthorized
	}
	if host := string(view.MachineID); host != "" {
		machine := string(call.Machine)
		if machine == "" || sameMachine == nil || !sameMachine(machine, host) {
			return modapi.WorkspaceDirection{}, modapi.ErrWorkspaceLeadUnauthorized
		}
	}
	return view, nil
}
