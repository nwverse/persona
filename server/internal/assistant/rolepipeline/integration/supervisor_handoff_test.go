package integration_test

import (
	"encoding/json"
	"fmt"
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

func TestPipelineSupervisorHandoffPreservesExactRequestKeysAfterCompaction(t *testing.T) {
	const id = "task_handoff"
	now := time.Now().UTC()
	doc, err := json.Marshal(blockedPipeline(t, id, now))
	if err != nil {
		t.Fatal(err)
	}
	st := newRoleStore([]db.TodoRow{{ID: id, Title: "Plan the trip", Origin: "conv1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now}}, nil, map[string][]byte{id: doc})
	st.supRows = []db.TodoSupervisionRow{{TodoID: id, Supervisor: "conv1", Reviews: json.RawMessage("[]"), UpdatedAt: now}}
	on, off := true, false
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off, AutoSupervisionMode: "all",
	}); err != nil {
		t.Fatal(err)
	}
	hub := newHandoffHub(true)
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	prefix := strings.Repeat("h", 220)
	cases := []struct{ key, note string }{
		{"take over", "Check departure times"},
		{"take  over", "Confirm the hotel"},
		{prefix + "a", "Compare train fares"},
		{prefix + "b", "Verify museum hours"},
	}
	for i := range 21 {
		cases = append(cases, struct{ key, note string }{fmt.Sprintf("handoff-%d", i), fmt.Sprintf("Recheck itinerary %d", i)})
	}
	seen := make(map[string]bool)
	for i, tc := range cases {
		raw, err := json.Marshal(assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: tc.key, Note: tc.note,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, replay := range []bool{false, true} {
			rec := recoverPost(t, svc, id, string(raw))
			var out assistantwire.RolePipelineResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || out.Replayed != replay || out.Pipeline == nil || len(out.Pipeline.RecoveryOps) != min(i+1, 20) {
				t.Fatalf("request %d replay=%v: %d %s", i, replay, rec.Code, rec.Body)
			}
			op := out.Pipeline.RecoveryOps[len(out.Pipeline.RecoveryOps)-1]
			if op.Key != tc.key || op.Note != tc.note || op.Pending || op.DeliveredSession != "conv1" || op.DeliveredAt.IsZero() {
				t.Fatalf("wrong persisted receipt: %+v", op)
			}
			sent := hub.sentToSupervisor()
			if len(sent) != i+1 {
				t.Fatalf("request %d replay=%v: got %d deliveries", i, replay, len(sent))
			}
			msg := sent[i]
			if msg.SessionID != "conv1" || msg.OnceID == "" || prompts.RelayMessageID(msg.Text) != msg.OnceID ||
				!strings.Contains(agentdelivery.RelayWords(msg.Text), tc.note) || seen[msg.OnceID] != replay {
				t.Fatalf("request %d replay=%v: wrong supervisor delivery %+v", i, replay, msg)
			}
			seen[msg.OnceID] = true
		}
	}
	svc = assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
	first := `{"action":"handoff_supervisor","idempotency_key":"take over","note":"Check departure times"}`
	before, err := st.TodoRolePipeline(t.Context(), id)
	if err != nil || before == nil {
		t.Fatalf("load before replay: %v", err)
	}
	rec := recoverPost(t, svc, id, first)
	var out assistantwire.RolePipelineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || !out.Replayed {
		t.Fatalf("replay of compacted key after restart: %d %s", rec.Code, rec.Body)
	}
	after, err := st.TodoRolePipeline(t.Context(), id)
	if err != nil || after == nil {
		t.Fatalf("load after replay: %v", err)
	}
	if got := len(hub.sentToSupervisor()); got != len(cases) || after.Revision != before.Revision || string(after.Pipeline) != string(before.Pipeline) {
		t.Fatalf("compacted replay changed the document or delivered again: %d sends for %d requests", got, len(cases))
	}
}
