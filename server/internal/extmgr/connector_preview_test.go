package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type previewConnector struct {
	preview *proto.ApprovalMessagePreview
}

func (*previewConnector) ID() string   { return "prevext" }
func (*previewConnector) Name() string { return "PreviewExt" }
func (*previewConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (*previewConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*previewConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "prevext_send"}}
}
func (c *previewConnector) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name, Preview: c.preview}, "Send preview", nil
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
	if res := h.callConnector(ownerCtx, asker{machine: "box", session: "conv-preview"}, "prevext_send", json.RawMessage(`{"text":"hello"}`)); res.IsError {
		t.Fatalf("callConnector failed: %+v", res)
	}
	if got.MessagePreview == nil || got.MessagePreview.Body != "hello" || got.MessagePreview.TargetName != "Release chat" {
		t.Fatalf("card preview = %+v", got.MessagePreview)
	}
	if got.RequiresReview {
		t.Fatal("full preview without editable text must not require review")
	}

	c.preview = nil
	if res := h.callConnector(ownerCtx, asker{machine: "box", session: "conv-preview"}, "prevext_send", json.RawMessage(`{"text":"hello"}`)); res.IsError {
		t.Fatalf("callConnector without preview failed: %+v", res)
	}
	if !got.RequiresReview {
		t.Fatal("outward card with absent preview and no editable text must require review")
	}
}

// The autonomous gate and the write must agree: a write the gate lets through runs, and one the write would refuse
// goes to the owner's card instead of ending as a card nobody saw.
func TestConnectorAutonomousGateMatchesTheWrite(t *testing.T) {
	full := proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", TargetID: "oc_release", Body: "hello"}
	truncated, everyone := full, full
	truncated.Truncated = true
	everyone.Mentions = []string{"@All"}
	caller := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext(settings.OrchestrationAutonomous, "box", "conv-preview").WithRoles(true, false, false, false))
	for name, tc := range map[string]struct {
		preview *proto.ApprovalMessagePreview
		direct  bool
	}{
		"full preview":      {&full, true},
		"no preview":        {nil, false},
		"truncated preview": {&truncated, false},
		"names everyone":    {&everyone, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h := newTestManager(t)
			h.startConnectorGate(ctx)
			if err := h.addConnector(&previewConnector{preview: tc.preview}); err != nil {
				t.Fatal(err)
			}
			cards := 0
			h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				if autonomy.EvaluatePreparedCard(caller, ix, func() bool { return false }, nil, op).Allowed() {
					text, err := op.Apply(ctx, autonomy.AutonomousCardResolution(proto.IxPermission))
					return approval.Outcome{Text: text}, err
				}
				cards++
				yes := true
				text, err := op.Apply(ctx, proto.Resolution{Allow: &yes})
				return approval.Outcome{Text: text}, err
			}
			res := h.callConnector(connector.WithOwnerCaller(ctx), asker{machine: "box", session: "conv-preview"}, "prevext_send", json.RawMessage(`{"text":"hello"}`))
			if res.IsError {
				t.Fatalf("send did not run: %+v", res)
			}
			if asked := cards == 1; asked == tc.direct {
				t.Fatalf("owner cards = %d, want sent without a card: %v", cards, tc.direct)
			}
		})
	}
}
