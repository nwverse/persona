package scan

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// DecorateTurns is the node bridge to the shared transcript decorator; the wiring keeps its output.
func TestBotmuxBridgeDecorateAndChanged(t *testing.T) {
	items := []proto.Item{{Seq: 1, Kind: proto.KindText, Botmux: &proto.Botmux{Text: "old"}}}
	turns := []transcript.BotmuxTurn{{Seq: 1, Replies: []transcript.BotmuxTurnReply{{Text: "new"}}}}
	out := DecorateTurns(items, turns, "tid")
	if len(out) != 1 {
		t.Fatalf("decorate returned %d items", len(out))
	}

	before := []proto.Item{{Seq: 1, Botmux: &proto.Botmux{Text: "a"}}}
	after := []proto.Item{{Seq: 1, Botmux: &proto.Botmux{Text: "b"}}}
	if changed := ChangedItems(before, after); len(changed) != 1 {
		t.Fatalf("changed = %d, want 1", len(changed))
	}
	if changed := ChangedItems(before, before); changed != nil {
		t.Fatalf("unchanged must be nil, got %v", changed)
	}
}
