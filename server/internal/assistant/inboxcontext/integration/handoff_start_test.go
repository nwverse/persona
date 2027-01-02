package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// A hand-off to a new conversation starts on what the user picked for it (#40534), read back from the stored turn.
func TestQueuedHandoffStartSelection(t *testing.T) {
	const id, path = "55555555-5555-4555-8555-555555555555", "/api/v1/inbox/gh:o%2Fr%2342/handoff/queue"
	for _, tc := range []struct {
		name, pick string
		want       map[string]any // the node's start; nil: nothing starts
		kept       string         // the conversation's model_pick: launcher/model/effort
	}{
		{"untouched", ``, map[string]any{"launcher": "claude"}, ""},
		{"launcher and model", `,"launcher":"cx","model":"test-codex","effort":"high","service_tier":"priority"`,
			map[string]any{"launcher": "cx", "model": "test-codex", "effort": "high", "service_tier": "priority"}, "cx/test-codex/high"},
		{"preset", `,"tier":"review"`,
			map[string]any{"launcher": "cx", "model": "preset-codex", "effort": "xhigh", "service_tier": "priority"}, "cx/preset-codex/xhigh"},
		{"preset as the picker sends it", `,"tier":"review","launcher":"cx","model":"preset-codex","effort":"low"`,
			map[string]any{"launcher": "cx", "model": "preset-codex", "effort": "low"}, "cx/preset-codex/low"},
		{"computer", `,"machine_id":"srv","launcher":"cx"`, map[string]any{"launcher": "cx"}, "cx//"},
		{"launcher that is not there", `,"launcher":"gone"`, nil, ""},
		{"preset that is not there", `,"tier":"unknown"`, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, hub := newHandoffImageHarness(t, true)
			hub.launchers["srv"] = append(hub.launchers["srv"], proto.Launcher{Name: "cx", Agent: "codex", Source: "zshrc", Assistant: true})
			for key, value := range map[string]any{
				models.ModelProfilesKey: models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{{ID: "work", Name: "Work",
					Tiers: map[string]models.ModelTier{"review": {Launcher: "cx", Model: "preset-codex", Effort: "xhigh", Speed: "fast"}}}}},
				models.ModelProfileStateKey: models.ModelProfileState{Active: "work"},
			} {
				if err := st.PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			if r := postJSON(svc, path, `{"text":"Check the dates","client_id":"`+id+`"`+tc.pick+`}`); r.Code != http.StatusAccepted {
				t.Fatalf("admit: %d %s", r.Code, r.Body)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				svc.Run(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				<-done
			})
			state, raw := settledTurn(t, st, id)
			var result struct {
				Session *proto.Session `json:"session"`
				Error   map[string]any `json:"error"`
			}
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatalf("result %s: %v", raw, err)
			}
			starts := hub.startCalls()
			if tc.want == nil {
				if why, _ := result.Error["error"].(string); state != "failed" || len(starts) != 0 || why == "" {
					t.Fatalf("refusal: %s, %d starts, %s", state, len(starts), raw)
				}
				return
			}
			if state != "done" || result.Session == nil || len(starts) != 1 {
				t.Fatalf("start: %s, %d starts, %s", state, len(starts), raw)
			}
			for key, want := range tc.want {
				if starts[0].Params[key] != want {
					t.Errorf("started with %s=%v, want %v", key, starts[0].Params[key], want)
				}
			}
			kept := ""
			if p := result.Session.ModelPick; p != nil {
				kept = p.Launcher + "/" + p.Model + "/" + p.Effort
			}
			if kept != tc.kept {
				t.Errorf("kept pick %q, want %q", kept, tc.kept)
			}
		})
	}
}

func TestQueuedHandoffSelectionNeedsNewConversation(t *testing.T) {
	svc, st, _ := newHandoffImageHarness(t, true)
	for name, extra := range map[string]string{
		"main chat":        `"main":true,"model":"opus"`,
		"existing chat":    `"session":{"machine_id":"srv","session_id":"conv-1"},"launcher":"claude"`,
		"unknown computer": `"machine_id":"gone"`,
		"unknown effort":   `"launcher":"claude","effort":"huge"`,
	} {
		const id = "66666666-6666-4666-8666-666666666666"
		if r := postJSON(svc, "/api/v1/inbox/gh:o%2Fr%2342/handoff/queue", `{"text":"Look","client_id":"`+id+`",`+extra+`}`); r.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
		if row, _ := st.AssistantTurn(t.Context(), id); row != nil {
			t.Errorf("%s: a refused hand-off was queued", name)
		}
	}
}

// settledTurn waits for the queued turn to end, either way.
func settledTurn(t *testing.T, st *handoffImageStore, id string) (string, json.RawMessage) {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if row, _ := st.AssistantTurn(t.Context(), id); row != nil && (row.State == "done" || row.State == "failed" || row.State == "unknown") {
			return row.State, row.Result
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("the hand-off did not settle")
		}
	}
}
