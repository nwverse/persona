package permissionmodel_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

func untrusted(req permissionmodel.EvalRequest) permissionmodel.EvalRequest {
	req.Trigger.Provenance = permissionmodel.ProvenanceUntrustedExternal
	return req
}

func TestUntrustedProvenanceCannotSilentlyAuthorizeSideEffects(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		readAction("read"),
		writeAction("write"),
		personalAction("spend", permissionmodel.SubMoneySpending, permissionmodel.SideEffectMoney),
		personalAction("send_message", permissionmodel.SubSpeakingAsOwner, permissionmodel.SideEffectOutward),
		credentialAction("login", permissionmodel.SubPasswordsLogin),
		policyMutationAction("edit_policy"),
	)
	full := permissionmodel.FullCustodyPreset()
	for _, action := range []string{"write", "spend", "send_message", "login", "edit_policy"} {
		req := untrusted(permissionmodel.EvalRequest{
			Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
			Action:  action,
			Target:  "repo/example",
		})
		res := evaluate(t, req, full, registry)
		if res.Outcome == permissionmodel.OutcomeAllow || res.Outcome == permissionmodel.OutcomeAllowAudit {
			t.Fatalf("untrusted external provenance silently authorized %s: %+v", action, res)
		}
	}
	// Full delegation with untrusted external provenance asks the owner instead of silently allowing writes.
	res := evaluate(t, untrusted(permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "write",
	}), full, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || res.ReasonCode != permissionmodel.ReasonConfirmExternalUntrustedAction ||
		res.TriggerCeiling != permissionmodel.OutcomeConfirm {
		t.Fatalf("untrusted write under full delegation = %+v, want confirm", res)
	}
	// Read-only actions stay allowed under full delegation.
	readRes := evaluate(t, untrusted(permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "read",
	}), full, registry)
	if readRes.Outcome != permissionmodel.OutcomeAllow {
		t.Fatalf("untrusted read under full delegation = %+v, want allow", readRes)
	}
}

func TestUntrustedProvenanceRoutesThroughExternalTriggerTier(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, readAction("read"), writeAction("write"))
	policy := permissionmodel.DeveloperVelocityPreset()
	policy.Trigger.ExternalTier = permissionmodel.ExternalReadOnlyDraft
	// Owner direct wake carrying untrusted external content uses the external tier, not the owner ceiling.
	res := evaluate(t, untrusted(permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "write",
	}), policy, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyExternalReadOnlyDraft {
		t.Fatalf("owner wake + untrusted write = %+v, want deny_external_read_only_draft", res)
	}
	res = evaluate(t, untrusted(permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "read",
	}), policy, registry)
	if res.Outcome != permissionmodel.OutcomeAllow || res.TriggerCeiling != permissionmodel.OutcomeAllow {
		t.Fatalf("owner wake + untrusted read = %+v, want allow under external read-only ceiling", res)
	}
	// Automation rule with untrusted provenance also falls under the external ceiling.
	policy.Trigger.AutomationTier = permissionmodel.AutomationFullDelegation
	res = evaluate(t, untrusted(permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule},
		Action:  "write",
	}), policy, registry)
	if res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("automation + untrusted write = %+v, want deny", res)
	}
	// Explicit allowlist match still requires confirmation for untrusted external content.
	policy.Trigger.ExternalTier = permissionmodel.ExternalAllowlisted
	policy.Trigger.ExternalAllowedActions = []string{"write"}
	res = evaluate(t, untrusted(permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "write",
	}), policy, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || res.ReasonCode != permissionmodel.ReasonConfirmExternalUntrustedAction {
		t.Fatalf("allowlisted untrusted write = %+v, want confirm", res)
	}
}

func TestTrustedAutomationProvenanceRunsWithinRuleAllowlist(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, readAction("read"), writeAction("deploy"))
	policy := permissionmodel.DeveloperVelocityPreset()
	policy.Trigger.AutomationTier = permissionmodel.AutomationRuleAllowlist
	policy.Trigger.AutomationRules = []permissionmodel.AutomationRuleSpec{{
		ID:              "oncall",
		Source:          "webhook:alerts",
		AllowedActions:  []string{"deploy"},
		TargetAllowlist: []string{"repo/service"},
	}}
	req := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{
			Source:     permissionmodel.TriggerAutomationRule,
			Origin:     "webhook:alerts",
			Provenance: permissionmodel.ProvenanceTrusted,
		},
		Action: "deploy",
		Target: "repo/service",
	}
	res := evaluate(t, req, policy, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit || res.MatchedRuleID != "oncall" {
		t.Fatalf("trusted automation rule match = %+v, want allow_audit oncall", res)
	}
	// Out of rule scope still fails closed.
	req.Target = "repo/other"
	res = evaluate(t, req, policy, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyAutomationRuleNotMatched {
		t.Fatalf("trusted automation out of scope = %+v, want deny", res)
	}
	// External trigger source is never loosened by owner or trusted provenance.
	req = permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{
			Source:     permissionmodel.TriggerExternalUntrusted,
			Provenance: permissionmodel.ProvenanceOwner,
		},
		Action: "deploy",
		Target: "repo/service",
	}
	res = evaluate(t, req, policy, registry)
	if res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("external source with owner provenance = %+v, want deny", res)
	}
}

func TestInvalidContentProvenanceDenied(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, readAction("read"))
	req := ownerRequest("read")
	req.Trigger.Provenance = permissionmodel.ContentProvenance("untrusted_everything")
	res := evaluate(t, req, permissionmodel.FullCustodyPreset(), registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyInvalidProvenance {
		t.Fatalf("invalid provenance = %+v, want deny_invalid_provenance", res)
	}
}

func TestEvaluateToolUntrustedExternalCannotSilentlyAllowWrite(t *testing.T) {
	t.Parallel()
	registry := permissionmodel.BuiltinToolCapabilityRegistry()
	req := untrusted(permissionmodel.EvalRequest{
		Trigger:   permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:    "message_send",
		Recipient: "team@example.com",
	})
	for _, policy := range []permissionmodel.Policy{
		permissionmodel.DeveloperVelocityPreset(),
		permissionmodel.FullCustodyPreset(),
	} {
		res := permissionmodel.EvaluateTool(req, policy, registry)
		if res.Outcome == permissionmodel.OutcomeAllow || res.Outcome == permissionmodel.OutcomeAllowAudit {
			t.Fatalf("EvaluateTool silently allowed untrusted message_send under %+v: %+v", policy.Trigger, res)
		}
	}
	allowlisted := permissionmodel.DeveloperVelocityPreset()
	allowlisted.Trigger.ExternalTier = permissionmodel.ExternalAllowlisted
	allowlisted.Trigger.ExternalAllowedActions = []string{"message_send"}
	res := permissionmodel.EvaluateTool(req, allowlisted, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || res.TriggerCeiling != permissionmodel.OutcomeConfirm {
		t.Fatalf("allowlisted untrusted message_send = %+v, want confirm trigger ceiling", res)
	}
}
