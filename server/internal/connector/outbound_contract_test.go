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
	action  Action
	summary string
	runs    int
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
func (c *contractConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	c.runs++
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

func TestPersistedUserRuleCannotBypassOutboundContract(t *testing.T) {
	cases := []struct {
		name         string
		action       Action
		summary      string
		wantCard     bool
		wantContract string
		wantComplete bool
	}{
		{
			name:         "complete external operation persisted rule falls back to card",
			action:       Action{OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: true},
			summary:      "Create monday item in board 7\nTitle: Keep context",
			wantCard:     true,
			wantContract: proto.OutboundContractExternalOperation,
			wantComplete: true,
		},
		{
			name:         "incomplete external operation persisted rule falls back to card",
			action:       Action{OutboundContract: proto.OutboundContractExternalOperation, SummaryComplete: false},
			summary:      "Create monday item in board 7",
			wantCard:     true,
			wantContract: proto.OutboundContractExternalOperation,
			wantComplete: false,
		},
		{
			name:         "opaque agent proxy persisted rule falls back to card",
			action:       Action{OutboundContract: proto.OutboundContractOpaqueAgentProxy, SummaryComplete: true},
			summary:      "Dispatch Persona Phone task",
			wantCard:     true,
			wantContract: proto.OutboundContractOpaqueAgentProxy,
			wantComplete: false,
		},
		{
			name:         "message requiring review persisted rule falls back to card",
			action:       Action{OutboundContract: proto.OutboundContractMessage, SummaryComplete: true},
			summary:      "Send a message without a preview",
			wantCard:     true,
			wantContract: proto.OutboundContractMessage,
			wantComplete: false,
		},
		{
			name: "complete message preview keeps existing auto-allow behavior",
			action: Action{OutboundContract: proto.OutboundContractMessage,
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
					t.Fatalf("persisted rule bypassed contract gate: prep=%+v immediate=%+v", prep, immediate)
				}
				if prep.OutboundContract() != tc.wantContract || prep.SummaryComplete() != tc.wantComplete {
					t.Fatalf("card contract=%q complete=%v, want %q/%v", prep.OutboundContract(), prep.SummaryComplete(), tc.wantContract, tc.wantComplete)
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
