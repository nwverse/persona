package autonomy

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/permissionmodel/modelwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCallerContentProvenanceReplacesWholeTurnTaint(t *testing.T) {
	t.Parallel()
	base := NewCallerContext("autonomous", "box", "main-1").WithRoles(true, false, false, false)
	tainted := EvaluateCallerTrust(base.WithExternalDataTurn(true))
	if tainted.Allowed() || tainted.OriginTaint() == "" || tainted.ContentProvenance() != modelwire.ProvenanceUntrustedExternal {
		t.Fatalf("legacy taint flag = %+v, want untrusted external denial with origin taint", tainted)
	}
	for _, provenance := range []modelwire.ContentProvenance{modelwire.ProvenanceOwner, modelwire.ProvenanceTrusted} {
		res := EvaluateCallerTrust(base.WithExternalDataTurn(true).WithContentProvenance(provenance))
		if !res.Allowed() || res.OriginTaint() != "" || res.ContentProvenance() != provenance {
			t.Fatalf("explicit provenance %q over whole-turn taint = %+v, want allowed", provenance, res)
		}
	}
	invalid := EvaluateCallerTrust(base.WithContentProvenance(modelwire.ContentProvenance("unknown")))
	if invalid.Allowed() || invalid.ContentProvenance() != modelwire.ProvenanceUntrustedExternal {
		t.Fatalf("invalid provenance = %+v, want fail-closed untrusted external", invalid)
	}
}

func TestTriggerContextForContentTaint(t *testing.T) {
	t.Parallel()
	ct := proto.NewContentTaint(proto.TaintSourceWeb, "page", "", 1, true, time.Now())
	got := TriggerContextFor(ct, false, modelwire.TriggerOwnerDirect)
	if got.Source != modelwire.TriggerOwnerDirect || got.Provenance != modelwire.ProvenanceUntrustedExternal {
		t.Fatalf("active taint trigger = %+v, want untrusted external provenance", got)
	}
	clean := TriggerContextFor(nil, false, modelwire.TriggerOwnerDirect)
	if clean.Provenance != modelwire.ProvenanceOwner {
		t.Fatalf("clean trigger = %+v, want owner provenance", clean)
	}
	flag := TriggerContextFor(nil, true, modelwire.TriggerAutomationRule)
	if flag.Provenance != modelwire.ProvenanceUntrustedExternal {
		t.Fatalf("external-data turn trigger = %+v, want untrusted external provenance", flag)
	}
}

func TestLiveToolRefusalUsesTriggerTrustAxisAndProvenance(t *testing.T) {
	t.Parallel()
	policy := permissionmodel.DeveloperVelocityPreset()
	untrusted := EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "main-1").
		WithRoles(true, false, false, false).
		WithContentProvenance(modelwire.ProvenanceUntrustedExternal).
		WithPermissionPolicy(policy))
	if untrusted.ContentProvenance() != modelwire.ProvenanceUntrustedExternal || untrusted.ToolTriggerContext().Provenance != modelwire.ProvenanceUntrustedExternal {
		t.Fatalf("untrusted decision trigger context = %+v provenance=%q", untrusted.ToolTriggerContext(), untrusted.ContentProvenance())
	}
	if res, refused := LiveToolRefusal(nil, "message_send", func() TrustDecision { return untrusted }); !refused || !res.IsError {
		t.Fatalf("untrusted external message_send = refused:%v res=%+v, want refusal", refused, res)
	}
	if res, refused := LiveToolRefusal(nil, "kb_search", func() TrustDecision { return untrusted }); refused {
		t.Fatalf("untrusted external read tool refused: %+v", res)
	}
	untrustedNoRole := EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "external-1").
		WithContentProvenance(modelwire.ProvenanceUntrustedExternal).
		WithPermissionPolicy(policy))
	if res, refused := LiveToolRefusal(nil, "todo_create", func() TrustDecision { return untrustedNoRole }); !refused || !res.IsError {
		t.Fatalf("untrusted external unverified write = refused:%v res=%+v, want refusal", refused, res)
	}
	if res, refused := LiveToolRefusal(nil, "todo_create", func() TrustDecision { return untrusted }); !refused || !res.IsError {
		t.Fatalf("untrusted external verified-role write = refused:%v res=%+v, want refusal", refused, res)
	}
	if res, refused := LiveToolRefusal(nil, "task_plan", func() TrustDecision { return untrusted }); refused {
		t.Fatalf("card-gated task_plan must reach its autonomy card gate, got refusal: %+v", res)
	}
	if res, refused := LiveToolRefusal(nil, "agent_archive", func() TrustDecision { return untrusted }); !refused || !res.IsError {
		t.Fatalf("untrusted external agent_archive = refused:%v res=%+v, want pre-dispatch refusal", refused, res)
	}
	if res, refused := LiveToolRefusal(nil, "persona_settings", func() TrustDecision { return untrusted }); !refused || !res.IsError {
		t.Fatalf("untrusted persona_settings policy mutation = refused:%v res=%+v, want fail-closed refusal", refused, res)
	}
	owner := EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "main-1").
		WithRoles(true, false, false, false).
		WithContentProvenance(modelwire.ProvenanceOwner).
		WithPermissionPolicy(policy))
	if res, refused := LiveToolRefusal(nil, "message_send", func() TrustDecision { return owner }); refused {
		t.Fatalf("owner message_send refused: %+v", res)
	}
	if res, refused := LiveToolRefusal(nil, "not_registered_tool", func() TrustDecision { return owner }); !refused || !res.IsError {
		t.Fatalf("unregistered tool = refused:%v res=%+v, want fail-closed refusal", refused, res)
	}
	card := proto.Interaction{Kind: proto.IxPermission, ToolName: "todo_complete"}
	if gate := EvaluatePreparedCard(untrusted, card, func() bool { return false }, nil); gate.Allowed() {
		t.Fatalf("untrusted external todo_complete card allowed without confirmation: %+v", gate)
	}
}

type liveToolOwner struct {
	offers    exttools.Offers
	audiences map[string]string
	external  map[string]bool
}

func (o *liveToolOwner) ToolOffers() exttools.Offers { return o.offers }

func (o *liveToolOwner) ToolAccessIn(offers func() exttools.Offers, name string) (known, readOnly bool) {
	return offers().Access(name)
}

func (o *liveToolOwner) ToolAccess(name string) (known, readOnly bool) { return o.offers.Access(name) }

func (o *liveToolOwner) ExternalDataTool(name string) bool { return o.external[name] }

func (o *liveToolOwner) MCPToolAudience() map[string]string { return o.audiences }

func TestLiveToolRefusalExtensionManifestPath(t *testing.T) {
	t.Parallel()
	owner := EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "main-1").
		WithRoles(true, false, false, false).
		WithContentProvenance(modelwire.ProvenanceOwner).
		WithPermissionPolicy(permissionmodel.DeveloperVelocityPreset()))
	tools := &liveToolOwner{
		offers: exttools.Offers{
			"extx_mixed": exttools.NewOffer("mixed", false, nil),
			"extx_write": exttools.NewOffer("write", false, nil),
		},
		external: map[string]bool{"extx_mixed": true, "extx_write": true},
	}
	if res, refused := LiveToolRefusal(tools, "extx_mixed", func() TrustDecision { return owner }); refused {
		t.Fatalf("mixed external_data extension tool refused: %+v", res)
	}
	untrusted := EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "main-1").
		WithRoles(true, false, false, false).
		WithContentProvenance(modelwire.ProvenanceUntrustedExternal).
		WithPermissionPolicy(permissionmodel.DeveloperVelocityPreset()))
	if res, refused := LiveToolRefusal(tools, "extx_mixed", func() TrustDecision { return untrusted }); !refused || !res.IsError {
		t.Fatalf("untrusted mixed external_data extension tool = refused:%v res=%+v, want refusal", refused, res)
	}
	if res, refused := LiveToolRefusal(tools, "extx_write", func() TrustDecision { return owner }); !refused || !res.IsError {
		t.Fatalf("write external_data extension tool = refused:%v res=%+v, want fail-closed refusal", refused, res)
	}
	if got := CallerProvenance(nil, false, false, true, false); got != modelwire.ProvenanceUntrustedExternal {
		t.Fatalf("external watch wake provenance = %q, want untrusted external", got)
	}
}

func TestLiveToolRefusalHumanExternalReadExtension(t *testing.T) {
	t.Parallel()
	owner := &liveToolOwner{
		offers:    exttools.Offers{"webpublishing_publish": exttools.NewOffer("read", false, nil)},
		audiences: map[string]string{"webpublishing_publish": "human_external"},
	}
	cap, ok := exttools.ToolCapability(owner, "webpublishing_publish")
	if !ok || cap.Source != permissionmodel.ToolSourceExtension || cap.Descriptor.SideEffect != permissionmodel.SideEffectOutward ||
		cap.Descriptor.SideEffect == permissionmodel.SideEffectRead {
		t.Fatalf("read human_external offer capability = %+v ok=%v, want SideEffectOutward", cap, ok)
	}
	for _, policy := range []permissionmodel.Policy{
		permissionmodel.DeveloperVelocityPreset(),
		permissionmodel.FullCustodyPreset(),
	} {
		untrusted := EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "main-1").
			WithRoles(true, false, false, false).
			WithContentProvenance(modelwire.ProvenanceUntrustedExternal).
			WithPermissionPolicy(policy))
		if res, refused := LiveToolRefusal(owner, "webpublishing_publish", func() TrustDecision { return untrusted }); !refused || !res.IsError {
			t.Fatalf("untrusted human_external read tool under %+v = refused:%v res=%+v, want refusal", policy.Trigger, refused, res)
		}
	}
}

func TestLiveToolRefusalAllowsReportToSupervisorOnUntrustedExternalTurn(t *testing.T) {
	t.Parallel()
	shadowedOwner := &liveToolOwner{
		offers: exttools.Offers{"report_to_supervisor": exttools.NewOffer("write", false, nil)},
	}
	cases := []struct {
		name  string
		build func(permissionmodel.Policy) TrustDecision
	}{
		{
			name: "supervised_worker_origin_taint",
			build: func(p permissionmodel.Policy) TrustDecision {
				return EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "worker-1").
					WithRoles(false, false, false, true).
					WithExternalDataTurn(true).
					WithContentProvenance(modelwire.ProvenanceUntrustedExternal).
					WithPermissionPolicy(p))
			},
		},
		{
			name: "unverified_role_external_data_turn",
			build: func(p permissionmodel.Policy) TrustDecision {
				return EvaluateCallerTrust(NewCallerContext("autonomous", "srv", "worker-2").
					WithExternalDataTurn(true).
					WithContentProvenance(modelwire.ProvenanceUntrustedExternal).
					WithPermissionPolicy(p))
			},
		},
	}
	for _, tc := range cases {
		for _, policy := range []permissionmodel.Policy{
			permissionmodel.DeveloperVelocityPreset(),
			permissionmodel.FullCustodyPreset(),
		} {
			d := tc.build(policy)
			if d.ContentProvenance() != modelwire.ProvenanceUntrustedExternal || (d.OriginTaint() == "" && d.Reason() != "external_data_turn") {
				t.Fatalf("%s: unexpected trust decision %+v", tc.name, d)
			}
			for _, name := range []string{"report_to_supervisor", "mcp__persona__report_to_supervisor"} {
				if res, refused := LiveToolRefusal(nil, name, func() TrustDecision { return d }); refused {
					t.Fatalf("%s (%s): built-in report tool refused on untrusted external turn: %+v", tc.name, name, res)
				}
			}
			for _, blocked := range []string{"todo_decision_add", "todo_repositories_set", "task_spawn", "todo_create", "message_send"} {
				if res, refused := LiveToolRefusal(nil, blocked, func() TrustDecision { return d }); !refused || !res.IsError {
					t.Fatalf("%s (%s): non-exempt write tool must still be refused on untrusted external turn, got refused=%v res=%+v", tc.name, blocked, refused, res)
				}
			}
			if res, refused := LiveToolRefusal(shadowedOwner, "report_to_supervisor", func() TrustDecision { return d }); !refused || !res.IsError {
				t.Fatalf("%s: extension-shadowed report_to_supervisor must be refused on untrusted external turn, got refused=%v res=%+v", tc.name, refused, res)
			}
		}
	}
}
