package connector

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type contractConnector struct {
	id      string
	name    string
	action  Action
	summary string
	runs    int
	doCalls int
}

func (c *contractConnector) ID() string {
	if c.id != "" {
		return c.id
	}
	return "monday"
}
func (*contractConnector) Name() string { return "Monday" }
func (*contractConnector) Manifest() Manifest {
	return Manifest{Capabilities: []Capability{CapStatus, CapActions}}
}
func (*contractConnector) Status(context.Context) Status { return Status{State: StateOK} }
func (c *contractConnector) Actions() []proto.Tool {
	if c.name != "" {
		return []proto.Tool{{Name: c.name}}
	}
	return []proto.Tool{{Name: "monday_create_item"}}
}
func (c *contractConnector) Describe(context.Context, string, json.RawMessage) (Action, string, error) {
	return c.action, c.summary, nil
}
func (c *contractConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	c.runs++
	c.doCalls++
	return "done", nil
}

func TestPreparedActionCarriesResolvedOutboundReviewState(t *testing.T) {
	cases := []struct {
		name      string
		action    Action
		summary   string
		wantState proto.OutboundReviewState
		wantCut   bool
	}{
		{
			name:      "complete external operation",
			action:    Action{Name: "monday_create_item", OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete},
			summary:   "Create monday item in board 7\nTitle: Keep context",
			wantState: proto.OutboundReviewStateExternalOperationComplete,
		},
		{
			name:      "incomplete external operation",
			action:    Action{Name: "monday_create_item", OutboundReviewState: proto.OutboundReviewStateExternalOperationIncomplete},
			summary:   "Create monday item in board 7",
			wantState: proto.OutboundReviewStateExternalOperationIncomplete,
		},
		{
			name:      "card cap downgrades complete external operation",
			action:    Action{Name: "monday_create_item", OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete},
			summary:   strings.Repeat("字", cardMost+10),
			wantState: proto.OutboundReviewStateExternalOperationIncomplete,
			wantCut:   true,
		},
		{
			name:      "opaque proxy stays opaque",
			action:    Action{Name: "monday_create_item", OutboundReviewState: proto.OutboundReviewStateOpaqueAgentProxy},
			summary:   "Dispatch task",
			wantState: proto.OutboundReviewStateOpaqueAgentProxy,
		},
		{
			name:      "preview overrides declaration to message",
			action:    Action{Name: "monday_create_item", OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete, Preview: &proto.ApprovalMessagePreview{Body: "hello"}},
			summary:   "Send hello",
			wantState: proto.OutboundReviewStateMessage,
		},
		{
			name:      "unknown declaration becomes unknown",
			action:    Action{Name: "monday_create_item", OutboundReviewState: "tool_name_guess"},
			summary:   "Create item",
			wantState: proto.OutboundReviewStateUnknown,
		},
		{
			name:      "legacy descriptor without declaration fails closed",
			action:    Action{Name: "monday_create_item"},
			summary:   "Legacy create item",
			wantState: proto.OutboundReviewStateUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRegistry(nil)
			if err := r.Add(&contractConnector{action: tc.action, summary: tc.summary}); err != nil {
				t.Fatal(err)
			}
			args := json.RawMessage(`{"board_id":7,"name":"Keep context"}`)
			prep, immediate := r.PrepareCall(context.Background(), "monday_create_item", args)
			if immediate != nil || prep == nil {
				t.Fatalf("PrepareCall = %+v, immediate %+v", prep, immediate)
			}
			if prep.OutboundReviewState() != tc.wantState || prep.CardTruncated() != tc.wantCut {
				t.Fatalf("state=%q card_truncated=%v, want %q/%v",
					prep.OutboundReviewState(), prep.CardTruncated(), tc.wantState, tc.wantCut)
			}
			if tc.wantCut && !strings.Contains(prep.Summary(), "卡片只显示前 16000 字") {
				t.Fatalf("truncated card summary = %q", prep.Summary())
			}
		})
	}
}

func TestCardTruncationBoundaryStructuredStatus(t *testing.T) {
	short, cut := card(strings.Repeat("字", cardMost))
	if len([]rune(short)) != cardMost || cut {
		t.Fatalf("exact boundary cut=%v len=%d", cut, len([]rune(short)))
	}
	long, cut := card(strings.Repeat("字", cardMost+1))
	if !cut || !strings.HasSuffix(long, "（后面还有 1 字，卡片只显示前 16000 字）") {
		t.Fatalf("over boundary cut=%v summary=%q", cut, long)
	}
}

func TestPersistedUserRuleCannotBypassOutboundReviewState(t *testing.T) {
	cases := []struct {
		name      string
		action    Action
		summary   string
		wantCard  bool
		wantState proto.OutboundReviewState
	}{
		{
			name:      "complete external operation persisted rule falls back to card",
			action:    Action{OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete},
			summary:   "Create monday item in board 7\nTitle: Keep context",
			wantCard:  true,
			wantState: proto.OutboundReviewStateExternalOperationComplete,
		},
		{
			name:      "incomplete external operation persisted rule falls back to card",
			action:    Action{OutboundReviewState: proto.OutboundReviewStateExternalOperationIncomplete},
			summary:   "Create monday item in board 7",
			wantCard:  true,
			wantState: proto.OutboundReviewStateExternalOperationIncomplete,
		},
		{
			name:      "opaque agent proxy persisted rule falls back to card",
			action:    Action{OutboundReviewState: proto.OutboundReviewStateOpaqueAgentProxy},
			summary:   "Dispatch Persona Phone task",
			wantCard:  true,
			wantState: proto.OutboundReviewStateOpaqueAgentProxy,
		},
		{
			name:      "message requiring review persisted rule falls back to card",
			action:    Action{OutboundReviewState: proto.OutboundReviewStateMessage},
			summary:   "Send a message without a preview",
			wantCard:  true,
			wantState: proto.OutboundReviewStateMessage,
		},
		{
			name:      "unknown declaration persisted rule falls back to card",
			action:    Action{OutboundReviewState: "vendor_future_state"},
			summary:   "Vendor write",
			wantCard:  true,
			wantState: proto.OutboundReviewStateUnknown,
		},
		{
			name:      "legacy absent descriptor persisted rule falls back to card",
			action:    Action{},
			summary:   "Legacy connector write",
			wantCard:  true,
			wantState: proto.OutboundReviewStateUnknown,
		},
		{
			name: "complete message preview keeps existing auto-allow behavior",
			action: Action{OutboundReviewState: proto.OutboundReviewStateMessage,
				Preview: &proto.ApprovalMessagePreview{Channel: "mail_send", Operation: "send", Body: "hello"}},
			summary:  "Send hello",
			wantCard: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRegistry(nil)
			c := &contractConnector{action: tc.action, summary: tc.summary}
			if err := r.Add(c); err != nil {
				t.Fatal(err)
			}
			rule, err := AutoAllowRule("monday", "monday_create_item", AutoAllowConversation, "conv-rule", "", "", AutoAllowWhileConversation, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if err := r.SetUserRules([]UserRule{rule}); err != nil {
				t.Fatal(err)
			}
			args := json.RawMessage(`{"board_id":7,"name":"Keep context"}`)
			prep, immediate := r.PrepareCall(ownerInConv("conv-rule"), "monday_create_item", args)
			if tc.wantCard {
				if prep == nil || immediate != nil {
					t.Fatalf("persisted rule bypassed review state gate: prep=%+v immediate=%+v", prep, immediate)
				}
				if prep.OutboundReviewState() != tc.wantState {
					t.Fatalf("card state=%q, want %q", prep.OutboundReviewState(), tc.wantState)
				}
				if c.runs != 0 {
					t.Fatalf("card fallback ran the action %d time(s)", c.runs)
				}
				return
			}
			if prep != nil || immediate == nil || immediate.IsError || c.runs != 1 {
				t.Fatalf("message auto-allow changed: prep=%+v immediate=%+v runs=%d", prep, immediate, c.runs)
			}
		})
	}
}

// TestLegacyDescriptorPersistedRuleFallsBackToCard is the minimized regression example for finding 5114155848:
// a connector that omits outbound_review_state and provides no canonical preview must never let a persisted
// user rule return ThroughRule, and the card it falls back to reports the explicit unknown state.
func TestLegacyDescriptorPersistedRuleFallsBackToCard(t *testing.T) {
	ctx := context.Background()
	for _, action := range []Action{{}, {OutboundReviewState: proto.OutboundReviewStateUnknown}, {OutboundReviewState: "future"}} {
		r := NewRegistry(nil)
		c := &contractConnector{action: action, summary: "Legacy write"}
		if err := r.Add(c); err != nil {
			t.Fatal(err)
		}
		rule, err := AutoAllowRule("monday", "monday_create_item", AutoAllowConversation, "conv-legacy", "", "", AutoAllowWhileConversation, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := r.SetUserRules([]UserRule{rule}); err != nil {
			t.Fatal(err)
		}
		prep, immediate := r.PrepareCall(ownerInConv("conv-legacy"), "monday_create_item", json.RawMessage(`{"board_id":7,"name":"x"}`))
		if prep == nil || immediate != nil || prep.OutboundReviewState() != proto.OutboundReviewStateUnknown || c.runs != 0 {
			t.Fatalf("legacy action %+v: prep=%+v immediate=%+v state=%v runs=%d", action, prep, immediate, prep.OutboundReviewState(), c.runs)
		}
		prep.Discard()
	}
	// A caller-role audit failure must also fall back to a card without consuming a limited rule.
	r := NewRegistry(nil)
	c := &contractConnector{id: "github", name: "github_comment",
		action: Action{OutboundReviewState: proto.OutboundReviewStateMessage,
			Preview: &proto.ApprovalMessagePreview{Channel: "github_comment", Operation: "comment", Body: "hello"}}, summary: "Comment"}
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	rule, err := ChatRuleFor("github", "github_comment", json.RawMessage(`{"ref":"example-org/example-repo#12"}`))
	if err != nil {
		t.Fatal(err)
	}
	rule.At = time.Now()
	rule.Rule.CallerRoles = []string{"main"}
	rule.MaxUses = 1
	rule.ExpiresAt = time.Now().Add(time.Hour)
	if err := r.SetUserRules([]UserRule{rule}); err != nil {
		t.Fatal(err)
	}
	var usedEvents []int
	r.SetUserRuleUsed(func(_ context.Context, id string, used int) {
		if id == rule.ID() {
			usedEvents = append(usedEvents, used)
		}
	})
	args := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"ok"}`)
	r.SetSent(nil, func(context.Context, CallerRoleAudit) bool { return false })
	roleCtx := WithCallContext(WithOwnerCaller(ctx), CallContext{ConversationID: "conv-role", CallerRoles: []string{"main"}})
	prep, immediate := r.PrepareCall(roleCtx, "github_comment", args)
	if prep == nil || immediate != nil || r.UserRuleUsedCount(rule.ID()) != 0 || len(usedEvents) != 0 {
		t.Fatalf("audit fallback consumed rule: prep=%v immediate=%+v used=%d events=%v", prep != nil, immediate, r.UserRuleUsedCount(rule.ID()), usedEvents)
	}
	prep.Discard()
	r.SetSent(nil, func(context.Context, CallerRoleAudit) bool { return true })
	prep, immediate = r.PrepareCall(roleCtx, "github_comment", args)
	if prep != nil || immediate == nil || immediate.IsError || r.UserRuleUsedCount(rule.ID()) != 1 || len(usedEvents) != 1 || usedEvents[0] != 1 {
		t.Fatalf("through rule did not consume exactly once: prep=%v immediate=%+v used=%d events=%v", prep != nil, immediate, r.UserRuleUsedCount(rule.ID()), usedEvents)
	}
}

// TestGitHubReviewWithBodyStaysExternalOperationComplete is the regression for ma-review finding 5115587621:
// a github_review carrying a body declares external_operation_complete with no message preview, so the server
// keeps it outside the message channel, forces a card for persisted user rules, and keeps the review floor.
func TestGitHubReviewWithBodyStaysExternalOperationComplete(t *testing.T) {
	summary := "在 GitHub 上要求修改（request changes）example-org/example-repo#12「Add the example」：\n\n请补测试"
	act := Action{Name: "github_review", OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete}
	if act.Preview != nil {
		t.Fatalf("review action must not carry a message preview: %+v", act.Preview)
	}
	state, requiresReview := ActionOutboundReviewState("github_review", act, summary)
	if state != proto.OutboundReviewStateExternalOperationComplete || !requiresReview {
		t.Fatalf("ActionOutboundReviewState = %q, requiresReview=%v; want external_operation_complete/true", state, requiresReview)
	}

	now := time.Now()
	ordinary, err := AutoAllowRule("github", "github_review", AutoAllowConversation, "conv-review", "", "", AutoAllowWhileConversation, now)
	if err != nil {
		t.Fatal(err)
	}
	limited, err := ChatRuleFor("github", "github_comment", json.RawMessage(`{"ref":"example-org/example-repo#12"}`))
	if err != nil {
		t.Fatal(err)
	}
	limited.At = now
	limited.MaxUses = 1
	limited.ExpiresAt = now.Add(time.Hour)

	for _, tc := range []struct {
		name  string
		rules []UserRule
	}{
		{"ordinary user rule", []UserRule{ordinary}},
		{"ordinary and limited user rules", []UserRule{ordinary, limited}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRegistry(nil)
			c := &contractConnector{id: "github", name: "github_review", action: act, summary: summary}
			if err := r.Add(c); err != nil {
				t.Fatal(err)
			}
			if err := r.SetUserRules(tc.rules); err != nil {
				t.Fatal(err)
			}
			var usedEvents []int
			r.SetUserRuleUsed(func(_ context.Context, id string, used int) {
				if id == limited.ID() {
					usedEvents = append(usedEvents, used)
				}
			})
			args := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"event":"REQUEST_CHANGES","body":"请补测试"}`)
			prep, immediate := r.PrepareCall(ownerInConv("conv-review"), "github_review", args)
			if prep == nil || immediate != nil {
				t.Fatalf("persisted rule bypassed review floor: prep=%+v immediate=%+v", prep, immediate)
			}
			if c.runs != 0 || c.doCalls != 0 {
				t.Fatalf("review ran without a card: runs=%d doCalls=%d", c.runs, c.doCalls)
			}
			if prep.OutboundReviewState() != proto.OutboundReviewStateExternalOperationComplete {
				t.Fatalf("card state = %q, want external_operation_complete", prep.OutboundReviewState())
			}
			if prep.Preview() != nil {
				t.Fatalf("card preview = %+v, want nil", *prep.Preview())
			}
			if r.UserRuleUsedCount(limited.ID()) != 0 || len(usedEvents) != 0 {
				t.Fatalf("card fallback consumed the limited rule: used=%d events=%v", r.UserRuleUsedCount(limited.ID()), usedEvents)
			}
			if r.UserRuleUsedCount(ordinary.ID()) != 0 {
				t.Fatalf("card fallback consumed the ordinary rule: used=%d", r.UserRuleUsedCount(ordinary.ID()))
			}
			prep.Discard()
		})
	}

	ix := proto.Interaction{
		Kind: proto.IxPermission, ToolName: "github_review", Summary: summary,
		OutboundReviewState: state, MessagePreview: act.Preview,
	}
	ix.EnforceMessagePreviewReviewFloor()
	if !ix.RequiresReview {
		t.Fatalf("review interaction requiresReview = false: %+v", ix)
	}
	yes := true
	res := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Allow: &yes}
	if proto.AutonomousAllowed(ix, res, now) {
		t.Fatalf("review interaction allowed autonomous approval: %+v", ix)
	}
}

func TestGuardedAutoConfirmRequiresCompleteReviewState(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	pinAutoConfirmClock(t, now)
	completePreview := &proto.ApprovalMessagePreview{Channel: "message_send", Operation: "send", Body: "full body"}
	cases := []struct {
		name        string
		action      Action
		summary     string
		wantAuto    bool
		wantState   proto.OutboundReviewState
		description string
	}{
		{"complete external operation auto-confirms", Action{OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete}, "Submit small request", true, proto.OutboundReviewStateExternalOperationComplete, "complete external operation"},
		{"incomplete external operation falls back to card", Action{OutboundReviewState: proto.OutboundReviewStateExternalOperationIncomplete}, "Submit small request", false, proto.OutboundReviewStateExternalOperationIncomplete, "incomplete"},
		{"opaque agent proxy falls back to card", Action{OutboundReviewState: proto.OutboundReviewStateOpaqueAgentProxy}, "Run opaque task", false, proto.OutboundReviewStateOpaqueAgentProxy, "opaque"},
		{"unknown declaration falls back to card", Action{OutboundReviewState: "vendor_future_state"}, "Vendor write", false, proto.OutboundReviewStateUnknown, "unknown"},
		{"legacy absent declaration falls back to card", Action{}, "Legacy write", false, proto.OutboundReviewStateUnknown, "legacy"},
		{"message complete preview auto-confirms", Action{Preview: completePreview}, "Send message", true, proto.OutboundReviewStateMessage, "message"},
		{"message truncated preview falls back to card", Action{Preview: &proto.ApprovalMessagePreview{Channel: "message_send", Operation: "send", Body: "cut", Truncated: true}}, "Send message", false, proto.OutboundReviewStateMessage, "truncated preview"},
		{"truncated summary downgrades complete external operation", Action{OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete}, strings.Repeat("字", cardMost+5), false, proto.OutboundReviewStateExternalOperationIncomplete, "truncated summary"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &approvalFake{
				id:       "example",
				actions:  []string{"example_submit"},
				ident:    ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
				hasIdent: true,
				describeHook: func(_ context.Context, name string, _ json.RawMessage, protocol string) (Action, string, *AutoConfirmGrant, error) {
					act := tc.action
					act.Name = name
					var grant *AutoConfirmGrant
					if protocol == ApprovalProtocolGuardedAutoConfirmV1 {
						grant = &AutoConfirmGrant{Token: "tok_auto", ExpiresAt: now.Add(time.Minute)}
					}
					return act, tc.summary, grant, nil
				},
			}
			r := NewRegistry(nil)
			r.SetAutoConfirmPolicies([]AutoConfirmPolicy{{
				Name: "small", Extension: "example-ext", Connector: "example", Actions: []string{"example_submit"}, MaxTTLSeconds: 90,
			}})
			if err := r.Add(c); err != nil {
				t.Fatal(err)
			}
			prep, immediate := r.PrepareCall(WithOwnerCaller(context.Background()), "example_submit", json.RawMessage(`{"amount":1}`))
			if tc.wantAuto {
				if prep != nil || immediate == nil || immediate.IsError || c.doCalls != 1 {
					t.Fatalf("expected auto-confirm: prep=%v imm=%+v do=%d", prep != nil, immediate, c.doCalls)
				}
				return
			}
			if prep == nil || immediate != nil || c.doCalls != 0 {
				t.Fatalf("expected card fallback: prep=%v imm=%+v do=%d", prep != nil, immediate, c.doCalls)
			}
			if prep.OutboundReviewState() != tc.wantState {
				t.Fatalf("card state=%q, want %q", prep.OutboundReviewState(), tc.wantState)
			}
			if c.describeCalls != 1 {
				t.Fatalf("card fallback described %d times, want 1 (reuse DescribeWithApproval result)", c.describeCalls)
			}
			prep.Discard()
		})
	}
}
