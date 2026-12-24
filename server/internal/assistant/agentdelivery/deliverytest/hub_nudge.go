package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type reminderDevice struct {
	rolepipeline.DeliveryHost
	ctx  context.Context
	doc  *assistantwire.RolePipeline
	call func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error)
	keys []string
}

func (h *reminderDevice) On(context.Context) bool { return h.ctx.Err() == nil }
func (h *reminderDevice) StageSessions(context.Context, *assistantwire.RolePipeline) ([]proto.Session, bool) {
	return []proto.Session{{MachineID: "m1", SessionID: "worker", State: proto.StateIdle}}, true
}
func (h *reminderDevice) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return rolepipeline.Clone(h.doc), nil
}
func (h *reminderDevice) Save(_ context.Context, p *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
	if h.doc.Revision != rev {
		return nil, rolepipeline.ErrConflict
	}
	h.doc = rolepipeline.Clone(p)
	h.doc.Revision, h.doc.UpdatedAt = rev+1, at
	return rolepipeline.Clone(h.doc), nil
}
func (h *reminderDevice) Call(ctx context.Context, machine, method string, params, out any) error {
	switch method {
	case assistantwire.DeviceSessionSendOnce, proto.MethodSessionSendUnseen:
		h.keys = append(h.keys, params.(map[string]any)["client_msg_id"].(string))
	case proto.MethodSessionEchoStatus:
	default:
		return errors.New("unexpected reminder probe " + method)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	result, err := h.call(ctx, assistantwire.DeviceCall{Device: machine, Method: method, Params: raw})
	if err != nil {
		return err
	}
	return json.Unmarshal(result, out)
}

// CheckPausedHubReminders runs each production reminder through a remote
// manager's bus and the hub's durable send-once guard on an older node.
func CheckPausedHubReminders(t *testing.T, connect func(*testing.T, func(context.Context, string, json.RawMessage) (any, error)) (
	func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error), func(context.Context) error, func())) {
	t.Helper()
	t.Run("route-refusal", func(t *testing.T) {
		call, pause, resume := connect(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			t.Errorf("refusal reached node: %s", method)
			return nil, errors.New("unexpected dispatch")
		})
		if err := pause(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer resume()
		for _, p := range []assistantwire.DeviceCall{
			{Device: "m1", Method: devicewire.MethodStartBackendSession, Params: json.RawMessage(`[]`)},
			{Device: "m1", Method: devicewire.MethodStartBackendSession, Params: json.RawMessage(`{}`)},
			{Device: "absent", Method: assistantwire.DeviceAssistantResumeTurn, Params: json.RawMessage(`{}`)},
			{Device: "m1", Method: assistantwire.DeviceAssistantAnswerAgain, Params: json.RawMessage(`{"client_msg_id":"follow-up","answer_again_after":"tail","session_id":"worker"}`)},
		} {
			if _, err := call(t.Context(), p); !errors.Is(err, rpc.ErrNotSent) {
				t.Errorf("unclassified refusal for %s: %v", p.Method, err)
			}
		}
	})
	for _, kind := range []string{"automatic", "manual"} {
		t.Run(kind, func(t *testing.T) {
			checkRefusedReminder(t, kind, connect)
		})
		t.Run("delivered-unknown-offline-"+kind, func(t *testing.T) {
			checkDeliveredUnknownOfflineReminder(t, kind, connect)
		})
	}
}

// Round-15 P1-1: Initiator BusHub.DeviceCall must preserve delivered:"unknown" and its Data
// even when the hub returns CodeMachineOffline / CodeNoDevice, so reminders record Unknown
// (never NotSent/Queued) and recover cleanly via echo_status -> session.send_unseen.
func checkDeliveredUnknownOfflineReminder(t *testing.T, kind string, connect func(*testing.T, func(context.Context, string, json.RawMessage) (any, error)) (
	func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error), func(context.Context) error, func())) {
	t.Helper()
	var sendOnceCalls, unseenCalls, echoCalls atomic.Int32
	var deliveredKey atomic.Pointer[string]
	call, _, _ := connect(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.DeviceSessionSend:
			n := sendOnceCalls.Add(1)
			if n == 1 {
				return nil, &rpc.Error{
					Code:    assistantwire.CodeMachineOffline,
					Message: "machine offline after restore side effect",
					Data:    json.RawMessage(`{"delivered":"unknown"}`),
				}
			}
			t.Errorf("unexpected second session.send via send_once: %s", raw)
			return nil, errors.New("duplicate send_once")
		case proto.MethodSessionEchoStatus:
			echoCalls.Add(1)
			return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
		case proto.MethodSessionSendUnseen:
			var msg struct {
				Session string `json:"session_id"`
				Key     string `json:"client_msg_id"`
			}
			if err := json.Unmarshal(raw, &msg); err != nil || msg.Session != "worker" || msg.Key == "" {
				t.Errorf("bad unseen reminder: %s", raw)
			}
			deliveredKey.Store(&msg.Key)
			unseenCalls.Add(1)
			return proto.SessionSendReceipt{OK: true}, nil
		default:
			t.Errorf("unexpected node method %q", method)
			return nil, errors.New("unexpected method")
		}
	})
	ctx, now := t.Context(), time.Now().UTC()
	// Also verify direct CodeNoDevice with delivered:"unknown" is preserved intact by BusHub.DeviceCall.
	if kind == "automatic" {
		directCall, _, _ := connect(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return nil, &rpc.Error{
				Code:    assistantwire.CodeNoDevice,
				Message: "device detached after side effect",
				Data:    json.RawMessage(`{"delivered":"unknown"}`),
			}
		})
		_, err := directCall(ctx, assistantwire.DeviceCall{
			Device: "m1", Method: assistantwire.DeviceSessionSend,
			Params: json.RawMessage(`{"session_id":"worker","client_msg_id":"no-device-unknown","text":"ping"}`),
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != assistantwire.CodeNoDevice || len(re.Data) == 0 ||
			errors.Is(err, assistantwire.ErrNoDevice) {
			t.Fatalf("BusHub.DeviceCall stripped delivered=unknown on CodeNoDevice: %v", err)
		}
	}
	h := &reminderDevice{ctx: ctx, call: call, doc: &assistantwire.RolePipeline{
		TodoID: "task", State: assistantwire.RolePipelineRunning, Revision: 1, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute),
		Stages:        []assistantwire.RolePipelineStage{{ID: "review", Kind: assistantwire.RoleStageReview, Role: "@review"}},
		StageSessions: []assistantwire.RolePipelineStageSession{{MachineID: "m1", SessionID: "worker", At: now.Add(-time.Hour)}},
	}}
	host := rolepipeline.NewRouteHost()
	host.LoadFn = func(ctx context.Context, _ string) (*assistantwire.RolePipeline, error) { return h.Load(ctx) }
	host.SaveFn = h.Save
	host.LangFn = func(context.Context) string { return "en" }
	host.TaskFactsFn = func(context.Context, string) rolepipeline.TaskFacts { return rolepipeline.TaskFacts{} }
	host.SessionsFn = func(ctx context.Context, _ string, p *assistantwire.RolePipeline) ([]proto.Session, bool) {
		return h.StageSessions(ctx, p)
	}
	host.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, at time.Time) error {
		return rolepipeline.NudgeReceiptFor(ctx, id, op, "en", at, h, host.LoadFn)
	}
	var key string
	var retryAt time.Time
	if kind == "automatic" {
		if err := rolepipeline.SelfHealReceiptMissing(ctx, h, h.doc, now); err != nil {
			t.Fatal(err)
		}
		n := h.doc.ReceiptNudge
		if n == nil || n.Delivery != proto.SessionDeliveryUnknown || n.LastKey == "" || sendOnceCalls.Load() != 1 {
			t.Fatalf("automatic reminder downgraded delivered=unknown: nudge=%+v sendOnce=%d", n, sendOnceCalls.Load())
		}
		key, retryAt = n.LastKey, n.NextAt
		if err := rolepipeline.SelfHealReceiptMissing(ctx, h, h.doc, retryAt); err != nil {
			t.Fatalf("probe unseen failed: %v", err)
		}
		if h.doc.ReceiptNudge.Delivery != proto.SessionDeliveryNotSent || !h.doc.ReceiptNudge.RetryUnseen || echoCalls.Load() != 1 {
			t.Fatalf("automatic reminder did not arm RetryUnseen after EchoKnownUnseen: %+v echoes=%d", h.doc.ReceiptNudge, echoCalls.Load())
		}
		if err := rolepipeline.SelfHealReceiptMissing(ctx, h, h.doc, h.doc.ReceiptNudge.NextAt); err != nil {
			t.Fatalf("guarded unseen retry failed: %v", err)
		}
	} else {
		req := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionNudgeReceipt, IdempotencyKey: "manual-unknown"}
		if _, _, err := rolepipeline.Recover(ctx, host, "task", req, now); err == nil || len(h.doc.RecoveryOps) != 1 {
			t.Fatalf("manual reminder: err=%v ops=%+v", err, h.doc.RecoveryOps)
		}
		op := h.doc.RecoveryOps[0]
		if op.NudgeDelivery != proto.SessionDeliveryUnknown || !op.NudgeSubmitted || !op.Pending || sendOnceCalls.Load() != 1 {
			t.Fatalf("manual reminder downgraded delivered=unknown: op=%+v sendOnce=%d", op, sendOnceCalls.Load())
		}
		key, retryAt = op.EffectKey, op.NudgeRetryAt
		if err := rolepipeline.ReconcileRecovery(ctx, host, "task", retryAt); err != nil {
			t.Fatalf("manual reconcile after EchoKnownUnseen failed: %v", err)
		}
	}
	n := h.doc.ReceiptNudge
	if sendOnceCalls.Load() != 1 || echoCalls.Load() != 1 || unseenCalls.Load() != 1 ||
		deliveredKey.Load() == nil || *deliveredKey.Load() != key ||
		n == nil || n.LastKey != key || n.Delivery != proto.SessionDeliveryDelivered {
		t.Fatalf("recovery after delivered=unknown offline failed: sendOnce=%d echoes=%d unseen=%d key=%q receipt=%+v",
			sendOnceCalls.Load(), echoCalls.Load(), unseenCalls.Load(), key, n)
	}
}

func checkRefusedReminder(t *testing.T, kind string, connect func(*testing.T, func(context.Context, string, json.RawMessage) (any, error)) (
	func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error), func(context.Context) error, func())) {
	t.Helper()
	var sent atomic.Int32
	var received atomic.Pointer[string]
	call, pause, resume := connect(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			t.Errorf("unexpected node method %q", method)
			return nil, errors.New("old node has no such method")
		}
		var message struct {
			Session string `json:"session_id"`
			Key     string `json:"client_msg_id"`
		}
		if err := json.Unmarshal(raw, &message); err != nil || message.Session != "worker" || message.Key == "" {
			t.Errorf("bad reminder: %s", raw)
		}
		received.Store(&message.Key)
		sent.Add(1)
		return proto.SessionSendReceipt{OK: true}, nil
	})
	ctx, now := t.Context(), time.Now().UTC()
	h := &reminderDevice{ctx: ctx, call: call, doc: &assistantwire.RolePipeline{
		TodoID: "task", State: assistantwire.RolePipelineRunning, Revision: 1, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute),
		Stages:        []assistantwire.RolePipelineStage{{ID: "review", Kind: assistantwire.RoleStageReview, Role: "@review"}},
		StageSessions: []assistantwire.RolePipelineStageSession{{MachineID: "m1", SessionID: "worker", At: now.Add(-time.Hour)}},
	}}
	host := rolepipeline.NewRouteHost()
	host.LoadFn = func(ctx context.Context, _ string) (*assistantwire.RolePipeline, error) { return h.Load(ctx) }
	host.SaveFn = h.Save
	host.LangFn = func(context.Context) string { return "en" }
	host.TaskFactsFn = func(context.Context, string) rolepipeline.TaskFacts { return rolepipeline.TaskFacts{} }
	host.SessionsFn = func(ctx context.Context, _ string, p *assistantwire.RolePipeline) ([]proto.Session, bool) {
		return h.StageSessions(ctx, p)
	}
	host.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, at time.Time) error {
		return rolepipeline.NudgeReceiptFor(ctx, id, op, "en", at, h, host.LoadFn)
	}
	if err := pause(ctx); err != nil {
		t.Fatal(err)
	}
	var key string
	var retry time.Time
	if kind == "automatic" {
		if err := rolepipeline.SelfHealReceiptMissing(ctx, h, h.doc, now); err != nil {
			t.Fatal(err)
		}
		n := h.doc.ReceiptNudge
		if n == nil || n.Dispatching || n.Delivery != proto.SessionDeliveryNotSent || n.Attempts != 0 || n.Count != 0 {
			t.Fatalf("paused automatic reminder: %+v", n)
		}
		key, retry = n.LastKey, n.NextAt
	} else {
		req := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionNudgeReceipt, IdempotencyKey: "manual"}
		if _, _, err := rolepipeline.Recover(ctx, host, "task", req, now); !errors.Is(err, rpc.ErrNotSent) || len(h.doc.RecoveryOps) != 1 {
			t.Fatalf("manual reminder: %v, %+v", err, h.doc.RecoveryOps)
		}
		op := h.doc.RecoveryOps[0]
		if op.NudgeDispatching || op.NudgeSubmitted || op.NudgeDelivery != proto.SessionDeliveryNotSent || op.NudgeAttempts != 0 || !op.Pending || h.doc.ReceiptNudge != nil {
			t.Fatalf("paused manual reminder: %+v", op)
		}
		key, retry = op.EffectKey, op.NudgeRetryAt
	}
	if key == "" || len(h.keys) != 1 || h.keys[0] != key || sent.Load() != 0 {
		t.Fatalf("paused: key=%q attempts=%v writes=%d", key, h.keys, sent.Load())
	}
	resume()
	var err error
	if kind == "automatic" {
		err = rolepipeline.SelfHealReceiptMissing(ctx, h, h.doc, retry)
	} else {
		err = rolepipeline.ReconcileRecovery(ctx, host, "task", retry)
	}
	n := h.doc.ReceiptNudge
	if err != nil || len(h.keys) != 2 || h.keys[1] != key || sent.Load() != 1 || *received.Load() != key ||
		n == nil || n.LastKey != key || n.Attempts != 1 || n.Count != 1 || n.Delivery != proto.SessionDeliveryDelivered {
		t.Fatalf("resumed: err=%v keys=%v writes=%d receipt=%+v", err, h.keys, sent.Load(), n)
	}
}
