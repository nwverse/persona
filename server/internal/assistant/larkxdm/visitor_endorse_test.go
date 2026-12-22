package larkxdm

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestEndorseNodeCall(t *testing.T) {
	svc := &Service{}
	isVisitor := func(id string) bool { return id == "vis-1" || id == "vis-agent" }

	t.Run("strips caller visitor on owner sends and starts", func(t *testing.T) {
		p := map[string]any{"session_id": "owner-1", "visitor": true, "text": "hello"}
		got := svc.EndorseNodeCall(assistantwire.DeviceSessionSend, p, "", isVisitor).(map[string]any)
		if _, has := got["visitor"]; has {
			t.Fatalf("owner send kept spoofed visitor: %+v", got)
		}
	})

	t.Run("vouches visitor on new start kept by KeepStart", func(t *testing.T) {
		type typedStart struct {
			SessionID string `json:"session_id"`
			Launcher  string `json:"launcher"`
		}
		got := svc.EndorseNodeCall("session.start", typedStart{SessionID: "new-1", Launcher: "claude"}, "root-1", isVisitor)
		m, ok := got.(map[string]any)
		if !ok || m["visitor"] != true || m["session_id"] != "new-1" {
			t.Fatalf("kept start = %#v, want visitor=true map", got)
		}
	})

	t.Run("vouches visitor on existing sends, resumes, compactions, and a2a wakes", func(t *testing.T) {
		cases := []struct {
			method string
			params map[string]any
		}{
			{assistantwire.DeviceSessionSend, map[string]any{"session_id": "vis-1", "text": "hi"}},
			{assistantwire.DeviceSessionSendOnce, map[string]any{"session_id": "vis-1", "text": "hi"}},
			{assistantwire.DeviceAssistantSend, map[string]any{"session_id": "vis-1", "text": "hi"}},
			{assistantwire.DeviceAssistantCompact, map[string]any{"session_id": "vis-1"}},
			{"session.start", map[string]any{"resume_session_id": "vis-agent"}},
			{"session.a2a.send", map[string]any{"session_id": "vis-agent", "text": "ping"}},
			{"session.a2a.wake", map[string]any{"session_id": "vis-agent"}},
		}
		for _, tc := range cases {
			got := svc.EndorseNodeCall(tc.method, tc.params, "", isVisitor).(map[string]any)
			if got["visitor"] != true {
				t.Errorf("%s(%+v) missing visitor=true: %+v", tc.method, tc.params, got)
			}
		}
	})

	t.Run("leaves narrow guest starts untouched", func(t *testing.T) {
		p := map[string]any{"new_session_id": "vis-1", "guest": map[string]any{"tools": []string{ReplyTool}, "kind": GuestKind}}
		got := svc.EndorseNodeCall(assistantwire.DeviceAssistantSend, p, "root-1", isVisitor).(map[string]any)
		if _, has := got["visitor"]; has {
			t.Fatalf("narrow guest start unexpectedly got visitor mark: %+v", got)
		}
	})
}
