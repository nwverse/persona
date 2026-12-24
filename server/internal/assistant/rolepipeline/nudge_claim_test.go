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

// Faults run after the document has actually committed. A manager restart
// preserves the hub's admission ledger and discards local task observations.
type fencedReminder struct {
	*reminderNode
	afterClaim                       func(*assistantwire.RolePipeline)
	afterSave                        func(*assistantwire.RolePipeline)
	preparedCut, failWrites, inDoubt bool
	failedWrites, admissions         int
	admissionErr                     error
}

func (h *fencedReminder) Load(ctx context.Context) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) {
		return nil, nil
	}
	return h.reminderNode.Load(ctx)
}

func (h *fencedReminder) Save(ctx context.Context, p *assistantwire.RolePipeline, rev int64, now time.Time) (*assistantwire.RolePipeline, error) {
	if h.failWrites {
		h.failedWrites++
		return nil, errors.New("store unavailable until restart")
	}
	saved, err := h.reminderNode.Save(ctx, p, rev, now)
	if err != nil {
		return nil, err
	}
	if h.afterSave != nil {
		h.afterSave(saved)
	}
	claimed := saved.ReceiptNudge != nil && saved.ReceiptNudge.Dispatching
	if len(saved.RecoveryOps) != 0 {
		op := saved.RecoveryOps[0]
		if h.preparedCut && !op.ClaimedAt.IsZero() && op.NudgeDelivery == proto.SessionDeliveryPrepared && !op.NudgeDispatching {
			h.preparedCut = false
			return nil, errors.New("lost preparation acknowledgement")
		}
		claimed = op.NudgeDispatching
	}
	if claimed && h.afterClaim != nil {
		f := h.afterClaim
		h.afterClaim = nil
		f(Clone(saved))
	}
	return saved, nil
}

func (h *fencedReminder) Call(ctx context.Context, machine, method string, params, out any) error {
	if method == assistantwire.DeviceSessionSendOnce {
		if h.admissionErr != nil {
			return h.admissionErr
		}
		h.admissions++
		key := params.(map[string]any)["client_msg_id"].(string)
		if slices.Contains(h.keys, key) {
			if h.inDoubt {
				return &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Data: json.RawMessage(`{"delivered":"unknown"}`)}
			}
			return json.Unmarshal([]byte(`{"sent_before":true}`), out)
		}
	}
	return h.reminderNode.Call(ctx, machine, method, params, out)
}

func (h *fencedReminder) restartManager(t *testing.T) *assistantwire.RolePipeline {
	t.Helper()
	h.restart(t)
	h.off, h.facts, h.failWrites = false, TaskFacts{}, false
	p, _ := h.load()
	return p
}

func manualFencedReminder(t *testing.T, now time.Time) (*assistantwire.RolePipeline, *fencedReminder, *routeHostAdapter) {
	t.Helper()
	p, node, route := manualNode(t, now)
	h := &fencedReminder{reminderNode: node}
	route.LoadFn = func(ctx context.Context, _ string) (*assistantwire.RolePipeline, error) { return h.Load(ctx) }
	route.SaveFn = h.Save
	route.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, at time.Time) error {
		return NudgeReceiptFor(ctx, id, op, "en", at, h, route.LoadFn)
	}
	return p, h, route
}

func TestReceiptNudgeRechecksAfterFinalCAS(t *testing.T) {
	for _, cut := range []string{"wait", "decision", "read failed", "disabled", "cancelled", "takeover", "new claim", "refund unavailable"} {
		t.Run(cut, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			p := stoppedStagePipeline(t, now)
			_, h, _ := manualFencedReminder(t, now)
			h.testCASStore = newTestCASStore(p)
			var concurrent *assistantwire.RolePipeline
			h.afterClaim = func(latest *assistantwire.RolePipeline) {
				if n := latest.ReceiptNudge; n.Count != 0 || n.Attempts != 0 || n.Delivery != proto.SessionDeliveryPrepared {
					t.Fatalf("preflight charged a send: %+v", n)
				}
				switch cut {
				case "wait":
					h.facts.Waiting = true
				case "decision":
					h.facts.DecisionOpen = true
				case "read failed":
					h.facts.ReadFailed = true
				case "disabled":
					h.off = true
				case "refund unavailable":
					h.failWrites, h.facts.Waiting = true, true
				default:
					switch cut {
					case "cancelled":
						latest.State, latest.ReceiptNudge = assistantwire.RolePipelineCancelled, nil
					case "takeover":
						latest.HandedOffToSupervisor, latest.ReceiptNudge = true, nil
					case "new claim":
						latest.ReceiptNudge.LastKey = "another-writer"
					}
					var err error
					concurrent, err = h.save(latest, latest.Revision, now)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil {
				t.Fatal(err)
			}
			if h.afterClaim != nil || h.admissions != 0 || h.writes != 0 || h.checks != 0 || len(h.keys) != 0 {
				t.Fatalf("late gate missed: admissions=%d sends=%v checks=%d", h.admissions, h.keys, h.checks)
			}
			cur := h.restartManager(t)
			if concurrent != nil {
				if !reflect.DeepEqual(cur, concurrent) {
					t.Fatal("compensation overwrote the concurrent writer")
				}
				if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil || h.admissions != 0 {
					t.Fatalf("stale sweep sent after a concurrent change: %v", err)
				}
				return
			}
			n := cur.ReceiptNudge
			if n == nil || n.Count != 0 || n.Attempts != 0 || n.Escalated || !n.SentAt.IsZero() || n.Delivery != proto.SessionDeliveryPrepared ||
				n.Dispatching != (cut == "refund unavailable") || (h.failedWrites > 0) != (cut == "refund unavailable") {
				t.Fatalf("wrong uncharged reservation: %+v failures=%d", n, h.failedWrites)
			}
			if err := SelfHealReceiptMissing(t.Context(), h, cur, n.NextAt); err != nil {
				t.Fatal(err)
			}
			done, _ := h.load()
			if got := done.ReceiptNudge; got.Count != 1 || got.Attempts != 1 || got.Dispatching || got.SentAt.IsZero() ||
				h.admissions != 1 || h.writes != 1 || !slices.Equal(h.keys, []string{n.LastKey}) {
				t.Fatalf("bad retry after restart: %+v sends=%v", got, h.keys)
			}
		})
	}
}

func TestManualNudgeUnsubmittedClaimSurvivesRestart(t *testing.T) {
	for _, cut := range []string{"prepared", "disabled", "refund unavailable"} {
		t.Run(cut, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			before, h, route := manualFencedReminder(t, now)
			if cut == "prepared" {
				h.preparedCut = true
			} else {
				h.afterClaim = func(saved *assistantwire.RolePipeline) {
					op := saved.RecoveryOps[0]
					if op.NudgeAttempts != 0 || op.NudgeDelivery != proto.SessionDeliveryPrepared || op.NudgeSubmitted {
						t.Fatalf("unsubmitted attempt charged: %+v", op)
					}
					if cut == "disabled" {
						h.off = true
					} else {
						h.failWrites, h.facts.ReadFailed = true, true
					}
				}
			}
			if _, _, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now); err == nil {
				t.Fatal("interrupted claim reported success")
			}
			cur := h.restartManager(t)
			op := cur.RecoveryOps[0]
			if h.afterClaim != nil || h.preparedCut || h.admissions != 0 || h.writes != 0 || h.checks != 0 || len(h.keys) != 0 ||
				!op.Pending || op.Stale || op.EffectKey == "" || op.NudgeSubmitted || op.NudgeDelivery.AwaitingReceipt() || op.NudgeAttempts != 0 ||
				op.NudgeDispatching != (cut == "refund unavailable") || (h.failedWrites > 0) != (cut == "refund unavailable") ||
				cur.State != before.State || !reflect.DeepEqual(cur.ReceiptNudge, before.ReceiptNudge) {
				t.Fatalf("false submission: %+v writes=%d sends=%v", op, h.failedWrites, h.keys)
			}
			if err := ReconcileRecovery(t.Context(), route, "t1", op.NudgeRetryAt); err != nil {
				t.Fatal(err)
			}
			h.restartManager(t)
			done, replay, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), op.NudgeRetryAt.Add(time.Second))
			wantProbes := 0
			if op.NudgeDispatching {
				wantProbes = 1
			}
			if err != nil || !replay || HasPendingRecovery(done) || done.RecoveryOps[0].NudgeAttempts != 1 || done.RecoveryOps[0].NudgeDispatching ||
				done.ReceiptNudge.Count != 1 || done.ReceiptNudge.LastKey != op.EffectKey || done.ReceiptNudge.SentAt.IsZero() ||
				h.checks != wantProbes || h.admissions != 1 || h.writes != 1 || !slices.Equal(h.keys, []string{op.EffectKey}) {
				t.Fatalf("replay failed: %v replay=%v admissions=%d sends=%v state=%+v", err, replay, h.admissions, h.keys, done)
			}
		})
	}
}

// If the worker accepted the first RPC but saving its outcome failed,
// replaying the reservation must stop at the hub's guard. A hub admission
// (even one marked delivered) does not prove the worker consumed a queue.
func TestReceiptNudgeLostLocalReceiptUsesHubGuard(t *testing.T) {
	for _, lane := range []string{"manual", "automatic"} {
		for _, state := range []string{"sent before", "sending"} {
			t.Run(lane+"/"+state, func(t *testing.T) {
				now := time.Now().UTC().Add(time.Hour)
				_, h, route := manualFencedReminder(t, now)
				h.afterClaim = func(*assistantwire.RolePipeline) { h.failWrites = true }
				h.inDoubt = state == "sending"
				if lane == "automatic" {
					p := stoppedStagePipeline(t, now)
					h.testCASStore = newTestCASStore(p)
					if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil {
						t.Fatal(err)
					}
				} else if _, _, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now); err == nil {
					t.Fatal("lost receipt reported success")
				}
				if h.failedWrites == 0 || len(h.keys) != 1 || h.writes != 1 || h.admissions != 1 {
					t.Fatalf("missing first write: attempts=%v writes=%d admissions=%d", h.keys, h.writes, h.admissions)
				}
				key := h.keys[0]
				// This restart cannot reach the hub. Its local refusal must
				// not turn the previous worker write into a fresh attempt.
				p := h.restartManager(t)
				h.admissionErr = rpc.ErrNotWritten
				if lane == "automatic" {
					if err := SelfHealReceiptMissing(t.Context(), h, p, p.ReceiptNudge.NextAt); err != nil {
						t.Fatal(err)
					}
					saved, _ := h.load()
					if n := saved.ReceiptNudge; !n.Dispatching || n.LastKey != key || n.Delivery != proto.SessionDeliveryPrepared || n.Attempts != 0 || n.Count != 0 {
						t.Fatalf("lost ambiguous automatic dispatch: %+v", n)
					}
				} else {
					if err := ReconcileRecovery(t.Context(), route, "t1", p.RecoveryOps[0].NudgeRetryAt); err == nil {
						t.Fatal("failed re-admission reported success")
					}
					saved, _ := h.load()
					if op := saved.RecoveryOps[0]; !op.Pending || op.Stale || !op.NudgeDispatching || op.EffectKey != key || op.NudgeDelivery != proto.SessionDeliveryPrepared || op.NudgeAttempts != 0 {
						t.Fatalf("lost ambiguous manual dispatch: %+v", op)
					}
				}
				if h.admissions != 1 || h.writes != 1 || h.checks != 1 {
					t.Fatalf("local failure reached the hub: admissions=%d writes=%d probes=%d", h.admissions, h.writes, h.checks)
				}
				h.admissionErr = nil
				for _, echo := range []proto.SessionEchoState{proto.EchoUnknown, proto.EchoKnownUnseen, proto.EchoSeen} {
					p := h.restartManager(t)
					h.echo = echo
					confirmed := echo == proto.EchoSeen
					if lane == "automatic" {
						if err := SelfHealReceiptMissing(t.Context(), h, p, p.ReceiptNudge.NextAt); err != nil {
							t.Fatal(err)
						}
					} else {
						err := ReconcileRecovery(t.Context(), route, "t1", p.RecoveryOps[0].NudgeRetryAt)
						if confirmed && err != nil || !confirmed && !errors.Is(err, ErrConflict) {
							t.Fatalf("recovery at %s: %v", echo, err)
						}
					}
					cur, _ := h.load()
					n := cur.ReceiptNudge
					if n == nil || n.SentAt.IsZero() == confirmed || h.writes != 1 || h.admissions != 2 || !slices.Equal(h.keys, []string{key}) {
						t.Fatalf("lost receipt at %s: sends=%v hub calls=%d nudge=%+v", echo, h.keys, h.admissions, n)
					}
					if confirmed && (n.LastKey != key || n.Count != 1 || n.Attempts != 1 || HasPendingRecovery(cur) || h.checks != 4) {
						t.Fatalf("confirmation did not settle the original input: %+v checks=%d", n, h.checks)
					}
				}
			})
		}
	}
}

// Earlier managers used session.send without a durable hub claim. Their
// unconfirmed attempts must never be replayed through a fresh send-once key.
func TestReceiptNudgeLegacySubmissionRequiresEcho(t *testing.T) {
	for _, state := range []proto.SessionDeliveryState{proto.SessionDeliverySubmitted, proto.SessionDeliveryUnknown} {
		for _, lane := range []string{"manual", "automatic"} {
			t.Run(lane+"/"+string(state), func(t *testing.T) {
				now := time.Now().UTC().Add(time.Hour)
				p, h, route := manualFencedReminder(t, now)
				const key = "preexisting-reminder"
				h.keys = []string{key}
				if lane == "manual" {
					op := newRecoveryOp(p, manualNudgeRequest(), RecoveryResult{EffectKey: key}, nil, now)
					op.NudgeDelivery, op.NudgeSubmitted, op.NudgeAttempts = state, true, 1
					recordPendingRecovery(p, op)
				} else {
					p.State = assistantwire.RolePipelineRunning
					p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{
						Round: 1, MachineID: "box", SessionID: "s1", LastKey: key, Count: 1, Attempts: 1, Delivery: state,
					}
				}
				h.testCASStore = newTestCASStore(p)
				for i, echo := range []proto.SessionEchoState{proto.EchoUnknown, proto.EchoSeen} {
					p = h.restartManager(t)
					h.echo = echo
					if lane == "manual" {
						err := ReconcileRecovery(t.Context(), route, "t1", now)
						if i == 0 && !errors.Is(err, ErrConflict) || i == 1 && err != nil {
							t.Fatalf("recovery at %s: %v", echo, err)
						}
					} else if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil {
						t.Fatal(err)
					}
					cur, _ := h.load()
					if h.checks != i+1 || h.writes != 0 || h.admissions != 0 || len(h.keys) != 1 || cur.ReceiptNudge.SentAt.IsZero() != (i == 0) {
						t.Fatalf("old claim at %s: calls=%d checks=%d state=%+v", echo, h.admissions, h.checks, cur.ReceiptNudge)
					}
					now = now.Add(ReceiptNudgeDelay)
				}
			})
		}
	}
}

func TestReceiptNudgePreTransportFailuresNeverCharge(t *testing.T) {
	now := time.Now().UTC().Add(time.Hour)
	node := &reminderNode{
		selfHealHost: &selfHealHost{testCASStore: newTestCASStore(stoppedStagePipeline(t, now)), known: true, sessions: idleSession()},
		reply:        proto.SessionSendReceipt{OK: true},
	}
	for i, failure := range []error{rpc.ErrNotSent, rpc.ErrNotWritten, assistantwire.ErrNoDevice, rpc.ErrNotWritten, rpc.ErrNotSent} {
		node.writeErr = failure
		p := node.poll(t, now)
		n := p.ReceiptNudge
		checks := min(i+1, receiptNudgeCheckBackoffMax)
		if n == nil || n.LastKey == "" || n.Count != 0 || n.Attempts != 0 || !n.LastAt.IsZero() || !n.SentAt.IsZero() ||
			n.Escalated || n.Dispatching || pendingAutomaticNudge(p) || !nudgeScheduled(n) || n.Delivery != proto.SessionDeliveryNotSent ||
			n.DeferredChecks != checks || !n.NextAt.Equal(now.Add(ReceiptNudgeDelay*time.Duration(checks))) ||
			len(node.keys) != i+1 || node.keys[0] != n.LastKey || node.keys[i] != n.LastKey || node.writes != 0 || node.checks != 0 {
			t.Fatalf("unwritten call %d: %+v calls=%v writes=%d probes=%d", i+1, n, node.keys, node.writes, node.checks)
		}
		node.restart(t)
		now = n.NextAt
		node.poll(t, now.Add(-time.Nanosecond))
		if len(node.keys) != i+1 {
			t.Fatalf("retry ignored backoff after restart: %v", node.keys)
		}
	}
	node.writeErr = nil
	n := node.poll(t, now).ReceiptNudge
	if n.Count != 1 || n.Attempts != 1 || n.SentAt.IsZero() || n.DeferredChecks != 0 ||
		n.LastKey != node.keys[0] || node.writes != 1 || node.checks != 0 {
		t.Fatalf("first actual send: %+v calls=%v writes=%d probes=%d", n, node.keys, node.writes, node.checks)
	}
}

func TestReceiptNudgeDispatchProbesWhileHeld(t *testing.T) {
	for _, lane := range []string{"automatic", "manual"} {
		t.Run(lane, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			_, h, route := manualFencedReminder(t, now)
			h.afterClaim = func(*assistantwire.RolePipeline) { h.failWrites = true }
			if lane == "automatic" {
				p := stoppedStagePipeline(t, now)
				h.testCASStore = newTestCASStore(p)
				if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil {
					t.Fatal(err)
				}
			} else if _, _, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now); err == nil {
				t.Fatal("lost settlement reported success")
			}
			if h.failedWrites == 0 || h.admissions != 1 || len(h.keys) != 1 || h.writes != 1 {
				t.Fatalf("missing first write: %+v", h.keys)
			}
			key := h.keys[0]
			p := h.restartManager(t)
			h.facts.Waiting = true
			route.TaskFactsFn = func(context.Context, string) TaskFacts { return h.facts }
			for i, echo := range []proto.SessionEchoState{proto.EchoKnownUnseen, proto.EchoSeen} {
				h.echo = echo
				if lane == "automatic" {
					p = h.poll(t, p.ReceiptNudge.NextAt.Add(time.Duration(i)*ReceiptNudgeDelay))
				} else {
					err := ReconcileRecovery(t.Context(), route, "t1", p.RecoveryOps[0].NudgeRetryAt)
					if i == 0 && !errors.Is(err, ErrConflict) || i == 1 && err != nil {
						t.Fatalf("reconcile at %s: %v", echo, err)
					}
					p, _ = h.load()
				}
				if h.writes != 1 || h.admissions != 1 || len(h.keys) != 1 || h.checks != i+1 || p.ReceiptNudge.SentAt.IsZero() != (i == 0) {
					t.Fatalf("held dispatch at %s: %+v sends=%v probes=%d", echo, p.ReceiptNudge, h.keys, h.checks)
				}
			}
			if n := p.ReceiptNudge; n.LastKey != key || n.Count != 1 || n.Attempts != 1 || n.Dispatching || HasPendingRecovery(p) {
				t.Fatalf("original key did not settle: %+v", p)
			}
		})
	}
}

// An interrupted second reminder may or may not have reached the worker.
// A manual takeover must settle that key exactly once in either case.
func TestManualNudgeAdoptsSecondAutomaticReminderBudget(t *testing.T) {
	for _, path := range []string{"echo", "queued", "guarded retry", "before transport", "new worker block"} {
		t.Run(path, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			_, h, route := manualFencedReminder(t, now)
			h.testCASStore = newTestCASStore(stoppedStagePipeline(t, now))
			advance := func(at time.Time) *assistantwire.RolePipeline {
				t.Helper()
				p, _ := h.load()
				if err := SelfHealReceiptMissing(t.Context(), h, p, at); err != nil {
					t.Fatal(err)
				}
				p, _ = h.load()
				return p
			}
			first := advance(now).ReceiptNudge
			if first.Count != 1 || h.writes != 1 || first.SentAt.IsZero() {
				t.Fatalf("first reminder: %+v writes=%d", first, h.writes)
			}
			now = first.NextAt
			wantAttempts, wantChecks := 1, 1
			if path == "guarded retry" {
				h.writeErr = context.DeadlineExceeded
				now = advance(now).ReceiptNudge.NextAt
				h.writeErr, h.echo = nil, proto.EchoKnownUnseen
				if n := advance(now).ReceiptNudge; !n.RetryUnseen || n.Count != 2 || n.Attempts != 1 {
					t.Fatalf("missing absence proof for the second key: %+v", n)
				}
				wantAttempts, wantChecks = 2, 2
			}
			unwritten := path == "before transport"
			h.afterClaim = func(*assistantwire.RolePipeline) {
				h.failWrites, h.facts.Waiting = true, unwritten
			}
			lost := advance(now).ReceiptNudge
			if unwritten && (h.writes != 1 || h.admissions != 1 || len(h.keys) != 1 || lost.Count != 1 || lost.Attempts != 0) {
				t.Fatalf("late gate charged a send: %+v keys=%v writes=%d", lost, h.keys, h.writes)
			}
			if h.failedWrites == 0 || !lost.Dispatching || !lost.SentAt.IsZero() || lost.LastKey == first.LastKey ||
				!unwritten && (h.writes != 2 || lost.LastKey != h.keys[len(h.keys)-1]) {
				t.Fatalf("second send: %+v keys=%v writes=%d", lost, h.keys, h.writes)
			}
			h.restartManager(t)
			h.echo = proto.EchoSeen
			wantAdmissions := h.admissions
			queued := path == "queued" || path == "new worker block"
			if unwritten {
				h.echo = proto.EchoKnownUnseen
				wantAdmissions++
			} else if queued {
				h.echo = proto.EchoUnknown
				wantAdmissions++
				wantChecks++
			}
			now = now.Add(time.Second)
			_, _, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now)
			blockedAt := now.Add(time.Second)
			if queued {
				waiting := h.restartManager(t)
				pending := waiting.RecoveryOps[0]
				if !errors.Is(err, ErrConflict) || pending.NudgeDelivery != proto.SessionDeliveryQueued || pending.EffectKey != lost.LastKey {
					t.Fatalf("lost queued adoption: %+v err=%v", pending, err)
				}
				if path == "new worker block" {
					in := assistantwire.RolePipelineReceipt{StageIndex: waiting.Current, Kind: assistantwire.RoleReceiptBlocked}
					if _, err := Decide(waiting, in, blockedAt); err != nil {
						t.Fatal(err)
					}
					if _, err := h.save(waiting, waiting.Revision, blockedAt); err != nil {
						t.Fatal(err)
					}
				}
				now, h.echo = pending.NudgeRetryAt, proto.EchoSeen
				err = ReconcileRecovery(t.Context(), route, "t1", now)
			}
			if err != nil {
				t.Fatal(err)
			}
			settled := h.restartManager(t)
			n, op := settled.ReceiptNudge, settled.RecoveryOps[0]
			if n.Count != 2 || n.Count != n.Max || n.Attempts != wantAttempts || n.LastKey != lost.LastKey ||
				n.Dispatching || !n.SentAt.Equal(now) || !n.NextAt.Equal(now.Add(ReceiptNudgeDelay)) ||
				op.Pending || op.EffectKey != lost.LastKey || op.NudgeAttempts != wantAttempts || h.checks != wantChecks {
				t.Fatalf("adopted budget: %+v operation=%+v probes=%d", n, op, h.checks)
			}
			replay, replayed, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now.Add(time.Second))
			if err != nil || !replayed || replay.Revision != settled.Revision || replay.ReceiptNudge.Count != 2 || h.checks != wantChecks {
				t.Fatalf("confirmation replay changed the budget: replayed=%v err=%v probes=%d", replayed, err, h.checks)
			}
			if early := advance(n.NextAt.Add(-time.Nanosecond)); early.Revision != settled.Revision || early.ReceiptNudge.Escalated {
				t.Fatalf("quiet period ended early: %+v", early.ReceiptNudge)
			}
			deadline := n.NextAt
			if path == "echo" {
				h.facts.Waiting = true
				if held := advance(deadline); held.Revision != settled.Revision || held.ReceiptNudge.Escalated {
					t.Fatalf("escalated during an external wait: %+v", held.ReceiptNudge)
				}
				h.facts.Waiting = false
				deadline = deadline.Add(time.Minute)
			}
			done := advance(deadline)
			if done.State != assistantwire.RolePipelineNeedsUser || done.ReceiptNudge.Count != 2 || h.writes != 2 ||
				h.admissions != wantAdmissions || len(h.keys) != wantAttempts+1 || h.keys[len(h.keys)-1] != lost.LastKey {
				t.Fatalf("unexpected third send: %+v keys=%v writes=%d admissions=%d", done.ReceiptNudge, h.keys, h.writes, h.admissions)
			}
			if path == "new worker block" {
				if done.ReceiptNudge.Escalated || done.Revision != settled.Revision || !done.BlockedAt.Equal(blockedAt) {
					t.Fatalf("confirmation or timer replaced the worker block: %+v", done)
				}
			} else if !done.ReceiptNudge.Escalated || !done.BlockedAt.Equal(deadline) {
				t.Fatalf("missing escalation after the quiet period: %+v", done.ReceiptNudge)
			}
		})
	}
}
