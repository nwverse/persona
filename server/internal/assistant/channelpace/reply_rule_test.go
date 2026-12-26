package channelpace_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/actionbatchhost"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// channel.ReplyRefused says no to exactly the cards whose plain yes the core's own checks turn down when it comes from
// a channel: with no device vouched for (a nil HandoffApprover) and not as the app's owner answer.
func TestReplyRuleIsTheCores(t *testing.T) {
	raw, err := os.ReadFile("../../channel/testdata/reply_rule.json")
	var cases map[string]proto.Interaction
	if err != nil || json.Unmarshal(raw, &cases) != nil || len(cases) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	ctx, allow := context.Background(), true
	yes := proto.Resolution{Allow: &allow}
	var device *assistantwire.HandoffApprover
	for name, ix := range cases {
		refused := ix.TerminalOnly && !cardanswer.HandsBack(ix, yes) ||
			cardanswer.ValidateSenderSelection(ix, yes) != nil ||
			outboundvoice.ValidateVoiceGateResolution(ix, yes, "") != nil ||
			!actionbatchhost.Permitted(ctx, ix, yes) ||
			ix.ToolName == proto.SecretHandoffTool && !device.AllowsHandoff() ||
			proto.SecretRunEnvInteraction(ix) && !device.AllowsSecretRunEnv() ||
			ix.ToolName == "collab_send" && !devicewire.IsOwnerAnswer(ctx)
		if refused != channel.ReplyRefused(ix) || refused != strings.HasPrefix(name, "refused: ") {
			t.Errorf("%s: the core refuses %v, ReplyRefused %v", name, refused, channel.ReplyRefused(ix))
		}
	}
}
