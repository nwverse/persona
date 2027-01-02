package connector

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestOutboundReviewContractGateProperty checks the changed gate invariants over randomized outbound
// review state, preview, summary, rule, guarded auto-confirm grant and caller-role audit combinations:
//
//   - a non-message state never returns ThroughRule, and an incomplete message preview never returns ThroughRule;
//   - guarded auto-confirm never accepts opaque_agent_proxy, external_operation_incomplete, unknown, absent
//     declarations or a truncated summary; a complete untruncated external operation may still auto-confirm;
//   - a limited-use user rule consumes its turn and persists used_count only when ThroughRule is returned;
//   - guarded auto-confirm never accepts opaque_agent_proxy, external_operation_incomplete, unknown, absent
//     declarations or a truncated summary.
//
// Minimized failing examples recorded as fixed regression tests:
//  1. state=external_operation_complete, preview=nil, summary=truncated, rule=none, autoConfirm=valid -> card.
//  2. state=opaque_agent_proxy, preview=nil, summary=complete, rule=limited, autoConfirm=valid -> card, used=0.
//  3. state="" (legacy descriptor), preview=nil, summary=complete, rule=user -> card.
//  4. state=message, preview=complete, summary=complete, rule=limited, callerRoleAudit=false -> card, used=0.
//  5. state=external_operation_complete, preview=nil, summary=complete, rule=none, autoConfirm=valid -> ThroughAutoConfirm.
func TestOutboundReviewContractGateProperty(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	prevUserNow := userRuleNow
	userRuleNow = func() time.Time { return now }
	t.Cleanup(func() { userRuleNow = prevUserNow })
	pinAutoConfirmClock(t, now)

	states := []string{
		"", "message", "external_operation_complete", "external_operation_incomplete",
		"opaque_agent_proxy", "unknown", "future_vendor_state",
	}
	previewKinds := []string{"nil", "complete", "truncated", "attachment", "empty"}
	summaryKinds := []string{"empty", "complete", "truncated"}
	ruleKinds := []string{"none", "user", "limited", "hand_confirm", "hand_deny"}
	autoConfirmKinds := []string{"none", "valid", "expired", "missing"}

	rapid.Check(t, func(rt *rapid.T) {
		stateRaw := rapid.SampledFrom(states).Draw(rt, "state")
		previewKind := rapid.SampledFrom(previewKinds).Draw(rt, "preview")
		summaryKind := rapid.SampledFrom(summaryKinds).Draw(rt, "summary")
		ruleKind := rapid.SampledFrom(ruleKinds).Draw(rt, "rule")
		autoConfirmKind := rapid.SampledFrom(autoConfirmKinds).Draw(rt, "autoConfirm")
		useRoles := rapid.Bool().Draw(rt, "useRoles")
		auditOK := rapid.Bool().Draw(rt, "auditOK")

		var preview *proto.ApprovalMessagePreview
		switch previewKind {
		case "complete":
			preview = &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "comment", Body: "full body"}
		case "truncated":
			preview = &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "comment", Body: "cut", Truncated: true}
		case "attachment":
			preview = &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "comment", Body: "full body", Attachments: []string{"report.pdf"}}
		case "empty":
			preview = &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "comment", Body: "   "}
		}

		var summary string
		summaryTruncated := summaryKind == "truncated"
		switch summaryKind {
		case "complete":
			summary = "Comment on example-org/example-repo#12"
		case "truncated":
			summary = strings.Repeat("字", cardMost+5)
		}

		c := &approvalFake{
			id:       "github",
			actions:  []string{"github_comment"},
			ident:    ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
			hasIdent: true,
			describeHook: func(_ context.Context, name string, _ json.RawMessage, protocol string) (Action, string, *AutoConfirmGrant, error) {
				act := Action{Name: name, Preview: preview, OutboundReviewState: proto.OutboundReviewState(stateRaw)}
				var grant *AutoConfirmGrant
				if protocol == ApprovalProtocolGuardedAutoConfirmV1 {
					switch autoConfirmKind {
					case "valid":
						grant = &AutoConfirmGrant{Token: "tok_prop", ExpiresAt: now.Add(time.Minute)}
					case "expired":
						grant = &AutoConfirmGrant{Token: "tok_expired", ExpiresAt: now}
					}
				}
				return act, summary, grant, nil
			},
		}
		r := NewRegistry(nil)
		if err := r.Add(c); err != nil {
			rt.Fatal(err)
		}
		if err := r.SetAutoConfirmPolicies([]AutoConfirmPolicy{{
			Name: "small", Extension: "example-ext", Connector: "github", Actions: []string{"github_comment"}, MaxTTLSeconds: 90,
		}}); err != nil {
			rt.Fatal(err)
		}

		var handRules []Rule
		var userRule *UserRule
		switch ruleKind {
		case "hand_confirm":
			handRules = []Rule{{Connector: "github", Action: "github_comment", Decision: Confirm}}
		case "hand_deny":
			handRules = []Rule{{Connector: "github", Action: "github_comment", Decision: Deny}}
		case "user", "limited":
			rule, err := ChatRuleFor("github", "github_comment", json.RawMessage(`{"ref":"example-org/example-repo#12"}`))
			if err != nil {
				rt.Fatal(err)
			}
			rule.At = now
			if useRoles {
				rule.Rule.CallerRoles = []string{"main"}
			}
			if ruleKind == "limited" {
				rule.MaxUses = 1
				rule.ExpiresAt = now.Add(time.Hour)
			}
			userRule = &rule
		}
		if userRule != nil {
			if err := r.SetUserRules([]UserRule{*userRule}); err != nil {
				rt.Fatal(err)
			}
		}
		r.mu.Lock()
		r.rules = append(handRules, r.rules...)
		r.mu.Unlock()

		var usedEvents []int
		r.SetUserRuleUsed(func(_ context.Context, id string, used int) {
			if userRule != nil && id == userRule.ID() {
				usedEvents = append(usedEvents, used)
			}
		})
		var through LetThrough
		r.SetSent(func(_ context.Context, s Sent) { through = s.Through }, func(context.Context, CallerRoleAudit) bool {
			return auditOK
		})

		roles := []string(nil)
		if useRoles {
			roles = []string{"main"}
		}
		ctx := WithCallContext(WithOwnerCaller(context.Background()), CallContext{ConversationID: "conv-prop", CallerRoles: roles})
		args := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"ok"}`)
		prep, immediate := r.PrepareCall(ctx, "github_comment", args)
		if prep != nil {
			defer prep.Discard()
		}

		// Independent oracle from the gate invariants.
		parsed := proto.ParseOutboundReviewState(stateRaw)
		var resolved proto.OutboundReviewState
		switch {
		case preview != nil:
			resolved = proto.OutboundReviewStateMessage
		case parsed == proto.OutboundReviewStateMessage:
			resolved = proto.OutboundReviewStateMessage
		case parsed == proto.OutboundReviewStateExternalOperationComplete:
			if summaryTruncated || strings.TrimSpace(summary) == "" {
				resolved = proto.OutboundReviewStateExternalOperationIncomplete
			} else {
				resolved = proto.OutboundReviewStateExternalOperationComplete
			}
		case parsed == proto.OutboundReviewStateExternalOperationIncomplete,
			parsed == proto.OutboundReviewStateOpaqueAgentProxy,
			parsed == proto.OutboundReviewStateUnknown:
			resolved = parsed
		default:
			resolved = proto.OutboundReviewStateUnknown
		}
		previewComplete := preview != nil && !preview.Truncated && strings.TrimSpace(preview.Body) != ""
		requiresReview := resolved != proto.OutboundReviewStateMessage || !previewComplete
		userRuleAllows := resolved == proto.OutboundReviewStateMessage && !requiresReview && (!useRoles || auditOK)
		autoConfirmAllows := autoConfirmKind == "valid" && !summaryTruncated &&
			((resolved == proto.OutboundReviewStateMessage && previewComplete && len(preview.Attachments) == 0) ||
				(resolved == proto.OutboundReviewStateExternalOperationComplete && strings.TrimSpace(summary) != ""))

		used := 0
		if userRule != nil {
			used = r.UserRuleUsedCount(userRule.ID())
		}

		// Hand-written Deny always refuses before Describe.
		if ruleKind == "hand_deny" {
			if prep != nil || immediate == nil || !immediate.IsError || immediate.ErrorKind != proto.ToolErrorDeclined ||
				c.doCalls != 0 || c.describeCalls != 0 || used != 0 || len(usedEvents) != 0 {
				rt.Fatalf("deny violated: state=%q preview=%s summary=%s prep=%v imm=%+v do=%d desc=%d used=%d events=%v",
					stateRaw, previewKind, summaryKind, prep != nil, immediate, c.doCalls, c.describeCalls, used, usedEvents)
			}
			return
		}

		// Hand-written Confirm always shows a card and runs nothing.
		if ruleKind == "hand_confirm" {
			if prep == nil || immediate != nil || c.doCalls != 0 || c.describeCalls != 1 {
				rt.Fatalf("hand confirm violated: state=%q preview=%s prep=%v imm=%+v do=%d desc=%d",
					stateRaw, previewKind, prep != nil, immediate, c.doCalls, c.describeCalls)
			}
			return
		}

		wantKind := ""
		switch {
		case (ruleKind == "user" || ruleKind == "limited") && userRuleAllows:
			wantKind = ThroughRule
		case ruleKind == "none" && autoConfirmAllows:
			wantKind = ThroughAutoConfirm
		}
		if wantKind == "" {
			if prep == nil || immediate != nil || c.doCalls != 0 || used != 0 || len(usedEvents) != 0 {
				rt.Fatalf("expected card without execution: state=%q preview=%s summary=%s rule=%s ac=%s roles=%v audit=%v prep=%v imm=%+v do=%d used=%d events=%v resolved=%q requiresReview=%v",
					stateRaw, previewKind, summaryKind, ruleKind, autoConfirmKind, useRoles, auditOK,
					prep != nil, immediate, c.doCalls, used, usedEvents, resolved, requiresReview)
			}
			if c.describeCalls != 1 {
				rt.Fatalf("card fallback described %d times, want 1", c.describeCalls)
			}
			if prep.OutboundReviewState() != resolved {
				rt.Fatalf("card state=%q, want %q", prep.OutboundReviewState(), resolved)
			}
			return
		}

		// Immediate execution: ThroughRule or ThroughAutoConfirm only for the oracle's allowed state.
		if prep != nil || immediate == nil || immediate.IsError || c.doCalls != 1 || c.describeCalls != 1 {
			rt.Fatalf("expected immediate %s: state=%q preview=%s summary=%s rule=%s ac=%s prep=%v imm=%+v do=%d desc=%d",
				wantKind, stateRaw, previewKind, summaryKind, ruleKind, autoConfirmKind, prep != nil, immediate, c.doCalls, c.describeCalls)
		}
		if through.Kind != wantKind {
			rt.Fatalf("through kind=%q, want %q (state=%q preview=%s rule=%s ac=%s)",
				through.Kind, wantKind, stateRaw, previewKind, ruleKind, autoConfirmKind)
		}
		if resolved != proto.OutboundReviewStateMessage && through.Kind == ThroughRule {
			rt.Fatalf("non-message state %q returned ThroughRule", resolved)
		}
		if through.Kind == ThroughAutoConfirm && resolved != proto.OutboundReviewStateMessage &&
			resolved != proto.OutboundReviewStateExternalOperationComplete {
			rt.Fatalf("fail-closed state %q returned ThroughAutoConfirm", resolved)
		}
		if summaryTruncated && through.Kind == ThroughAutoConfirm {
			rt.Fatalf("truncated summary returned ThroughAutoConfirm")
		}
		wantUsed := 0
		if ruleKind == "limited" && wantKind == ThroughRule {
			wantUsed = 1
		}
		if used != wantUsed || len(usedEvents) != wantUsed {
			rt.Fatalf("limited rule used=%d events=%v, want %d (rule=%s kind=%s)", used, usedEvents, wantUsed, ruleKind, wantKind)
		}
		if wantUsed == 1 && usedEvents[0] != 1 {
			rt.Fatalf("used event = %v, want [1]", usedEvents)
		}
	})
}
