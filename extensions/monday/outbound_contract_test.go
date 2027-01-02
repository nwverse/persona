package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDescribeActionDeclaresExternalOperationContract(t *testing.T) {
	cases := []struct {
		name        string
		args        string
		token       string
		wantSummary string
		wantState   string
	}{
		{
			name:        "create item complete",
			args:        `{"board_id":7,"name":"Keep context"}`,
			token:       "tok123456789",
			wantSummary: "Create monday item in board 7\nTitle: Keep context",
			wantState:   outboundReviewStateExternalOperationComplete,
		},
		{
			name:        "update status complete",
			args:        `{"board_id":7,"item_id":42,"column_id":"status","label":"Done"}`,
			token:       "tok123456789",
			wantSummary: "Update monday item 42 on board 7\nColumn status → Done",
			wantState:   outboundReviewStateExternalOperationComplete,
		},
		{
			name:        "create item hides token in name",
			args:        `{"board_id":7,"name":"Keep tok123456789 context"}`,
			token:       "tok123456789",
			wantSummary: "Create monday item in board 7\nTitle: Keep [REDACTED] context",
			wantState:   outboundReviewStateExternalOperationIncomplete,
		},
		{
			name:        "update status hides token in label",
			args:        `{"board_id":7,"item_id":42,"column_id":"status","label":"Done tok123456789"}`,
			token:       "tok123456789",
			wantSummary: "Update monday item 42 on board 7\nColumn status → Done [REDACTED]",
			wantState:   outboundReviewStateExternalOperationIncomplete,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := "monday_create_item"
			if strings.Contains(tc.args, "item_id") {
				name = "monday_update_status"
			}
			res, err := describeActionWithToken(name, json.RawMessage(tc.args), tc.token)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.ValidateJSON("ConnectorDescribeResult", raw); err != nil {
				t.Fatalf("describe result failed ConnectorDescribeResult schema: %v\n%s", err, raw)
			}
			action, ok := res["action"].(map[string]any)
			if !ok {
				t.Fatalf("action = %#v", res["action"])
			}
			for _, holder := range []map[string]any{res, action} {
				if holder["outbound_review_state"] != tc.wantState {
					t.Fatalf("outbound_review_state=%v, want %s", holder["outbound_review_state"], tc.wantState)
				}
			}
			if got := res["summary"]; got != tc.wantSummary {
				t.Fatalf("summary = %q, want %q", got, tc.wantSummary)
			}
			if tc.token != "" && strings.Contains(res["summary"].(string), tc.token) {
				t.Fatalf("summary leaked token: %q", res["summary"])
			}
		})
	}
}
