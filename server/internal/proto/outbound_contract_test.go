package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNormalizeOutboundContractPriority(t *testing.T) {
	cases := []struct {
		name            string
		ix              Interaction
		wantContract    string
		wantComplete    bool
		wantRequiresRev bool
	}{
		{
			name: "gated command wins over external declaration",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, GatedCommand: &GatedCommandSummary{},
				OutboundContract: OutboundContractExternalOperation, SummaryComplete: true, Summary: "Create item"},
			wantContract:    OutboundContractMessage,
			wantRequiresRev: true,
		},
		{
			name: "outward channel alone wins over external declaration",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "larkx_send",
				OutboundContract: OutboundContractExternalOperation, SummaryComplete: true, Summary: "Send message"},
			wantContract:    OutboundContractMessage,
			wantRequiresRev: true,
		},
		{
			name: "canonical preview wins over opaque declaration",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "larkx_send",
				OutboundContract: OutboundContractOpaqueAgentProxy, SummaryComplete: true, Summary: "Run",
				MessagePreview: &ApprovalMessagePreview{Channel: "larkx_send", Body: "full body"}},
			wantContract: OutboundContractMessage,
		},
		{
			name: "complete external operation",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
				OutboundContract: OutboundContractExternalOperation, SummaryComplete: true, Summary: "Create item in board 7"},
			wantContract: OutboundContractExternalOperation,
			wantComplete: true,
		},
		{
			name: "blank summary clears summary_complete",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
				OutboundContract: OutboundContractExternalOperation, SummaryComplete: true, Summary: "   "},
			wantContract:    OutboundContractExternalOperation,
			wantRequiresRev: true,
		},
		{
			name: "incomplete external operation fails closed",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
				OutboundContract: OutboundContractExternalOperation, SummaryComplete: false, Summary: "Create item in board 7"},
			wantContract:    OutboundContractExternalOperation,
			wantRequiresRev: true,
		},
		{
			name: "opaque proxy forces summary_complete false",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "personaphone_run_task",
				OutboundContract: OutboundContractOpaqueAgentProxy, SummaryComplete: true, Summary: "Dispatch task"},
			wantContract:    OutboundContractOpaqueAgentProxy,
			wantRequiresRev: true,
		},
		{
			name: "unknown declaration fails closed",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_action",
				OutboundContract: "vendor_heuristic", SummaryComplete: true, Summary: "Vendor action"},
			wantRequiresRev: true,
		},
		{
			name: "explicit message declaration without preview",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_send",
				OutboundContract: OutboundContractMessage, SummaryComplete: true, Summary: "Send"},
			wantContract:    OutboundContractMessage,
			wantRequiresRev: true,
		},
		{
			name: "absent contract stays unknown",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_action",
				Summary: "Vendor action"},
			wantRequiresRev: true,
		},
		{
			name: "full message preview stays out of review",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_send",
				OutboundContract: OutboundContractMessage, MessagePreview: &ApprovalMessagePreview{Body: "full body"}},
			wantContract: OutboundContractMessage,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := tc.ix
			ix.EnforceMessagePreviewReviewFloor()
			ix.EnforceMessagePreviewReviewFloor()
			if ix.OutboundContract != tc.wantContract || ix.SummaryComplete != tc.wantComplete || ix.RequiresReview != tc.wantRequiresRev {
				t.Fatalf("resolved contract=%q summary_complete=%v requires_review=%v, want %q/%v/%v",
					ix.OutboundContract, ix.SummaryComplete, ix.RequiresReview, tc.wantContract, tc.wantComplete, tc.wantRequiresRev)
			}
		})
	}
}

func TestOutboundContractWireRoundTripAndOmitEmpty(t *testing.T) {
	ix := Interaction{
		ID: "ix_contract", Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
		OutboundContract: OutboundContractExternalOperation, SummaryComplete: true,
		Summary: "Create monday item in board 7\nTitle: Keep context",
	}
	raw, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"outbound_contract":"external_operation"`, `"summary_complete":true`} {
		if !strings.Contains(text, want) {
			t.Fatalf("contract JSON missing %s: %s", want, text)
		}
	}
	var got Interaction
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.OutboundContract != OutboundContractExternalOperation || !got.SummaryComplete {
		t.Fatalf("round trip contract = %q/%v", got.OutboundContract, got.SummaryComplete)
	}

	legacyRaw, err := json.Marshal(Interaction{ID: "ix_legacy", Kind: IxPermission})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacyRaw), "outbound_contract") || strings.Contains(string(legacyRaw), "summary_complete") {
		t.Fatalf("zero interaction must omit additive contract fields: %s", legacyRaw)
	}
	var legacy Interaction
	if err := json.Unmarshal([]byte(`{"id":"ix_old","kind":"permission","requires_review":true}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.OutboundContract != "" || legacy.SummaryComplete || !legacy.RequiresReview {
		t.Fatalf("legacy decode = %+v", legacy)
	}
}

func TestAutonomousApprovalRejectsExternalOperationAndOpaqueProxy(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	yes := true
	res := Resolution{Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous"}
	for _, contract := range []string{OutboundContractExternalOperation, OutboundContractOpaqueAgentProxy} {
		for _, preview := range []*ApprovalMessagePreview{
			nil,
			{Channel: "mail_send", Operation: "send", Body: "full body"},
		} {
			ix := Interaction{
				Kind:             IxPermission,
				OutwardWrite:     true,
				ToolName:         "monday_create_item",
				Summary:          "Create monday item in board 7",
				OutboundContract: contract,
				SummaryComplete:  contract == OutboundContractExternalOperation,
				MessagePreview:   preview,
				ExpiresAt:        now.Add(time.Minute),
			}
			if AutonomousApprovalEligible(ix) {
				t.Fatalf("contract %q preview=%v must never be autonomously eligible", contract, preview != nil)
			}
			if AutonomousAllowed(ix, res, now) {
				t.Fatalf("contract %q preview=%v must never be autonomously allowed", contract, preview != nil)
			}
		}
	}
	// A plain non-outward permission stays eligible as before.
	plain := Interaction{Kind: IxPermission, ToolName: "read_tool", ExpiresAt: now.Add(time.Minute)}
	if !AutonomousApprovalEligible(plain) || !AutonomousAllowed(plain, res, now) {
		t.Fatal("plain permission card regressed")
	}
}
