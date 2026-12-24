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
	// undeclared: the manifest does not list the secure call in confirm_owner (a version from before it did).
	undeclared bool
	// upgradeAt: when set, the status check the registry makes on its way to that write declares the action, as an
	// upgrade landing after the manager read the manifest does.
	upgradeAt atomic.Bool
	upgraded  atomic.Bool
}

const (
	ownerConfirmCall       = "examplehome_call"
	ownerConfirmSecureCall = "examplehome_secure_call"
	ownerConfirmUnlockArgs = `{"entity_id":"lock.front_door","service":"unlock"}`
)

func (*ownerConfirmConnector) ID() string   { return "examplehome" }
func (*ownerConfirmConnector) Name() string { return "Example Home" }
func (c *ownerConfirmConnector) Manifest() connector.Manifest {
	m := connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapStatus, connector.CapActions},
		ConfirmAlways: []string{ownerConfirmCall, ownerConfirmSecureCall},
	}
	if !c.undeclared || c.upgraded.Load() {
		m.ConfirmOwner = []string{ownerConfirmSecureCall}
	}
	return m
}
func (c *ownerConfirmConnector) Status(context.Context) connector.Status {
	if c.upgradeAt.Load() {
		c.upgraded.Store(true)
	}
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
	return newOwnerConfirmManagerWith(t, &ownerConfirmConnector{})
}

func newOwnerConfirmManagerWith(t *testing.T, c *ownerConfirmConnector) (*Manager, *ownerConfirmConnector) {
	t.Helper()
	h := newTestManager(t)
	h.store = newSentLedgerStore()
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
		if _, err := op.Apply(ctx, proto.Resolution{Allow: &yes, Remembered: true}); !errors.Is(err, approval.ErrNotApplied) {
			t.Errorf("Apply with a remembered allow: err=%v, want ErrNotApplied", err)
		}
		if n := c.applied.Load(); n != 0 {
			t.Errorf("%s ran %d time(s) before the owner's own answer", ownerConfirmSecureCall, n)
		}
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

// The card outlives a manager restart: the replayed descriptor still takes only the owner's own answer. The
// descriptor's own mark and the manifest as it is at the replay each hold on their own: the mark when the connector no
// longer declares the action, the manifest when the card was made before the connector declared it.
func TestConfirmOwnerDurableReplayTakesOnlyTheOwnersAnswer(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		madeUndeclared, replayed bool
	}{
		{name: "declared when made and at the replay"},
		{name: "declared when made, not at the replay", replayed: true},
		{name: "made before the connector declared it", madeUndeclared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h1, c1 := newOwnerConfirmManagerWith(t, &ownerConfirmConnector{undeclared: tc.madeUndeclared})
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
			h2, c2 := newOwnerConfirmManagerWith(t, &ownerConfirmConnector{undeclared: tc.replayed})
			yes := true
			for label, r := range map[string]proto.Resolution{
				"an autonomous resolution": autonomy.AutonomousCardResolution(proto.IxPermission),
				"a remembered allow":       {Allow: &yes, Remembered: true},
			} {
				if _, err := h2.ExecuteDurableApproval(context.Background(), restored, r); !errors.Is(err, approval.ErrNotApplied) {
					t.Fatalf("durable replay with %s: err=%v, want ErrNotApplied", label, err)
				}
				if n := c2.applied.Load(); n != 0 {
					t.Fatalf("%s ran %d time(s) on %s", ownerConfirmSecureCall, n, label)
				}
			}
			if _, err := h2.ExecuteDurableApproval(context.Background(), restored, proto.Resolution{Allow: &yes}); err != nil {
				t.Fatalf("durable replay with the owner's answer: %v", err)
			}
			if n := c2.applied.Load(); n != 1 {
				t.Fatalf("the owner's replayed answer ran the write %d time(s), want 1", n)
			}
		})
	}
}

// A connector that does not declare the action keeps today's behavior: the autonomous tier runs its confirm_always
// write, live and on a replay. This is what #39136 reported for a write whose lock is named only in its arguments.
func TestUndeclaredConfirmAlwaysWriteStaysWithTheTier(t *testing.T) {
	h, c := newOwnerConfirmManagerWith(t, &ownerConfirmConnector{undeclared: true})
	var (
		allowed bool
		reason  string
	)
	h.opts.AskPrepared = autonomousAssistant(t, &allowed, &reason)
	ctx := connector.WithOwnerCaller(context.Background())
	res := h.callConnector(ctx, asker{machine: "box", session: "conv1"}, ownerConfirmSecureCall, json.RawMessage(ownerConfirmUnlockArgs))
	if !allowed || res.IsError || c.applied.Load() != 1 {
		t.Fatalf("undeclared write under the autonomous tier: allowed=%v reason=%q applied=%d result %+v", allowed, reason, c.applied.Load(), res)
	}
}

// An upgrade that starts keeping the action for the owner may land after the manager read the manifest and before the
// registry runs the write: the connector that runs it is asked again, live and on a replay, and the owner's own answer
// still runs it.
func TestConfirmOwnerHoldsWhenTheUpgradeLandsDuringApply(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		name    string
		answer  proto.Resolution
		applied int32
	}{
		{name: "autonomous", answer: autonomy.AutonomousCardResolution(proto.IxPermission)},
		{name: "remembered", answer: proto.Resolution{Allow: &yes, Remembered: true}},
		{name: "owner", answer: proto.Resolution{Allow: &yes}, applied: 1},
	} {
		check := func(t *testing.T, c *ownerConfirmConnector, err error) {
			t.Helper()
			if !c.upgraded.Load() {
				t.Fatal("the upgrade did not land during the apply")
			}
			if n := c.applied.Load(); n != tc.applied {
				t.Fatalf("applied %d time(s), want %d (err %v)", n, tc.applied, err)
			}
			if refused := errors.Is(err, approval.ErrNotApplied); refused != (tc.applied == 0) {
				t.Fatalf("err=%v, want ErrNotApplied: %v", err, tc.applied == 0)
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			h, c := newOwnerConfirmManagerWith(t, &ownerConfirmConnector{undeclared: true})
			var durable approval.Durable
			h.opts.AskPrepared = func(ctx context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				durable = *op.Durable
				c.upgradeAt.Store(true)
				text, err := op.Apply(ctx, tc.answer)
				check(t, c, err)
				return approval.Outcome{Text: text}, err
			}
			ctx := connector.WithOwnerCaller(context.Background())
			h.callConnector(ctx, asker{machine: "box", session: "conv1"}, ownerConfirmSecureCall, json.RawMessage(ownerConfirmUnlockArgs))

			h2, c2 := newOwnerConfirmManagerWith(t, &ownerConfirmConnector{undeclared: true})
			c2.upgradeAt.Store(true)
			_, err := h2.ExecuteDurableApproval(context.Background(), durable, tc.answer)
			check(t, c2, err)
		})
	}
}
