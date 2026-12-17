package assistantwire

import (
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// BackendLaunchRepository is one repository resolved for a backend workspace launch.
type BackendLaunchRepository struct {
	workspacenaming.RepositoryPlan
	ResolvedRef    string `json:"resolved_ref,omitempty"`
	ResolvedCommit string `json:"resolved_commit,omitempty"`
}

// TaskWorkspaceResolved is the server-computed checkout or directory. WorkspaceID belongs to the engine.
type TaskWorkspaceResolved struct {
	BackendWorkspaceID string                         `json:"backend_workspace_id,omitempty"`
	OperationID        string                         `json:"operation_id,omitempty"`
	Repositories       []BackendLaunchRepository      `json:"repositories,omitempty"`
	Machine            string                         `json:"machine"`
	Path               string                         `json:"path"`
	SpaceDir           string                         `json:"space_dir,omitempty"`
	TargetDir          string                         `json:"target_dir,omitempty"`
	Branch             string                         `json:"branch,omitempty"`
	WorkspaceID        string                         `json:"workspace_id,omitempty"`
	Origin             repositorywire.WorkspaceOrigin `json:"origin,omitempty"`
	Created            bool                           `json:"created,omitempty"`
	Reused             bool                           `json:"reused,omitempty"`
	Shared             bool                           `json:"shared,omitempty"`
}
