package outwardpreview

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type stateInvoker struct{ payload string }

func (s stateInvoker) Invoke(_ context.Context, _ string, _ any, out any) error {
	return json.Unmarshal([]byte(s.payload), out)
}

func TestDescribeApprovalReadsOutboundReviewState(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    proto.OutboundReviewState
	}{
		{
			name:    "action state wins over top-level",
			payload: `{"action":{"outbound_review_state":"external_operation_complete"},"summary":"Create item","outbound_review_state":"opaque_agent_proxy"}`,
			want:    proto.OutboundReviewStateExternalOperationComplete,
		},
		{
			name:    "top-level state mirrors onto action",
			payload: `{"action":{},"summary":"Run task","outbound_review_state":"opaque_agent_proxy"}`,
			want:    proto.OutboundReviewStateOpaqueAgentProxy,
		},
		{
			name:    "unrecognized state decodes as unknown",
			payload: `{"action":{"outbound_review_state":"vendor_future"},"summary":"Vendor write"}`,
			want:    proto.OutboundReviewStateUnknown,
		},
		{
			name:    "null state decodes as unknown",
			payload: `{"action":{},"summary":"Legacy","outbound_review_state":null}`,
			want:    proto.OutboundReviewStateUnknown,
		},
		{
			name:    "absent declaration stays empty",
			payload: `{"action":{},"summary":"Legacy"}`,
			want:    "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			act := connector.Action{Name: "contractext_write"}
			got, summary, err := DescribeApproval(context.Background(), stateInvoker{payload: tc.payload}, act, "contractext", "contractext_write", json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			if got.OutboundReviewState != tc.want {
				t.Fatalf("state = %q, want %q (summary %q)", got.OutboundReviewState, tc.want, summary)
			}
		})
	}
	_, _, err := DescribeApproval(context.Background(), stateInvoker{payload: `{"outbound_review_state":42}`}, connector.Action{}, "contractext", "contractext_write", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("non-string outbound_review_state must fail decoding")
	}
}
