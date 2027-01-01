package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNormalizeOutboundReviewStatePriority(t *testing.T) {
	cases := []struct {
		name            string
		ix              Interaction
		wantState       OutboundReviewState
		wantRequiresRev bool
	}{
		{
			name: "gated command wins over external declaration",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, GatedCommand: &GatedCommandSummary{},
				OutboundReviewState: OutboundReviewStateExternalOperationComplete, Summary: "Create item"},
			wantState:       OutboundReviewStateMessage,
			wantRequiresRev: true,
		},
		{
			name: "outward channel alone wins over external declaration",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "larkx_send",
				OutboundReviewState: OutboundReviewStateExternalOperationComplete, Summary: "Send message"},
			wantState:       OutboundReviewStateMessage,
			wantRequiresRev: true,
		},
		{
			name: "canonical preview wins over opaque declaration",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "larkx_send",
				OutboundReviewState: OutboundReviewStateOpaqueAgentProxy, Summary: "Run",
				MessagePreview: &ApprovalMessagePreview{Channel: "larkx_send", Body: "full body"}},
			wantState: OutboundReviewStateMessage,
		},
		{
			name: "complete external operation still requires review",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
				OutboundReviewState: OutboundReviewStateExternalOperationComplete, Summary: "Create item in board 7"},
			wantState:       OutboundReviewStateExternalOperationComplete,
			wantRequiresRev: true,
		},
		{
			name: "blank summary downgrades complete external operation",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
				OutboundReviewState: OutboundReviewStateExternalOperationComplete, Summary: "   "},
			wantState:       OutboundReviewStateExternalOperationIncomplete,
			wantRequiresRev: true,
		},
		{
			name: "incomplete external operation fails closed",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
				OutboundReviewState: OutboundReviewStateExternalOperationIncomplete, Summary: "Create item in board 7"},
			wantState:       OutboundReviewStateExternalOperationIncomplete,
			wantRequiresRev: true,
		},
		{
			name: "opaque proxy stays fail closed",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "personaphone_run_task",
				OutboundReviewState: OutboundReviewStateOpaqueAgentProxy, Summary: "Dispatch task"},
			wantState:       OutboundReviewStateOpaqueAgentProxy,
			wantRequiresRev: true,
		},
		{
			name: "unrecognized declaration becomes unknown",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_action",
				OutboundReviewState: "vendor_heuristic", Summary: "Vendor action"},
			wantState:       OutboundReviewStateUnknown,
			wantRequiresRev: true,
		},
		{
			name: "explicit unknown declaration fails closed",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_action",
				OutboundReviewState: OutboundReviewStateUnknown, Summary: "Vendor action"},
			wantState:       OutboundReviewStateUnknown,
			wantRequiresRev: true,
		},
		{
			name: "explicit message declaration without preview",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_send",
				OutboundReviewState: OutboundReviewStateMessage, Summary: "Send"},
			wantState:       OutboundReviewStateMessage,
			wantRequiresRev: true,
		},
		{
			name: "absent declaration on outward card keeps baseline review floor",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_action",
				Summary: "Vendor action"},
			wantState:       "",
			wantRequiresRev: true,
		},
		{
			name: "absent declaration with editable text stays out of review",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_action",
				Summary: "Vendor action", EditableText: "full draft"},
			wantState: "",
		},
		{
			name: "full message preview stays out of review",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_send",
				OutboundReviewState: OutboundReviewStateMessage, MessagePreview: &ApprovalMessagePreview{Body: "full body"}},
			wantState: OutboundReviewStateMessage,
		},
		{
			name: "truncated message preview requires review",
			ix: Interaction{Kind: IxPermission, OutwardWrite: true, ToolName: "vendor_send",
				OutboundReviewState: OutboundReviewStateMessage, MessagePreview: &ApprovalMessagePreview{Body: "cut", Truncated: true}},
			wantState:       OutboundReviewStateMessage,
			wantRequiresRev: true,
		},
		{
			name: "plain non-outward permission card keeps empty state",
			ix:   Interaction{Kind: IxPermission, ToolName: "read_tool"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := tc.ix
			ix.EnforceMessagePreviewReviewFloor()
			ix.EnforceMessagePreviewReviewFloor()
			if ix.OutboundReviewState != tc.wantState || ix.RequiresReview != tc.wantRequiresRev {
				t.Fatalf("resolved state=%q requires_review=%v, want %q/%v",
					ix.OutboundReviewState, ix.RequiresReview, tc.wantState, tc.wantRequiresRev)
			}
		})
	}
}

func TestOutboundReviewStateClosedDecoding(t *testing.T) {
	for _, known := range OutboundReviewStates {
		if !known.Valid() {
			t.Fatalf("%q must be valid", known)
		}
		var got OutboundReviewState
		raw, err := json.Marshal(known)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &got); err != nil || got != known {
			t.Fatalf("round trip %q -> %q (%v)", known, got, err)
		}
	}
	for _, raw := range []string{`"future_state"`, `"Message"`, `"message "`, `"vendor_heuristic"`} {
		var got OutboundReviewState
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		if got != OutboundReviewStateUnknown {
			t.Fatalf("unrecognized %s decoded to %q, want unknown", raw, got)
		}
	}
	var null OutboundReviewState
	if err := json.Unmarshal([]byte("null"), &null); err != nil || null != OutboundReviewStateUnknown {
		t.Fatalf("null decoded to %q (%v), want unknown", null, err)
	}
	var empty OutboundReviewState
	if err := json.Unmarshal([]byte(`""`), &empty); err != nil || empty != "" {
		t.Fatalf("empty decoded to %q (%v), want empty", empty, err)
	}
	var bad OutboundReviewState
	if err := json.Unmarshal([]byte(`123`), &bad); err == nil {
		t.Fatalf("non-string decoded to %q, want error", bad)
	}
	encoded, err := json.Marshal(OutboundReviewState("future_state"))
	if err != nil || string(encoded) != `"unknown"` {
		t.Fatalf("marshal unrecognized = %s (%v), want \"unknown\"", encoded, err)
	}
	if got := ParseOutboundReviewState("future_state"); got != OutboundReviewStateUnknown {
		t.Fatalf("ParseOutboundReviewState = %q", got)
	}
	if got := ParseOutboundReviewState(""); got != "" {
		t.Fatalf("ParseOutboundReviewState(empty) = %q", got)
	}
	if got := ParseOutboundReviewState("external_operation_complete"); got != OutboundReviewStateExternalOperationComplete {
		t.Fatalf("ParseOutboundReviewState(known) = %q", got)
	}
}

func TestOutboundReviewStateWireRoundTripAndOmitEmpty(t *testing.T) {
	ix := Interaction{
		ID: "ix_state", Kind: IxPermission, OutwardWrite: true, ToolName: "monday_create_item",
		OutboundReviewState: OutboundReviewStateExternalOperationComplete,
		Summary:             "Create monday item in board 7\nTitle: Keep context",
	}
	raw, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"outbound_review_state":"external_operation_complete"`) {
		t.Fatalf("state JSON missing: %s", text)
	}
	var got Interaction
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.OutboundReviewState != OutboundReviewStateExternalOperationComplete {
		t.Fatalf("round trip state = %q", got.OutboundReviewState)
	}

	legacyRaw, err := json.Marshal(Interaction{ID: "ix_legacy", Kind: IxPermission})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacyRaw), "outbound_review_state") {
		t.Fatalf("zero interaction must omit additive state field: %s", legacyRaw)
	}
	var legacy Interaction
	if err := json.Unmarshal([]byte(`{"id":"ix_old","kind":"permission","requires_review":true}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.OutboundReviewState != "" || !legacy.RequiresReview {
		t.Fatalf("legacy decode = %+v", legacy)
	}
	var future Interaction
	if err := json.Unmarshal([]byte(`{"id":"ix_future","kind":"permission","outbound_review_state":"future_state"}`), &future); err != nil {
		t.Fatal(err)
	}
	if future.OutboundReviewState != OutboundReviewStateUnknown {
		t.Fatalf("future wire state decoded to %q, want unknown", future.OutboundReviewState)
	}
}

func TestAutonomousApprovalRejectsNonMessageReviewStates(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	yes := true
	res := Resolution{Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous"}
	for _, state := range []OutboundReviewState{
		OutboundReviewStateExternalOperationComplete, OutboundReviewStateExternalOperationIncomplete,
		OutboundReviewStateOpaqueAgentProxy, OutboundReviewStateUnknown,
	} {
		for _, preview := range []*ApprovalMessagePreview{
			nil,
			{Channel: "mail_send", Operation: "send", Body: "full body"},
		} {
			ix := Interaction{
				Kind:                IxPermission,
				OutwardWrite:        true,
				ToolName:            "monday_create_item",
				Summary:             "Create monday item in board 7",
				OutboundReviewState: state,
				MessagePreview:      preview,
				ExpiresAt:           now.Add(time.Minute),
			}
			if AutonomousApprovalEligible(ix) {
				t.Fatalf("state %q preview=%v must never be autonomously eligible", state, preview != nil)
			}
			if AutonomousAllowed(ix, res, now) {
				t.Fatalf("state %q preview=%v must never be autonomously allowed", state, preview != nil)
			}
		}
	}
	// A plain non-outward permission stays eligible as before.
	plain := Interaction{Kind: IxPermission, ToolName: "read_tool", ExpiresAt: now.Add(time.Minute)}
	if !AutonomousApprovalEligible(plain) || !AutonomousAllowed(plain, res, now) {
		t.Fatal("plain permission card regressed")
	}
}

// A safe local gated command is not an outward write: it keeps its empty review state and stays out of the
// message-preview review floor, so quick allow and autonomous approval keep working.
func TestAutonomousApprovalLocalNonOutwardGatedCommand(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	yes := true
	res := Resolution{Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous"}
	for _, editable := range []string{"", "draft"} {
		ix := Interaction{
			Kind: IxPermission, ToolName: "lark-cli", OutwardWrite: false,
			GatedCommand: &GatedCommandSummary{Risk: GatedCommandWrite, LocalFiles: true},
			Summary:      "Download a Lark file", EditableText: editable,
			ExpiresAt: now.Add(time.Minute),
		}
		ix.EnforceMessagePreviewReviewFloor()
		if ix.OutboundReviewState != "" || ix.RequiresReview {
			t.Fatalf("editable=%q: state=%q requires_review=%v, want empty/false", editable, ix.OutboundReviewState, ix.RequiresReview)
		}
		if !AutonomousApprovalEligible(ix) || !AutonomousAllowed(ix, res, now) {
			t.Fatalf("editable=%q: local non-outward gated command lost autonomous approval", editable)
		}
	}
}

// An outward gated command stays a message card under review even with editable text or a non-message declaration.
func TestAutonomousApprovalOutwardGatedCommandRequiresReview(t *testing.T) {
	cases := []struct {
		name string
		ix   Interaction
	}{
		{"editable text", Interaction{
			Kind: IxPermission, ToolName: "lark-cli", OutwardWrite: true,
			GatedCommand: &GatedCommandSummary{}, Summary: "Send a message", EditableText: "draft",
		}},
		{"external declaration without preview", Interaction{
			Kind: IxPermission, ToolName: "lark-cli", OutwardWrite: true,
			GatedCommand: &GatedCommandSummary{}, Summary: "Send a message",
			OutboundReviewState: OutboundReviewStateExternalOperationComplete, MessagePreview: nil,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := tc.ix
			ix.EnforceMessagePreviewReviewFloor()
			if ix.OutboundReviewState != OutboundReviewStateMessage || !ix.RequiresReview {
				t.Fatalf("state=%q requires_review=%v, want message/true", ix.OutboundReviewState, ix.RequiresReview)
			}
			if AutonomousApprovalEligible(ix) {
				t.Fatal("outward gated command must not be autonomously eligible")
			}
		})
	}
}

// A non-outward card that nonetheless declares the message review state must not receive autonomous approval
// when its canonical preview is missing, blank or truncated.
func TestAutonomousApprovalRejectsNonOutwardMessageWithoutUsablePreview(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	yes := true
	res := Resolution{Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous"}
	for _, preview := range []*ApprovalMessagePreview{
		nil,
		{Channel: "larkcli", Operation: "send", Body: "   "},
		{Channel: "larkcli", Operation: "send", Body: "cut", Truncated: true},
	} {
		ix := Interaction{
			Kind: IxPermission, ToolName: "lark-cli", OutwardWrite: false,
			OutboundReviewState: OutboundReviewStateMessage, MessagePreview: preview,
			Summary: "Send a message", ExpiresAt: now.Add(time.Minute),
		}
		if AutonomousApprovalEligible(ix) || AutonomousAllowed(ix, res, now) {
			t.Fatalf("preview=%+v: non-outward message declaration must not be autonomously eligible", preview)
		}
	}
}
