package ccplugin

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPeerRefreshWindow(t *testing.T) {
	var reg peer.PluginRegistry
	at := time.Unix(20, 0)
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if ClaimRefresh(&reg, at) {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if got := count.Load(); got != 1 {
		t.Fatalf("admitted %d scans", got)
	}
	if ClaimRefresh(&reg, at.Add(2*time.Second-time.Nanosecond)) || !ClaimRefresh(&reg, at.Add(2*time.Second)) {
		t.Fatal("changed refresh boundary")
	}
}

type cards struct{ dismissed, held, withdrawn bool }

func (c *cards) PrepareExitPlan(_ string, _ []byte, ix *proto.Interaction) { ix.Kind = proto.IxPlan }
func (c *cards) BeforePluginQuestion(context.Context, string)              { c.withdrawn = true }
func (c *cards) DismissOutsideAskFor(string, string)                       { c.dismissed = true }
func (c *cards) HoldOutsideAskFor(string, string)                          { c.held = true }

func TestPermissionHandoff(t *testing.T) {
	for _, tool := range []string{"Bash", "AskUserQuestion", "ExitPlanMode"} {
		for _, tc := range []struct {
			name     string
			err      error
			terminal bool
			want     string
		}{
			{"disconnect", hooks.ErrDisconnected, false, Retry},
			{"timeout", context.DeadlineExceeded, false, ""},
			{"terminal", nil, true, ""},
			{"canceled", context.Canceled, false, ""},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				var c cards
				var auth hooks.Authorizer
				in := hookwire.Input{SessionID: "33333333-3333-4333-8333-333333333333", HookEventName: "PermissionRequest", ToolName: tool, ToolUseID: "call", ToolInput: hookwire.Payload(`{"questions":[{"question":"Which?"}]}`)}
				called := false
				r := NewReview(&auth, func(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
					called = true
					if (tool == "AskUserQuestion") != c.withdrawn {
						t.Fatal("wrong fallback withdrawal before publication")
					}
					if tc.terminal {
						auth.Decide(in, time.Now())
						if ctx.Err() == nil {
							t.Fatal("terminal did not cancel pending interaction")
						}
					}
					return proto.Resolution{Allow: proto.Bool(true), Approve: proto.Bool(true), Cancel: true}, true, tc.err
				}, &c, &c)
				a := r.Decide(t.Context(), in, proto.Interaction{})
				if !called || a.Kind() != tc.want || c.dismissed || c.held {
					t.Fatalf("kind %q, called %t, outside cards %+v", a.Kind(), called, c)
				}
			})
		}
	}
}

func TestQuestionHandbackAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		res           proto.Resolution
		want          string
		dismiss, hold bool
	}{
		{"dismiss", proto.Resolution{Dismiss: true}, "", true, false},
		{"cancel", proto.Resolution{Cancel: true}, Deny, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c cards
			in := hookwire.Input{ToolName: "AskUserQuestion", ToolInput: hookwire.Payload(`{"questions":[{"question":"Which?"}]}`)}
			ask := func(context.Context, proto.Interaction) (proto.Resolution, bool, error) { return tc.res, true, nil }
			a := NewReview(&hooks.Authorizer{}, ask, &c, &c).Decide(t.Context(), in, proto.Interaction{})
			if a.Kind() != tc.want || c.dismissed != tc.dismiss || c.held != tc.hold {
				t.Fatalf("kind %q, outside cards %+v", a.Kind(), c)
			}
		})
	}
	in := hookwire.Input{ToolName: "AskUserQuestion", ToolInput: hookwire.Payload(`{"questions":[{"question":"Which?"},{"question":"Which?"}]}`)}
	a := NewReview(&hooks.Authorizer{}, nil, nil, nil).Decide(t.Context(), in, proto.Interaction{})
	if a.Kind() != Deny || a.Message() != hooks.DuplicateQuestionReason {
		t.Fatalf("duplicate question: %+v", a)
	}
}
