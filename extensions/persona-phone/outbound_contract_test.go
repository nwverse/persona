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
		name         string
		args         map[string]any
		wantContract string
		wantComplete bool
	}{
		{"personaphone_run_task", map[string]any{"goal": "Open weather", "request_id": "11111111-2222-4333-8444-555555555555"}, outboundContractOpaqueAgentProxy, false},
		{"personaphone_answer", map[string]any{"task_id": "hp_test1", "text": "Continue"}, outboundContractOpaqueAgentProxy, false},
		{"personaphone_steer_task", map[string]any{"task_id": "hp_test1", "text": "Only today"}, outboundContractOpaqueAgentProxy, false},
		{"personaphone_cancel_task", map[string]any{"task_id": "hp_test1"}, outboundContractExternalOperation, true},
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
				OutboundContract string `json:"outbound_contract"`
				SummaryComplete  bool   `json:"summary_complete"`
			} `json:"action"`
			OutboundContract string `json:"outbound_contract"`
			SummaryComplete  bool   `json:"summary_complete"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Action.OutboundContract != tc.wantContract || decoded.Action.SummaryComplete != tc.wantComplete ||
			decoded.OutboundContract != tc.wantContract || decoded.SummaryComplete != tc.wantComplete {
			t.Fatalf("%s contract action=%q/%v top=%q/%v, want %q/%v",
				tc.name, decoded.Action.OutboundContract, decoded.Action.SummaryComplete,
				decoded.OutboundContract, decoded.SummaryComplete, tc.wantContract, tc.wantComplete)
		}
	}
}
