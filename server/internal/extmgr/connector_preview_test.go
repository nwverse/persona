package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type previewConnector struct {
	preview *proto.ApprovalMessagePreview
	state   proto.OutboundReviewState
}

func (*previewConnector) ID() string   { return "prevext" }
func (*previewConnector) Name() string { return "PreviewExt" }
func (*previewConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (*previewConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*previewConnector) Actions() []proto.Tool { return []proto.Tool{{Name: "prevext_send"}} }
func (c *previewConnector) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name, Preview: c.preview, OutboundReviewState: c.state}, "Send preview", nil
}
func (*previewConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	return "sent", nil
}

func TestConnectorCardCarriesMessagePreviewAndReviewFloor(t *testing.T) {
	ctx := context.Background()
	h := newTestManager(t)
	h.startConnectorGate(ctx)
	c := &previewConnector{preview: &proto.ApprovalMessagePreview{
		Channel: "larkx_send", Operation: "send", TargetName: "Release chat", TargetID: "oc_release",
		Body: "hello", OriginalRunes: 5,
	}}
	mustAddConnector(t, h, c)
	var got proto.Interaction
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		got = ix
		return proto.Resolution{Allow: &testAllowTrue}
	}
	if res := h.callConnector(connector.WithOwnerCaller(ctx), asker{machine: "box", session: "conv-preview"}, "prevext_send", json.RawMessage(`{"text":"hello"}`)); res.IsError {
		t.Fatalf("callConnector failed: %+v", res)
	}
	if got.MessagePreview == nil || got.MessagePreview.Body != "hello" || got.MessagePreview.TargetName != "Release chat" {
		t.Fatalf("card preview = %+v", got.MessagePreview)
	}
	if got.RequiresReview || got.OutboundReviewState != proto.OutboundReviewStateMessage || len(got.AutoAllowOptions) == 0 {
		t.Fatalf("full preview card state=%q review=%v auto_allow=%d", got.OutboundReviewState, got.RequiresReview, len(got.AutoAllowOptions))
	}
	for _, tc := range []struct {
		preview     *proto.ApprovalMessagePreview
		state, want proto.OutboundReviewState
	}{
		{nil, proto.OutboundReviewStateExternalOperationComplete, proto.OutboundReviewStateExternalOperationComplete}, {nil, proto.OutboundReviewStateExternalOperationIncomplete, proto.OutboundReviewStateExternalOperationIncomplete}, {nil, proto.OutboundReviewStateOpaqueAgentProxy, proto.OutboundReviewStateOpaqueAgentProxy},
		{nil, "", proto.OutboundReviewStateUnknown}, {&proto.ApprovalMessagePreview{Channel: "larkx_send", Body: "cut", Truncated: true}, "", proto.OutboundReviewStateMessage},
	} {
		c.preview, c.state = tc.preview, tc.state
		if res := h.callConnector(connector.WithOwnerCaller(ctx), asker{machine: "box", session: "conv-preview"}, "prevext_send", json.RawMessage(`{"text":"hello"}`)); res.IsError {
			t.Fatalf("callConnector failed: %+v", res)
		}
		if got.OutboundReviewState != tc.want || !got.RequiresReview || len(got.AutoAllowOptions) != 0 {
			t.Fatalf("card state=%q requires_review=%v auto_allow=%d, want %q review=true auto_allow=0", got.OutboundReviewState, got.RequiresReview, len(got.AutoAllowOptions), tc.want)
		}
	}
}
