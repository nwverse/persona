package computerport

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCuaTypedWireResultsJSONEquivalence(t *testing.T) {
	cases := []struct {
		name string
		val  any
		want string
	}{
		{name: "clipboard set", val: proto.ComputerClipboardSet(), want: `{"ok":true}`},
		{name: "clipboard read non-empty", val: proto.ComputerClipboardText("hello"), want: `{"text":"hello"}`},
		{name: "clipboard read empty", val: proto.ComputerClipboardText(""), want: `{"text":""}`},
		{name: "cursor restarted true", val: proto.ComputerCursorResult{Restarted: true}, want: `{"restarted":true}`},
		{name: "cursor restarted false", val: proto.ComputerCursorResult{Restarted: false}, want: `{"restarted":false}`},
		{name: "nolock held true", val: proto.ComputerNoLockResult{Held: true}, want: `{"held":true}`},
		{name: "nolock held false", val: proto.ComputerNoLockResult{Held: false}, want: `{"held":false}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.val)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if string(raw) != tc.want {
				t.Fatalf("wire JSON = %s, want %s", raw, tc.want)
			}
		})
	}
}
