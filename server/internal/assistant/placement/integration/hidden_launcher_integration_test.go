package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// newHiddenDefaultFixture has new Agents run Codex by default, which only healthy-disk has, while low-disk ranks first;
// hidden is what Settings hides from the pickers.
func newHiddenDefaultFixture(t *testing.T, hidden ...string) (*assistant.Service, *intTestHub) {
	t.Helper()
	svc, hub, devs, st := newIntegrationService(t, nil)
	hub.dispatchOn = true
	hub.mu.Lock()
	hub.launchers[preferredExecutionMachine] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}}
	hub.launchers[codexExecutionMachine] = []proto.Launcher{{Name: "codex", Agent: "codex", Source: "path"}}
	hub.launchers[hubExecutionMachine] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}}
	hub.mu.Unlock()
	devs.mu.Lock()
	devs.samples[preferredExecutionMachine] = makeSample(0.2, 64, 16, 0, proto.DiskSpace{Mount: "/", Free: 500 * testGiB, Total: 1000 * testGiB})
	devs.samples[codexExecutionMachine] = makeSample(1.2, 32, 12, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
	devs.mu.Unlock()
	for key, value := range map[string]any{
		models.ModelRecordKey("agent.new"): models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.codex"}},
		models.LaunchersHiddenKey:          hidden,
	} {
		if err := st.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	return svc, hub
}

// requireCodexStart wants the start on the computer that has Codex, and running it: not another launcher in its place.
func requireCodexStart(t *testing.T, hub *intTestHub) {
	t.Helper()
	machine, started := readDispatchStart(t, hub)
	if machine != codexExecutionMachine || started.Exec.Spec.Runtime != "codex" {
		t.Fatalf("started %q on %q, want codex on %q", started.Exec.Spec.Runtime, machine, codexExecutionMachine)
	}
}

// A launcher hidden from the pickers still starts where a configuration names it (#4659), so placement finds the computer
// that has it all the same, and still rules out the others (#41754).
func TestPlacementFindsAHiddenDefaultLauncher(t *testing.T) {
	for name, hidden := range map[string][]string{"shown": nil, "hidden": {"codex"}} {
		t.Run("recommendation, "+name, func(t *testing.T) {
			svc, _ := newHiddenDefaultFixture(t, hidden...)
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(`{"launcher":"codex"}`)))
			var got assistantwire.PlacementRecommendResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("status=%d err=%v body=%s", rec.Code, err, rec.Body)
			}
			if got.AutoMachineID != codexExecutionMachine {
				t.Fatalf("auto = %q, want %q: %+v", got.AutoMachineID, codexExecutionMachine, got.Recommendations)
			}
			dispatchExclusion(t, dispatchRecommendation(t, got.Recommendations, preferredExecutionMachine), "launcher_missing")
		})
		t.Run("automatic dispatch, "+name, func(t *testing.T) {
			svc, hub := newHiddenDefaultFixture(t, hidden...)
			res := dispatchNodeResult(t, svc, hubExecutionMachine, "caller-1", `{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose"}`)
			if res.IsError {
				t.Fatalf("automatic dispatch refused: %+v", res)
			}
			requireCodexStart(t, hub)
		})
		t.Run("planned task, "+name, func(t *testing.T) {
			svc, hub := newHiddenDefaultFixture(t, hidden...)
			res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: hubExecutionMachine, SessionID: "main-sess", Name: "task_plan", Arguments: json.RawMessage(
				`{"tasks":[{"title":"Look","prompt":"Look around","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"Look","user_requested":true,"why":"Test"}]}`)})
			if res.IsError {
				t.Fatalf("task_plan refused: %+v", res)
			}
			requireCodexStart(t, hub)
		})
	}
}
