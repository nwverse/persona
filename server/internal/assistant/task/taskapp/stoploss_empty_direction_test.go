package taskapp

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

// A direction mapping read failure must not stop a machine-scoped cancel: the session target keeps an empty
// direction while machine/model/global scopes still match and the running session is interrupted.
func TestApplyStopLossEffectsCancelsWhenDirectionMappingEmpty(t *testing.T) {
	ctrl := stoploss.NewController(nil)
	d, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
		ID: "sl-machine", Scope: proto.StopLossScopeMachine, Target: "box",
		Action: proto.StopLossActionCancel, State: proto.StopLossStateActive,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var interrupted []string
	interruptedCount, _ := ApplyStopLossEffects(
		t.Context(), ctrl, d, snap, struct{}{},
		nil,
		nil,
		func(m string) string { return m },
		func(context.Context) []proto.Session {
			return []proto.Session{{MachineID: "box", SessionID: "s-running", Status: proto.StatusWorking, State: proto.StateWorking}}
		},
		func(_ context.Context, _ proto.Session) (stoploss.Target, error) {
			// The root loader logged the mapping failure and continues with an empty direction.
			return StopLossTarget("", "", "", "box", "claude", "model", "s-running"), nil
		},
		func(_ context.Context, machine, sid string) error {
			if machine != "box" {
				t.Errorf("machine = %q, want box", machine)
			}
			interrupted = append(interrupted, sid)
			return nil
		},
	)
	if interruptedCount < 1 || len(interrupted) != 1 || interrupted[0] != "s-running" {
		t.Fatalf("interrupted=%d sessions=%v, want s-running", interruptedCount, interrupted)
	}
}
