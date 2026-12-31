package push

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// Neutral outcomes keep their historical root spellings; the canonical string values live in pushburst.
// gradingPolicy projects the root Policy onto the pure evaluator's policy shape.
func gradingPolicyOf(policy Policy) pushburst.Policy {
	return pushburst.Policy{
		Kind:              policy.Kind,
		Level:             policy.Level,
		RelatedKey:        policy.RelatedKey,
		Depth:             policy.Depth,
		Track:             policy.Track,
		MachineID:         policy.MachineID,
		SessionID:         policy.SessionID,
		Manager:           policy.Manager,
		Done:              policy.Done,
		System:            policy.System,
		Asked:             policy.Asked,
		DerivedLevel:      policy.DerivedLevel,
		MainConv:          policy.MainConv,
		ScheduledBriefing: policy.ScheduledBriefing,
		UnverifiedP0:      policy.UnverifiedP0,
		GateClass:         policy.GateClass,
	}
}

type pushGradingEvaluation = pushburst.GradingEvaluation

func evaluatePushGradingDecision(
	now time.Time,
	cfg pushGradingEffective,
	baseCfg pushGradingEffective,
	attn assistantwire.Attention,
	lastAlert map[string]time.Time,
	policy Policy,
) pushGradingEvaluation {
	return pushburst.EvaluateGradingDecision(now, cfg, baseCfg, attn, lastAlert, gradingPolicyOf(policy))
}
