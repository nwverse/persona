package autonomy

import "github.com/nwverse/persona/server/internal/assistant/settings"

type RiskTier = settings.RiskTier

const (
	TierUnknown             = settings.TierUnknown
	Tier0ReadOnly           = settings.Tier0ReadOnly
	Tier1InternalReversible = settings.Tier1InternalReversible
	Tier2OwnerSixClassSoft  = settings.Tier2OwnerSixClassSoft
	Tier3HardRedLine        = settings.Tier3HardRedLine
)

type AuthDisposition uint8

const (
	DispositionDeny AuthDisposition = iota
	DispositionAllowSilent
	DispositionAllowAuditedReversible
	DispositionRequireOwnerOrGrant
	DispositionRequireOwnerHard
)

func EvaluateCallerTrust(c CallerContext) TrustDecision {
	d := verifyCaller(c)
	d.policy = c.policy
	d.trusted = d.allowed
	d.allowed = d.trusted && settings.IsAutonomousOrchestration(c.policy)
	return d
}
func (d TrustDecision) Trusted() bool  { return d.trusted }
func (d TrustDecision) Policy() string { return d.policy }

func Authorize(trust TrustDecision, policy string, tier RiskTier) AuthDisposition {
	if tier == Tier3HardRedLine {
		return DispositionRequireOwnerHard
	}
	if !trust.Trusted() || policy != trust.Policy() || (policy != settings.OrchestrationGuided && policy != settings.OrchestrationAutonomous) {
		return DispositionDeny
	}
	switch tier {
	case Tier0ReadOnly:
		return DispositionAllowSilent
	case Tier1InternalReversible:
		return DispositionAllowAuditedReversible
	case Tier2OwnerSixClassSoft:
		return DispositionRequireOwnerOrGrant
	}
	return DispositionDeny
}
func (d TrustDecision) CanAudit() bool {
	return Authorize(d, d.policy, Tier1InternalReversible) == DispositionAllowAuditedReversible
}
