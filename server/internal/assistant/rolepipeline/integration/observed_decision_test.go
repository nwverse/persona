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
	"github.com/nwverse/persona/server/internal/rpc"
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
	refuse      atomic.Bool
	notSent     atomic.Bool
	attempts    atomic.Int32
}

func (h *observedHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceSessionSend || call.Method == proto.MethodSessionSendUnseen {
		h.attempts.Add(1)
		if h.refuse.CompareAndSwap(true, false) {
			return nil, &rpc.Error{Code: "dialog_open", Message: "a dialog is open", Data: json.RawMessage(`{"delivered":"none"}`)}
		}
		if h.notSent.CompareAndSwap(true, false) {
			return nil, rpc.NotSent(errors.New("not written"))
		}
	}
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
	if !at.IsZero() || intent.ProbePhase != proto.SessionDeliveryQueued || intent.Choice != "Wait" || len(hub.sent()) != 1 || store.pipelineDocumentForTest(t, observedID).State != assistantwire.RolePipelineNeedsUser {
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
	if confirmed.ProbePhase != proto.SessionDeliveryDelivered || !confirmed.ConfirmedAt.After(intent.Observed.CreatedAt) {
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
	if intent.ProbePhase != proto.SessionDeliveryUnknown || len(hub.sent()) != 0 || hub.interrupted.Load() == nil {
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

func TestPreparedDecisionRecoversConfirmedAbsentPipeline(t *testing.T) {
	for _, scenario := range []string{"ordinary_task", "new_pipeline"} {
		t.Run(scenario, func(t *testing.T) {
			store, hub, fresh, asked := newObservedDecision(t)
			if err := store.DeleteTodoRolePipeline(t.Context(), observedID); err != nil {
				t.Fatal(err)
			}
			store.failPipelineRead.Store(true)
			store.failSubmission.Store(true)
			relayDecision(t, fresh(), "Continue", "owner-ordinary-task")
			_, intent := readObservation(t, store)
			if intent.ProbePhase != proto.SessionDeliveryPrepared || !intent.DecisionAskedAt.Equal(asked) ||
				intent.DecisionBlock != "unavailable" || intent.ProbeID == "" || hub.attempts.Load() != 0 {
				t.Fatalf("expected unbound preparation: %+v sends=%v", intent, hub.sent())
			}
			retryObservation(t, fresh(), asked, "Continue", http.StatusAccepted)
			if hub.attempts.Load() != 0 {
				t.Fatal("unavailable read authorized a send")
			}
			store.failPipelineRead.Store(false)
			if scenario == "new_pipeline" {
				now := time.Now().UTC()
				raw := needsUserPipeline(t, observedID, "current-worker", now)
				if _, err := store.PutTodoRolePipeline(t.Context(), observedID, raw, 0, now); err != nil {
					t.Fatal(err)
				}
				retryObservation(t, fresh(), asked, "Continue", http.StatusAccepted)
				_, kept := readObservation(t, store)
				if hub.attempts.Load() != 0 || kept.ProbePhase != proto.SessionDeliveryPrepared ||
					store.pipelineDocumentForTest(t, observedID).State != assistantwire.RolePipelineNeedsUser {
					t.Fatalf("new pipeline consumed the old ask: %+v sends=%v", kept, hub.sent())
				}
				return
			}
			for range 2 {
				retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
			}
			_, settled := readObservation(t, store)
			sent := hub.sent()
			if settled.DecisionBlock != "none" || settled.Delivery != "sent" || settled.PipelineResumePending ||
				len(sent) != 1 || hub.attempts.Load() != 1 || sent[0].ClientMsgID != intent.ProbeID ||
				sent[0].Device != intent.ProbeMachine || sent[0].SessionID != intent.ProbeSession {
				t.Fatalf("ordinary answer did not recover once: %+v sends=%v attempts=%d", settled, sent, hub.attempts.Load())
			}
		})
	}
}

func TestDecisionRecoversUnavailableInitialBlock(t *testing.T) {
	for _, phase := range []string{"prepared", "delivered", "newer_block"} {
		t.Run(phase, func(t *testing.T) {
			store, hub, fresh, asked := newObservedDecision(t)
			store.failPipelineRead.Store(true)
			store.failSubmission.Store(phase == "prepared")
			relayDecision(t, fresh(), "Continue", "owner-initial-read-error")
			accepted, receipt := readObservation(t, store)
			if receipt.DecisionBlock != "unavailable" {
				t.Fatalf("mistook unavailable for absent: %+v", receipt)
			}
			if phase == "prepared" {
				if !accepted.IsZero() || len(hub.sent()) != 0 || receipt.ProbePhase != proto.SessionDeliveryPrepared {
					t.Fatalf("prepared receipt %s %+v sends=%v", accepted, receipt, hub.sent())
				}
				retryObservation(t, fresh(), asked, "Continue", http.StatusAccepted)
			} else {
				if accepted.IsZero() || len(hub.sent()) != 1 || receipt.Delivery != "sent" || !receipt.PipelineResumePending {
					t.Fatalf("lost resume while binding unavailable: %s %+v sends=%v", accepted, receipt, hub.sent())
				}
				retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
				if _, kept := readObservation(t, store); !kept.PipelineResumePending {
					t.Fatalf("retry cleared the unresolved binding: %+v", kept)
				}
			}
			if phase == "newer_block" {
				doc := store.pipelineDocumentForTest(t, observedID)
				doc.BlockedAt = asked.Add(time.Second)
				raw, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				store.mu.Lock()
				store.pipeRows[observedID] = raw
				store.pipeRevs[observedID]++
				store.mu.Unlock()
			}
			store.failPipelineRead.Store(false)
			for range 2 {
				retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
			}
			_, settled := readObservation(t, store)
			doc := store.pipelineDocumentForTest(t, observedID)
			if hub.attempts.Load() != 1 || len(hub.sent()) != 1 || settled.Delivery != "sent" {
				t.Fatalf("wrong delivery count: %+v sends=%v calls=%d", settled, hub.sent(), hub.attempts.Load())
			}
			if phase == "newer_block" {
				if doc.State != assistantwire.RolePipelineNeedsUser || !settled.PipelineResumePending {
					t.Fatalf("bound to a later block: %+v %+v", doc, settled)
				}
			} else if doc.State != assistantwire.RolePipelineRunning || settled.PipelineResumePending || settled.DecisionBlock == "unavailable" {
				t.Fatalf("original block did not recover: %+v %+v", doc, settled)
			}
		})
	}
}

func TestDecisionRecoversUnavailableInitialBlockOnlyForOriginalAsk(t *testing.T) {
	store, hub, fresh, asked := newObservedDecision(t)
	store.failPipelineRead.Store(true)
	relayDecision(t, fresh(), "Continue", "owner-initial-read-error")
	store.failPipelineRead.Store(false)
	settings := func(on bool) {
		if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on}); err != nil {
			t.Fatal(err)
		}
	}
	settings(false)
	retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
	_, kept := readObservation(t, store)
	if !kept.PipelineResumePending || kept.DecisionBlock != "unavailable" || !kept.DecisionAskedAt.Equal(asked) {
		t.Fatalf("disabled pipeline lost pending binding: %+v", kept)
	}
	settings(true)
	// Carry the old receipt under a different round. The original pipeline
	// still predates this new ask, so its timestamp alone cannot authorize it.
	var asks map[string]map[string]any
	if ok, err := store.Setting(t.Context(), "assistant.acceptance", &asks); !ok || err != nil {
		t.Fatalf("acceptance: %t %v", ok, err)
	}
	later := asked.Add(time.Second)
	asks[observedID]["asked_at"] = later
	if err := store.PutSetting(t.Context(), "assistant.acceptance", asks); err != nil {
		t.Fatal(err)
	}
	retryObservation(t, fresh(), later, "Continue", http.StatusConflict)
	_, kept = readObservation(t, store)
	if !kept.PipelineResumePending || kept.DecisionBlock != "unavailable" || !kept.DecisionAskedAt.Equal(asked) ||
		hub.attempts.Load() != 1 || store.pipelineDocumentForTest(t, observedID).State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("old answer was consumed by the new round: %+v calls=%d", kept, hub.attempts.Load())
	}
}

func TestPreparedDecisionDefiniteRefusalCanBeRetried(t *testing.T) {
	for _, reason := range []string{"rejected", "not_sent"} {
		t.Run(reason, func(t *testing.T) {
			store, hub, fresh, asked := newObservedDecision(t)
			store.failSubmission.Store(true)
			relayDecision(t, fresh(), "Continue", "owner-prepared")
			_, intent := readObservation(t, store)
			hub.refuse.Store(reason == "rejected")
			hub.notSent.Store(reason == "not_sent")
			wantCode, wantPhase := http.StatusLocked, proto.SessionDeliveryRejected
			if reason == "not_sent" {
				wantCode, wantPhase = http.StatusAccepted, proto.SessionDeliveryNotSent
			}
			retryObservation(t, fresh(), asked, "Continue", wantCode)
			at, refused := readObservation(t, store)
			if !at.IsZero() || refused.ProbePhase != wantPhase || refused.ProbeID != intent.ProbeID || len(hub.sent()) != 0 || hub.attempts.Load() != 1 || hub.probes.Load() != 0 {
				t.Fatalf("lost negative evidence: %+v calls=%d probes=%d", refused, hub.attempts.Load(), hub.probes.Load())
			}
			if reason == "rejected" && refused.Sweepable() {
				t.Fatal("the terminal refusal allowed a background retry")
			}
			for range 2 {
				retryObservation(t, fresh(), asked, "Continue", http.StatusOK)
			}
			sent := hub.sent()
			if len(sent) != 1 || sent[0].ClientMsgID != intent.ProbeID || sent[0].SessionID != intent.ProbeSession || hub.attempts.Load() != 2 || hub.probes.Load() != 0 {
				t.Fatalf("retry: %+v calls=%d probes=%d", sent, hub.attempts.Load(), hub.probes.Load())
			}
		})
	}
}

func TestCardAndSupervisorToolQueueRequireConfirmedDecision(t *testing.T) {
	for _, source := range []string{"card", "tool"} {
		for _, choice := range []string{"Continue", "Wait"} {
			t.Run(source+"/"+choice, func(t *testing.T) {
				store, hub, fresh, asked := newObservedDecision(t)
				hub.flag = "queued"
				if source == "card" {
					retryObservation(t, fresh(), asked, choice, http.StatusAccepted)
				} else {
					raw, _ := json.Marshal(map[string]any{"todo_id": observedID, "option": choice, "said": choice})
					result := fresh().Tool(t.Context(), assistant.ToolCall{Name: "task_decided", MachineID: "server", SessionID: "conv1", Arguments: raw})
					if text := toolResultText(result); result.IsError || !strings.Contains(text, "pending") {
						t.Fatalf("tool did not disclose pending delivery: %s", text)
					}
				}
				accepted, queued := readObservation(t, store)
				sent := hub.sent()
				if accepted.IsZero() || queued.Delivery != "pending" || queued.ProbePhase != proto.SessionDeliveryQueued ||
					len(sent) != 1 || queued.ProbeID == "" || queued.ProbeID != sent[0].ClientMsgID || queued.ProbeSession != sent[0].SessionID ||
					queued.ProbeMachine != sent[0].Device || queued.PipelineResumePending || store.pipelineDocumentForTest(t, observedID).State != assistantwire.RolePipelineNeedsUser {
					t.Fatalf("queued input misclassified: %s %+v sends=%v", accepted, queued, sent)
				}
				retryObservation(t, fresh(), asked, choice, http.StatusAccepted)
				store.failWrite.Store(true)
				body, _ := json.Marshal(map[string]any{"asked_at": asked.Format(time.RFC3339Nano), "option": choice})
				reply := pipelineRequest(fresh(), "tasks/"+observedID+"/accept", "full", "en", string(body))
				_, durable := readObservation(t, store)
				if reply.Code < 400 || store.failWrite.Load() || durable.ProbePhase != proto.SessionDeliveryDelivered ||
					durable.ConfirmedAt.IsZero() || store.pipelineDocumentForTest(t, observedID).State != assistantwire.RolePipelineNeedsUser {
					t.Fatalf("lost proof or resumed before final receipt: HTTP %d %s %+v", reply.Code, reply.Body, durable)
				}
				for range 2 {
					retryObservation(t, fresh(), asked, choice, http.StatusOK)
				}
				at, settled := readObservation(t, store)
				rows, _ := store.ListTodoDecisions(t.Context(), observedID, true)
				if !at.Equal(accepted) || settled.Delivery != "sent" || !settled.ConfirmedAt.Equal(durable.ConfirmedAt) || settled.PipelineResumePending ||
					len(rows) != 1 || len(hub.sent()) != 1 || hub.attempts.Load() != 1 || hub.probes.Load() != 2 || store.pipelineDocumentForTest(t, observedID).State != assistantwire.RolePipelineRunning {
					t.Fatalf("receipt %+v rows=%v calls=%d sends=%v probes=%d", settled, rows, hub.attempts.Load(), hub.sent(), hub.probes.Load())
				}
			})
		}
	}
}
