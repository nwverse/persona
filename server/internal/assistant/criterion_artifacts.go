package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/prvalidation"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func cleanCriterionArtifactsForSession(t todobook.Todo, callerMachine, callerSession string, input []assistantwire.CriterionArtifact, prVal prvalidation.Settings, warns *[]string) ([]assistantwire.CriterionArtifact, error) {
	baseDir := taskapp.ResolveAgentArtifactBase(callerMachine, callerSession, len(t.Agents), func(i int) (string, string, string, bool) {
		return t.Agents[i].MachineID, t.Agents[i].SessionID, t.Agents[i].Cwd, t.Agents[i].DismissedAt == nil && t.Agents[i].ReleasedAt == nil
	})
	return taskapp.CleanCriterionArtifactsWithBase(input, wireids.MachineID(callerMachine), baseDir, func(a *assistantwire.CriterionArtifact) error {
		m := todobook.CiPRURL.FindStringIndex(a.URL)
		warn, err := prVal.ValidateCriterionPR(a, m != nil && m[0] == 0, t.ObservedPRHead)
		if warn != "" && warns != nil {
			*warns = append(*warns, warn)
		}
		return err
	}, t.HasLinkedMachine)
}
