package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskPermissionPreview is the server's proposed start, before any task, worktree
// or session is created. A reason means this item cannot launch as requested.
type TaskPermissionPreview struct {
	Requested    string   `json:"requested"`
	Effective    string   `json:"effective"`
	Source       string   `json:"source"`
	Reason       string   `json:"reason,omitempty"`
	Revision     string   `json:"revision"`
	AllowedModes []string `json:"allowed_modes"`
	Machine      string   `json:"machine"`
	RoleID       string   `json:"role_id,omitempty"`
	Role         string   `json:"role,omitempty"`
	Workspace    string   `json:"workspace"`
	Launcher     string   `json:"launcher"`
	Host         string   `json:"host,omitempty"`
	Agent        string   `json:"agent"`
	Model        string   `json:"model,omitempty"`
}

func permissionRevision(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (p *TaskPermissionPreview) target(m Device, r assistantwire.ResolvedLaunchWire, fit models.StartAgent) {
	p.Machine, p.RoleID = m.ID, r.Preset
	p.Role = cmp.Or(r.PresetDisplayName, r.Preset)
	p.Launcher, p.Host = cmp.Or(r.LegacyLauncher, r.Runtime), cmp.Or(r.Host, m.Engine)
	p.Agent, p.Model = fit.Agent, r.EffectiveModel()
}

func (p TaskPermissionPreview) sameTarget(other TaskPermissionPreview) bool {
	return p.Effective == other.Effective && p.Machine == other.Machine && p.RoleID == other.RoleID &&
		p.Launcher == other.Launcher && p.Agent == other.Agent && p.Host == other.Host &&
		p.Model == other.Model && p.Workspace == other.Workspace
}

// The ordinary taskRunDir intentionally returns the source directory until a
// new worktree exists. Confirmation instead pins the previewed destination.
func permissionWorkspace(t PlanTask) string {
	if w := t.WorkspaceResolved; w != nil && w.Machine == t.Machine && proto.NodeAbs(w.Path) {
		return w.Path
	}
	if t.Workspace != nil && t.Workspace.Mode != workspaceNone {
		return ""
	}
	return t.Cwd
}

// An engine-managed launch is compatible only when no permission was asked
// for. A generated "default" on a Codex task is not an affirmative request.
// An unknown target must never hide an inherited role or Agent permission.
func (s *Service) agentManagedPermission(ctx context.Context, t PlanTask) bool {
	if t.Readonly || t.ExecutionDecisionID != "" || t.Capability != "" || t.Permission != "" ||
		t.PermissionConfirmation != nil || s.settings(ctx).DefaultPermissionMode != "" ||
		t.Resolved != nil && t.Resolved.ConfiguredLegacyMode() != "" {
		return false
	}
	if t.Tier != "" || s.collaborationRolesEnabled(ctx) {
		_, role, found, err := s.models().RolePolicy(ctx, t.Tier)
		if err != nil || !found || role.Readonly || role.PermissionMode != "" {
			return false
		}
		for _, c := range role.Candidates {
			if c.PermissionMode != "" {
				return false
			}
		}
	}
	b, err := s.models().ResolveModel(ctx, "agent.new")
	return err == nil && b.PermissionMode == ""
}

func (p *TaskPermissionPreview) agentManaged() {
	p.Source, p.Requested, p.Effective, p.Reason = "native", "", "", ""
}

// Resolve from the caller's choice, never a previous generated mode. Start
// defaults and role selection must see the same original input as admission.
func (s *Service) previewTaskPermission(ctx context.Context, t PlanTask, requested string) (p TaskPermissionPreview) {
	requested = strings.TrimSpace(requested)
	p = TaskPermissionPreview{Requested: requested, Source: "device", Reason: "unverified", AllowedModes: []string{},
		Machine: t.Machine, Workspace: permissionWorkspace(t), RoleID: t.Tier, Launcher: t.Launcher, Host: t.Host, Model: t.Model}
	defer func() {
		p.Revision = permissionRevision([]any{p, t.Title, t.Prompt, t.Cwd, t.Workspace, t.Capability, t.Continues, t.ExecutionDecisionID})
	}()
	if t.ExecutionDecisionID != "" {
		todo, exists := s.todoNow(t.Continues)
		pred, _ := s.todoPredecessor(ctx, todo)
		grant, ok := s.continuationExecution(ctx, todo, pred)
		if !exists || !ok || grant.ID != t.ExecutionDecisionID || s.bindExecutionGrant(&t, grant) != nil ||
			requested != "" && requested != grant.ExecutionMode {
			p.Reason = "scope_changed"
			return p
		}
	}
	if t.CallerPermission != nil {
		t.Permission = strings.TrimSpace(*t.CallerPermission)
	}
	readonly := dispatchcap.ReadonlyIntent(t.Readonly, t.Permission, t.Capability)
	if (readonly || dispatchcap.IsPlanCapability(t.Capability)) && requested != "" && requested != proto.ModePlan {
		p.Effective, p.Reason = proto.ModePlan, "readonly"
		return p
	}
	if requested != "" {
		t.Permission, t.CallerPermission = requested, &requested
	}
	if err := s.enforceReadonlyRole(ctx, &t, map[string]rolePolicyLookup{}); err != nil {
		p.Effective, p.Reason = proto.ModePlan, "readonly"
		return p
	}
	if t.backendWorkspace() && p.Workspace == "" {
		if err := s.resolveTaskWorkspaceForDispatch(ctx, &t, false); err != nil {
			return p
		}
		p.Workspace = permissionWorkspace(t)
	}
	if t.Machine == "" || t.Pool != "" || !proto.NodeAbs(p.Workspace) {
		if t.Pool != "" && s.taskDispatchSpace(ctx, t.Supervisor) == "" && s.agentManagedPermission(ctx, t) {
			p.agentManaged()
		}
		return p
	}
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok || !m.Reachable {
		return p
	}
	t.Machine, t.MachinePolicy = m.ID, machineFixed
	if defaults, _, apply := s.taskStartDefaults(ctx, &t); apply {
		params := map[string]any{}
		s.applyStartPreset(ctx, &t, t.launchPick(), defaults, params)
		if tier, _ := params["tier"].(string); tier != "" {
			t.Tier = tier
		}
	}
	r, _, fit, _, err := s.resolvePlanTask(ctx, &t, nil, s.taskKeep(ctx, &t), &m)
	if err != nil || t.Machine != m.ID || string(r.Machine) != m.ID {
		return p
	}
	p.target(m, r, fit)
	if t.backendWorkspace() && t.backendHost() != "" && t.backendHost() != p.Host {
		return p
	}
	if fit.Agent == "" || fit.Snapshot == "" {
		if s.agentManagedPermission(ctx, t) {
			p.agentManaged()
		}
		return p
	}
	if readonly || t.Readonly || r.Capability == "readonly" || r.LegacyMode == proto.ModePlan || dispatchcap.IsPlanCapability(t.Capability) {
		p.Effective, p.Source = proto.ModePlan, "explicit"
		if requested != "" && requested != proto.ModePlan {
			p.Reason = "readonly"
			return p
		}
		p.Requested = proto.ModePlan
		if !fit.SupportsPermissionMode(proto.ModePlan) || !models.StartTakesModes(fit.Agent) {
			p.Reason = "unsupported"
			return p
		}
		p.AllowedModes, p.Reason = []string{proto.ModePlan}, ""
		return p
	}
	mode := cmp.Or(t.Permission, dispatchcap.TaskWorkspaceMode(t.Capability, r, t.CallerPermission, false), r.ConfiguredLegacyMode())
	if mode == "" {
		mode = dispatchcap.TaskDefault(fit, false, "", "", nil)
		if mode == "" {
			mode = s.taskPermission(ctx, m.ID, nil)
		}
	}
	p.Requested, p.Source = mode, s.taskModeSource(ctx, r, fit, mode)
	if t.ExecutionDecisionID != "" {
		p.Source = t.PermissionSource
	} else if requested != "" {
		p.Source = "once"
	}
	for _, candidate := range []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass} {
		if t.ExecutionDecisionID != "" && candidate != mode ||
			t.Capability == "workspace" && dispatchcap.ModeRequiredCeiling(candidate) == "full" {
			continue
		}
		if supportsConfirmedMode(m, r, fit, candidate) {
			p.AllowedModes = append(p.AllowedModes, candidate)
		}
	}
	if !slices.Contains(p.AllowedModes, mode) {
		if s.agentManagedPermission(ctx, t) {
			p.agentManaged()
			return p
		}
		p.Reason = "unsupported"
		return p
	}
	p.Effective, p.Reason = mode, ""
	return p
}

// Called only after the server re-resolved the preview and matched the owner's
// revision. Persist it on the plan so a queued start cannot re-read defaults.
func applyTaskPermissionConfirmation(t *PlanTask, fresh TaskPermissionPreview) {
	if fresh.Source == "native" && fresh.Reason == "" && fresh.Requested == "" && fresh.Effective == "" {
		// Preserve the engine's existing start path and retry behavior. In
		// particular, do not synthesize a permission or override its launcher.
		t.PermissionSource, t.PermissionDeferred, t.NativePermission = "native", false, ""
		return
	}
	t.PermissionConfirmation, t.PermissionDeferred = &fresh, false
	t.Permission, t.PermissionSource = fresh.Effective, fresh.Source
	t.CallerPermission, t.preservePermission = &fresh.Effective, true
	t.Machine, t.MachinePolicy = fresh.Machine, machineFixed
	t.NativePermission = ""
	if fresh.Effective == proto.ModePlan && !dispatchcap.NamedWriteCapability(t.Capability) {
		t.Readonly, t.Capability = true, "readonly"
	}
}

func validateTaskPermissionStart(t *PlanTask, m Device, r assistantwire.ResolvedLaunchWire, fit models.StartAgent) error {
	p := t.PermissionConfirmation
	if p == nil {
		return nil
	}
	actual := TaskPermissionPreview{}
	actual.target(m, r, fit)
	actual.Effective, actual.Workspace = t.Permission, permissionWorkspace(*t)
	if p.Revision == "" || p.Reason != "" || p.Effective == "" || !p.sameTarget(actual) || !slices.Contains(p.AllowedModes, t.Permission) ||
		t.backendWorkspace() && t.backendHost() != "" && t.backendHost() != p.Host {
		return errExecutionPermissionChanged
	}
	if p.Effective == proto.ModePlan {
		if !fit.SupportsPermissionMode(proto.ModePlan) || !models.StartTakesModes(fit.Agent) || fit.Snapshot == "" {
			return errExecutionPermissionChanged
		}
		return nil
	}
	if t.Readonly || r.Capability == "readonly" || r.LegacyMode != t.Permission ||
		!supportsConfirmedMode(m, r, fit, t.Permission) {
		return errExecutionPermissionChanged
	}
	return nil
}
