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
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type observedStore struct {
	*roleStore
	failWrite  atomic.Bool
	failIntent atomic.Bool
	decisions  []db.TodoDecisionRow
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
	probes atomic.Int32
	flag   string
}

func (h *observedHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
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

func TestObservedDecisionReceiptWriteFailureSurvivesRestart(t *testing.T) {
	for _, path := range []string{"supervisor", "told", "queued", "held", "waits_on_computer", "compact_after_turn"} {
		t.Run(path, func(t *testing.T) {
			const id = "todo_replay_observed"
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
			store.failWrite.Store(true)
			hub := &observedHub{roleTestHub: &roleTestHub{}}
			if path != "supervisor" && path != "told" {
				hub.flag = path
				store.failWrite.Store(false)
			}
			hub.setSessions([]proto.Session{{MachineID: "server", SessionID: "current-worker", Agent: "claude", Title: "Reviewer", Cwd: "/work", State: proto.StateWorking, Status: proto.StatusWorking}})
			fresh := func() *assistant.Service {
				return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: t.Logf, Modules: kernel.Builtin(), ID: "assistant"})
			}
			want := 0
			attempt := func(message string) {
				svc := fresh()
				if path != "told" {
					want = 1
					ref := assistant.SessionRef{MachineID: "server", SessionID: "conv1"}
					svc.UserSpokeMessage(t.Context(), ref, "Continue", message, true)
					svc.ConversationSent(t.Context(), assistant.ConversationSent{MachineID: ref.MachineID, SessionID: ref.SessionID, Outcome: assistantwire.ConversationDelivered, ClientMsgID: message})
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
			if path != "told" {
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
			rows, _ := store.ListTodoDecisions(t.Context(), id, true)
			if raw := read(); !strings.Contains(raw, `"delivery":"sent"`) || strings.Contains(raw, `"pipeline_resume_pending":true`) || len(rows) != 1 || doc.State != assistantwire.RolePipelineRunning || len(hub.sent()) != want || int(hub.probes.Load()) != 2*want {
				t.Fatalf("restart receipt=%s decisions=%+v state=%s sends=%+v probes=%d", raw, rows, doc.State, hub.sent(), hub.probes.Load())
			}
		})
	}
}
