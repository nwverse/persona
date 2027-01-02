package permissionmodel_test

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

var allProvenances = []permissionmodel.ContentProvenance{
	permissionmodel.ProvenanceUnspecified,
	permissionmodel.ProvenanceOwner,
	permissionmodel.ProvenanceTrusted,
	permissionmodel.ProvenanceUntrustedExternal,
}

func genProvenanceRequest(t *rapid.T, action string) permissionmodel.EvalRequest {
	req := genRequest(t, action)
	req.Trigger.Provenance = rapid.SampledFrom(allProvenances).Draw(t, "provenance")
	return req
}

func TestRapidTriggerTrustAxisMonotonicUnderProvenance(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		policy := genPolicy(t)
		desc := genDescriptor(t)
		registry := mustRegistry(t, desc)
		req := genRequest(t, desc.Name)
		base := req
		base.Trigger = permissionmodel.TriggerContext{
			Source: req.Trigger.Source,
			RuleID: req.Trigger.RuleID,
			Origin: req.Trigger.Origin,
			Provenance: rapid.SampledFrom([]permissionmodel.ContentProvenance{
				permissionmodel.ProvenanceOwner,
				permissionmodel.ProvenanceTrusted,
				permissionmodel.ProvenanceUnspecified,
			}).Draw(t, "base_provenance"),
		}
		untrustedReq := base
		untrustedReq.Trigger.Provenance = permissionmodel.ProvenanceUntrustedExternal
		baseRes := permissionmodel.Evaluate(base, policy, registry)
		untrustedRes := permissionmodel.Evaluate(untrustedReq, policy, registry)
		if testRank(untrustedRes.Outcome) < testRank(baseRes.Outcome) {
			t.Fatalf("untrusted provenance loosened outcome: base=%+v untrusted=%+v", baseRes, untrustedRes)
		}
		if testRank(untrustedRes.TriggerCeiling) < testRank(baseRes.TriggerCeiling) {
			t.Fatalf("untrusted provenance loosened trigger ceiling: base=%+v untrusted=%+v", baseRes, untrustedRes)
		}
		if untrustedRes.EffectiveCeiling != untrustedRes.Outcome {
			t.Fatalf("effective ceiling %q != outcome %q", untrustedRes.EffectiveCeiling, untrustedRes.Outcome)
		}
	})
}

func TestRapidUntrustedExternalBoundaryNeverSilentlyAllowsSideEffects(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		policy := genPolicy(t)
		desc := genDescriptor(t)
		registry := mustRegistry(t, desc)
		req := genRequest(t, desc.Name)
		req.Trigger.Provenance = permissionmodel.ProvenanceUntrustedExternal
		res := permissionmodel.Evaluate(req, policy, registry)
		if desc.SideEffect != permissionmodel.SideEffectRead || desc.HighRiskKind != permissionmodel.HighRiskNone {
			if res.Outcome == permissionmodel.OutcomeAllow || res.Outcome == permissionmodel.OutcomeAllowAudit {
				t.Fatalf("untrusted external provenance silently allowed side effect %q: desc=%+v req=%+v res=%+v",
					desc.SideEffect, desc, req, res)
			}
		}
		if res.Outcome == permissionmodel.OutcomeDeny && !res.RequiresAudit {
			t.Fatalf("deny without audit: %+v", res)
		}
	})
}

func TestRapidUnregisteredToolFailsClosed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		policy := genPolicy(t)
		desc := genDescriptor(t)
		name := rapid.SampledFrom([]string{"", "missing", "unregistered_tool"}).Draw(t, "missing_name")
		if name == desc.Name {
			return
		}
		req := genRequest(t, name)
		res := permissionmodel.EvaluateTool(req, policy, nil)
		if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyUnregisteredTool {
			t.Fatalf("nil tool registry = %+v", res)
		}
		toolDesc := desc
		if len(toolDesc.SubDomains) == 0 {
			toolDesc.SubDomains = []permissionmodel.SubDomain{permissionmodel.SubWorkspaceDevice}
			if !containsTrack(toolDesc.Tracks, permissionmodel.TrackWorkspaceDevice) {
				toolDesc.Tracks = append(append([]permissionmodel.CapabilityTrack(nil), toolDesc.Tracks...), permissionmodel.TrackWorkspaceDevice)
			}
		}
		toolDesc.TargetKind = permissionmodel.TargetKindGeneric
		toolDesc.TargetExtractor = permissionmodel.GenericTargetExtractor
		toolRegistry, err := permissionmodel.NewToolCapabilityRegistry(permissionmodel.ToolCapability{
			Source:     permissionmodel.ToolSourceBuiltin,
			Descriptor: toolDesc,
		})
		if err != nil {
			t.Fatalf("tool registry: %v", err)
		}
		res = permissionmodel.EvaluateTool(req, policy, toolRegistry)
		if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyUnregisteredTool {
			t.Fatalf("unregistered tool %q = %+v", name, res)
		}
		// The registered descriptor evaluates through the same single-point path as Evaluate.
		req = genRequest(t, toolDesc.Name)
		req.Trigger.Provenance = permissionmodel.ProvenanceOwner
		byTool := permissionmodel.EvaluateTool(req, policy, toolRegistry)
		byAction := permissionmodel.Evaluate(req, policy, mustRegistry(t, toolDesc))
		if byTool.Outcome != byAction.Outcome || byTool.ReasonCode != byAction.ReasonCode {
			t.Fatalf("EvaluateTool diverged from Evaluate: tool=%+v action=%+v", byTool, byAction)
		}
	})
}
