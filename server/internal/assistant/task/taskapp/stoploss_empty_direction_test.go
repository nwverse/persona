package taskapp

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

// A handed its direction over and leads another; its task still names it by A. While the seats cannot be read, a stop of
// the direction kept as A is not for that task, and a stop by computer, model or of everything is for it as ever.
func TestStopLossWithoutTheSeatsStopsNoDirectionByItsLeadsName(t *testing.T) {
	for _, tc := range []struct {
		scope  proto.StopLossScope
		target string
		stops  bool
	}{
		{proto.StopLossScopeDirection, "A", false}, {proto.StopLossScopeMachine, "box", true},
		{proto.StopLossScopeModel, "model", true}, {proto.StopLossScopeMachine, "*", true}, {proto.StopLossScopeLauncher, "claude", true},
	} {
		t.Run(string(tc.scope)+" "+tc.target, func(t *testing.T) {
			ctrl := stoploss.NewController(nil)
			d, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{ID: "stop", Scope: tc.scope, Target: tc.target,
				Action: proto.StopLossActionCancel, State: proto.StopLossStateActive}, 0)
			if err != nil {
				t.Fatal(err)
			}
			targets := NewStopLossTargets(func() *stoploss.Controller { return ctrl },
				func(string) (string, string, string, bool) { return "", "A", "", true }, nil,
				func(context.Context) (supervisionstore.DirectionKeys, error) { return nil, errors.New("seats unread") }, nil, nil)
			targetOf, err := targets.Round(t.Context())
			if err == nil {
				t.Error("the seats passed for read")
			}
			stopped, _ := ApplyStopLossEffects(t.Context(), ctrl, d, snap, struct{}{}, nil, nil, func(m string) string { return m },
				func(context.Context) []proto.Session {
					return []proto.Session{{MachineID: "box", SessionID: "working", Status: proto.StatusWorking, State: proto.StateWorking}}
				},
				func(_ context.Context, s proto.Session) stoploss.Target {
					return targetOf("todo_1", "", s.MachineID, "claude", "model", s.SessionID)
				},
				func(context.Context, string, string) error { return nil })
			if (stopped == 1) != tc.stops {
				t.Errorf("stopped %d, want a stop %v", stopped, tc.stops)
			}
			if !targets.Drains(t.Context(), "todo_1", "elsewhere", "claude", "other") || targets.CheckStart(t.Context(), "todo_1", "elsewhere", "claude", "other") == nil {
				t.Error("work started without knowing its direction")
			}
		})
	}
}
