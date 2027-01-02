package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) autoTaskUsesAssistantWorkspace(ctx context.Context, t *PlanTask) bool {
	existing := ""
	if t.Workspace != nil && t.Workspace.Mode == workspaceExisting {
		existing = t.Workspace.Existing
	}
	for _, dir := range []string{t.Cwd, existing} {
		if s.agentWorkdirBlocked(ctx, Device{}, dir) {
			return true
		}
	}
	for _, d := range s.devices(ctx) {
		for _, dir := range []string{t.Cwd, existing} {
			if s.agentWorkdirBlocked(ctx, d, proto.ExpandHome(dir, d.Home)) {
				return true
			}
		}
	}
	return false
}

func workdirCatalog(m Device, tracks []trackEntry) spaceprofileadapt.Catalog {
	var cat spaceprofileadapt.Catalog
	cat.AddStateDir(".persona")
	if compat.StateDir != ".persona" {
		cat.AddStateDir(compat.StateDir)
	}
	dataDir := m.DataDir
	if dataDir == "" && identity.Getenv("PERSONA_HOME") != "" {
		dataDir = identity.HomeDir()
	}
	cat.SetDataDir(identity.NodePath(dataDir))
	for _, e := range tracks {
		cat.Add(spaceprofileadapt.FromConfig(e.Slug, e.DirName, e.Config, ""))
	}
	return cat
}

// agentWorkdirBlocked is the unified SpaceProfile workdir check: refuses assistant/space roots, allows <space>/work/.
func (s *Service) agentWorkdirBlocked(ctx context.Context, m Device, cwd string) bool {
	cat := workdirCatalog(m, s.tracks(ctx))
	return cat.JudgeWorkdir(identity.NodePath(cwd)).Rejected()
}

// checkSpaceTaskCwd validates an optional scheduled-task target directory. Empty cwd is the registry probe used by
// TaskSpaceAllowed; execution returns before calling it with an empty target.
func (s *Service) checkSpaceTaskCwd(ctx context.Context, machine, space, cwd string) error {
	if cwd == "" {
		if _, ok := s.spaceTrack(ctx, space); !ok {
			return i18n.Err("assistant-schedule.unknown_space")
		}
		return nil
	}
	m, _ := s.machineByName(ctx, machine)
	cwd = spacework.NormalizeCwd(cwd, m.Home)
	cat := workdirCatalog(m, s.tracks(ctx))
	_, verdict := cat.JudgeWorkdirForCaller(cwd, space)
	if !verdict.Rejected() {
		return nil
	}
	if verdict == spaceprofile.WorkdirVerdictRejectAssistant() {
		return i18n.Err("rpc-errors.agent_assistant_workspace")
	}
	return i18n.Err("assistant-tasks_workspace.space_workdir_required")
}

func assistantWorkspace(m Device, cwd string) bool {
	cat := workdirCatalog(m, nil)
	return cat.JudgeWorkdir(identity.NodePath(cwd)).Rejected()
}

// spaceSlugAt identifies the Space owning cwd, including a registered custom directory under this machine's data dir.
func (s *Service) spaceSlugAt(ctx context.Context, m Device, cwd string) string {
	cat := workdirCatalog(m, s.tracks(ctx))
	return cat.OwnerSpaceSlug(identity.NodePath(cwd)).Slug
}

// checkPlanDirectory collects the task's placement and directory facts; managedworkspace owns the decision.
func (s *Service) checkPlanDirectory(ctx context.Context, t PlanTask) error {
	mode := ""
	if t.Workspace != nil {
		mode = t.Workspace.Mode
	}
	return managedworkspace.CheckPlanDirectory(ctx, t.Cwd, t.Machine, mode, t.Workspace != nil, planDirectoryFacts{s: s, t: t})
}

// planDirectoryFacts is one plan-directory check's read-only view of the root's device and placement state.
type planDirectoryFacts struct {
	s *Service
	t PlanTask
}

func (f planDirectoryFacts) PlanMachineByName(ctx context.Context, machine string) (Device, bool) {
	return f.s.machineByName(ctx, machine)
}

func (f planDirectoryFacts) PlanOnlineDevices(ctx context.Context) []Device { return f.s.devices(ctx) }

func (f planDirectoryFacts) PlanPlacementMatches(ctx context.Context, d Device) bool {
	_, _, err := f.s.machineMatchesPlacementConstraints(ctx, f.t, d)
	return err == nil
}

func (f planDirectoryFacts) PlanDirectoryMissing(ctx context.Context, machine, dir string) bool {
	return f.s.taskDirectoryStatus(ctx, machine, dir) == "directory_missing"
}

func (f planDirectoryFacts) PlanCanInferContainer(ctx context.Context) bool {
	return f.s.canInferContainerWorkspace(ctx, f.t)
}
