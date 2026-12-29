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
