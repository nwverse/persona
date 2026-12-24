package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPipelineOrdinaryPatchReopensAndArchiveBlocksReview(t *testing.T) {
	hub := &roleTestHub{}
	svc, _, store := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Reopen the work item")
	p := pendingReviewPipeline(t, id, time.Now().UTC(), false)
	store.seedPipeline(t, id, p)
	for _, patch := range []struct {
		body  string
		state assistantwire.RolePipelineState
	}{
		{`{"done":true}`, assistantwire.RolePipelineCancelled},
		{`{"done":false}`, assistantwire.RolePipelineRunning},
	} {
		result := pipelineWrite(t, svc, http.MethodPatch, "/api/v1/todos/"+id, patch.body)
		if doc := store.pipelineDocument(t, id); result.Code != http.StatusOK || doc.State != patch.state || len(doc.Attempts) != len(p.Attempts) {
			t.Fatalf("PATCH %s = %d %s, pipeline %+v", patch.body, result.Code, result.Body, doc)
		}
	}

	archived := recoverPost(t, svc, id, `{"action":"archive","idempotency_key":"archive-review"}`)
	if archived.Code != http.StatusOK {
		t.Fatalf("archive = %d %s", archived.Code, archived.Body)
	}
	raw, feed, sends := string(store.pipelineRaw(id)), store.feedCount(), len(hub.sent())
	for _, verdict := range []string{"accepted", "rework"} {
		res := reviewTodo(t, svc, id, map[string]any{"verdict": verdict, "note": "Try this review"})
		if !res.IsError || !strings.Contains(strings.ToLower(toolResultText(res)), "archived") {
			t.Fatalf("%s after archive = %s", verdict, toolResultText(res))
		}
	}
	if string(store.pipelineRaw(id)) != raw || store.feedCount() != feed || len(hub.sent()) != sends {
		t.Fatal("an archived review changed the document or sent work")
	}
}

func TestDeliveredDecisionResumesOnlyTheCurrentPipelineBlock(t *testing.T) {
	now := time.Now().UTC()
	hub := &roleTestHub{}
	svc, mem, store := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Continue after an answer")
	session := proto.Session{MachineID: "server", SessionID: "decision-stage", Title: "Stage worker", Cwd: "/code", Agent: "claude", State: proto.StateWorking, Status: "working"}
	hub.setSessions([]proto.Session{session})
	linkReviewAgent(t, svc, id, "server", session.SessionID)
	var doc assistantwire.RolePipeline
	if err := json.Unmarshal(needsUserPipeline(t, id, session.SessionID, now), &doc); err != nil {
		t.Fatal(err)
	}
	store.seedPipeline(t, id, &doc)
	if res := reviewTodo(t, svc, id, map[string]any{"verdict": "accepted", "user_check": true, "note": "Ready for owner"}); res.IsError {
		t.Fatalf("ledger setup = %s", toolResultText(res))
	}
	res := reviewTodo(t, svc, id, map[string]any{
		"verdict": "needs_user", "why_owner": "priority", "prior_decision": "none", "new_context": "Checks passed",
		"reason": "Continue?", "recommend": "Continue", "cost_of_waiting": "The stage pauses",
		"options": []map[string]any{{"label": "Continue", "leads_to": "Proceed with checks"}, {"label": "Wait", "leads_to": "Reschedule later"}},
	})
	if res.IsError {
		t.Fatalf("ask = %s", toolResultText(res))
	}
	round := readAcceptanceAsk(t, mem, id).UTC().Format(time.RFC3339Nano)
	raw, _ := json.Marshal(map[string]any{"asked_at": round, "option": "Continue"})
	reply := pipelineWrite(t, svc, http.MethodPost, "/api/v1/todos/"+id+"/accept", string(raw))
	after, sent := store.pipelineDocument(t, id), hub.sent()
	if reply.Code != http.StatusOK || after.State != assistantwire.RolePipelineRunning || len(sent) != 1 ||
		sent[0].SessionID != session.SessionID || !strings.Contains(sent[0].Text, "Continue") || len(after.RecoveryOps) != 1 || after.RecoveryOps[0].Pending {
		t.Fatalf("decision = %d %s, state=%s, sends=%+v, ops=%+v", reply.Code, reply.Body, after.State, sent, after.RecoveryOps)
	}
}

type decisionEchoHub struct {
	*roleTestHub
}

type continuationSessionsHub struct {
	*roleTestHub
	unavailable atomic.Bool
}

func (h *continuationSessionsHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceSessionsList && h.unavailable.Load() {
		return nil, errors.New("session list unavailable")
	}
	return h.roleTestHub.DeviceCall(ctx, call)
}

func TestPipelineDecisionResumeWaitsForUnavailableBoundSession(t *testing.T) {
	t.Run("working", func(t *testing.T) {
		checkDecisionResumeAfterUnavailableSession(t, proto.Session{State: proto.StateWorking, Status: proto.StatusWorking}, 0)
	})
	t.Run("idle", func(t *testing.T) {
		checkDecisionResumeAfterUnavailableSession(t, proto.Session{State: proto.StateIdle, Status: proto.StatusIdle}, 1)
	})
}

func checkDecisionResumeAfterUnavailableSession(t *testing.T, finalSession proto.Session, wantSends int) {
	t.Helper()
	now := time.Now().UTC()
	hub := &continuationSessionsHub{roleTestHub: &roleTestHub{}}
	svc, _, store := newReviewService(t, hub)
	id := createReviewTodo(t, svc, "Resume only if the worker is idle")
	const session = "bound-worker"
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: session, State: proto.StateWorking, Status: proto.StatusWorking}})
	linkReviewAgent(t, svc, id, "server", session)
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(needsUserPipeline(t, id, session, now), &p); err != nil {
		t.Fatal(err)
	}
	p.State = assistantwire.RolePipelineRunning
	p.RecoveryOps = []assistantwire.RolePipelineRecoveryOp{{
		Key: "decision-resume", EffectKey: "continuation", Action: assistantwire.RolePipelineRecoveryActionRetryStage,
		At: now, DocCreatedAt: p.CreatedAt, StageIndex: p.Current, StageID: p.Stages[p.Current].ID,
		MachineID: "server", SessionID: session, Pending: true, DecisionResume: true,
	}}
	store.seedPipeline(t, id, &p)
	request := `{"action":"retry_stage","idempotency_key":"decision-resume"}`
	hub.unavailable.Store(true)
	out := recoverPost(t, svc, id, request)
	defer hub.unavailable.Store(false)
	cur := store.pipelineDocument(t, id)
	if out.Code != http.StatusServiceUnavailable || !cur.RecoveryOps[0].Pending || len(hub.sent()) != 0 {
		t.Fatalf("read failure should preserve the pending resume: %d %s, pending %t, sends %v", out.Code, out.Body, cur.RecoveryOps[0].Pending, hub.sent())
	}
	hub.unavailable.Store(false)
	finalSession.MachineID, finalSession.SessionID = "server", session
	hub.setSessions([]proto.Session{finalSession})
	for range 2 {
		out = recoverPost(t, svc, id, request)
		cur = store.pipelineDocument(t, id)
		sent := hub.sent()
		if out.Code != http.StatusOK || cur.RecoveryOps[0].Pending || len(sent) != wantSends {
			t.Fatalf("recovery should settle with %d sends: %d %s, pending %t, sends %v", wantSends, out.Code, out.Body, cur.RecoveryOps[0].Pending, sent)
		}
		if wantSends == 1 && (sent[0].SessionID != session || sent[0].ClientMsgID != "continuation") {
			t.Fatalf("recovery changed the original recipient or key: %+v", sent[0])
		}
	}
}

func (h decisionEchoHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method != proto.MethodSessionEchoStatus {
		return h.roleTestHub.DeviceCall(ctx, call)
	}
	var in proto.SessionEchoParams
	if err := json.Unmarshal(call.Params, &in); err != nil || in.SessionID != "restart-stage" || in.ClientMsgID == "" {
		return nil, errors.New("unexpected decision echo target")
	}
	return json.Marshal(proto.SessionEchoStatus{State: proto.EchoSeen})
}

func TestRestartedPipelineDecisionEchoResumesWithoutAnotherSend(t *testing.T) {
	now := time.Now().UTC()
	asked := now.Add(-time.Minute)
	accepted := asked.Add(time.Second)
	on := true
	id := "todo_restart_decision"
	raw := needsUserPipeline(t, id, "restart-stage", asked.Add(-time.Minute))
	store := newRoleStore([]db.TodoRow{{ID: id, Title: "Reconcile the answer", Origin: "conv1", CreatedAt: asked.Add(-time.Hour), UpdatedAt: accepted}},
		[]db.TodoAgentRow{{TodoID: id, MachineID: "server", SessionID: "restart-stage", LinkedAt: asked.Add(-time.Hour)}}, map[string][]byte{id: raw})
	store.supRows = []db.TodoSupervisionRow{{TodoID: id, Supervisor: "conv1", Reviews: json.RawMessage("[]"), UpdatedAt: accepted}}
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on}); err != nil {
		t.Fatal(err)
	}
	// Simulate the persisted answer after the previous manager lost the node's confirmation.
	ask := map[string]any{"asked_at": asked, "accepted_at": accepted, "recommend": "Continue", "outcome": "decide",
		"answer_receipt": map[string]any{"choice": "Continue", "relay_text": "Continue the check", "answer": "Continue",
			"delivery": "pending", "needs_reconcile": true, "updated_at": accepted}}
	if err := store.PutSetting(t.Context(), "assistant.acceptance", map[string]any{id: ask}); err != nil {
		t.Fatal(err)
	}
	hub := decisionEchoHub{&roleTestHub{}}
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "restart-stage", Title: "Stage worker", Cwd: "/code", State: proto.StateWorking, Status: "working"}})
	restarted := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: t.Logf, Modules: kernel.Builtin(), ID: "assistant"})
	body, _ := json.Marshal(map[string]any{"asked_at": asked.Format(time.RFC3339Nano), "option": "Continue"})
	reply := pipelineWrite(t, restarted, http.MethodPost, "/api/v1/todos/"+id+"/accept", string(body))
	after := store.pipelineDocumentForTest(t, id)
	if reply.Code != http.StatusOK || after.State != assistantwire.RolePipelineRunning || len(hub.sent()) != 0 || len(after.RecoveryOps) != 1 || after.RecoveryOps[0].Pending {
		t.Fatalf("restart echo = %d %s, state=%s, sends=%+v, recovery=%+v", reply.Code, reply.Body, after.State, hub.sent(), after.RecoveryOps)
	}
}

func pipelineWrite(t *testing.T, svc *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set("Accept-Language", "en")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	return w
}
