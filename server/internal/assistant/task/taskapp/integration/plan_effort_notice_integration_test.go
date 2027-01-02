package integration_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Claude takes an effort, but the chosen model may not take the level the caller names: the plan is saved without it
// and its reply says so. A level the model takes is kept and not reported.
func TestTaskPlanReportsEffortOnlyTheModelRefuses(t *testing.T) {
	for effort, dropped := range map[string]bool{"max": true, "low": false} {
		t.Run(effort, func(t *testing.T) {
			hub := &runtimeOpusPermHub{
				permTestHub:  newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude", Source: "builtin"}),
				claudeModels: []proto.AgentModel{{ID: "opus", Resolved: "claude-opus-5-5", Efforts: []string{"low", "medium"}}},
			}
			svc, _ := setupPermService(t, hub)
			permHTTP(t, svc, http.MethodGet, "/api/v1/machines/box/launchers/claude/models", nil, "", http.StatusOK) // the hub knows the model's levels
			out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
				"title": "Fix the parser", "role": "worker", "prompt": "Fix it.", "machine": "box", "cwd": "/home/me/proj", "workspace": "none",
				"launcher": "claude", "model": "opus", "effort": effort, "done_when": []string{"tests pass"}, "expect_minutes": 30,
			}}})
			if err != nil {
				t.Fatalf("task_plan: %v", err)
			}
			if got := strings.Count(out, `does not accept effort "`+effort+`"`); got != map[bool]int{true: 1}[dropped] {
				t.Fatalf("drop notices = %d, dropped = %v:\n%s", got, dropped, out)
			}
		})
	}
}
