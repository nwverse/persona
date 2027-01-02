package connector

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type previewFake struct {
	*policyFake
	describe, run int
	invalid       bool
	visible       string
}

func (f *previewFake) Manifest() Manifest {
	m := f.policyFake.Manifest()
	if f.visible != "" {
		m.VisibleWrites = []VisibleWritePolicy{{Action: exUpsert, Audience: f.visible}}
	}
	return m
}
func (f *previewFake) Describe(ctx context.Context, name string, args json.RawMessage) (Action, string, error) {
	f.describe++
	if !DryRunOnly(ctx) || f.invalid {
		return Action{}, "", errors.New("preview validation failed")
	}
	return Action{Name: name}, "validated", nil
}
func (f *previewFake) Do(ctx context.Context, name string, args json.RawMessage) (string, error) {
	f.run++
	cc, ok := CallContextOf(ctx)
	if !DryRunOnly(ctx) || !ok || cc.ConversationID != "worker" || OwnerCallerOf(ctx) {
		return "", errors.New("wrong preview authority")
	}
	return "read only", nil
}

func TestPreviewRequiresAnIsolatedValidatedCall(t *testing.T) {
	for _, tc := range []struct {
		name, args    string
		rules         []Rule
		invalid       bool
		describe, run int
	}{
		{"preview", `{"dry_run":true}`, nil, false, 1, 1},
		{"invalid", `{"dry_run":true}`, nil, true, 1, 0},
		{"string", `{"dry_run":"true"}`, nil, false, 0, 0},
		{"number", `{"dry_run":1}`, nil, false, 0, 0},
		{"false", `{"dry_run":false}`, nil, false, 0, 0},
		{"implicit", `{}`, nil, false, 0, 0},
		{"duplicate", `{"dry_run":false,"dry_run":true}`, nil, false, 0, 0},
		{"nested", `{"x":{"dry_run":true}}`, nil, false, 0, 0},
		{"deny", `{"dry_run":true}`, []Rule{{Connector: "example", Action: exUpsert, Decision: Deny}}, false, 0, 0},
		{"masked deny", `{"dry_run":true}`, []Rule{{Connector: "example", Action: exUpsert, Decision: Allow}, {Connector: "example", Action: exUpsert, Decision: Deny}}, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &previewFake{policyFake: newPolicyFake(), invalid: tc.invalid}
			f.policies[0].DryRunArg = "dry_run"
			r, sent := registryWith(t, f, tc.rules)
			ctx := WithCallContext(t.Context(), CallContext{ConversationID: "worker"})
			ctx = WithOutboundPrivacy(ctx, func(context.Context) bool { t.Fatal("privacy review on preview"); return true })
			prep, res := r.PrepareCall(ctx, exUpsert, json.RawMessage(tc.args))
			if prep != nil || res == nil || res.IsError != (tc.run == 0) || f.describe != tc.describe || f.run != tc.run || len(*sent) != 0 || DryRunOnly(ctx) {
				t.Fatalf("card=%v result=%+v describe=%d run=%d sent=%v", prep, res, f.describe, f.run, *sent)
			}
		})
	}
}

func TestPreviewRuntimeFloorAndLedgerGuidance(t *testing.T) {
	f := &previewFake{policyFake: newPolicyFake()}
	f.policies[0].DryRunArg = "dry_run"
	r, _ := registryWith(t, f, nil)
	guard, _ := guardFor("main", "shared")
	r.SetLedgerGuard(guard)
	args := json.RawMessage(`{"book":"shared"}`)
	for _, ctx := range []context.Context{ownerIn("worker"), WithCallContext(t.Context(), CallContext{ConversationID: "worker"})} {
		card, res := r.PrepareCall(ctx, exUpsert, args)
		if card != nil || res == nil || res.ErrorKind != proto.ToolErrorDeclined || !strings.Contains(res.Content[0].Text, "main") || !strings.Contains(res.Content[0].Text, "dry_run=true") {
			t.Fatalf("writer guidance: %v %+v", card, res)
		}
	}
	for _, why := range []string{"remote", "unidentified", "external", "always", "network", "send", "pay", "delete", "merge", "post", "token_set"} {
		t.Run(why, func(t *testing.T) {
			f := &previewFake{policyFake: newPolicyFake()}
			p := &f.policies[0]
			p.DryRunArg = "dry_run"
			switch why {
			case "remote":
				f.ident.Remote = true
			case "unidentified":
				f.noIdent = true
			case "external":
				f.visible = connectorwire.VisibleWriteAudienceHumanExternal
			case "always":
				f.confirm = []string{"example_*"}
			case "network":
				p.Ledger = ""
			default:
				p.Action = "example_" + why
			}
			plan := prepareGate(ownerIn("main"), nil, nil, gatePolicy{}, f, f, p.Action, json.RawMessage(`{"dry_run":true}`), nil)
			if plan.through.Kind == ThroughDryRun || !plan.needsCard && plan.result == nil {
				t.Fatalf("risk admitted: %+v", plan)
			}
		})
	}
}

type unavailablePreview struct{ *policyFake }

func (f unavailablePreview) Describe(ctx context.Context, name string, args json.RawMessage) (Action, string, error) {
	if DryRunOnly(ctx) {
		return Action{}, "", ErrPreviewSandboxUnavailable
	}
	return f.policyFake.Describe(ctx, name, args)
}

func TestPreviewConfirmationFloor(t *testing.T) {
	confirm := Rule{Connector: "example", Action: exUpsert, Decision: Confirm}
	allow := Rule{Connector: "example", Action: exUpsert, Decision: Allow}
	for _, tc := range []struct {
		name              string
		rules             []Rule
		each, unavailable bool
	}{
		{"confirm", []Rule{confirm}, false, false},
		{"masked confirm", []Rule{allow, confirm}, false, false},
		{"each", nil, true, false},
		{"each overrides allow", []Rule{allow}, true, false},
		{"sandbox unavailable", []Rule{allow}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPolicyFake()
			f.policies[0].DryRunArg = "dry_run"
			var c Connector = f
			if tc.unavailable {
				c = unavailablePreview{f}
			}
			r, _ := registryWith(t, c, tc.rules)
			ctx := ownerIn("main")
			if tc.each {
				ctx = ConfirmEach(ctx)
			}
			args := json.RawMessage("{\"dry_run\":true,\"book\":\"shared\"}")
			if card, res := r.PrepareCall(ctx, exUpsert, args); card != nil || res == nil || !res.IsError || f.runs() != 0 {
				t.Fatal("missing writer reached confirmation or execution")
			}
			guard, _ := guardFor("main", "shared")
			r.SetLedgerGuard(guard)
			card, res := r.PrepareCall(ctx, exUpsert, args)
			if card == nil || !card.OwnerOnly() || card.InternalReversible() || res != nil || f.runs() != 0 {
				t.Fatalf("expected owner confirmation: %v %+v", card, res)
			}
			card.Discard()
		})
	}
}
