package models

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// relayAsks relays messages to conversation "chat", whose launcher was deleted, on a computer that may answer some of what
// it is asked and not the rest.
type relayAsks struct {
	c    *Component
	pin  string           // the launcher the conversation is pinned to, "" for none
	errs map[string]error // by launcher: what the next question about it comes to, once
}

func newRelayAsks(t *testing.T, tc afterRemoval, pin string) *relayAsks {
	t.Helper()
	c := tc.component(t)
	h := c.host.(segmentHost)
	h.conv = switchedLogicalConversation("server", "chat", "own", "claude", "claude", "own", "", "high")
	c.host = relayedHost{h}
	return &relayAsks{c: c, pin: pin, errs: map[string]error{}}
}

// relay asks in the order of Service.resolveLogicalSendModel: for the pin's engine, and without a pin that fits for the
// default's.
func (r *relayAsks) relay(t *testing.T) (params map[string]any, err error) {
	t.Helper()
	params = map[string]any{"text": "continue"}
	err = r.c.Relay(t.Context(), "server", "chat", "assistant", false, true, params,
		func(ctx context.Context, machine, sid string, p map[string]any, _ i18n.Lang, _, follows bool) (bool, error) {
			engine := func(name string) (string, error) {
				if err := r.errs[name]; err != nil {
					delete(r.errs, name)
					return "", Asked(ctx, err)
				}
				return afterRemovalEngine(name)
			}
			if r.pin != "" {
				if e, err := engine(r.pin); err == nil && e == "claude" {
					p["launcher"] = r.pin
					return true, nil
				}
			}
			_, done, err := r.c.ApplyLogicalSegmentDefault(ctx, "assistant", machine, sid, machine,
				"own", "claude", "claude", "own", "", "high", "plan", "", "", false, follows, p, engine)
			return done, err
		})
	return params, err
}

// waits checks that the message is not sent now because of cause, and is as it was; then that the next try goes to want.
func (r *relayAsks) waits(t *testing.T, cause error, want string) {
	t.Helper()
	if p, err := r.relay(t); !errors.Is(err, rpc.ErrNotSent) || !errors.Is(err, cause) || len(p) != 1 {
		t.Fatalf("relayed with %v (%v), want it not sent: %v", p, err, cause)
	}
	if p, err := r.relay(t); err != nil || p["launcher"] != want {
		t.Fatalf("tried again: relayed with %v (%v), want it on %s", p, err, want)
	}
}

// The computer connects between two questions: what it did not say of the first launcher is no reason to send the message on
// another one. What it refuses is.
func TestRelayAfterItsGatewayIsDeletedWhileTheComputerIsAway(t *testing.T) {
	for name, away := range map[string]error{"offline": apierr.ErrOffline, "timeout": context.DeadlineExceeded} {
		t.Run("the pin, "+name, func(t *testing.T) {
			r := newRelayAsks(t, afterRemoval{def: "claude"}, "gw-key")
			r.errs["gw-key"] = away
			r.waits(t, away, "gw-key")
		})
		t.Run("the default before a substitute, "+name, func(t *testing.T) {
			r := newRelayAsks(t, afterRemoval{def: "claude", substitutes: []string{"gw-key"}}, "")
			r.errs["claude"] = away
			r.waits(t, away, "claude")
		})
	}
	t.Run("the pin is refused", func(t *testing.T) {
		r := newRelayAsks(t, afterRemoval{def: "claude"}, "gw-key")
		r.errs["gw-key"] = &rpc.Error{Code: assistantwire.CodeBadRequest, Message: "unknown_engine"}
		if p, err := r.relay(t); err != nil || p["launcher"] != "claude" {
			t.Fatalf("relayed with %v (%v), want it on the default", p, err)
		}
	})
}

// A message that waits leaves the default's recovery probe alone: others would go to the backup until it timed out.
func TestRelayThatWaitsTakesNoRecoveryProbe(t *testing.T) {
	key := PurposeHealthKey{Purpose: "assistant", Provider: "launcher.claude"}
	for name, tc := range map[string]struct {
		pin, silent string // the launcher the computer does not answer for, once
	}{
		"it goes in":  {},
		"the pin":     {pin: "gw-key", silent: "gw-key"},
		"the default": {silent: "claude"}, // which is asked for again at once, and answered
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelayAsks(t, afterRemoval{def: "claude", backup: "gw-login", limited: true}, tc.pin)
			book := r.c.PurposeHealthState()
			book.Now = func() time.Time { return time.Now().Add(24 * time.Hour) } // the default may be tried again
			if tc.silent != "" {
				r.errs[tc.silent] = apierr.ErrOffline
			}
			p, err := r.relay(t)
			if waits := tc.silent != ""; errors.Is(err, rpc.ErrNotSent) != waits || entryProbing(book, key) == waits || !waits && p["launcher"] != "claude" {
				t.Fatalf("relayed with %v (%v), the default probed: %v", p, err, entryProbing(book, key))
			}
		})
	}
}

// Without the computer's list nothing says which agent a launcher of its own runs. A relayed message then asks for the
// launcher itself, and waits when that is not answered either.
func TestRelayedAgentOfALauncherThatIsNotListed(t *testing.T) {
	for name, tc := range map[string]struct {
		agent, engine string
		err           error
		typed         bool
		want          string
		asks, waits   bool
	}{
		"listed":              {agent: "codex", engine: "claude", want: "codex"},
		"answered":            {engine: "claude", want: "claude", asks: true},
		"a runtime's":         {engine: "agy|runtime:agy", want: "agy", asks: true},
		"not answered":        {err: apierr.ErrOffline, asks: true, waits: true},
		"refused":             {err: &rpc.Error{Code: assistantwire.CodeBadRequest, Message: "unknown_engine"}, asks: true},
		"for a typed message": {engine: "claude", typed: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, asked := t.Context(), false
			if !tc.typed {
				ctx = context.WithValue(ctx, relayingKey{}, &relaying{})
			}
			got := RelayedAgent(ctx, tc.agent, "shell", func(launcher string) (string, error) {
				asked = launcher == "shell"
				return tc.engine, Asked(ctx, tc.err)
			})
			if got != tc.want || asked != tc.asks || (unanswered(ctx) != nil) != tc.waits {
				t.Errorf("agent %q, asked %v, unanswered: %v", got, asked, unanswered(ctx))
			}
		})
	}
}
