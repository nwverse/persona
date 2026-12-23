package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A write can fail before leaving the hub, enter a device queue, or reach
// the transcript. Keep calls, queue entries and echo probes independent.
type reminderNode struct {
	*selfHealHost
	reply          proto.SessionSendReceipt
	writeErr       error
	echo           proto.SessionEchoState
	methods, keys  []string
	checks, writes int
	afterSubmit    func()
}

func (h *reminderNode) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	saved, err := h.selfHealHost.Save(ctx, p, expected, now)
	if err == nil && h.afterSubmit != nil && len(saved.RecoveryOps) > 0 && saved.RecoveryOps[0].NudgeDelivery == proto.SessionDeliverySubmitted {
		h.afterSubmit()
		h.afterSubmit = nil
	}
	return saved, err
}

func (h *reminderNode) CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}
func (h *reminderNode) Call(_ context.Context, machine, method string, params, out any) error {
	if machine != "box" {
		return errors.New("wrong reminder machine")
	}
	switch method {
	case proto.MethodSessionEchoStatus:
		h.checks++
		in := params.(proto.SessionEchoParams)
		if in.SessionID != "s1" || len(h.keys) == 0 || string(in.ClientMsgID) != h.keys[0] {
			return errors.New("wrong reminder echo key")
		}
		*out.(*proto.SessionEchoStatus) = proto.SessionEchoStatus{State: h.echo}
		return nil
	case assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen:
		data := params.(map[string]any)
		key := data["client_msg_id"].(string)
		h.methods = append(h.methods, method)
		h.keys = append(h.keys, key)
		if data["session_id"] != "s1" || key == "" {
			return errors.New("wrong reminder target")
		}
		p, _ := h.load()
		if n := currentNudge(p); n == nil || n.LastKey != key || n.Delivery != proto.SessionDeliverySubmitted {
			if len(p.RecoveryOps) == 0 || p.RecoveryOps[0].EffectKey != key || p.RecoveryOps[0].NudgeDelivery != proto.SessionDeliverySubmitted {
				return errors.New("reminder sent before saving submission")
			}
		}
		if h.writeErr != nil {
			return h.writeErr
		}
		if h.reply.Delivered != "none" {
			h.writes++
		}
		*out.(*proto.SessionSendReceipt) = h.reply
		return nil
	}
	return errors.New("unexpected reminder RPC")
}

func (h *reminderNode) restart(t *testing.T) {
	t.Helper()
	p, _ := h.load()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot assistantwire.RolePipeline
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	h.testCASStore = &testCASStore{doc: snapshot, rev: snapshot.Revision}
}

func (h *reminderNode) poll(t *testing.T, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	ctx := t.Context()
	p, _ := h.load()
	PollPending(ctx, Outstanding(map[string]*assistantwire.RolePipeline{"t1": p}), now,
		func(string) (TaskFacts, bool) { return h.TaskFactsFor(ctx), true },
		func(ctx context.Context, _ string, doc *assistantwire.RolePipeline, at time.Time) error {
			return ReconcileDelivery(ctx, h, doc, at)
		}, func(context.Context, string, time.Time) error { return nil }, t.Errorf)
	cur, _ := h.load()
	return cur
}

func manualNode(t *testing.T, now time.Time) (*assistantwire.RolePipeline, *reminderNode, *routeHostAdapter) {
	t.Helper()
	p, dev, h := manualNudgeFixture(t, now)
	node := &reminderNode{selfHealHost: dev, reply: proto.SessionSendReceipt{OK: true}}
	h.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, at time.Time) error {
		return NudgeReceiptFor(ctx, id, op, "en", at, node, h.LoadFn)
	}
	return p, node, h
}

func TestManualNudgeExplicitNotSentRetriesOriginalKeyWithoutEcho(t *testing.T) {
	for _, failure := range []error{rpc.ErrNotSent, rpc.ErrNotWritten, assistantwire.ErrNoDevice} {
		t.Run(failure.Error(), func(t *testing.T) {
			now := time.Now().UTC()
			p, node, h := manualNode(t, now)
			node.writeErr = failure
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, failure) {
				t.Fatalf("failed write returned %v", err)
			}
			node.restart(t)
			cur, _ := node.load()
			op := cur.RecoveryOps[0]
			if op.NudgeSubmitted || op.NudgeDelivery != proto.SessionDeliveryNotSent || !op.Pending || op.Stale ||
				!op.NudgeRetryAt.Equal(now.Add(ReceiptNudgeDelay)) || op.NudgeAttempts != 1 || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) {
				t.Fatalf("unsent reminder did not preserve escalation and backoff: %+v", cur)
			}
			node.writeErr = nil
			if err := ReconcileRecovery(t.Context(), h, "t1", op.NudgeRetryAt.Add(-time.Nanosecond)); err != nil || len(node.keys) != 1 {
				t.Fatalf("early retry: %v", err)
			}
			if err := ReconcileRecovery(t.Context(), h, "t1", op.NudgeRetryAt); err != nil {
				t.Fatal(err)
			}
			cur, replayed, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), op.NudgeRetryAt.Add(time.Second))
			if err != nil || !replayed || HasPendingRecovery(cur) || node.writes != 1 || node.checks != 0 ||
				!slices.Equal(node.keys, []string{op.EffectKey, op.EffectKey}) || !slices.Equal(node.methods, []string{assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSend}) ||
				cur.ReceiptNudge.SentAt.IsZero() || cur.RecoveryOps[0].NudgeDelivery != proto.SessionDeliveryDelivered {
				t.Fatalf("replay after explicit failure: writes=%d probes=%d keys=%v methods=%v err=%v", node.writes, node.checks, node.keys, node.methods, err)
			}
		})
	}
}

func TestManualNudgeRechecksHoldAfterSubmissionSave(t *testing.T) {
	now := time.Now().UTC()
	p, node, host := manualNode(t, now)
	node.afterSubmit = func() { node.facts.Waiting = true }
	if _, _, err := Recover(t.Context(), host, "t1", manualNudgeRequest(), now); err == nil {
		t.Fatal("a hold landed before the send")
	}
	cur, _ := node.load()
	op := cur.RecoveryOps[0]
	if node.afterSubmit != nil || len(node.keys) != 0 || node.writes != 0 || node.checks != 0 || op.NudgeAttempts != 0 || !op.Stale ||
		op.NudgeDelivery != proto.SessionDeliveryNotSent || op.NudgeSubmitted || cur.State != p.State || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) {
		t.Fatalf("blocked reminder spent its real send budget or changed the escalation: %+v, keys=%v", op, node.keys)
	}
}

func TestManualNudgeRefusalAndExhaustionReleaseOwnership(t *testing.T) {
	for _, kind := range []string{"not sent", "rejected", "error refusal"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Now().UTC()
			p, node, h := manualNode(t, now)
			want := 1
			switch kind {
			case "not sent":
				node.writeErr = rpc.ErrNotSent
				want = receiptNudgeAttemptsMax
			case "rejected":
				node.reply = proto.SessionSendReceipt{Delivered: "none"}
			default:
				node.writeErr = &rpc.Error{Code: "refused", Data: json.RawMessage(`{"delivered":"none"}`)}
			}
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); err == nil {
				t.Fatal("failed reminder reported success")
			}
			for i := 1; i < want; i++ {
				node.restart(t)
				cur, _ := node.load()
				op := cur.RecoveryOps[0]
				if !op.Pending || op.NudgeSubmitted || op.NudgeAttempts != i || op.NudgeRetryAt.Sub(now) != ReceiptNudgeDelay*time.Duration(i) {
					t.Fatalf("lost retry budget: %+v", op)
				}
				now = op.NudgeRetryAt
				if err := ReconcileRecovery(t.Context(), h, "t1", now); !errors.Is(err, rpc.ErrNotSent) {
					t.Fatalf("retry: %v", err)
				}
			}
			cur, _ := node.load()
			op := cur.RecoveryOps[0]
			if HasPendingRecovery(cur) || pendingManualNudge(cur) || !op.Stale || op.NudgeSubmitted || !op.NudgeRetryAt.IsZero() || node.checks != 0 || node.writes != 0 || len(node.keys) != want ||
				!reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) || cur.State != p.State {
				t.Fatalf("failed operation retained ownership or consumed a reminder: %+v", op)
			}
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now.Add(time.Hour)); err == nil || len(node.keys) != want {
				t.Fatalf("stale replay revived the rejected send: %v", err)
			}
		})
	}
}

func TestReceiptNudgeQueuedUntilExactEchoAcrossRestart(t *testing.T) {
	for _, kind := range []string{"queued", "held", "compact", "waiting"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Now().UTC()
			p := stoppedStagePipeline(t, now)
			node := &reminderNode{selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p), known: true, sessions: idleSession()}}
			node.reply = proto.SessionSendReceipt{OK: true, Queued: kind == "queued", Held: kind == "held", Compact: kind == "compact", Waits: kind == "waiting"}
			queued := node.poll(t, now)
			n := queued.ReceiptNudge
			if n == nil || n.Delivery != proto.SessionDeliveryQueued || !n.SentAt.IsZero() || n.Count != 1 || n.Attempts != 1 || node.writes != 1 || n.LastKey != node.keys[0] {
				t.Fatalf("queue incorrectly settled: writes=%d nudge=%+v", node.writes, n)
			}
			if manualNudgeAllowed(queued, TaskFacts{ReceiptMissing: true}) {
				t.Fatal("manual reminder can replace an acknowledged queue entry")
			}
			node.restart(t)
			node.poll(t, n.NextAt.Add(-time.Nanosecond))
			if node.checks != 0 {
				t.Fatal("probe bypassed backoff")
			}
			for i := range receiptNudgeAttemptsMax + 2 {
				node.echo = proto.EchoKnownUnseen
				if i%2 == 0 {
					node.echo = proto.EchoUnknown
				}
				if i > 1 {
					node.facts.Waiting = true
					node.sessions[0].State = proto.StateWorking
				}
				now = n.NextAt
				cur := node.poll(t, now)
				n = cur.ReceiptNudge
				if n.Delivery != proto.SessionDeliveryQueued || !n.SentAt.IsZero() || n.Escalated || n.Count != 1 || n.Attempts != 1 || n.LastKey != node.keys[0] ||
					len(node.keys) != 1 || node.writes != 1 || node.checks != i+1 || !n.NextAt.After(now) {
					t.Fatalf("queued reminder consumed an attempt or changed keys: %+v checks=%d sends=%d", n, node.checks, node.writes)
				}
			}
			node.restart(t)
			now = n.NextAt
			node.echo = proto.EchoSeen
			cur := node.poll(t, now)
			n = cur.ReceiptNudge
			if n.Delivery != proto.SessionDeliveryDelivered || !n.SentAt.Equal(now) || !n.NextAt.Equal(now.Add(ReceiptNudgeDelay)) || n.LastKey != node.keys[0] ||
				len(node.keys) != 1 || node.writes != 1 || node.checks != receiptNudgeAttemptsMax+3 {
				t.Fatalf("exact echo did not settle one reminder: %+v", n)
			}
			if err := SelfHealReceiptMissing(t.Context(), node, queued, now.Add(time.Hour)); err != nil || node.writes != 1 || node.checks != receiptNudgeAttemptsMax+3 {
				t.Fatalf("old timer re-used a settled key: %v", err)
			}
		})
	}
}

func TestManualNudgeQueuedKnownUnseenOnlyProbes(t *testing.T) {
	now := time.Now().UTC()
	p, node, h := manualNode(t, now)
	node.reply.Queued = true
	node.echo = proto.EchoKnownUnseen
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrConflict) {
		t.Fatalf("queued reply: %v", err)
	}
	node.restart(t)
	queued, _ := node.load()
	if err := ReconcileRecovery(t.Context(), h, "t1", queued.RecoveryOps[0].NudgeRetryAt); !errors.Is(err, ErrConflict) {
		t.Fatalf("unseen queue reply: %v", err)
	}
	waiting, _ := node.load()
	op := waiting.RecoveryOps[0]
	if !op.Pending || op.NudgeDelivery != proto.SessionDeliveryQueued || op.NudgeAttempts != 1 || !reflect.DeepEqual(waiting.ReceiptNudge, p.ReceiptNudge) || len(node.keys) != 1 || node.checks != 1 {
		t.Fatalf("queue was retried or marked delivered: %+v", op)
	}
	node.echo = proto.EchoSeen
	h.TaskFactsFn = func(context.Context, string) TaskFacts { return TaskFacts{ReadFailed: true} }
	if err := ReconcileRecovery(t.Context(), h, "t1", op.NudgeRetryAt); err != nil {
		t.Fatal(err)
	}
	cur, _ := node.load()
	if node.writes != 1 || node.checks != 2 || len(node.keys) != 1 || HasPendingRecovery(cur) || cur.ReceiptNudge.SentAt.IsZero() || cur.ReceiptNudge.LastKey != op.EffectKey {
		t.Fatalf("confirmation depended on new send eligibility: %+v", cur)
	}
}

func TestReceiptNudgeUnknownRequiresGuardedRetryAfterRestart(t *testing.T) {
	now := time.Now().UTC()
	node := &reminderNode{
		selfHealHost: &selfHealHost{testCASStore: newTestCASStore(stoppedStagePipeline(t, now)), known: true, sessions: idleSession()},
		writeErr:     errors.New("lost connection"),
		reply:        proto.SessionSendReceipt{OK: true},
	}
	p := node.poll(t, now)
	first := p.ReceiptNudge
	if first.Delivery != proto.SessionDeliveryUnknown || !first.SentAt.IsZero() || len(node.keys) != 1 {
		t.Fatalf("lost reply: %+v", first)
	}
	node.restart(t)
	node.echo = proto.EchoKnownUnseen
	node.facts.Waiting = true
	p = node.poll(t, first.NextAt)
	if p.ReceiptNudge.Delivery != proto.SessionDeliveryNotSent || !p.ReceiptNudge.RetryUnseen || node.checks != 1 || len(node.keys) != 1 {
		t.Fatalf("expected probe only: %+v", p)
	}
	node.restart(t)
	node.poll(t, p.ReceiptNudge.NextAt)
	if len(node.keys) != 1 {
		t.Fatal("guarded retry ignored external wait")
	}
	node.facts.Waiting = false
	node.writeErr = rpc.ErrNotSent
	p = node.poll(t, p.ReceiptNudge.NextAt)
	if p.ReceiptNudge.Delivery != proto.SessionDeliveryNotSent || !p.ReceiptNudge.RetryUnseen || p.ReceiptNudge.Attempts != 2 {
		t.Fatalf("retry lost its guard: %+v", p.ReceiptNudge)
	}
	node.restart(t)
	node.writeErr = nil
	p = node.poll(t, p.ReceiptNudge.NextAt)
	if p.ReceiptNudge.Delivery != proto.SessionDeliveryDelivered || p.ReceiptNudge.SentAt.IsZero() || node.writes != 1 ||
		!slices.Equal(node.keys, []string{first.LastKey, first.LastKey, first.LastKey}) ||
		!slices.Equal(node.methods, []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen, proto.MethodSessionSendUnseen}) {
		t.Fatalf("unconfirmed retry: %+v calls=%v keys=%v", p.ReceiptNudge, node.methods, node.keys)
	}
}
