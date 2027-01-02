package outwardwrite

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestApprovalDecisionClass(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  proto.DecisionClass
	}{
		// Explicit local maintenance must stay untagged so it routes to the supervisor.
		{"example_rebuild", `{"force":true}`, ""},
		// Outward connector writes act as the owner (category 3).
		{"mail_send", `{"to":"user@example.com"}`, proto.DecisionOutward},
		{"github_comment", `{"body":"LGTM"}`, proto.DecisionOutward},
		{"lark_reply", `{"text":"ok"}`, proto.DecisionOutward},
		// Destructive/mutating connector writes are irreversible (category 5).
		{"mail_move", `{"folder":"Archive"}`, proto.DecisionIrreversible},
		{"mail_delete", `{"id":"m1"}`, proto.DecisionIrreversible},
		{"calendar_remove_event", `{"id":"e1"}`, proto.DecisionIrreversible},
		// Spending connector writes are money (category 4).
		{"store_purchase", `{"sku":"pro"}`, proto.DecisionMoney},
		// Other external connector writes still act under the owner's account (category 3).
		{"github_create_issue", `{"title":"bug"}`, proto.DecisionOutward},
	}
	for _, tc := range cases {
		got := ApprovalDecisionClass(tc.name, tc.want == "")
		if got != tc.want {
			t.Errorf("ApprovalDecisionClass(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestArgsPrivacyText(t *testing.T) {
	got := ArgsPrivacyText(json.RawMessage(`{"subject":"Example subject","text":"Plain text","html":"<i>Formatted text</i>","account_id":"account"}`))
	if got != strings.Join([]string{"Example subject", "Plain text", "<i>Formatted text</i>"}, "\n") {
		t.Fatalf("screened the wrong mail fields: %q", got)
	}
	if got := ArgsPrivacyText(json.RawMessage(`not-json`)); got != "" {
		t.Fatalf("invalid args text = %q", got)
	}
}

type contractTestConnector struct {
	action  connector.Action
	summary string
	err     error
}

func (*contractTestConnector) ID() string   { return "contractext" }
func (*contractTestConnector) Name() string { return "ContractExt" }
func (*contractTestConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (*contractTestConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*contractTestConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "contractext_write"}}
}
func (c *contractTestConnector) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	if c.err != nil {
		return connector.Action{}, "", c.err
	}
	return c.action, c.summary, nil
}
func (*contractTestConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	return "done", nil
}

type noActionsConnector struct{ contractTestConnector }

func (*noActionsConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus}}
}

func TestAutoAllowContractAllowsCardStates(t *testing.T) {
	complete := &proto.ApprovalMessagePreview{Channel: "message_send", Operation: "send", Body: "full body"}
	cases := []struct {
		name string
		ix   proto.Interaction
		want bool
	}{
		{"complete message card", proto.Interaction{OutboundReviewState: proto.OutboundReviewStateMessage, MessagePreview: complete}, true},
		{"review-required message card", proto.Interaction{OutboundReviewState: proto.OutboundReviewStateMessage, RequiresReview: true}, false},
		{"complete external operation", proto.Interaction{OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete}, false},
		{"incomplete external operation", proto.Interaction{OutboundReviewState: proto.OutboundReviewStateExternalOperationIncomplete}, false},
		{"opaque agent proxy", proto.Interaction{OutboundReviewState: proto.OutboundReviewStateOpaqueAgentProxy}, false},
		{"unknown state", proto.Interaction{OutboundReviewState: proto.OutboundReviewStateUnknown}, false},
		{"absent legacy declaration", proto.Interaction{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AutoAllowContractAllows(context.Background(), nil, "contractext_write", json.RawMessage(`{}`), tc.ix); got != tc.want {
				t.Fatalf("AutoAllowContractAllows = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAutoAllowContractAllowsDescribedActions(t *testing.T) {
	complete := &proto.ApprovalMessagePreview{Channel: "message_send", Operation: "send", Body: "full body"}
	cases := []struct {
		name string
		conn connector.Connector
		want bool
	}{
		{"complete preview message", &contractTestConnector{action: connector.Action{Preview: complete}, summary: "Send"}, true},
		{"truncated preview message", &contractTestConnector{action: connector.Action{Preview: &proto.ApprovalMessagePreview{Body: "cut", Truncated: true}}, summary: "Send"}, false},
		{"empty preview message", &contractTestConnector{action: connector.Action{Preview: &proto.ApprovalMessagePreview{Body: "   "}}, summary: "Send"}, false},
		{"missing preview legacy descriptor", &contractTestConnector{action: connector.Action{}, summary: "Legacy write"}, false},
		{"unknown declaration", &contractTestConnector{action: connector.Action{OutboundReviewState: "vendor_future"}, summary: "Vendor write"}, false},
		{"complete external operation still fails closed", &contractTestConnector{action: connector.Action{OutboundReviewState: proto.OutboundReviewStateExternalOperationComplete}, summary: "Create item"}, false},
		{"opaque proxy", &contractTestConnector{action: connector.Action{OutboundReviewState: proto.OutboundReviewStateOpaqueAgentProxy}, summary: "Dispatch"}, false},
		{"describe error", &contractTestConnector{err: errors.New("boom")}, false},
		{"missing connector", nil, false},
		{"connector without actions capability", &noActionsConnector{contractTestConnector: contractTestConnector{action: connector.Action{Preview: complete}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner := func(string) connector.Connector { return tc.conn }
			if got := AutoAllowContractAllows(context.Background(), owner, "contractext_write", json.RawMessage(`{}`)); got != tc.want {
				t.Fatalf("AutoAllowContractAllows = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDurableReplayInteractionReviewFloor(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	yes := true
	res := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	args := json.RawMessage(`{"task_id":"task-1"}`)
	complete := &proto.ApprovalMessagePreview{Channel: "message_send", Operation: "send", Body: "full outgoing body"}
	cases := []struct {
		name       string
		tool       string
		class      proto.DecisionClass
		preview    *proto.ApprovalMessagePreview
		state      proto.OutboundReviewState
		summary    string
		wantState  proto.OutboundReviewState
		wantReview bool
		wantAuto   bool
		wantKeep   bool
	}{
		{"legacy missing state without preview", "personaphone_cancel_task", proto.DecisionIrreversible, nil, "", "Cancel task task-1", proto.OutboundReviewStateUnknown, true, false, true},
		{"non-outward message declaration without preview", "personaphone_cancel_task", proto.DecisionIrreversible, nil, proto.OutboundReviewStateMessage, "Cancel task task-1", proto.OutboundReviewStateMessage, true, false, true},
		{"legacy missing state with complete preview", "sample_post", proto.DecisionOutward, complete, "", "Post sample update", proto.OutboundReviewStateMessage, false, true, true},
		{"complete external operation without preview", "personaphone_cancel_task", proto.DecisionOutward, nil, proto.OutboundReviewStateExternalOperationComplete, "Cancel task task-1", proto.OutboundReviewStateExternalOperationComplete, true, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := DurableReplayInteraction(tc.tool, args, tc.class, false, tc.preview, tc.state, tc.summary)
			if ix.Kind != proto.IxPermission || ix.ToolName != tc.tool || ix.DecisionClass != tc.class || ix.OutwardWrite != (tc.class == proto.DecisionOutward) {
				t.Fatalf("interaction = %+v", ix)
			}
			if ix.OutboundReviewState != tc.wantState || ix.RequiresReview != tc.wantReview || proto.AutonomousAllowed(ix, res, now) != tc.wantAuto {
				t.Fatalf("state=%q review=%v auto=%v, want %q/%v/%v", ix.OutboundReviewState, ix.RequiresReview, proto.AutonomousAllowed(ix, res, now), tc.wantState, tc.wantReview, tc.wantAuto)
			}
			if tc.wantKeep && ix.Summary != tc.summary {
				t.Fatalf("summary = %q, want %q", ix.Summary, tc.summary)
			}
		})
	}
}

type internalConnector struct {
	*contractTestConnector
	manifest connector.Manifest
}

func (c *internalConnector) Manifest() connector.Manifest { return c.manifest }
func (c *internalConnector) ExtensionIdentity() (connector.ExtensionIdentity, bool) {
	return connector.ExtensionIdentity{Extension: "example"}, true
}

func TestClassifyUsesThePreparedContract(t *testing.T) {
	for _, mode := range []string{"internal", "external", "unknown", "outbound", "owner", "irreversible"} {
		t.Run(mode, func(t *testing.T) {
			const name = "contractext_write"
			pol := connector.WritePolicy{Action: name, Reversible: mode != "irreversible", InternalOnly: mode != "external"}
			c := &internalConnector{contractTestConnector: &contractTestConnector{}, manifest: connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}, WritePolicies: []connector.WritePolicy{pol}}}
			if mode == "unknown" {
				c.manifest.WritePolicies = nil
			}
			if mode == "outbound" {
				c.action.Preview = &proto.ApprovalMessagePreview{Body: "hello"}
			}
			reg := connector.NewRegistry(nil)
			if err := reg.Add(c); err != nil {
				t.Fatal(err)
			}
			prep, res := reg.PrepareCall(t.Context(), name, json.RawMessage(`{"item":"sample"}`))
			if prep == nil {
				t.Fatalf("not prepared: %+v", res)
			}
			defer prep.Discard()
			ix := proto.Interaction{Kind: proto.IxPermission, ToolName: name, ToolInput: prep.Input(), MessagePreview: prep.Preview(), OutboundReviewState: prep.OutboundReviewState(), ExpiresAt: time.Now().Add(time.Hour)}
			dc := Classify(&ix, prep, mode == "owner")
			if mode != "internal" {
				if dc != proto.DecisionOutward || ix.InternalReversible || !ix.OutwardWrite {
					t.Fatalf("lost owner review: %+v", ix)
				}
				return
			}
			if dc != "" || ix.OutwardWrite || !proto.InternalMaintenanceApproval(ix) {
				t.Fatalf("not internal: %+v", ix)
			}
			yes := true
			answer := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}
			if !Authorized(ix, answer, false, time.Now()) {
				t.Fatal("fresh supervisor answer refused")
			}
			if Authorized(ix, answer, true, time.Now()) || Authorized(ix, answer, false, ix.ExpiresAt) {
				t.Fatal("owner or expiry bypass")
			}
			answer.Reason = "autonomous"
			if Authorized(ix, answer, false, time.Now()) {
				t.Fatal("autonomous grant")
			}
		})
	}
}
