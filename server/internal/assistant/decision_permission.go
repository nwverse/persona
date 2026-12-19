package assistant

import (
	"cmp"
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type executionModeKey struct{}
type executionRevisionKey struct{}
type verifiedExecutionKey struct{}

var errExecutionPermissionChanged = i18n.ErrEnglish("assistant-reports.execution_permission_changed")

func executionMode(ctx context.Context) string {
	mode, _ := ctx.Value(executionModeKey{}).(string)
	return mode
}

// The card and the eventual start consult the same launcher, role, space and
// device rules. Never infer a writable target from the reviewer's own role.
func (s *Service) executionOffer(ctx context.Context, todo Todo) *assistantwire.TodoExecutionPermission {
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok || !pred.executionNeedsApproval() || pred.agent.SessionID != lastAgent(todo).SessionID {
		return nil
	}
	next := PlanTask{Machine: pred.agent.MachineID, Cwd: pred.cwd(), Supervisor: supervisorOf(todo), TodoID: todo.ID}
	preview := s.previewTaskPermission(ctx, next, "")
	offer := &assistantwire.TodoExecutionPermission{
		Mode: cmp.Or(preview.Effective, preview.Requested, proto.ModeDefault), Source: preview.Source,
		Role: preview.Role, RoleID: preview.RoleID, Machine: preview.Machine, Launcher: preview.Launcher,
		Agent: preview.Agent, Host: preview.Host, Workspace: preview.Workspace, Reason: preview.Reason,
		AllowedModes: preview.AllowedModes,
	}
	switch {
	case preview.Source == "native":
		// A new writable grant always needs a verifiable explicit mode.
		offer.Reason, offer.AllowedModes = "unverified", []string{}
	case offer.Mode == proto.ModePlan || offer.Reason == "readonly":
		offer.Reason, offer.AllowedModes = "readonly", []string{}
	case offer.Reason == "unsupported" && slices.Contains(offer.AllowedModes, proto.ModeDefault):
		// A narrower alternative requires its own explicit selection.
		offer.AllowedModes = []string{proto.ModeDefault}
	case offer.Reason != "":
		offer.AllowedModes = []string{}
	}
	var scope string
	if brief, exists := s.briefOfTodo(todo.ID); exists {
		scope = brief.scopeRevision().UTC().String()
	}
	offer.Revision = permissionRevision([]any{preview.Revision, pred.agent.SessionID, pred.agent.LinkedAt, scope})
	return offer
}

// Terminal Claude takes an explicit permission flag. A generic runtime can
// degrade auto to bypass, and terminal Codex uses its local config for modes
// other than plan and bypass. Do not promise a prompting mode on those hosts.
func supportsConfirmedMode(machine Device, launch assistantwire.ResolvedLaunchWire, fit models.StartAgent, mode string) bool {
	if mode == "" || fit.Snapshot == "" || fit.Snapshot != fit.Agent || !fit.SupportsPermissionMode(mode) || fit.PermissionModes != 0 && !fit.PermissionModes.Has(mode) ||
		proto.IsExternalLauncher(launch.LegacyLauncher) {
		return false
	}
	host := cmp.Or(launch.Host, machine.Engine)
	terminal := models.IsTerminalLauncherSource(fit.Source, fit.Agent) &&
		(host == "" || host == proto.EngineHerdrBoth || proto.IsEngineHost(host) && !proto.RuntimeEngine(host))
	if mode == proto.ModeBypass {
		return terminal && (fit.Agent == "claude" || fit.Agent == "codex" || fit.Agent == "agy") ||
			fit.Agent == "agy" && host == proto.HostAgy
	}
	return fit.Agent == "claude" && !fit.AutoAccept && terminal
}

func (s *Service) taskModeSource(ctx context.Context, resolved assistantwire.ResolvedLaunchWire, fit models.StartAgent, mode string) string {
	switch resolved.Sources.Capability {
	case "preset":
		return "role"
	case "space_default":
		return "space"
	case "model_config":
		return "agent"
	case "explicit":
		return "explicit"
	}
	if !fit.AllowAll() && mode != "" && s.settings(ctx).DefaultPermissionMode == mode {
		return "global"
	}
	return "launcher"
}

// Only an owner-app option press can name a mode. Pending offers can change
// with settings. Bind exactly the displayed revision to the answer, including
// when the recommendation is selected through the one-click accept path.
func (s *Service) checkExecutionMode(ctx context.Context, todo Todo, ask *acceptAsk, index int) (context.Context, error) {
	mode := executionMode(ctx)
	if mode == "" {
		if index >= 0 && ask.Options[index].ExecutionPermission != nil && ctx.Value(ownerDecisionCardKey{}) == true {
			return ctx, errExecutionPermissionChanged
		}
		return ctx, nil
	}
	if index < 0 || ctx.Value(ownerDecisionCardKey{}) != true || ask.ByDefault || ask.Check != "" || ask.OutsideID != "" {
		return ctx, errExecutionPermissionChanged
	}
	option := ask.Options[index]
	offer := option.ExecutionPermission
	if !option.GrantsExecute || offer == nil {
		return ctx, errExecutionPermissionChanged
	}
	revision, _ := ctx.Value(executionRevisionKey{}).(string)
	current := s.executionOffer(ctx, todo)
	if current == nil || revision == "" || revision != current.Revision || offer.Workspace != current.Workspace ||
		!slices.Contains(current.AllowedModes, mode) {
		return ctx, errExecutionPermissionChanged
	}
	return context.WithValue(ctx, verifiedExecutionKey{}, current), nil
}

// The one-time choice names the assignment that was shown. A later machine,
// pooled placement, or different worktree requires a fresh owner decision.
func (s *Service) bindExecutionGrant(t *PlanTask, grant db.TodoDecisionRow) error {
	if grant.ExecutionWorkspace == "" || !proto.NodeAbs(grant.ExecutionWorkspace) ||
		grant.ExecutionLauncher == "" || grant.ExecutionAgent == "" ||
		t.Launcher != "" && t.Launcher != grant.ExecutionLauncher ||
		t.Host != "" && t.Host != grant.ExecutionHost ||
		t.Tier != "" && t.Tier != grant.ExecutionRole ||
		t.Cwd != grant.ExecutionWorkspace || taskRunDir(*t) != grant.ExecutionWorkspace ||
		t.Machine != "" && !s.sameMachine(t.Machine, grant.SourceMachine) ||
		t.Permission != "" && t.Permission != grant.ExecutionMode ||
		t.Capability != "" && t.Capability != dispatchcap.ModeRequiredCeiling(grant.ExecutionMode) {
		return errExecutionPermissionChanged
	}
	if w := t.Workspace; w != nil && w.Mode != workspaceNone &&
		(w.Mode != workspaceExisting || w.Existing != grant.ExecutionWorkspace) {
		return errExecutionPermissionChanged
	}
	if t.Workspace == nil {
		t.Workspace = &TaskWorkspace{Mode: workspaceNone}
	}
	t.Machine, t.MachinePolicy = grant.SourceMachine, machineFixed
	t.Tier = grant.ExecutionRole
	if t.Tier == "" {
		t.Launcher = grant.ExecutionLauncher
	}
	t.ExecutionDecisionID, t.PermissionSource = grant.ID, grant.ExecutionSource
	t.Permission, t.CallerPermission = grant.ExecutionMode, &grant.ExecutionMode
	t.ReadonlyOwnerApproved, t.preservePermission = true, true
	return nil
}

func (s *Service) checkExecutionStart(ctx context.Context, t *PlanTask, machine Device, launch assistantwire.ResolvedLaunchWire, fit models.StartAgent) error {
	todo, exists := s.todoNow(t.Continues)
	if !exists || !supportsConfirmedMode(machine, launch, fit, t.Permission) || t.Readonly ||
		machine.ID != t.Machine || launch.Capability == "readonly" || launch.LegacyMode != t.Permission {
		return errExecutionPermissionChanged
	}
	pred, _ := s.todoPredecessor(ctx, todo)
	grant, ok := s.continuationExecution(ctx, todo, pred)
	if !ok || grant.ID != t.ExecutionDecisionID || grant.ExecutionMode != t.Permission || grant.ExecutionRole != launch.Preset ||
		grant.ExecutionLauncher != cmp.Or(launch.LegacyLauncher, launch.Runtime) || grant.ExecutionAgent != fit.Agent ||
		grant.ExecutionHost != cmp.Or(launch.Host, machine.Engine) {
		return errExecutionPermissionChanged
	}
	return s.bindExecutionGrant(t, grant)
}
