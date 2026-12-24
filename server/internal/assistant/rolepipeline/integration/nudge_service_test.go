package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const reminderTask = "task_reminder"
const reminderSession = "sess_" + reminderTask

// The service checks tombstones inside its write guard. Fail the storage
// read only after the dispatch claim was committed.
type reminderServiceStore struct {
	*roleStore
	failPreflight, loseReceipt, dispatching atomic.Bool
	outcome                                 chan struct{}
}

func (*reminderServiceStore) PutConversationDeletion(context.Context, string, string, json.RawMessage) error {
	return errors.New("unexpected deletion")
}

func (*reminderServiceStore) ConversationDeletedID(context.Context, string) (bool, error) {
	return false, nil
}

func (s *reminderServiceStore) ConversationDeletion(_ context.Context, _, id string) (json.RawMessage, bool, error) {
	if id == reminderSession && s.dispatching.Load() && s.failPreflight.CompareAndSwap(true, false) {
		return nil, false, errors.New("conversation store unavailable")
	}
	return nil, false, nil
}

func (s *reminderServiceStore) PutTodoRolePipeline(ctx context.Context, id string, raw json.RawMessage, rev int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	n := p.ReceiptNudge
	if n != nil && !n.SentAt.IsZero() && s.loseReceipt.CompareAndSwap(true, false) {
		s.outcome <- struct{}{}
		return nil, errors.New("receipt storage unavailable")
	}
	row, err := s.roleStore.PutTodoRolePipeline(ctx, id, raw, rev, at)
	if err == nil {
		if len(p.RecoveryOps) != 0 {
			s.dispatching.Store(p.RecoveryOps[0].NudgeDispatching)
		} else if n != nil {
			s.dispatching.Store(n.Dispatching)
			if n.Delivery == proto.SessionDeliveryNotSent || !n.SentAt.IsZero() {
				s.outcome <- struct{}{}
			}
		}
	}
	return row, err
}

type reminderServiceHub struct {
	*roleTestHub
	probes, writes atomic.Int32
}

func (h *reminderServiceHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case proto.MethodSessionEchoStatus:
		h.probes.Add(1)
		sent := h.sent()
		var in proto.SessionEchoParams
		if json.Unmarshal(call.Params, &in) != nil || len(sent) != 1 || call.Device != sent[0].Device ||
			string(in.SessionID) != sent[0].SessionID || string(in.ClientMsgID) != sent[0].ClientMsgID || in.ClientMsgID == "" {
			return nil, errors.New("probe did not name the original write")
		}
		return json.Marshal(proto.SessionEchoStatus{State: proto.EchoSeen})
	case assistantwire.DeviceSessionSendOnce:
		h.writes.Add(1)
	case assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen:
		h.writes.Add(1)
		return nil, errors.New("reminder bypassed the hub guard")
	}
	return h.roleTestHub.DeviceCall(ctx, call)
}

func TestPipelineNudgeServiceWriteBoundary(t *testing.T) {
	for _, lane := range []string{"automatic", "manual"} {
		for _, fault := range []string{"preflight", "working", "waiting", "pipeline-waiting"} {
			t.Run(lane+"/"+fault, func(t *testing.T) {
				testNudgeServiceWrite(t, lane, fault)
			})
		}
	}
}

func testNudgeServiceWrite(t *testing.T, lane, fault string) {
	t.Helper()
	now := time.Now().UTC().Add(-time.Hour)
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(toReviewPipeline(t, reminderTask, reminderSession, now), &p); err != nil {
		t.Fatal(err)
	}
	if lane == "automatic" {
		p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{
			StageIndex: 2, Round: 1, MachineID: "server", SessionID: reminderSession,
			LastKey: "prepared-reminder", Delivery: proto.SessionDeliveryPrepared, NextAt: now,
		}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	st := &reminderServiceStore{roleStore: newRoleStore(
		[]db.TodoRow{{ID: reminderTask, Title: "Check the review", Origin: "conv1", ItemType: "task", CreatedAt: now, UpdatedAt: now}},
		[]db.TodoAgentRow{{TodoID: reminderTask, MachineID: "server", SessionID: reminderSession, LinkedAt: now}},
		map[string][]byte{reminderTask: raw},
	), outcome: make(chan struct{}, 4)}
	st.failPreflight.Store(fault == "preflight")
	st.loseReceipt.Store(fault != "preflight")
	on, off := true, false
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off}); err != nil {
		t.Fatal(err)
	}
	hub := &reminderServiceHub{roleTestHub: &roleTestHub{}}
	session := proto.Session{MachineID: "server", SessionID: reminderSession, State: proto.StateIdle, Status: "idle", Agent: "claude", Cwd: "/code"}
	hub.setSessions([]proto.Session{session})
	run := func(restart bool) assistantwire.RolePipeline {
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant"})
		if lane == "manual" {
			res := recoverPost(t, svc, reminderTask, `{"action":"nudge_receipt","idempotency_key":"remind"}`)
			if (res.Code == http.StatusOK) != restart {
				t.Fatalf("recover restart=%t: %d %s", restart, res.Code, res.Body)
			}
		} else {
			// Loading the task inventory rearms the actual persisted reminder timer.
			listProjectedTodo(t, svc, reminderTask)
			select {
			case <-st.outcome:
			case <-time.After(5 * time.Second):
				t.Fatalf("no timer outcome: %+v", st.pipelineDocumentForTest(t, reminderTask).ReceiptNudge)
			}
		}
		if restart && fault != "preflight" && fault != "pipeline-waiting" {
			want := assistantwire.RolePipelineEffectiveStateRunning
			if fault == "waiting" {
				want = assistantwire.RolePipelineEffectiveStateTaskWaiting
			}
			if got := listedPipeline(t, svc, "todos", reminderTask); got.EffectiveState != want {
				t.Fatalf("expected %s to block a fresh send, got %+v", want, got)
			}
		}
		return st.pipelineDocumentForTest(t, reminderTask)
	}
	p = run(false)
	key, dispatching, attempts := "", false, 0
	if lane == "manual" {
		if len(p.RecoveryOps) != 1 || !p.RecoveryOps[0].Pending || p.RecoveryOps[0].NudgeSubmitted || p.ReceiptNudge != nil {
			t.Fatalf("lost manual reservation: %+v", p)
		}
		op := &p.RecoveryOps[0]
		key, dispatching, attempts = op.EffectKey, op.NudgeDispatching, op.NudgeAttempts
		if fault == "preflight" && (op.NudgeDelivery != proto.SessionDeliveryNotSent || !op.NudgeRetryAt.After(now)) {
			t.Fatalf("unwritten reminder was not deferred: %+v", op)
		}
		op.NudgeRetryAt, op.ClaimUntil = now, now
	} else {
		n := p.ReceiptNudge
		if n.Count != 0 || !n.SentAt.IsZero() {
			t.Fatalf("charged unconfirmed send: %+v", n)
		}
		key, dispatching, attempts = n.LastKey, n.Dispatching, n.Attempts
		if fault == "preflight" && (n.Delivery != proto.SessionDeliveryNotSent || !n.NextAt.After(now)) {
			t.Fatalf("unwritten reminder was not deferred: %+v", n)
		}
		n.NextAt = now
	}
	seen := fault != "preflight"
	if key == "" || dispatching != seen || attempts != 0 || st.failPreflight.Load() || st.loseReceipt.Load() || hub.probes.Load() != 0 {
		t.Fatalf("wrong reservation: %+v attempts=%d probes=%d", p, attempts, hub.probes.Load())
	}
	if sent := hub.sent(); int(hub.writes.Load()) != len(sent) || !seen && len(sent) != 0 || seen && (len(sent) != 1 || sent[0].ClientMsgID != key) {
		t.Fatalf("unexpected writes before restart: %+v", sent)
	}
	if fault == "working" {
		session.State, session.Status = proto.StateWorking, proto.StatusWorking
		hub.setSessions([]proto.Session{session})
	}
	if fault == "pipeline-waiting" {
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, time.Now().UTC()
		if lane == "manual" {
			p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: p.Current, Round: 1, Escalated: true}
		}
	}
	// Advance only the stored deadlines so the new service can reconcile now.
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.pipeRows[reminderTask] = raw
	if fault == "waiting" {
		st.todoRows[0].WaitingKind, st.todoRows[0].WaitingOn = db.WaitingKindExternal, "Delivery approval"
	}
	st.mu.Unlock()
	done := run(true)
	if fault == "pipeline-waiting" && (done.State != p.State || !done.BlockedAt.Equal(p.BlockedAt)) {
		t.Fatalf("confirming the old receipt changed a newer hold: %+v", done)
	}
	n := done.ReceiptNudge
	if n == nil || n.Count != 1 || n.Attempts != 1 || n.Dispatching || n.LastKey != key || n.SentAt.IsZero() ||
		lane == "manual" && (done.RecoveryOps[0].Pending || done.RecoveryOps[0].NudgeAttempts != 1) {
		t.Fatalf("unsettled after restart: %+v ops=%+v", n, done.RecoveryOps)
	}
	if sent := hub.sent(); hub.writes.Load() != 1 || len(sent) != 1 || sent[0].ClientMsgID != key || seen && hub.probes.Load() != 1 || !seen && hub.probes.Load() != 0 {
		t.Fatalf("writes=%+v probes=%d", sent, hub.probes.Load())
	}
}
