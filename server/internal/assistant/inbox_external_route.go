package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

type externalTarget = w.ExternalInboxTarget
type externalDelivery = w.ExternalInboxDelivery
type externalSelection = taskapp.ExternalSelection
type externalCandidateBrief = w.ExternalCandidateBrief
type externalTriageInput = w.ExternalTriageInput
type externalVerdict = w.ExternalVerdict

type externalInboxTriager func(context.Context, externalTriageInput) ([]externalVerdict, error)

func selectExternalCandidates(work w.ExternalInboxWork, config w.ExternalRoutingConfiguration,
	brief func(externalTarget) (externalCandidateBrief, bool)) (externalSelection, error) {
	return taskapp.SelectExternalCandidates(work, config, func(target externalTarget) (string, string, w.ExternalCandidateStatus, bool) {
		if brief == nil {
			return "", "", "", false
		}
		b, ok := brief(target)
		return b.Title, b.Scope, b.Status, ok
	})
}
