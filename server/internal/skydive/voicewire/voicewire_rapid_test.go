package voicewire

import (
	"errors"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/skydive"
)

// TestRapidValidateBatchGateClassification generates structurally valid ControlBatch values with arbitrary
// protected-app choices and secret markers in every scanned field (including nested fallback) and checks that the
// batch gate always classifies them fail-closed in the documented order.
func TestRapidValidateBatchGateClassification(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		clean := []string{"Continue", "vault", "clipboard", "Sign in"}
		secret := []string{"op://vault/item/password", " OP://Vault/Item ", "secret://token", "onepassword:item", " x op://y "}
		pick := func(name string) (string, bool) {
			if rapid.Bool().Draw(rt, name+"Secret") {
				return rapid.SampledFrom(secret).Draw(rt, name+"Value"), true
			}
			return rapid.SampledFrom(clean).Draw(rt, name+"Value"), false
		}
		query, qSecret := pick("query")
		title, tSecret := pick("title")
		actionText, aSecret := pick("actionText")
		fallbackQuery, fSecret := pick("fallbackQuery")
		appProtected := rapid.Bool().Draw(rt, "protected")
		app := "SafeApp"
		if appProtected {
			app = "System Settings"
		}
		actionKind := rapid.IntRange(0, 2).Draw(rt, "actionKind")
		withFallback := rapid.Bool().Draw(rt, "withFallback")
		hasSecret := qSecret || tSecret || (actionKind != 0 && aSecret) || (withFallback && fSecret)
		action := &proto.PersonaControlAction{}
		switch actionKind {
		case 0:
			action.Op, action.Ref = "click", "$ok"
		case 1:
			action.Op, action.Ref, action.Text = "fill", "$ok", actionText
		default:
			action.Op, action.Key = "press", actionText
		}
		steps := []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "ok", Query: query, Title: title},
			{Kind: proto.ControlBatchKindAct, Action: action},
		}
		if withFallback {
			steps = append(steps, proto.ControlBatchStep{
				Kind:      proto.ControlBatchKindRecover,
				TimeoutMS: 100,
				Fallback:  &proto.ControlBatchStep{Kind: proto.ControlBatchKindFind, Query: fallbackQuery},
			})
		}
		batch := proto.ControlBatch{
			ApprovalRevision: rapid.Int64Range(1, 10).Draw(rt, "approval"),
			LeaseEpoch:       rapid.Int64Range(1, 10).Draw(rt, "lease"),
			TreeRevision:     rapid.Int64Range(1, 10).Draw(rt, "tree"),
			TotalTimeoutMS:   5000,
			Steps:            steps,
		}
		if err := batch.Validate(); err != nil {
			rt.Fatalf("generated batch invalid: %v (%+v)", err, batch)
		}
		err := ValidateBatch(app, batch, func(s string) bool { return s == "System Settings" })
		var se *skydive.Error
		switch {
		case appProtected:
			if !errors.As(err, &se) || se.Code != skydive.CodeProtectedApp {
				rt.Fatalf("protected app = %v, want protected_app", err)
			}
		case hasSecret:
			if !errors.As(err, &se) || se.Code != skydive.CodeSecretPlaintext {
				rt.Fatalf("secret batch = %v, want secret_plaintext_refused (app=%q steps=%+v)", err, app, steps)
			}
		default:
			if err != nil {
				rt.Fatalf("clean batch refused: %v (%+v)", err, batch)
			}
		}
		// The gate is deterministic for the same input.
		if again := ValidateBatch(app, batch, func(s string) bool { return s == "System Settings" }); (again == nil) != (err == nil) {
			rt.Fatalf("non-deterministic gate: %v then %v", err, again)
		}
	})
}
