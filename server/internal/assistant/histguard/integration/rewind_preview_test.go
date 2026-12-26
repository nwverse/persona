package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The preview says that messages are told again also in a conversation that was never switched or cleared, which has no logical one. In an
// Agent's session nothing is, so it does not say so there.
func TestThePreviewOfAPlainConversationSaysWhatIsToldAgain(t *testing.T) {
	h := newHistoryTestHarness(t, func(_, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method == assistantwire.DeviceSessionRewindPreview {
			return json.RawMessage(`{"target_item_id":"sup#0","turns":2,"supervision":1,"relayed":1}`), nil
		}
		return json.RawMessage(`{}`), nil
	})
	h.devs.setSessions("server", []proto.Session{
		{MachineID: "server", SessionID: "plain", Cwd: "/home/u/.persona/assistant", Agent: "claude", Assistant: true}, {MachineID: "server", SessionID: "agent", Cwd: "/home/u/repo", Agent: "claude"}})
	for session, want := range map[string]string{
		"plain": `{"supervision":1,"relayed":1,"target_item_id":"sup#0","told_again":true,"turns":2}`,
		"agent": `{"supervision":1,"relayed":1,"target_item_id":"sup#0","turns":2}`,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		var got, wanted assistantwire.RewindPreview
		err := h.peer.Call(ctx, devicewire.MethodCall, devicewire.NodeCall{MachineID: "server", Method: assistantwire.DeviceSessionRewindPreview,
			Params: json.RawMessage(`{"session_id":"` + session + `","target_item_id":"sup#0"}`)}, &got)
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", session, err)
		}
		if err := json.Unmarshal([]byte(want), &wanted); err != nil {
			t.Fatal(err)
		}
		if got != wanted {
			t.Errorf("%s: %+v, want %+v", session, got, wanted)
		}
	}
}
