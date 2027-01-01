package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	_ "github.com/nwverse/persona/server/internal/modules/all" // link the task workspace, whose OKR tools ask who leads
	"github.com/nwverse/persona/server/internal/proto"
)

// A handoff gives the next lead the direction's history, so a conversation in a space cannot take one from outside it.
// Pinning refuses such a conversation already.
func TestDirectionHandoffRefusesAnotherSpace(t *testing.T) {
	store := newMemTodoStore()
	seedProfileRaw(t, store, "main-0001", []string{"dir-a"})
	garden := idleAssistant("conv-garden")
	garden.Cwd = "/home/u/.persona/tracks/garden"
	svc, hn := newHandoffService(t, store, idleAssistant("main-0001"), idleAssistant("dir-a"), garden)
	hn.handoffSummary = "what dir-a knows"
	rec := postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "conv-garden"}, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "another space") {
		t.Errorf("the refusal does not say why: %s", rec.Body)
	}
	if got := readLeaderIDs(t, store); !slices.Equal(got, []string{"dir-a"}) {
		t.Errorf("leaders after the refusal: %v", got)
	}
	params, err := svc.SendParams(t.Context(), assistant.SendParams{MachineID: "mac", SessionID: "conv-garden", Params: map[string]any{"text": "hi"}})
	if err != nil || params["text"] != "hi" {
		t.Errorf("the refused target was told %q (%v)", params["text"], err)
	}
}

// lead-x handed its direction to lead-y. Who may write its OKR is who sits in its seat, not who is spelled like its id.
func TestOKRIsWrittenByWhoLeads(t *testing.T) {
	store, observer, _ := postgres(t)
	for key, value := range map[string]any{
		settings.ProfileKey: map[string]any{"machine_id": "mac", "main": "main-0001", "leaders": []string{"lead-x"}, "tasks_kernel": true},
		"assistant.modules": map[string]any{"enabled": []string{"task-workspace"}},
	} {
		g.Put(t, store, key, value)
	}
	hn := &handoffNode{Node: g.Inventory("mac")}
	hn.Rows = []proto.Session{idleAssistant("main-0001"), idleAssistant("lead-x"), idleAssistant("lead-y")}
	open := func() *assistant.Service {
		return assistant.New(assistant.Options{Store: func() assistant.Store { return store }, Hub: hn, Devices: &handoffDevices{node: hn}})
	}
	svc := open()
	if !slices.Contains(svc.Routes(), "GET /api/v1/modules/task-workspace/okr/overview") {
		t.Skip("task-workspace is not in this build")
	}
	if _, err := observer.Exec(t.Context(), `WITH ended AS (
			UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id='lead-x' RETURNING seat_id
		), began AS (
			INSERT INTO assistant_supervisors(conversation_id,scope) VALUES('lead-y','direction') RETURNING seat_id
		) INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id) SELECT began.seat_id,ended.seat_id,'lead-x' FROM began,ended`); err != nil {
		t.Fatal(err)
	}
	svc = open()
	save := func(session, direction string) (string, bool) {
		t.Helper()
		args, err := json.Marshal(map[string]any{"direction_id": direction, "enabled": true, "objective": "Ship it"})
		if err != nil {
			t.Fatal(err)
		}
		out := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "mac", SessionID: session, Name: "workspace_okr_save", Arguments: args})
		return out.Content[0].Text, !out.IsError
	}
	for _, tc := range []struct {
		session, direction string
		allowed            bool
	}{
		{"lead-y", "lead-y", true},
		{"lead-y", "lead-x", true}, // the id it is fixed to
		{"lead-x", "lead-x", false},
		{"lead-x", "lead-y", false},
		{"main-0001", "lead-y", false},
	} {
		if text, ok := save(tc.session, tc.direction); ok != tc.allowed {
			t.Errorf("%s writes %s: %v, want %v: %s", tc.session, tc.direction, ok, tc.allowed, text)
		}
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/modules/task-workspace/directions/lead-y/okr", nil)
	req.Header.Set(w.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Ship it") {
		t.Errorf("the lead's OKR: %d %s", rec.Code, rec.Body)
	}
}
