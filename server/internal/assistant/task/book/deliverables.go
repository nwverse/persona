package book

import (
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ---- moved from todo_deliverables.go
func (t Todo) RegisteredDeliverables() []assistantwire.CriterionArtifact {
	out := []assistantwire.CriterionArtifact{}
	if t.Supervision != nil {
		for _, c := range t.Supervision.Criteria {
			out = taskapp.AppendUniqueDeliverables(out, CriterionView(t, c).Artifacts)
		}
		if n := len(t.Supervision.Reviews); n > 0 {
			for _, c := range t.Supervision.Reviews[n-1].Checks {
				out = taskapp.AppendUniqueDeliverables(out, ArtifactViews(t, c.Artifacts, &t.Supervision.Reviews[n-1].At))
			}
		}
	}
	return out
}
