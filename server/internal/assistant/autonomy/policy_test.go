package autonomy

import (
	"context"
	"errors"
	"testing"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGuidedTier1Trust(t *testing.T) {
	c := NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false)
	d := EvaluateCallerTrust(c)
	if !d.CanAudit() || d.Allowed() || Authorize(d, "guided", Tier2OwnerSixClassSoft) != DispositionRequireOwnerOrGrant {
		t.Fatal(d)
	}
	for _, bad := range []CallerContext{c.WithGuest(true), c.WithWebBundleReview(true), c.WithExternalWatchWake(true), c.WithExternalOrigin(true), c.WithExternalDataTurn(true), c.WithUnauthenticated(true), c.WithTrustVerificationError(true)} {
		if EvaluateCallerTrust(bad).CanAudit() {
			t.Fatal("tainted caller")
		}
	}
}

func TestTier3HardRedLine(t *testing.T) {
	for _, policy := range []string{"guided", "autonomous"} {
		d := EvaluateCallerTrust(NewCallerContext(policy, "machine", "session").WithRoles(true, false, false, false))
		if Authorize(d, policy, Tier3HardRedLine) != DispositionRequireOwnerHard {
			t.Fatal(policy)
		}
		for _, ix := range []proto.Interaction{
			{ToolName: "secret_run"}, {ToolName: "secret_handoff"}, {ToolName: "ask_user"}, {ToolName: "secret_store"}, {ToolName: "persona_settings", ToolInput: []byte(`{"key":"assistant.delivery_gate","action":"set"}`)}, {ToolName: "persona_settings", ToolInput: []byte(`{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}`)}, {ToolName: "schedule_routine", Private: true},
		} {
			ix.Kind = proto.IxPermission
			if EvaluatePreparedCard(d, ix, privacy(false), nil).Allowed() || EvaluateHubCard(d, ix, false, privacy(false)).Allowed() {
				t.Errorf("%s allowed %s %s", policy, ix.ToolName, ix.ToolInput)
			}
		}
		if EvaluateTaskPlan(d, false, "irreversible", false).Allowed() || EvaluateTaskPlan(d, true, "", false).Allowed() || EvaluateParkWatch(d, "forbidden", "machine", "").Allowed() {
			t.Fatal(policy)
		}
	}
}

type failedAudit struct{ *memSettingStore }

func (failedAudit) PutSetting(context.Context, string, any) error { return errors.New("unavailable") }

func TestGuidedTier1AuditFailure(t *testing.T) {
	d := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	gate := EvaluateTaskPlan(d, false, "", false)
	_, err := ExecutePreparedCard(context.Background(), NewEngine(), failedAudit{newMemSettingStore()}, d, gate, proto.Interaction{}, approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) { t.Fatal("executed"); return "", nil }}, CaptureHooks{})
	if !gate.Allowed() || err == nil {
		t.Fatal("audit failure ignored")
	}
}
