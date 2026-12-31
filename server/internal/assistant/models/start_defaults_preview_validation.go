package models

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// NormalizePreviewFacts validates and normalizes a preview task exactly as the HTTP body offered it, then resolves the
// machine id the way a real start does. supervisorClasses is dispatchcontrol.Classes(), passed by the root because
// that package depends on models. A nonzero status accompanies a returned validation error.
func (c *Component) NormalizePreviewFacts(ctx context.Context, in StartFacts, supervisorClasses, allowedOrigins []string, inboxOrigin string) (StartFacts, int, error) {
	if strings.TrimSpace(in.Machine) == "" {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_required", i18n.Args{"field": i18n.Verbatim("task.machine")})
	}
	m, ok := c.host.MachineByName(ctx, in.Machine)
	if !ok {
		return in, http.StatusNotFound, ErrUnknownMachine
	}
	if in.Role != "" && !slices.Contains(startdefaults.Roles(), in.Role) {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("task.role"), "values": i18n.Verbatim(strings.Join(startdefaults.Roles(), ", ")),
		})
	}
	if in.Supervisor != "" && !slices.Contains(supervisorClasses, in.Supervisor) {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("task.supervisor"), "values": i18n.Verbatim(strings.Join(supervisorClasses, ", ")),
		})
	}
	if in.DoneWhen < 0 {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_nonnegative", i18n.Args{"field": i18n.Verbatim("task.done_when")})
	}
	origin := strings.TrimSpace(in.Origin)
	if origin == "origin:"+inboxOrigin {
		origin = inboxOrigin
	}
	if origin != "" && !slices.Contains(allowedOrigins, origin) {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("task.origin"), "values": i18n.Verbatim(strings.Join(allowedOrigins, ", ")),
		})
	}
	workload := strings.ToLower(strings.TrimSpace(in.Workload))
	allowedWorkloads := []string{"light", "standard", "heavy"}
	if workload != "" && !slices.Contains(allowedWorkloads, workload) {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("task.workload"), "values": i18n.Verbatim(strings.Join(allowedWorkloads, ", ")),
		})
	}
	permission := strings.TrimSpace(in.Permission)
	if permission != "" && !slices.Contains(proto.PermissionModes, permission) {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("task.permission"), "values": i18n.Verbatim(strings.Join(proto.PermissionModes, ", ")),
		})
	}
	workMode := strings.TrimSpace(in.WorkMode)
	allowedWorkModes := []string{"execute", "research", "coordinate"}
	if workMode != "" && !slices.Contains(allowedWorkModes, workMode) {
		return in, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("task.work_mode"), "values": i18n.Verbatim(strings.Join(allowedWorkModes, ", ")),
		})
	}
	taskType, err := startdefaults.ValidatePreviewTaskFacts(in.TaskType, in.Direction, in.Project)
	if err != nil {
		return in, http.StatusBadRequest, err
	}
	in.Machine, in.Origin, in.Workload, in.Permission, in.WorkMode, in.TaskType = m.ID, origin, workload, permission, workMode, taskType
	if in.Role == "" {
		in.Role = "worker"
	}
	return in, 0, nil
}

// NormalizePreviewAgyMode validates and trims the caller's optional agy_mode.
func NormalizePreviewAgyMode(value *string) (*string, int, error) {
	if value == nil {
		return nil, 0, nil
	}
	v := strings.TrimSpace(*value)
	if !agentprompt.ValidAgyMode(v) {
		return nil, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("caller.agy_mode"), "values": i18n.Verbatim(strings.Join(agentprompt.AgyModes, ", ")),
		})
	}
	return &v, 0, nil
}
