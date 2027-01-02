package autonomy

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/permissionmodel/modelwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProvenanceForTaint maps the legacy transitive content-taint marker and whole-turn taint flag into the closed
// content provenance consumed by the single-point permission evaluator.
func ProvenanceForTaint(ct *proto.ContentTaint, externalDataTurn bool) modelwire.ContentProvenance {
	if ct.Active() || externalDataTurn {
		return modelwire.ProvenanceUntrustedExternal
	}
	return modelwire.ProvenanceOwner
}

// CallerProvenance resolves the content provenance of a live caller from its content-taint marker and turn origin
// flags. Guest, external-watch and external-origin turns are untrusted external regardless of taint.
func CallerProvenance(ct *proto.ContentTaint, externalDataTurn, guest, externalWatchWake, externalOrigin bool) modelwire.ContentProvenance {
	if guest || externalWatchWake || externalOrigin {
		return modelwire.ProvenanceUntrustedExternal
	}
	return TriggerContextFor(ct, externalDataTurn, modelwire.TriggerOwnerDirect).Provenance
}

// TriggerContextFor builds the trigger trust context of an evaluator request from a content-taint marker and the
// declared trigger source. Active taint or an external-data turn yields untrusted_external provenance, which the
// evaluator intersects with the declared source ceiling instead of silently degrading the whole turn.
func TriggerContextFor(ct *proto.ContentTaint, externalDataTurn bool, source modelwire.TriggerSource) modelwire.TriggerContext {
	return modelwire.TriggerContext{
		Source:     source,
		Provenance: ProvenanceForTaint(ct, externalDataTurn),
	}
}

// TriggerContext returns the evaluator trigger context of this trust decision for source.
func (d TrustDecision) TriggerContext(source modelwire.TriggerSource) modelwire.TriggerContext {
	provenance := d.ContentProvenance()
	switch provenance {
	case modelwire.ProvenanceOwner, modelwire.ProvenanceTrusted, modelwire.ProvenanceUntrustedExternal:
	default:
		provenance = modelwire.ProvenanceUntrustedExternal
	}
	return modelwire.TriggerContext{Source: source, Provenance: provenance}
}

// ToolTriggerContext builds the live Trigger Trust Axis context of this decision for tool evaluation.
func (d TrustDecision) ToolTriggerContext() modelwire.TriggerContext {
	return d.TriggerContext(modelwire.TriggerOwnerDirect)
}

// EvaluateToolCeiling runs the live tool capability through the single-point permission evaluator with the caller's
// policy and resolved content provenance. It reports a denial only for untrusted external provenance; owner or trusted
// turns keep their existing card and autonomy paths.
func (d TrustDecision) EvaluateToolCeiling(cap permissionmodel.ToolCapability, policy modelwire.Policy) (modelwire.ReasonCode, bool) {
	if d.ContentProvenance() != modelwire.ProvenanceUntrustedExternal {
		return "", false
	}
	reg, err := permissionmodel.NewToolCapabilityRegistry(cap)
	if err != nil {
		return modelwire.ReasonDenyInvalidToolDescriptor, true
	}
	req := permissionmodel.EvalRequest{Trigger: d.ToolTriggerContext(), Action: cap.Descriptor.Name}
	res := permissionmodel.EvaluateTool(req, policy, reg)
	if res.Outcome == modelwire.OutcomeAllow || res.Outcome == modelwire.OutcomeAllowAudit {
		return "", false
	}
	return res.ReasonCode, true
}

func interactionToolCapability(ix proto.Interaction) (permissionmodel.ToolCapability, bool) {
	name := strings.TrimSpace(ix.ToolName)
	if name == "" {
		return permissionmodel.ToolCapability{}, false
	}
	if cap, ok := permissionmodel.BuiltinToolCapability(compat.MCPToolIdentity(name)); ok {
		return cap, true
	}
	meta := permissionmodel.ExtensionToolMeta{Access: "write"}
	if ix.OutwardWrite || ix.DecisionClass == proto.DecisionOutward {
		meta.Audience = "human_external"
	}
	if ix.DecisionClass == proto.DecisionMoney {
		meta.Sensitivity = "high"
	}
	cap, err := permissionmodel.ExtensionToolDescriptor(name, meta)
	if err != nil {
		return permissionmodel.ToolCapability{}, false
	}
	return cap, true
}

// untrustedToolDenial evaluates the card's tool capability under untrusted external provenance when the production
// caller carries the live permission policy. Direct unit callers that did not attach a policy keep their prior path.
func (d TrustDecision) untrustedToolDenial(ix proto.Interaction) (GateDecision, bool) {
	if !d.hasPermissionPolicy || d.ContentProvenance() != modelwire.ProvenanceUntrustedExternal ||
		(d.OriginTaint() == "" && d.Reason() != "external_data_turn") {
		return GateDecision{}, false
	}
	cap, ok := interactionToolCapability(ix)
	if !ok {
		return denyGate(string(modelwire.ReasonDenyUnregisteredTool)), true
	}
	if reason, denied := d.EvaluateToolCeiling(cap, d.permissionPolicy); denied {
		return denyGate(string(reason)), true
	}
	return GateDecision{}, false
}

// cardGatedWriteTool reports whether a built-in write tool's dispatch path evaluates an autonomy card gate
// before any side effect. Those handlers apply untrustedToolDenial themselves and fall back to an owner card.
func cardGatedWriteTool(name string) bool {
	switch compat.MCPToolIdentity(name) {
	case "task_plan", "todo_complete", "todo_reopen":
		return true
	}
	return false
}

// supervisorReportTool reports whether name is the built-in worker-to-supervisor status reporting tool.
// report_to_supervisor only delivers a structured status/artifact report back to the worker's own assigned
// supervisor (which independently verifies external state and applies its own autonomy gates); it does not
// mutate external systems or send outbound messages, and any nested watch request still runs its own gate.
func supervisorReportTool(name string) bool {
	return compat.MCPToolIdentity(name) == "report_to_supervisor"
}

// LiveToolRefusal is the runtime capability and untrusted-external ceiling gate called before every dispatch branch.
// An unregistered tool fails closed. Under untrusted external provenance every non-read capability is evaluated
// through permissionmodel.EvaluateTool, so untrusted external content cannot silently authorize write, outward,
// spending, credential or high-risk actions. Card-gated write tools continue to their autonomy card gate, and the
// built-in worker status report tool (report_to_supervisor) continues to its supervisor-bound dispatch handler.
func LiveToolRefusal(owner any, name string, caller func() TrustDecision) (proto.ToolResult, bool) {
	cap, ok := exttools.ToolCapability(owner, name)
	if !ok {
		return proto.TextResult("unknown tool "+name, true), true
	}
	if cap.Descriptor.SideEffect == modelwire.SideEffectRead || caller == nil {
		return proto.ToolResult{}, false
	}
	d := caller()
	if d.ContentProvenance() != modelwire.ProvenanceUntrustedExternal ||
		(d.OriginTaint() == "" && d.Reason() != "external_data_turn") {
		return proto.ToolResult{}, false
	}
	if cap.Source == permissionmodel.ToolSourceBuiltin && cap.Descriptor.SideEffect == modelwire.SideEffectWrite &&
		(cardGatedWriteTool(name) || supervisorReportTool(name)) {
		return proto.ToolResult{}, false
	}
	policy := d.permissionPolicy
	if !d.hasPermissionPolicy {
		policy = permissionmodel.DefaultPolicy()
	}
	if _, denied := d.EvaluateToolCeiling(cap, policy); denied {
		return proto.TextResult("tool "+name+" requires owner confirmation before running on untrusted external content", true), true
	}
	return proto.ToolResult{}, false
}
