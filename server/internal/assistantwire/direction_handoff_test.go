package assistantwire

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDirectionHandoffWireCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want DirectionHandoffRequest
	}{
		{"defaults", `{}`, DirectionHandoffRequest{}},
		{"existing", `{"target_conversation_id":"target","carry":"none","old_conversation":"keep"}`,
			DirectionHandoffRequest{TargetConversationID: "target", Carry: DirectionHandoffCarryNone, OldConversation: DirectionHandoffOldKeep}},
		{"fresh", `{"carry":"summary","old_conversation":"archive","prompt":"Continue the draft","machine_id":"computer","launcher":"terminal","model":"fast","effort":"high","runtime":"local","channel":"example"}`,
			DirectionHandoffRequest{Carry: DirectionHandoffCarrySummary, OldConversation: DirectionHandoffOldArchive,
				Prompt: "Continue the draft", MachineID: "computer", Launcher: "terminal", Model: "fast", Effort: "high", Runtime: "local", Channel: "example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var value DirectionHandoffRequest
			if err := json.Unmarshal([]byte(tc.body), &value); err != nil || !reflect.DeepEqual(value, tc.want) {
				t.Fatalf("request %+v, err %v", value, err)
			}
			encoded, err := json.Marshal(value)
			if err != nil || string(encoded) != tc.body {
				t.Fatalf("round trip %s, err %v", encoded, err)
			}
		})
	}
	// Explicit false flags and zero counts distinguish a committed result from
	// an unrecognizable response in the mobile client.
	answer := DirectionHandoffResponse{OK: true, OldConversationID: "source", NewConversationID: "target", MachineID: "computer"}
	encoded, err := json.Marshal(answer)
	const expected = `{"ok":true,"old_conversation_id":"source","new_conversation_id":"target","machine_id":"computer","carried":false,"archived":false,"transferred_todos":0}`
	if err != nil || string(encoded) != expected {
		t.Fatalf("receipt %s, err %v", encoded, err)
	}
}
