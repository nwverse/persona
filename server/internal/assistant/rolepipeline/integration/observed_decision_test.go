package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type observedStore struct {
	*roleStore
	failWrite        atomic.Bool
	failIntent       atomic.Bool
	failSubmission   atomic.Bool
	failPipelineRead atomic.Bool
	decisions        []db.TodoDecisionRow
}

func (s *observedStore) TodoRolePipeline(ctx context.Context, id string) (*db.TodoRolePipelineRow, error) {
	if s.failPipelineRead.Load() {
		return nil, errors.New("pipeline temporarily unreadable")
	}
	return s.roleStore.TodoRolePipeline(ctx, id)
}

func (s *observedStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == "assistant.acceptance" {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), `"delivery":"verifying"`) && s.failIntent.CompareAndSwap(true, false) {
			return errors.New("intent storage temporarily unavailable")
		}
		if strings.Contains(string(raw), `"probe_phase":"submitted"`) && s.failSubmission.CompareAndSwap(true, false) {
			return errors.New("interrupted before transport submission")
		}
		if strings.Contains(string(raw), `"delivery":"sent"`) && s.failWrite.CompareAndSwap(true, false) {
			return errors.New("receipt storage temporarily unavailable")
		}
	}
	return s.roleStore.PutSetting(ctx, key, value)
}

func (s *observedStore) InsertTodoDecision(_ context.Context, row db.TodoDecisionRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, old := range s.decisions {
		if old.AskID == row.AskID {
			return false, nil
		}
	}
	s.decisions = append(s.decisions, row)
	return true, nil
}

func (s *observedStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.TodoDecisionRow(nil), s.decisions...), nil
}

type observedHub struct {
	*roleTestHub
	probes      atomic.Int32
	flag        string
	interrupted atomic.Pointer[assistant.DeviceCall]
	retried     atomic.Pointer[assistant.DeviceCall]
}

func (h *observedHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if h.flag == "unseen" {
		switch call.Method {
		case assistantwire.DeviceSessionSend:
			h.interrupted.Store(&call)
			return nil, context.DeadlineExceeded
		case proto.MethodSessionEchoStatus:
			if h.probes.Add(1) == 1 {
				return json.Marshal(proto.SessionEchoStatus{State: proto.EchoUnknown})
			}
			return json.Marshal(proto.SessionEchoStatus{State: proto.EchoKnownUnseen})
		case proto.MethodSessionSendUnseen:
			h.retried.Store(&call)
			actual := call
			actual.Method = assistantwire.DeviceSessionSend
			return h.roleTestHub.DeviceCall(ctx, actual)
		}
	}
	if call.Method == assistantwire.DeviceSessionSend && h.flag != "" {
		if _, err := h.roleTestHub.DeviceCall(ctx, call); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true, h.flag: true})
	}
	if call.Method != proto.MethodSessionEchoStatus {
		return h.roleTestHub.DeviceCall(ctx, call)
	}
	if h.probes.Add(1) == 1 {
		return json.Marshal(proto.SessionEchoStatus{State: proto.EchoUnknown})
	}
	var params proto.SessionEchoParams
	sent := h.sent()
	if err := json.Unmarshal(call.Params, &params); err != nil || len(sent) != 1 || string(params.SessionID) != sent[0].SessionID || string(params.ClientMsgID) != sent[0].ClientMsgID || params.ClientMsgID == "" {
		return nil, errors.New("wrong recipient or message identity")
	}
	return json.Marshal(proto.SessionEchoStatus{State: proto.EchoSeen})
}

const observedID = "todo_replay_observed"

func newObservedDecision(t *testing.T) (*observedStore, *observedHub, func() *assistant.Service, time.Time) {
	t.Helper()
	const id = observedID
	now := time.Now().UTC()
	asked := now.Add(-time.Minute)
	store := &observedStore{roleStore: newRoleStore(
		[]db.TodoRow{{ID: id, Title: "Unblock the review", Origin: "conv1", CreatedAt: asked.Add(-time.Hour), UpdatedAt: asked}},
		[]db.TodoAgentRow{{TodoID: id, MachineID: "server", SessionID: "current-worker", LinkedAt: asked.Add(-time.Hour)}},
		map[string][]byte{id: needsUserPipeline(t, id, "current-worker", asked.Add(-time.Minute))},
	)}
	store.supRows = []db.TodoSupervisionRow{{TodoID: id, Supervisor: "conv1", State: "needs_user", Reviews: json.RawMessage("[]"), UpdatedAt: asked}}
	on, off := true, false
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off}); err != nil {
		t.Fatal(err)
	}
	ask := map[string]any{"asked_at": asked, "outcome": "decide", "conclusion": true, "reason": "Proceed?", "recommend": "Wait", "options": []map[string]string{{"label": "Continue", "leads_to": "Continue the review"}, {"label": "Wait", "leads_to": "Wait for details"}}}
	if err := store.PutSetting(t.Context(), "assistant.acceptance", map[string]any{id: ask}); err != nil {
		t.Fatal(err)
	}
	hub := &observedHub{roleTestHub: &roleTestHub{}}
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "current-worker", Agent: "claude", Title: "Reviewer", Cwd: "/work", State: proto.StateWorking, Status: proto.StatusWorking}})
	fresh := func() *assistant.Service {
		return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: t.Logf, Modules: kernel.Builtin(), ID: "assistant"})
	}

	return store, hub, fresh, asked
}

func relayDecision(t *testing.T, svc *assistant.Service, choice, message string) {
	t.Helper()
	ref := assistant.SessionRef{MachineID: "server", SessionID: "conv1"}
	svc.UserSpokeMessage(t.Context(), ref, choice, message, true)
	svc.ConversationSent(t.Context(), assistant.ConversationSent{MachineID: ref.MachineID, SessionID: ref.SessionID, Outcome: assistantwire.ConversationDelivered, ClientMsgID: message})
}

func readObservation(t *testing.T, store *observedStore) (time.Time, agentdelivery.DecisionAnswerReceipt) {
	t.Helper()
	var asks map[string]struct {
		AcceptedAt time.Time                           `json:"accepted_at"`
		Answer     agentdelivery.DecisionAnswerReceipt `json:"answer_receipt"`
	}
	if ok, err := store.Setting(t.Context(), "assistant.acceptance", &asks); !ok || err != nil {
		t.Fatalf("acceptance: %v %v", ok, err)
	}
	return asks[observedID].AcceptedAt, asks[observedID].Answer
}

func retryObservation(t *testing.T, svc *assistant.Service, asked time.Time, choice string, want int) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"asked_at": asked.Format(time.RFC3339Nano), "option": choice})
	reply := pipelineRequest(svc, "tasks/"+observedID+"/accept", "full", "en", string(body))
	if reply.Code != want {
		t.Fatalf("restart: %d %s, want %d", reply.Code, reply.Body, want)
	}
}

func TestObservedDecisionReceiptWriteFailureSurvivesRestart(t *testing.T) {
	for _, path := range []string{"supervisor", "told", "queued", "held", "waits_on_computer", "compact_after_turn"} {
		t.Run(path, func(t *testing.T) {
			const id = observedID
			store, hub, fresh, asked := newObservedDecision(t)
			store.failWrite.Store(true)
			if path != "supervisor" && path != "told" {
				hub.flag = path
				store.failWrite.Store(false)
			}
			want := 0
			attempt := func(message string) {
				svc := fresh()
				if path != "told" {
					want = 1
					relayDecision(t, svc, "Continue", message)
					return
				}
				raw, _ := json.Marshal(map[string]any{"todo_id": id, "option": "Continue", "told_agent": true, "said": "Please continue"})
				reply := svc.Tool(t.Context(), assistant.ToolCall{Name: "task_decided", MachineID: "server", SessionID: "conv1", Arguments: raw})
				if !reply.IsError {
					t.Fatalf("failed receipt write reported success: %s", toolResultText(reply))
				}
			}
			store.failIntent.Store(true)
			attempt("owner-first")
			if rows, _ := store.ListTodoDecisions(t.Context(), id, true); store.failIntent.Load() || len(hub.sent()) != 0 || len(rows) != 0 {
				t.Fatalf("failed preflight sent or recorded a reply: %v %v", hub.sent(), rows)
			}
			attempt("owner-retry")
			read := func() string {
				var raw json.RawMessage
				if ok, err := store.Setting(t.Context(), "assistant.acceptance", &raw); !ok || err != nil {
					t.Fatalf("acceptance %t %v", ok, err)
				}
				return string(raw)
			}
			if raw := read(); store.failWrite.Load() || len(hub.sent()) != want || !strings.Contains(raw, `"delivery":"verifying"`) || store.pipelineDocumentForTest(t, id).State != assistantwire.RolePipelineNeedsUser {
				t.Fatalf("intent missing after failed write: %s sends=%+v", raw, hub.sent())
			}
			if rows, _ := store.ListTodoDecisions(t.Context(), id, true); hub.flag != "" && len(rows) != 0 {
				t.Fatalf("deferred relay cleared the decision before confirmation: %+v", rows)
			}
			body, _ := json.Marshal(map[string]any{"asked_at": asked.Format(time.RFC3339Nano), "option": "Continue"})
			if hub.flag != "" {
				reply := pipelineRequest(fresh(), "tasks/"+id+"/accept", "full", "en", string(body))
				if reply.Code != http.StatusAccepted || len(hub.sent()) != 1 || store.pipelineDocumentForTest(t, id).State != assistantwire.RolePipelineNeedsUser {
					t.Fatalf("unknown delivery evidence: %d %s sends=%+v", reply.Code, reply.Body, hub.sent())
				}
			}
			for range 2 {
				reply := pipelineRequest(fresh(), "tasks/"+id+"/accept", "full", "en", string(body))
				if reply.Code != http.StatusOK {
					t.Fatalf("restart: %d %s", reply.Code, reply.Body)
				}
			}
			doc := store.pipelineDocumentForTest(t, id)
			expectedProbes := 0
			if hub.flag != "" {
				expectedProbes = 2
			}
			rows, _ := store.ListTodoDecisions(t.Context(), id, true)
			if raw := read(); !strings.Contains(raw, `"delivery":"sent"`) || strings.Contains(raw, `"pipeline_resume_pending":true`) || len(rows) != 1 || doc.State != assistantwire.RolePipelineRunning || len(hub.sent()) != want || int(hub.probes.Load()) != expectedProbes {
				t.Fatalf("restart receipt=%s decisions=%+v state=%s sends=%+v probes=%d", raw, rows, doc.State, hub.sent(), hub.probes.Load())
			}
		})
	}
}

func assertPendingToldAgent(t *testing.T, svc *assistant.Service, choice string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"todo_id": observedID, "option": choice, "told_agent": true, "said": choice})
	result := svc.Tool(t.Context(), assistant.ToolCall{Name: "task_decided", MachineID: "server", SessionID: "conv1", Arguments: raw})
	if text := toolResultText(result); result.IsError || !strings.Contains(text, "pending") || strings.Contains(text, "Recorded") || strings.Contains(text, "is answered") {
		t.Fatalf("premature told_agent: %s", text)
	}

}

func TestPreparedSupervisorDecisionRestartsAtOriginalWorker(t *testing.T) {
	store, hub, fresh, asked := newObservedDecision(t)
	store.failSubmission.Store(true)
	relayDecision(t, fresh(), "Continue", "owner-choice")
	at, intent := readObservation(t, store)
	if !at.IsZero() || intent.ProbePhase != "prepared" || intent.ProbeID == "" || intent.ProbeSession != "current-worker" || len(hub.sent()) != 0 {
		t.Fatalf("pre-submit crash: at=%v receipt=%+v sends=%v", at, intent, hub.sent())
	}
	assertPendingToldAgent(t, fresh(), "Continue")
	if len(hub.sent()) != 0 || hub.probes.Load() != 0 {
		t.Fatal("told_agent submitted a prepared relay")
	}
	// The original worker is unavailable. A newly selected task agent cannot take its intent.
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "replacement", Status: proto.StatusWorking}})
	retryObservation(t, fresh(), asked, "Continue", http.StatusAccepted)
	if len(hub.sent()) != 0 {
		t.Fatalf("sent through another session: %v", hub.sent())
	}
	hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "current-worker", Status: proto.StatusWorking, State: proto.StateWorking}})
	for range 2 {
		retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
	}
	sends := hub.sent()
	if len(sends) != 1 || sends[0].ClientMsgID != intent.ProbeID || sends[0].SessionID != intent.ProbeSession || sends[0].Device != intent.ProbeMachine || sends[0].Text != prompts.MessageSourceText(intent.RelayText, prompts.SentSource("conv1", intent.RelayText)) {
		t.Fatalf("wrong resumed relay: %+v intent=%+v", sends, intent)
	}
	accepted, settled := readObservation(t, store)
	if settled.Delivery != "sent" || !accepted.Equal(intent.Observed.CreatedAt) || !settled.UpdatedAt.After(accepted) {
		t.Fatalf("answer time changed: %s %+v", accepted, settled)
	}
}

func TestRecommendedSupervisorRelayWaitsForConfirmedDelivery(t *testing.T) {
	store, hub, fresh, asked := newObservedDecision(t)
	hub.flag = "queued"
	relayDecision(t, fresh(), "Wait", "owner-recommend")
	at, intent := readObservation(t, store)
	if !at.IsZero() || intent.ProbePhase != "accepted" || intent.Choice != "Wait" || len(hub.sent()) != 1 || store.pipelineDocumentForTest(t, observedID).State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("queued recommendation settled early: %s %+v", at, intent)
	}
	assertPendingToldAgent(t, fresh(), "Wait")
	retryObservation(t, fresh(), asked, "", http.StatusAccepted)
	if rows, _ := store.ListTodoDecisions(t.Context(), observedID, true); len(rows) != 0 || len(hub.sent()) != 1 {
		t.Fatalf("pending told_agent changed the ledger or delivery: %v %v", rows, hub.sent())
	}
	store.failWrite.Store(true)
	body, _ := json.Marshal(map[string]any{"asked_at": asked.Format(time.RFC3339Nano)})
	reply := pipelineRequest(fresh(), "tasks/"+observedID+"/accept", "full", "en", string(body))
	if reply.Code < 400 || store.failWrite.Load() || len(hub.sent()) != 1 {
		t.Fatalf("failed final write: %d %s sends=%+v", reply.Code, reply.Body, hub.sent())
	}
	_, confirmed := readObservation(t, store)
	if confirmed.ProbePhase != "confirmed" || !confirmed.ConfirmedAt.After(intent.Observed.CreatedAt) {
		t.Fatalf("lost the delivery time across a failed write: %+v", confirmed)
	}
	for range 2 {
		retryObservation(t, fresh(), asked, "", http.StatusOK)
	}
	accepted, settled := readObservation(t, store)
	rows, _ := store.ListTodoDecisions(t.Context(), observedID, true)
	if settled.Delivery != "sent" || !accepted.Equal(intent.Observed.CreatedAt) || !settled.ConfirmedAt.Equal(confirmed.ConfirmedAt) || len(rows) != 1 || len(hub.sent()) != 1 || hub.probes.Load() != 2 {
		t.Fatalf("recommended choice: %s %+v rows=%+v sends=%+v probes=%d", accepted, settled, rows, hub.sent(), hub.probes.Load())
	}
}

func TestDelayedSupervisorReceiptLeavesNewBlockIntact(t *testing.T) {
	for _, change := range []string{"block", "document", "round"} {
		t.Run(change, func(t *testing.T) {
			store, hub, fresh, asked := newObservedDecision(t)
			hub.flag = "queued"
			relayDecision(t, fresh(), "Continue", "owner-reply")
			_, intent := readObservation(t, store)
			if intent.Observed == nil || intent.DecisionBlock == "" {
				t.Fatalf("no original observation: %+v", intent)
			}
			doc := store.pipelineDocumentForTest(t, observedID)
			switch change {
			case "block":
				doc.BlockedAt = time.Now().UTC()
			case "document":
				doc.CreatedAt = doc.CreatedAt.Add(-time.Minute)
			case "round":
				doc.ReworkRounds++
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			store.mu.Lock()
			store.pipeRows[observedID] = raw
			store.pipeRevs[observedID]++
			store.mu.Unlock()
			retryObservation(t, fresh(), asked, "Continue", http.StatusAccepted)
			retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
			accepted, settled := readObservation(t, store)
			current := store.pipelineDocumentForTest(t, observedID)
			if settled.Delivery != "sent" || settled.PipelineResumePending || !accepted.Equal(intent.Observed.CreatedAt) || !settled.UpdatedAt.After(accepted) ||
				current.State != assistantwire.RolePipelineNeedsUser || len(current.RecoveryOps) != 0 || len(hub.sent()) != 1 {
				t.Fatalf("delayed answer changed a different block: %+v %+v sends=%v", settled, current, hub.sent())
			}
		})
	}
}

func TestSubmittedSupervisorRelayRequiresGuardedOriginalSend(t *testing.T) {
	store, hub, fresh, asked := newObservedDecision(t)
	hub.flag = "unseen"
	relayDecision(t, fresh(), "Continue", "owner-choice")
	_, intent := readObservation(t, store)
	if intent.ProbePhase != "submitted" || len(hub.sent()) != 0 || hub.interrupted.Load() == nil {
		t.Fatalf("lost the in-flight submission: %+v, sends=%+v", intent, hub.sent())
	}
	for range 2 {
		retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
	}
	first, second := hub.interrupted.Load(), hub.retried.Load()
	if second == nil || second.Device != first.Device || second.Method != proto.MethodSessionSendUnseen || len(hub.sent()) != 1 {
		t.Fatalf("wrong guarded submission: %+v sends=%+v", second, hub.sent())
	}
	var before, after map[string]json.RawMessage
	if json.Unmarshal(first.Params, &before) != nil || json.Unmarshal(second.Params, &after) != nil {
		t.Fatal("unreadable send parameters")
	}
	for _, field := range []string{"session_id", "text", "client_msg_id", "message_source", "model_source", "origin", "origin_known", "permission_mode"} {
		if string(before[field]) != string(after[field]) {
			t.Fatalf("different %s on retry: %s %s", field, before[field], after[field])
		}
	}
}

func TestPreparedSupervisorDecisionRejectsUnknownPipeline(t *testing.T) {
	store, hub, fresh, asked := newObservedDecision(t)
	if err := store.DeleteTodoRolePipeline(t.Context(), observedID); err != nil {
		t.Fatal(err)
	}
	store.failSubmission.Store(true)
	relayDecision(t, fresh(), "Continue", "owner-prepare")
	_, intent := readObservation(t, store)
	if intent.ProbePhase != "prepared" || intent.DecisionBlock != "none" {
		t.Fatalf("missing no-pipeline binding: %+v", intent)
	}
	store.failPipelineRead.Store(true)
	retryObservation(t, fresh(), asked, "Continue", http.StatusAccepted)
	if len(hub.sent()) != 0 {
		t.Fatalf("unreadable pipeline permitted a retry: %v", hub.sent())
	}
	store.failPipelineRead.Store(false)
	retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
	if len(hub.sent()) != 1 {
		t.Fatalf("failed to retry once after recovery: %v", hub.sent())
	}
}
