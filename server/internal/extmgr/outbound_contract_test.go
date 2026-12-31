package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type contractCardConnector struct {
	action  connector.Action
	summary string
}

func (*contractCardConnector) ID() string   { return "contractext" }
func (*contractCardConnector) Name() string { return "ContractExt" }
func (*contractCardConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (*contractCardConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*contractCardConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "contractext_write"}}
}
func (c *contractCardConnector) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	act := c.action
	act.Name = "contractext_write"
	return act, c.summary, nil
}
func (*contractCardConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	return "done", nil
}

func TestConnectorCardResolvesOutboundContract(t *testing.T) {
	cases := []struct {
		name            string
		action          connector.Action
		summary         string
		wantContract    string
		wantComplete    bool
		wantRequiresRev bool
		wantPreview     bool
	}{
		{
			name:            "complete external operation",
			action:          connector.Action{OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: true},
			summary:         "Create monday item in board 7\nTitle: Keep context",
			wantContract:    proto.OutboundContractExternalOperation,
			wantComplete:    true,
			wantRequiresRev: false,
		},
		{
			name:            "incomplete external operation",
			action:          connector.Action{OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: false},
			summary:         "Create monday item in board 7",
			wantContract:    proto.OutboundContractExternalOperation,
			wantComplete:    false,
			wantRequiresRev: true,
		},
		{
			name:            "shrunk summary clears summary_complete",
			action:          connector.Action{OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: true},
			summary:         strings.Repeat("字", 16010),
			wantContract:    proto.OutboundContractExternalOperation,
			wantComplete:    false,
			wantRequiresRev: true,
		},
		{
			name:            "opaque agent proxy stays fail closed",
			action:          connector.Action{OutboundContract: proto.OutboundContractOpaqueAgentProxy, SummaryComplete: true},
			summary:         "Dispatch Persona Phone task",
			wantContract:    proto.OutboundContractOpaqueAgentProxy,
			wantComplete:    false,
			wantRequiresRev: true,
		},
		{
			name:            "unknown contract fails closed",
			action:          connector.Action{OutboundContract: "tool_name_heuristic", SummaryComplete: true},
			summary:         "Vendor write",
			wantContract:    "",
			wantComplete:    false,
			wantRequiresRev: true,
		},
		{
			name: "canonical preview forces message contract",
			action: connector.Action{
				OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: true,
				Preview: &proto.ApprovalMessagePreview{Channel: "mail_send", Operation: "send", Body: "hello"},
			},
			summary:         "Send hello",
			wantContract:    proto.OutboundContractMessage,
			wantComplete:    false,
			wantRequiresRev: false,
			wantPreview:     true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newTestManager(t)
			h.startConnectorGate(ctx)
			c := &contractCardConnector{action: tc.action, summary: tc.summary}
			if err := h.addConnector(c); err != nil {
				t.Fatal(err)
			}
			var got proto.Interaction
			yes := true
			hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
				got = ix
				return proto.Resolution{Allow: &yes}
			}
			ownerCtx := connector.WithOwnerCaller(ctx)
			if res := h.callConnector(ownerCtx, asker{machine: "box", session: "conv-contract"}, "contractext_write", json.RawMessage(`{"text":"x"}`)); res.IsError {
				t.Fatalf("callConnector failed: %+v", res)
			}
			if got.OutboundContract != tc.wantContract || got.SummaryComplete != tc.wantComplete || got.RequiresReview != tc.wantRequiresRev || (got.MessagePreview != nil) != tc.wantPreview {
				t.Fatalf("card contract=%q summary_complete=%v requires_review=%v preview=%v, want %q/%v/%v/%v",
					got.OutboundContract, got.SummaryComplete, got.RequiresReview, got.MessagePreview != nil,
					tc.wantContract, tc.wantComplete, tc.wantRequiresRev, tc.wantPreview)
			}
		})
	}
}
