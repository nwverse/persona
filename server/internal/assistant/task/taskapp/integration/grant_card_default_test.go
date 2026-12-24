package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/proto"
)

// A read-only task's card that recommends letting the work run commands waits for the owner's press: it is raised with
// no deadline and no default, also when the assistant asks for one, because a default grants nothing. The same card
// recommending to stop keeps the ordinary 24-hour default.
func TestGrantCardWaitsForTheOwnersPress(t *testing.T) {
	for _, tc := range []struct {
		name, recommend string
		args            map[string]any
		deadline        time.Duration
	}{
		{name: "nothing said", recommend: "Allow"},
		{name: "a default asked for", recommend: "Allow", args: map[string]any{"deadline": "2h", "reversible": true}},
		{name: "a recommendation that grants nothing", recommend: "Stop", deadline: 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newPermTestHub()
			svc, _ := setupPermService(t, hub)
			hub.setSessions("box", proto.Session{SessionID: "ro000001", MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app",
				PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
			if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "ro000001", "text": "Count the nodes",
				"task": map[string]any{"title": "Count the nodes", "readonly": true, "done_when": []string{"numbers posted"}}}); err != nil {
				t.Fatal(err)
			}
			var list struct {
				Todos []struct {
					ID  string `json:"id"`
					Ask *struct {
						Deadline time.Time `json:"deadline"`
						Default  string    `json:"default"`
					} `json:"ask"`
				} `json:"todos"`
			}
			todos := func() {
				t.Helper()
				if err := json.Unmarshal(permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK), &list); err != nil || len(list.Todos) != 1 {
					t.Fatalf("todos: %v %+v", err, list)
				}
			}
			todos()
			args := map[string]any{"todo_id": list.Todos[0].ID, "verdict": "needs_user", "why_owner": "only_owner_knows", "prior_decision": "none", "new_context": "the session is read-only",
				"headline": "Let it run commands", "recommend": tc.recommend, "cost_of_waiting": "Blocked",
				"options": []map[string]any{{"label": "Allow", "leads_to": "Run commands", "grants_execute": true}, {"label": "Stop", "leads_to": "Close it"}}}
			for k, v := range tc.args {
				args[k] = v
			}
			raw, _ := json.Marshal(args)
			if res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_review", Arguments: raw}); res.IsError {
				t.Fatalf("task_review: %+v", res)
			}
			todos()
			ask, want := list.Todos[0].Ask, askround.DefaultNever
			if tc.deadline > 0 {
				want = askround.DefaultTaken
			}
			if ask == nil || ask.Default != want || ask.Deadline.IsZero() != (tc.deadline == 0) ||
				tc.deadline > 0 && (time.Until(ask.Deadline) > tc.deadline || time.Until(ask.Deadline) < tc.deadline-time.Minute) {
				t.Fatalf("ask = %+v, want default %q and a deadline in %v", ask, want, tc.deadline)
			}
		})
	}
}
