package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDescribeActionDeclaresOutboundContracts(t *testing.T) {
	dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
	hub := newFakeDeviceRelayHub(dev)
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": true}), hub); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name      string
		args      map[string]any
		wantState string
	}{
		{"personaphone_run_task", map[string]any{"goal": "Open weather", "request_id": "11111111-2222-4333-8444-555555555555"}, outboundReviewStateOpaqueAgentProxy},
		{"personaphone_answer", map[string]any{"task_id": "hp_test1", "text": "Continue"}, outboundReviewStateOpaqueAgentProxy},
		{"personaphone_steer_task", map[string]any{"task_id": "hp_test1", "text": "Only today"}, outboundReviewStateOpaqueAgentProxy},
		{"personaphone_cancel_task", map[string]any{"task_id": "hp_test1"}, outboundReviewStateExternalOperationComplete},
	}
	for _, tc := range cases {
		res, err := a.connector(context.Background(), "actions.describe", mustJSON(map[string]any{
			"contribution": connectorID,
			"name":         tc.name,
			"args":         tc.args,
		}))
		if err != nil {
			t.Fatalf("actions.describe(%s): %v", tc.name, err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateJSON("ConnectorDescribeResult", raw); err != nil {
			t.Fatalf("actions.describe(%s) failed schema: %v\n%s", tc.name, err, raw)
		}
		var decoded struct {
			Action struct {
				OutboundReviewState string `json:"outbound_review_state"`
			} `json:"action"`
			OutboundReviewState string `json:"outbound_review_state"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Action.OutboundReviewState != tc.wantState || decoded.OutboundReviewState != tc.wantState {
			t.Fatalf("%s state action=%q top=%q, want %q",
				tc.name, decoded.Action.OutboundReviewState, decoded.OutboundReviewState, tc.wantState)
		}
	}
}
