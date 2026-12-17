//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The fields the node keys a conversation's process by (node processKey: every encoded modelExecution field but the
// model and effort) as they reach it with a send. A supervision digest or relay into a lead or the background
// supervisor and the owner's own message carry the same values, or every turn between the two restarts the
// conversation on the same model (each restart a cold start that writes the whole prompt cache again). The role
// policy (supervision_instructions) is left out: its text follows the supervision policy's own rules for each send.
var processKeyParams = []string{"model", "effort", "model_fingerprint", "proc_fingerprint", "model_source", "is_main",
	"is_leader", "main_compact_window", "follows_setting", "cache_keepalive", "claude_interactive", "origin",
	"style_instructions", "task_execution", "external"}

func TestRelayCarriesTheProcessFieldsOfTheOwnersMessage(t *testing.T) {
	s, f := pickFixture(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg", "server"
	})
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "claude"},
		proto.Session{SessionID: "lead", Assistant: true, Launcher: "claude"},
		proto.Session{SessionID: "bg", Assistant: true, Launcher: "claude"})
	f.mu.Lock()
	f.known["lead"], f.known["bg"] = true, true
	f.mu.Unlock()
	for _, id := range []string{"lead", "bg"} {
		if r := putPick(t, s, id, `{"launcher":"claude","model":"opus","effort":"high"}`); r.Code != http.StatusOK {
			t.Fatalf("PUT %s pick: %d %s", id, r.Code, r.Body.String())
		}
	}
	decoded := func(t *testing.T, sent map[string]any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(sent) // as the node decodes it
		if err != nil {
			t.Fatal(err)
		}
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, id := range []string{"lead", "bg"} {
		t.Run(id, func(t *testing.T) {
			// The hub sends the owner's message with what SendParams answers (bus.go), not through Service.call.
			owner, err := send(t, s, id, map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			typed := decoded(t, owner)
			if typed["follows_setting"] != true {
				t.Fatalf("the owner's message to %s does not follow the setting: %v", id, typed)
			}
			if err := s.deliverRelay(ctx, "server", id, relayMsg{Tool: superviseTool, Text: "a digest"}); err != nil {
				t.Fatal(err)
			}
			relayed := decoded(t, f.lastSend(t))
			for _, k := range processKeyParams {
				a, _ := json.Marshal(typed[k])
				b, _ := json.Marshal(relayed[k])
				if string(a) != string(b) {
					t.Errorf("%s: the owner's message carries %s=%s, a relay %s", id, k, a, b)
				}
			}
		})
	}
}
