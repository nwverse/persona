package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestPipelineSupervisorHandoffIdentifiesTaskAndStageWithoutNote(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct{ id, title, stageID, detail string }{
		{"task_trip", "Plan the trip", "prepare_itinerary", "stage 2/3 (stage_index=1, stage_id=prepare_itinerary, role=@dev)"},
		{"task_prices", "Compare prices", "verify_budget", "stage 3/3 (stage_index=2, stage_id=verify_budget, role=@review)"},
	}
	var todos []db.TodoRow
	var supervision []db.TodoSupervisionRow
	docs := map[string][]byte{}
	for i, tc := range cases {
		todos = append(todos, db.TodoRow{ID: tc.id, Title: tc.title, Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
		supervision = append(supervision, db.TodoSupervisionRow{TodoID: tc.id, Supervisor: "conv1", Reviews: json.RawMessage("[]"), UpdatedAt: now})
		doc := blockedPipeline(t, tc.id, now)
		doc.Current = i + 1
		stage := &doc.Stages[doc.Current]
		stage.ID = assistantwire.RolePipelineStageID(tc.stageID)
		blocked := doc.Attempts[len(doc.Attempts)-1]
		blocked.StageIndex, blocked.Role = doc.Current, stage.Role
		doc.Attempts = append(doc.Attempts[:doc.Current], blocked)
		doc.StageSessions[0].StageIndex = doc.Current
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		docs[tc.id] = raw
	}
	hub := newHandoffHub(true)
	st := newRoleStore(todos, nil, docs)
	st.supRows = supervision
	on, off := true, false
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off, AutoSupervisionMode: "all",
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	const request = `{"action":"handoff_supervisor","idempotency_key":"owner-handoff"}`
	for _, tc := range cases {
		for range 2 {
			res := recoverPost(t, svc, tc.id, request)
			if res.Code != http.StatusOK {
				t.Fatalf("handoff %s: %d %s", tc.id, res.Code, res.Body)
			}
		}
	}
	sent := hub.sentToSupervisor()
	if len(sent) != 2 || sent[0].OnceID == sent[1].OnceID {
		t.Fatalf("expected two distinct deliveries, got %+v", sent)
	}
	for i, tc := range cases {
		msg := sent[i]
		if msg.SessionID != "conv1" || msg.OnceID == "" || prompts.RelayMessageID(msg.Text) != msg.OnceID {
			t.Fatalf("supervisor relay envelope: %+v", msg)
		}
		words := agentdelivery.RelayWords(msg.Text)
		for _, want := range []string{tc.id, tc.title, tc.detail} {
			if strings.Count(words, want) != 1 {
				t.Fatalf("expected %q once in %q", want, words)
			}
		}
		other := cases[1-i]
		for _, unwanted := range []string{other.id, other.title, other.stageID, "Fix the regression", "token=secret"} {
			if strings.Contains(words, unwanted) {
				t.Fatalf("handoff for %s included %q: %q", tc.id, unwanted, words)
			}
		}
	}
}
