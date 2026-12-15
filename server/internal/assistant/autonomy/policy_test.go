package autonomy

import (
	"context"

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
			{ToolName: "secret_run"},
			{ToolName: "secret_handoff"},
			{ToolName: "ask_user"},
			{ToolName: "secret_store"},
			{ToolName: "persona_settings", ToolInput: []byte(`{"key":"assistant.delivery_gate","action":"set"}`)},
			{ToolName: "persona_settings", ToolInput: []byte(`{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}`)},
			{ToolName: "schedule_routine", Private: true},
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

func TestGuidedTier1AuditFailure(t *testing.T) {
	d := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: []byte(`{"action":"set","key":"assistant.main_background_folded"}`)}
	gate := EvaluatePreparedCard(d, ix, privacy(false), nil)
	_, err := ExecutePreparedCard(context.Background(), NewEngine(), failingStore{}, d, gate, ix, approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) { t.Fatal("executed"); return "", nil }}, CaptureHooks{})
	if !gate.Allowed() || err == nil {
		t.Fatal("audit failure ignored")
	}
}

func TestGuidedTier1GateBoundaries(t *testing.T) {
	caller := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	display := proto.Interaction{Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: []byte(`{"action":"set","key":"assistant.main_background_folded","value":true}`)}
	if !EvaluateHubCard(caller, display, false, privacy(false)).Allowed() || !EvaluatePreparedCard(caller, display, privacy(false), nil).Allowed() {
		t.Fatal("display preference held")
	}
	if EvaluateHubCard(caller, display, true, privacy(false)).Allowed() || EvaluatePreparedCard(caller, display, privacy(true), nil).Allowed() {
		t.Fatal("protected card released")
	}
	for _, raw := range []string{`{"action":"set","key":"extension.example.enabled"}`, `{"action":"set","key":"assistant.delivery_gate","key":"assistant.main_background_folded"}`, `{"action":"set","key":"model_profiles.tiers"}`} {
		display.ToolInput = []byte(raw)
		if EvaluateHubCard(caller, display, false, privacy(false)).Allowed() || EvaluatePreparedCard(caller, display, privacy(false), nil).Allowed() {
			t.Fatal(raw)
		}
	}
	for _, tool := range []string{"todo_reopen", "todo_complete", "todo_delete"} {
		card := todoCard(tool, `{"id":"item"}`)
		for _, private := range []bool{true, false} {
			got := EvaluateTodoManage(caller, card, "item", privacy(false), func(string) (bool, bool) { return private, true })
			if got.Allowed() != (tool == "todo_reopen" && !private) {
				t.Fatalf("%s private=%t", tool, private)
			}
		}
	}
	for _, risk := range []string{"low", "high", "forbidden", "unknown"} {
		want := risk == "low"
		if EvaluateRoutineCheck(caller, "pwd", func(string) string { return risk }).Allowed() != want || EvaluateParkWatch(caller, risk, "machine", "pwd").Allowed() != want {
			t.Fatal(risk)
		}
	}
	for _, step := range []string{"money", "irreversible", "outward"} {
		if EvaluateTaskPlan(caller, false, step, false).Allowed() {
			t.Fatal(step)
		}
	}
}

func TestGuidedTier1ReopenDoesNotResume(t *testing.T) {
	d := EvaluateCallerTrust(NewCallerContext("guided", "srv", "owner").WithRoles(true, false, false, false))
	guard := guardOf(map[string]todoState{"item": {}})
	for _, raw := range []string{`{"id":"item","resume":true}`, `{"id":"item","session_id":"old"}`, `{"id":"item","machine":"computer"}`, `{"id":"item","resume":true,"resume":false}`} {
		if EvaluateTodoManage(d, todoCard("todo_reopen", raw), "item", privacy(false), guard).Allowed() {
			t.Fatal(raw)
		}
	}
}
