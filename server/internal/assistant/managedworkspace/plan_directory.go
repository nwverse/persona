package managedworkspace

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// PlanDirectoryHost supplies the read-only facts behind a submitted task directory. The root implements it over its
// device inventory, placement matcher and directory probe; none of these methods occupies or releases a workspace.
type PlanDirectoryHost interface {
	PlanMachineByName(ctx context.Context, machine string) (assistantwire.Device, bool)
	PlanOnlineDevices(ctx context.Context) []assistantwire.Device
	PlanPlacementMatches(ctx context.Context, d assistantwire.Device) bool
	PlanDirectoryMissing(ctx context.Context, machine, dir string) bool
	PlanCanInferContainer(ctx context.Context) bool
}

// CheckPlanDirectory checks the submitted directory before saving a plan. An offline computer can be the only
// candidate when the task should wait for it to reconnect. Automatic placement cannot verify directories there.
// workspaceMode is the task's declared workspace mode; workspaceDeclared distinguishes no declaration from an
// explicitly empty mode, exactly as the plan's wire shape does.
func CheckPlanDirectory(ctx context.Context, cwd, machine, workspaceMode string, workspaceDeclared bool, host PlanDirectoryHost) error {
	if cwd == "" || workspaceDeclared && workspaceMode != assistantwire.WorkspaceModeNone {
		return nil
	}
	var target assistantwire.Device
	if machine != "" {
		target, _ = host.PlanMachineByName(ctx, machine)
	} else {
		for _, d := range host.PlanOnlineDevices(ctx) {
			if !d.Reachable {
				continue
			}
			if !host.PlanPlacementMatches(ctx, d) {
				continue
			}
			if target.ID != "" {
				return nil // another online computer could have the directory
			}
			target = d
		}
	}
	if !target.Reachable || strings.HasPrefix(cwd, "~") && target.Home == "" {
		return nil
	}
	dir := proto.ExpandHome(cwd, target.Home)
	// An inferred container uses its prepared directory instead of the submitted cwd.
	if host.PlanDirectoryMissing(ctx, target.ID, dir) && !host.PlanCanInferContainer(ctx) {
		return i18n.Err("assistant-tasks.placement_directory_missing", i18n.Args{
			"directory": dir, "machine": firstNonEmpty(target.Name, target.ID),
		})
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
