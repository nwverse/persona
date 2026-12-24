package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// ownerConfirmConnector is a home connector whose secure write names neither the lock nor the service:
// examplehome_secure_call carries both in its arguments. Its manifest keeps that action for the owner in every tier
// (confirm_owner) and its ordinary write on a card (confirm_always).
type ownerConfirmConnector struct {
	applied atomic.Int32
}

const (
	ownerConfirmCall       = "examplehome_call"
	ownerConfirmSecureCall = "examplehome_secure_call"
	ownerConfirmUnlockArgs = `{"entity_id":"lock.front_door","service":"unlock"}`
)

func (*ownerConfirmConnector) ID() string   { return "examplehome" }
func (*ownerConfirmConnector) Name() string { return "Example Home" }
func (*ownerConfirmConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapStatus, connector.CapActions},
		ConfirmAlways: []string{ownerConfirmCall},
		ConfirmOwner:  []string{ownerConfirmSecureCall},
	}
}
func (*ownerConfirmConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*ownerConfirmConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: ownerConfirmCall}, {Name: ownerConfirmSecureCall}}
}
func (*ownerConfirmConnector) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name, Visible: "your home"}, "Call a home service", nil
}
func (c *ownerConfirmConnector) Do(context.Context, string, json.RawMessage) (string, error) {
	c.applied.Add(1)
	return "Done.", nil
}

func newOwnerConfirmManager(t *testing.T) (*Manager, *ownerConfirmConnector) {
	t.Helper()
	h := newTestManager(t)
	h.store = newSentLedgerStore()
	c := &ownerConfirmConnector{}
	h.connectors = h.newConnectors(nil)
	h.registerConnectors()
	if err := h.addConnector(c); err != nil {
		t.Fatal(err)
	}
	return h, c
}

// autonomousAssistant answers a prepared card as the assistant does under the autonomous tier
// (assistant.tryAutonomousPreparedCard): the autonomous gate decides, and an allowed card is applied with the
// manager-attributed autonomous resolution. A card the gate keeps waits for the owner, who never answers here.
func autonomousAssistant(t *testing.T, gateAllowed *bool, gateReason *string) func(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error) {
	t.Helper()
	caller := autonomy.EvaluateCaller(autonomy.NewCallerContext(settings.OrchestrationAutonomous, "box", "conv1").WithRoles(true, false, false, false))
	if !caller.Allowed() {
		t.Fatalf("test caller is not a trusted autonomous caller: %q", caller.Reason())
	}
	return func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		gate := autonomy.EvaluatePreparedCard(caller, ix, func() bool { return false }, func(string) string { return "low" }, op)
		*gateAllowed, *gateReason = gate.Allowed(), gate.Reason()
		if !gate.Allowed() {
			return approval.Outcome{Text: op.Unanswered}, nil
		}
		text, err := op.Apply(ctx, autonomy.AutonomousCardResolution(ix.Kind))
		return approval.Outcome{Text: text}, err
	}
}

// #39136: a write that opens a lock through a tool whose name says neither "unlock" nor "disarm" keeps the owner's card
// under the autonomous tier because its manifest says so (confirm_owner), while an ordinary confirm_always write of the
// same connector still runs on the hub's decision.
func TestAutonomousTierKeepsOwnerCardForConfirmOwnerAction(t *testing.T) {
	h, c := newOwnerConfirmManager(t)
	var (
		allowed bool
		reason  string
	)
	h.opts.AskPrepared = autonomousAssistant(t, &allowed, &reason)
	ctx := connector.WithOwnerCaller(context.Background())
	res := h.callConnector(ctx, asker{machine: "box", session: "conv1"}, ownerConfirmSecureCall, json.RawMessage(ownerConfirmUnlockArgs))
	if allowed || reason != "owner_approval_required" {
		t.Errorf("autonomous gate on %s: allowed=%v reason=%q, want the owner's card (owner_approval_required)", ownerConfirmSecureCall, allowed, reason)
	}
	if n := c.applied.Load(); n != 0 {
		t.Fatalf("%s ran %d time(s) with no owner answer; result %+v", ownerConfirmSecureCall, n, res)
	}
	if !res.IsError {
		t.Fatalf("an unanswered %s reported success: %+v", ownerConfirmSecureCall, res)
	}

	res = h.callConnector(ctx, asker{machine: "box", session: "conv1"}, ownerConfirmCall, json.RawMessage(`{"entity_id":"light.hall","service":"turn_on"}`))
	if !allowed || res.IsError || c.applied.Load() != 1 {
		t.Fatalf("ordinary confirm_always write under the autonomous tier: allowed=%v reason=%q applied=%d result %+v", allowed, reason, c.applied.Load(), res)
	}
}

// The prepared write refuses an autonomous resolution itself, whoever hands it one, and runs on the owner's own answer.
func TestConfirmOwnerApplyTakesOnlyTheOwnersAnswer(t *testing.T) {
	h, c := newOwnerConfirmManager(t)
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		if !op.OwnerOnly {
			t.Error("the prepared operation is not marked OwnerOnly")
		}
		if _, err := op.Apply(ctx, autonomy.AutonomousCardResolution(ix.Kind)); !errors.Is(err, approval.ErrNotApplied) {
			t.Errorf("Apply with an autonomous resolution: err=%v, want ErrNotApplied", err)
		}
		if n := c.applied.Load(); n != 0 {
			t.Errorf("%s ran %d time(s) on an autonomous resolution", ownerConfirmSecureCall, n)
		}
		yes := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &yes})
		return approval.Outcome{Text: text}, err
	}
	ctx := connector.WithOwnerCaller(context.Background())
	res := h.callConnector(ctx, asker{machine: "box", session: "conv1"}, ownerConfirmSecureCall, json.RawMessage(ownerConfirmUnlockArgs))
	if res.IsError || c.applied.Load() != 1 {
		t.Fatalf("the owner's own answer: applied=%d result %+v", c.applied.Load(), res)
	}
}

// An embedder without AskPrepared asks through the one-shot path: an autonomous answer there does not run the write.
func TestConfirmOwnerLegacyAskRefusesAutonomousAnswer(t *testing.T) {
	h, c := newOwnerConfirmManager(t)
	h.opts.AskPrepared = nil
	h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		return autonomy.AutonomousCardResolution(ix.Kind), nil
	}
	ctx := connector.WithOwnerCaller(context.Background())
	res := h.callConnector(ctx, asker{machine: "box", session: "conv1"}, ownerConfirmSecureCall, json.RawMessage(ownerConfirmUnlockArgs))
	if n := c.applied.Load(); n != 0 || !res.IsError {
		t.Fatalf("%s on an autonomous one-shot answer: applied=%d result %+v", ownerConfirmSecureCall, n, res)
	}
}

// The card outlives a manager restart: the replayed descriptor still takes only the owner's own answer.
func TestConfirmOwnerDurableReplayTakesOnlyTheOwnersAnswer(t *testing.T) {
	h1, c1 := newOwnerConfirmManager(t)
	var raw []byte
	h1.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		if op.Durable == nil {
			t.Fatal("no durable descriptor")
		}
		var err error
		if raw, err = json.Marshal(*op.Durable); err != nil {
			t.Fatalf("marshal durable: %v", err)
		}
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	ctx := connector.WithOwnerCaller(context.Background())
	h1.callConnector(ctx, asker{machine: "box", session: "conv1"}, ownerConfirmSecureCall, json.RawMessage(ownerConfirmUnlockArgs))
	if c1.applied.Load() != 0 {
		t.Fatal("write ran before approval")
	}
	var restored approval.Durable
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatalf("unmarshal durable: %v", err)
	}
	h2, c2 := newOwnerConfirmManager(t)
	if _, err := h2.ExecuteDurableApproval(context.Background(), restored, autonomy.AutonomousCardResolution(proto.IxPermission)); !errors.Is(err, approval.ErrNotApplied) {
		t.Fatalf("durable replay with an autonomous resolution: err=%v, want ErrNotApplied", err)
	}
	if n := c2.applied.Load(); n != 0 {
		t.Fatalf("%s ran %d time(s) on a replayed autonomous resolution", ownerConfirmSecureCall, n)
	}
	yes := true
	if _, err := h2.ExecuteDurableApproval(context.Background(), restored, proto.Resolution{Allow: &yes}); err != nil {
		t.Fatalf("durable replay with the owner's answer: %v", err)
	}
	if n := c2.applied.Load(); n != 1 {
		t.Fatalf("the owner's replayed answer ran the write %d time(s), want 1", n)
	}
}
