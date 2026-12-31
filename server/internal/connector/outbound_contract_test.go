package connector

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type contractConnector struct {
	action  Action
	summary string
}

func (*contractConnector) ID() string   { return "monday" }
func (*contractConnector) Name() string { return "Monday" }
func (*contractConnector) Manifest() Manifest {
	return Manifest{Capabilities: []Capability{CapStatus, CapActions}}
}
func (*contractConnector) Status(context.Context) Status { return Status{State: StateOK} }
func (*contractConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "monday_create_item"}}
}
func (c *contractConnector) Describe(context.Context, string, json.RawMessage) (Action, string, error) {
	return c.action, c.summary, nil
}
func (*contractConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	return "done", nil
}

func TestPreparedActionCarriesResolvedOutboundContract(t *testing.T) {
	cases := []struct {
		name         string
		action       Action
		summary      string
		wantContract string
		wantComplete bool
		wantCut      bool
	}{
		{
			name:         "complete external operation",
			action:       Action{Name: "monday_create_item", OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: true},
			summary:      "Create monday item in board 7\nTitle: Keep context",
			wantContract: proto.OutboundContractExternalOperation,
			wantComplete: true,
		},
		{
			name:         "incomplete external operation",
			action:       Action{Name: "monday_create_item", OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: false},
			summary:      "Create monday item in board 7",
			wantContract: proto.OutboundContractExternalOperation,
			wantComplete: false,
		},
		{
			name:         "card cap clears summary complete",
			action:       Action{Name: "monday_create_item", OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: true},
			summary:      strings.Repeat("字", cardMost+10),
			wantContract: proto.OutboundContractExternalOperation,
			wantComplete: false,
			wantCut:      true,
		},
		{
			name:         "opaque proxy forces summary complete false",
			action:       Action{Name: "monday_create_item", OutboundContract: proto.OutboundContractOpaqueAgentProxy, SummaryComplete: true},
			summary:      "Dispatch task",
			wantContract: proto.OutboundContractOpaqueAgentProxy,
			wantComplete: false,
		},
		{
			name:         "preview overrides contract to message",
			action:       Action{Name: "monday_create_item", OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: true, Preview: &proto.ApprovalMessagePreview{Body: "hello"}},
			summary:      "Send hello",
			wantContract: proto.OutboundContractMessage,
			wantComplete: false,
		},
		{
			name:         "unknown contract is cleared",
			action:       Action{Name: "monday_create_item", OutboundContract: "tool_name_guess", SummaryComplete: true},
			summary:      "Create item",
			wantContract: "",
			wantComplete: false,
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
			if prep.OutboundContract() != tc.wantContract ||
				prep.SummaryComplete() != tc.wantComplete || prep.CardTruncated() != tc.wantCut {
				t.Fatalf("contract=%q summary_complete=%v card_truncated=%v, want %q/%v/%v",
					prep.OutboundContract(), prep.SummaryComplete(), prep.CardTruncated(),
					tc.wantContract, tc.wantComplete, tc.wantCut)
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
