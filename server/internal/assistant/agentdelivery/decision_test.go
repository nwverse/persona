package agentdelivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDecisionResumeAliasMustNameOneSessionOnOriginalMachine(t *testing.T) {
	r := agentdelivery.DecisionAnswerReceipt{ProbeMachine: "box", ProbeSession: "placeholder"}
	r.Resume.Required = true
	r.Resume.Entity = "uuid"
	row := func(machine, session string) proto.Session {
		s := proto.Session{MachineID: machine, SessionID: session}
		s.SetAliases([]string{"placeholder"})
		return s
	}
	for _, tc := range []struct {
		name string
		rows []proto.Session
		want bool
	}{
		{"one", []proto.Session{row("box", "uuid")}, true},
		{"ambiguous", []proto.Session{row("box", "uuid"), row("box", "another")}, false},
		{"rebound", []proto.Session{row("box", "another")}, false},
		{"address removed", []proto.Session{{MachineID: "box", SessionID: "uuid"}}, false},
		{"other computer", []proto.Session{row("other", "uuid")}, false},
		{"same computer only", []proto.Session{row("box", "uuid"), row("other", "another")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := r.OriginalTarget(tc.rows)
			if ok != tc.want || ok && (got.SessionID != "uuid" || !proto.SessionNamesID(got, r.ProbeSession)) {
				t.Fatalf("resolved %+v, %v", got, ok)
			}
		})
	}
}

func TestLegacyDecisionDoesNotProbeAnUnboundAgyPane(t *testing.T) {
	r := agentdelivery.DecisionAnswerReceipt{NeedsReconcile: true, Delivery: "pending", RelayText: "Keep the original plan"}
	probes := 0
	call := func(_ context.Context, _ string, _ string, _ any, out any) error {
		probes++
		out.(*proto.SessionEchoStatus).State = proto.EchoSeen
		return nil
	}
	persist := func(_, _ *agentdelivery.DecisionAnswerReceipt) error { return nil }
	if err := r.ConfirmLegacy(t.Context(), "box", "agy-w1-p1", "answer", call, persist); err != nil || probes != 0 || r.ProbeID != "" {
		t.Fatalf("a legacy pane can no longer prove its original owner: probes=%d receipt=%+v err=%v", probes, r, err)
	}
	const nativeID = "agy-188d8b74-0e65-4660-8392-be7c5d414db4"
	if err := r.ConfirmLegacy(t.Context(), "box", nativeID, "answer", call, persist); err != nil || probes != 1 || r.ProbeID != "answer" {
		t.Fatalf("original native address could not confirm delivery: probes=%d receipt=%+v err=%v", probes, r, err)
	}
}

func TestObservedAnswerRequiresProofForEachSendPhase(t *testing.T) {
	for _, tc := range []struct {
		phase     proto.SessionDeliveryState
		echo      proto.SessionEchoState
		confirmed bool
		send      string
	}{
		{"prepared", proto.EchoUnknown, false, assistantwire.DeviceSessionSend},
		{"prepared", proto.EchoKnownUnseen, false, assistantwire.DeviceSessionSend},
		{"submitted", proto.EchoUnknown, false, ""},
		{"submitted", proto.EchoKnownUnseen, false, proto.MethodSessionSendUnseen},
		{"submitted", proto.EchoSeen, true, ""},
		{proto.SessionDeliveryUnknown, proto.EchoKnownUnseen, false, proto.MethodSessionSendUnseen},
		{proto.SessionDeliveryRejected, proto.EchoUnknown, false, assistantwire.DeviceSessionSend},
		{proto.SessionDeliveryNotSent, proto.EchoUnknown, false, assistantwire.DeviceSessionSend},
		{proto.SessionDeliveryQueued, proto.EchoKnownUnseen, false, ""},
		{proto.SessionDeliveryDelivered, proto.EchoUnknown, true, ""},
		{"accepted", proto.EchoKnownUnseen, false, ""},
		{"accepted", proto.EchoUnknown, false, ""},
		{"accepted", proto.EchoSeen, true, ""},
		{"confirmed", proto.EchoUnknown, true, ""},
		{"", proto.EchoKnownUnseen, false, ""},
	} {
		t.Run(string(tc.phase)+"/"+string(tc.echo), func(t *testing.T) {
			r := agentdelivery.DecisionAnswerReceipt{ProbePhase: tc.phase, ProbeMachine: "server", ProbeSession: "worker", ProbeID: "answer-key", NeedsReconcile: true}
			persisted := r
			sends := 0
			call := func(_ context.Context, machine, method string, params, out any) error {
				if machine != "server" {
					t.Fatalf("wrong host: %q", machine)
				}
				if method == proto.MethodSessionEchoStatus {
					probe := params.(proto.SessionEchoParams)
					if probe.SessionID != "worker" || probe.ClientMsgID != "answer-key" {
						t.Fatalf("probe: %+v", probe)
					}
					out.(*proto.SessionEchoStatus).State = tc.echo
					return nil
				}
				if method != tc.send || persisted.ProbePhase != "submitted" {
					t.Fatalf("unclaimed or wrong send: %s %+v", method, persisted)
				}
				sends++
				return json.Unmarshal([]byte(`{"ok":true,"queued":true}`), out)
			}
			confirmed, retry := r.Observation(t.Context(), call)
			if confirmed != tc.confirmed || retry != (tc.send != "") {
				t.Fatalf("confirmed=%v retry=%v", confirmed, retry)
			}
			if !retry {
				return
			}
			ctx := r.WithProbe(t.Context(), func(prior, next *agentdelivery.DecisionAnswerReceipt) error {
				if prior == nil || prior.ProbePhase != persisted.ProbePhase {
					t.Fatalf("lost send phase: %+v %+v", prior, persisted)
				}
				persisted = *next
				return nil
			})
			if err := agentdelivery.PrepareDecisionRecipient(ctx, proto.Session{MachineID: "server", SessionID: "other"}, "answer-key"); err == nil {
				t.Fatal("retargeted the answer")
			}
			if err := agentdelivery.PrepareDecisionRecipient(ctx, proto.Session{MachineID: "server", SessionID: "worker"}, "other-key"); err == nil {
				t.Fatal("replaced the original send key")
			}
			if err := agentdelivery.PrepareDecisionRecipient(ctx, proto.Session{MachineID: "server", SessionID: "worker"}, "answer-key"); err != nil {
				t.Fatal(err)
			}
			pending := errors.New("pending")
			err := agentdelivery.SendTaskMessage(ctx, "server", assistantwire.DeviceSessionSend, nil, call, func(string, error) error { return pending })
			if !errors.Is(err, pending) || sends != 1 || persisted.ProbePhase != proto.SessionDeliveryQueued {
				t.Fatalf("queued: %v sends=%d receipt=%+v", err, sends, persisted)
			}
			if seen, again := persisted.Observation(t.Context(), call); seen || again {
				t.Fatal("queued send promoted or repeated")
			}
		})
	}
}

// A pre-write failure on the guarded RPC establishes nothing about the
// original submission. Its next retry must go through the node guard again.
func TestObservedAnswerRetryNeverDowngradesAfterRefusal(t *testing.T) {
	r := agentdelivery.DecisionAnswerReceipt{ProbePhase: proto.SessionDeliverySubmitted, ProbeMachine: "server", ProbeSession: "worker", ProbeID: "answer", NeedsReconcile: true}
	stored := r
	writes, probes := 0, 0
	call := func(_ context.Context, _ string, method string, _ any, out any) error {
		if method == proto.MethodSessionEchoStatus {
			probes++
			out.(*proto.SessionEchoStatus).State = proto.EchoKnownUnseen
			return nil
		}
		if method != proto.MethodSessionSendUnseen {
			t.Fatalf("unsafe retry method %s", method)
		}
		writes++
		if writes == 1 {
			return rpc.NotSent(errors.New("link unavailable"))
		}
		out.(*proto.SessionSendReceipt).OK = true
		return nil
	}
	for i := range 2 {
		r = stored
		if seen, retry := r.Observation(t.Context(), call); seen || !retry {
			t.Fatalf("restart %d: %+v", i, r)
		}
		ctx := r.WithProbe(t.Context(), func(_, next *agentdelivery.DecisionAnswerReceipt) error { stored = *next; return nil })
		if err := agentdelivery.PrepareDecisionRecipient(ctx, proto.Session{MachineID: "server", SessionID: "worker"}, "answer"); err != nil {
			t.Fatal(err)
		}
		err := agentdelivery.SendTaskMessage(ctx, "server", assistantwire.DeviceSessionSend, nil, call, func(_ string, e error) error { return e })
		if (err != nil) != (i == 0) {
			t.Fatalf("write %d error %v", i, err)
		}
	}
	if writes != 2 || probes != 2 || stored.ProbePhase != proto.SessionDeliveryDelivered {
		t.Fatalf("calls=%d probes=%d receipt=%+v", writes, probes, stored)
	}
}

func TestDecisionDispatchRechecksOriginalLinkAfterClaim(t *testing.T) {
	const machine, address, key = "box", "agy-w1-p1", "original-answer"
	const entity = "agy-188d8b74-0e65-4660-8392-be7c5d414db4"
	row := proto.Session{MachineID: machine, SessionID: entity}
	row.SetAliases([]string{address})
	for _, method := range []string{"answer", "wake", "handback"} {
		t.Run(method, func(t *testing.T) {
			r := agentdelivery.DecisionAnswerReceipt{Delivery: "pending"}
			at := time.Now().UTC().Truncate(time.Microsecond)
			current := true
			persist := func(_, next *agentdelivery.DecisionAnswerReceipt) error {
				if next.ProbePhase == proto.SessionDeliverySubmitted || next.Resume.Submitted {
					current = false // Replacement commits while the claim is being saved.
				}
				return nil
			}
			withLink := func(ctx context.Context, linkedAt time.Time) context.Context {
				return agentdelivery.WithDecisionLink(ctx, linkedAt, func(context.Context, string) bool { return current },
					func(context.Context, string) []proto.Session { return []proto.Session{row} })
			}
			ctx := withLink(r.WithProbe(t.Context(), persist), at)
			pinned := agentdelivery.PinDecisionSession(row, address)
			var err error
			if method == "answer" {
				err = agentdelivery.PrepareDecisionRecipient(ctx, pinned, key)
			} else {
				err = agentdelivery.PrepareDecisionResume(ctx, machine, address, entity, key)
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx = withLink(r.WithProbe(t.Context(), persist), at)
			calls := 0
			call := func(context.Context, string, string, any, any) error { calls++; return nil }
			afterWrite := func(_ string, err error) error { return err }
			switch method {
			case "answer":
				err = agentdelivery.SendTaskMessage(ctx, machine, assistantwire.DeviceSessionSend,
					map[string]any{"session_id": address, "client_msg_id": key}, call, afterWrite)
			case "wake":
				err = agentdelivery.StartDecisionSession(ctx, machine, assistantwire.DeviceSessionStart, map[string]any{"resume_session_id": address},
					false, call, func(error) bool { return false }, afterWrite)
			case "handback":
				ctx = withLink(r.WithProbe(t.Context(), persist), at.Add(time.Second))
				err = agentdelivery.RefuseDecisionResume(ctx, machine, address, entity, key)
			}
			if !errors.Is(err, agentdelivery.ErrDecisionResumePending) || calls != 0 || r.ProbeID != key ||
				r.ProbePhase != proto.SessionDeliveryPrepared || r.Resume.Submitted || !r.ProbeLinkedAt.Equal(at) ||
				r.HandbackPending() {
				t.Fatalf("replacement changed or used original claim: err=%v calls=%d receipt=%+v", err, calls, r)
			}
		})
	}
}

// Round-17 P1-A1: Final send/wake/recipient gates must classify ownership in a single pass so a
// subsequent aliasless or empty session list can never erase an already observed definitive conflict.
func TestFinalSendGateSingleOwnershipReadDoesNotMaskConflict(t *testing.T) {
	const machine, address, key = "box", "agy-w1-p1", "original-answer"
	const entity = "agy-188d8b74-0e65-4660-8392-be7c5d414db4"
	row := proto.Session{MachineID: machine, SessionID: entity}
	row.SetAliases([]string{address})
	for _, gate := range []string{"send", "wake", "check_recipient"} {
		t.Run(gate, func(t *testing.T) {
			r := agentdelivery.DecisionAnswerReceipt{Delivery: "pending"}
			at := time.Now().UTC().Truncate(time.Microsecond)
			var savedJSON []byte
			persist := func(_, next *agentdelivery.DecisionAnswerReceipt) error {
				raw, err := json.Marshal(next)
				if err != nil {
					return err
				}
				savedJSON = raw
				return nil
			}
			initialCtx := agentdelivery.WithDecisionLink(r.WithProbe(t.Context(), persist), at,
				func(context.Context, string) bool { return true },
				func(context.Context, string) []proto.Session { return []proto.Session{row} })
			pinned := agentdelivery.PinDecisionSession(row, address)
			var err error
			if gate == "wake" {
				err = agentdelivery.PrepareDecisionResume(initialCtx, machine, address, entity, key)
			} else {
				err = agentdelivery.PrepareDecisionRecipient(initialCtx, pinned, key)
			}
			if err != nil {
				t.Fatal(err)
			}
			// Inject breakpoint: first ownership read sees definitive cross-task conflict (false),
			// while every subsequent read simulates alias loss / empty inventory returning true/empty.
			var ownedCalls int
			conflictCtx := agentdelivery.WithDecisionLink(r.WithProbe(t.Context(), persist), at,
				func(context.Context, string) bool {
					ownedCalls++
					return ownedCalls > 1
				},
				func(context.Context, string) []proto.Session { return nil })
			calls := 0
			call := func(context.Context, string, string, any, any) error { calls++; return nil }
			afterWrite := func(_ string, e error) error { return e }
			switch gate {
			case "send":
				err = agentdelivery.SendTaskMessage(conflictCtx, machine, assistantwire.DeviceSessionSend,
					map[string]any{"session_id": address, "client_msg_id": key}, call, afterWrite)
			case "wake":
				err = agentdelivery.StartDecisionSession(conflictCtx, machine, assistantwire.DeviceSessionStart, map[string]any{"resume_session_id": address},
					false, call, func(error) bool { return false }, afterWrite)
			case "check_recipient":
				err = agentdelivery.CheckDecisionRecipient(conflictCtx, func(context.Context, string) []proto.Session { return nil })
			}
			if !errors.Is(err, agentdelivery.ErrDecisionResumePending) || calls != 0 || ownedCalls != 1 || !r.OwnershipBlocked {
				t.Fatalf("gate %s masked first conflict: err=%v calls=%d ownedCalls=%d receipt=%+v", gate, err, calls, ownedCalls, r)
			}
			// Simulate restart from persisted JSON with aliasless live row: 0 RPCs allowed.
			var restored agentdelivery.DecisionAnswerReceipt
			if err := json.Unmarshal(savedJSON, &restored); err != nil {
				t.Fatal(err)
			}
			if !restored.OwnershipBlocked || restored.ProbeID != key || restored.ProbePhase != proto.SessionDeliveryPrepared {
				t.Fatalf("persisted receipt lost OwnershipBlocked: %+v", restored)
			}
			restartCtx := agentdelivery.WithDecisionLink(restored.WithProbe(t.Context(), persist), at,
				func(context.Context, string) bool { return true },
				func(context.Context, string) []proto.Session { return []proto.Session{row} })
			if gate == "wake" {
				err = agentdelivery.StartDecisionSession(restartCtx, machine, assistantwire.DeviceSessionStart, map[string]any{"resume_session_id": address},
					false, call, func(error) bool { return false }, afterWrite)
			} else {
				err = agentdelivery.SendTaskMessage(restartCtx, machine, assistantwire.DeviceSessionSend,
					map[string]any{"session_id": address, "client_msg_id": key}, call, afterWrite)
			}
			if !errors.Is(err, agentdelivery.ErrDecisionResumePending) || calls != 0 {
				t.Fatalf("restarted %s delivered despite persisted OwnershipBlocked: err=%v calls=%d", gate, err, calls)
			}
		})
	}
}
