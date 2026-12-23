package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
)

func TestObservedDecisionReplaysExactChoiceWithoutResend(t *testing.T) {
	for _, tc := range []struct{ label, display, other string }{
		{"Wait", "Wait", "Ship"},
		{"Ship", "", "Wait"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			hub := &roleTestHub{}
			svc, mem, st := newReviewService(t, hub)
			id := createReviewTodo(t, svc, "Answer a decision")
			if res := reviewTodo(t, svc, id, map[string]any{"verdict": "accepted", "user_check": true, "note": "Verify build"}); res.IsError {
				t.Fatal(toolResultText(res))
			}
			res := reviewTodo(t, svc, id, map[string]any{
				"verdict": "needs_user", "why_owner": "priority", "prior_decision": "none", "new_context": "Tests passed",
				"reason": "Ship now?", "recommend": "Ship", "cost_of_waiting": "Delay release",
				"options": []map[string]any{{"label": "Ship", "leads_to": "Release now"}, {"label": "Wait", "leads_to": "Delay release"}},
			})
			if res.IsError {
				t.Fatal(toolResultText(res))
			}
			round := readAcceptanceAsk(t, mem, id).UTC().Format(time.RFC3339Nano)
			before := len(hub.sent())
			said := "Please choose " + tc.label
			raw, _ := json.Marshal(map[string]any{"todo_id": id, "option": tc.label, "said": said, "told_agent": true})
			res = svc.Tool(t.Context(), assistant.ToolCall{Name: "task_decided", MachineID: "server", SessionID: "conv1", Arguments: raw})
			if res.IsError {
				t.Fatal(toolResultText(res))
			}
			var asks map[string]map[string]json.RawMessage
			if ok, err := mem.Setting(t.Context(), "assistant.acceptance", &asks); !ok || err != nil {
				t.Fatalf("read ask: ok=%t err=%v", ok, err)
			}
			var receipt struct {
				Choice, Answer, Delivery string
				RelayText                string `json:"relay_text"`
			}
			var chosen string
			if raw := asks[id]["chosen"]; raw != nil {
				if err := json.Unmarshal(raw, &chosen); err != nil {
					t.Fatal(err)
				}
			}
			if err := json.Unmarshal(asks[id]["answer_receipt"], &receipt); err != nil {
				t.Fatal(err)
			}
			if chosen != tc.display || receipt.Choice != tc.label || receipt.Answer != tc.label || receipt.RelayText != said || receipt.Delivery != "sent" {
				t.Fatalf("chosen=%q receipt=%+v", chosen, receipt)
			}
			for _, version := range []string{"current", "legacy"} {
				if version == "legacy" {
					asks[id]["answer_receipt"], _ = json.Marshal(map[string]string{"choice": tc.display, "delivery": "sent"})
					if err := mem.PutSetting(t.Context(), "assistant.acceptance", asks); err != nil {
						t.Fatal(err)
					}
				}
				restarted := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
				for _, alias := range []string{"todos", "tasks"} {
					for _, option := range []string{tc.label, "", tc.other} {
						body := map[string]string{"asked_at": round}
						if option != "" {
							body["option"] = option
						}
						raw, _ := json.Marshal(body)
						rec := pipelineRequest(restarted, alias+"/"+id+"/accept", "full", "en", string(raw))
						want := http.StatusOK
						if option == tc.other || option == "" && tc.label != "Ship" {
							want = http.StatusConflict
						}
						if rec.Code != want || len(hub.sent()) != before {
							t.Fatalf("%s %s replay %q: status=%d want=%d body=%s sends=%+v", version, alias, option, rec.Code, want, rec.Body, hub.sent())
						}
					}
				}
			}
		})
	}
}
