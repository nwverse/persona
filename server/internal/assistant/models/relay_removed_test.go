package models

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// relayedStore exposes the switched conversation through the store reader used by logicalPickConversation.
type relayedStore struct {
	platform.Store
	conv *db.LogicalConversation
}

func (s relayedStore) LogicalConversation(_ context.Context, machine, sid string) (*db.LogicalConversation, error) {
	if s.conv != nil && s.conv.MachineID == machine && s.conv.SessionID == sid {
		return s.conv, nil
	}
	return nil, nil
}

// relayedHost has the switched conversation a relayed message is for.
type relayedHost struct{ segmentHost }

func (h relayedHost) Store() platform.Store {
	return relayedStore{Store: h.segmentHost.Store(), conv: h.conv}
}

// relayed relays a message to conversation "chat", which is switched to launcher; own is the launcher that was deleted. typed
// is what a message typed there would do to params. asked says how often it was asked.
func relayed(t *testing.T, launcher string, typed func(params map[string]any) error) (params map[string]any, asked int, err error) {
	t.Helper()
	c := afterRemoval{def: "claude"}.component(t)
	h := c.host.(segmentHost)
	h.conv = switchedLogicalConversation("server", "chat", launcher, "claude", "claude", launcher, "", "high")
	c.host = relayedHost{h}
	params = map[string]any{"text": "continue"}
	err = c.Relay(t.Context(), "server", "chat", "assistant", false, true, params,
		func(_ context.Context, machine, sid string, p map[string]any, _ i18n.Lang, supervisor, follows bool) (bool, error) {
			if machine != "server" || sid != "chat" || !supervisor || !follows {
				t.Errorf("asked for %s/%s, supervisor %v, follows %v", machine, sid, supervisor, follows)
			}
			asked++
			return true, typed(p)
		})
	return params, asked, err
}

// To a conversation whose launcher was deleted a message is relayed on what a typed one runs on, all of it; to any other as
// before, without asking.
func TestRelayAfterRemovalRunsOnWhatATypedMessageDoes(t *testing.T) {
	typed := func(p map[string]any) error {
		p["launcher"], p["model"], p["permission_mode"] = "gw-key", "m-default", "plan"
		return nil
	}
	if p, _, err := relayed(t, "own", typed); err != nil || p["text"] != "continue" || p["launcher"] != "gw-key" || p["model"] != "m-default" || p["permission_mode"] != "plan" {
		t.Errorf("relayed with %v (%v)", p, err)
	}
	if p, asked, err := relayed(t, "shell", typed); err != nil || asked != 0 || p["launcher"] != "shell" || p["effort"] != "high" {
		t.Errorf("shell is there: asked %d times, relayed with %v (%v)", asked, p, err)
	}
	same := func(p map[string]any) error { p["launcher"] = "own"; return nil }
	if p, asked, err := relayed(t, "own", same); err != nil || asked != 1 || p["permission_mode"] != nil {
		t.Errorf("a typed message runs on it all the same: relayed with %v (%v)", p, err)
	}
}

// What the owner has to choose first makes a relayed message wait as for any missing launcher: with that code, and certain
// not to have arrived. What can pass by itself is only not sent now.
func TestRelayAfterRemovalRefused(t *testing.T) {
	coded := func(code string) error {
		return &rpc.Error{Code: code, Message: code, Data: []byte(`{"delivered":"none"}`)}
	}
	for name, one := range map[string]struct {
		err  error
		code string // "" for one that is only not sent now
	}{
		"nothing takes its place":   {noSubstitute(i18n.Args{"launcher": "own", "machine": "server"}, true), proto.CodeLauncherMissing},
		"a pinned model is gone":    {coded(proto.CodeModelNotOffered), proto.CodeModelNotOffered},
		"a launcher sets its model": {i18n.Err("assistant-model_pick.err_locked", i18n.Args{"launcher": "shell"}), proto.CodeLauncherMissing},
		"the pin's launcher":        {coded(proto.CodeLauncherOutOfScope), proto.CodeLauncherOutOfScope},
		"an outdated computer":      {coded(proto.CodeNodeOutdated), proto.CodeNodeOutdated},
		"the picks can't be read":   {i18n.Err("assistant-model_pick.err_unreadable"), ""},
		"the model's limit":         {i18n.Err("assistant-start.model_quota_unavailable", i18n.Args{"model": "m"}), ""},
		"the conversation moves":    {coded(assistantwire.CodeConversationBusy), ""},
		"the computer reconnects":   {ReconnectingLauncherErrorOn("server", apierr.ErrReconnecting), ""},
		"the time ran out":          {context.DeadlineExceeded, ""},
	} {
		p, _, err := relayed(t, "own", func(p map[string]any) error { p["launcher"] = "half done"; return one.err })
		var refusal *rpc.Error
		switch {
		case err == nil || len(p) != 1:
			t.Errorf("%s: relayed with %v (%v)", name, p, err)
		case one.code == "":
			if !errors.Is(err, rpc.ErrNotSent) {
				t.Errorf("%s: %v, want it marked not sent", name, err)
			}
		case !errors.As(err, &refusal) || refusal.Code != one.code || callerror.Delivered(err) != "none" || errors.Is(err, rpc.ErrNotSent):
			t.Errorf("%s: %v, want %s", name, err, one.code)
		case one.code == proto.CodeLauncherMissing && !strings.Contains(string(refusal.Data), `"launcher":"own"`):
			t.Errorf("%s: the refusal does not name the deleted launcher: %s", name, refusal.Data)
		}
	}
}

// relayChecks is a computer that is asked about launchers: what it is asked about fails fails with err, until it is asked
// about another one after that. pin is the direction lead's, "" for none.
type relayChecks struct {
	pin, fails string
	err        error
	failed     bool
	asked      []string
	refused    error // what choosing a launcher came to
}

func (r *relayChecks) engine(ctx context.Context) func(string) (string, error) {
	return func(name string) (string, error) {
		r.asked = append(r.asked, name)
		if name == r.fails {
			r.failed = true
			return "", Asked(ctx, r.err)
		}
		if r.failed {
			r.fails = ""
		}
		engine, err := afterRemovalEngine(name)
		return engine, Asked(ctx, err)
	}
}

// relay relays a message to "chat", whose launcher own was deleted: on the pin when it runs the conversation's engine, else on
// what the conversation goes to (ApplyLogicalSegmentDefault), as Service.resolveLogicalSendModel has it.
func (r *relayChecks) relay(t *testing.T, c *Component) (params map[string]any, err error) {
	t.Helper()
	params = map[string]any{"text": "continue"}
	err = c.Relay(t.Context(), "server", "chat", "assistant", false, true, params,
		func(ctx context.Context, machine, sid string, p map[string]any, _ i18n.Lang, _, follows bool) (bool, error) {
			check := r.engine(ctx)
			if r.pin != "" {
				if engine, err := check(r.pin); err == nil && engine == "claude" {
					p["launcher"] = r.pin
					return true, nil
				}
			}
			_, _, r.refused = c.ApplyLogicalSegmentDefault(ctx, "assistant", machine, sid, machine, "own", "claude", "claude", "own", "", "high", "plan", "", "", false, follows, p, check)
			return true, r.refused
		})
	return params, err
}

func relayedAfterRemoval(t *testing.T, tc afterRemoval) *Component {
	t.Helper()
	c := tc.component(t)
	h := c.host.(segmentHost)
	h.conv = switchedLogicalConversation("server", "chat", "own", "claude", "claude", "own", "", "high")
	c.host = relayedHost{h}
	return c
}

// A computer that answers again between two questions has still not said whether the first launcher runs there. The message
// waits, instead of going to the default or a substitute, and the next try finds the launcher it belongs on (#52863).
func TestRelayWaitsWhenTheComputerMissedAnEarlierQuestion(t *testing.T) {
	coded := func(code string) error { return &rpc.Error{Code: code, Message: code} }
	for name, err := range map[string]error{
		"offline":      apierr.ErrOffline,
		"timeout":      context.DeadlineExceeded,
		"machine gone": coded(assistantwire.CodeMachineOffline),
		"link dropped": coded(assistantwire.CodeNodeClosed),
		"reconnecting": coded(devicewire.CodeNodeReconnecting),
		"deadline":     coded(devicewire.CodeDeadline),
	} {
		for what, tc := range map[string]struct {
			setup      afterRemoval
			pin, fails string
			want       string // where the next try goes
		}{
			"the pin, then the default":                 {afterRemoval{def: "claude"}, "shell", "shell", "shell"},
			"the pin, then a substitute":                {afterRemoval{def: "cx", substitutes: []string{"gw-key"}}, "shell", "shell", "shell"},
			"the default, then a substitute":            {afterRemoval{def: "claude", substitutes: []string{"gw-key"}}, "", "claude", "claude"},
			"the first substitute, then the second one": {afterRemoval{def: "cx", substitutes: []string{"shell", "gw-key"}}, "", "shell", "shell"},
		} {
			t.Run(name+"/"+what, func(t *testing.T) {
				c := relayedAfterRemoval(t, tc.setup)
				r := &relayChecks{pin: tc.pin, fails: tc.fails, err: err}
				if p, got := r.relay(t, c); !errors.Is(got, rpc.ErrNotSent) || !errors.Is(got, err) || len(p) != 1 {
					t.Fatalf("asked about %v: relayed with %v (%v), want it not sent", r.asked, p, got)
				}
				if r.refused == nil { // a choice may claim the one try that a model over its limit gets
					t.Fatalf("asked about %v: a launcher was chosen, and then not used", r.asked)
				}
				if p, got := r.relay(t, c); got != nil || p["launcher"] != tc.want {
					t.Fatalf("the next try: relayed with %v (%v), want it on %s", p, got, tc.want)
				}
			})
		}
	}
}

// The same where the choice comes to a launcher without another question to the computer.
func TestRelayWaitsWhenALauncherIsChosenWithoutAnAnswer(t *testing.T) {
	c := relayedAfterRemoval(t, afterRemoval{def: "claude"})
	params := map[string]any{"text": "continue"}
	err := c.Relay(t.Context(), "server", "chat", "assistant", false, true, params,
		func(ctx context.Context, _, _ string, p map[string]any, _ i18n.Lang, _, _ bool) (bool, error) {
			_ = Asked(ctx, apierr.ErrOffline)
			p["launcher"] = "claude"
			return true, nil
		})
	if !errors.Is(err, rpc.ErrNotSent) || len(params) != 1 {
		t.Fatalf("relayed with %v (%v), want it not sent", params, err)
	}
}

// A computer that says no has answered: the message goes on to the default, or to a substitute, at once.
func TestRelayGoesOnAfterTheComputerRefusedALauncher(t *testing.T) {
	coded := func(code string) error { return &rpc.Error{Code: code, Message: code} }
	for name, err := range map[string]error{
		"missing":        coded(proto.CodeLauncherMissing),
		"out of scope":   coded(proto.CodeLauncherOutOfScope),
		"own service":    coded(proto.CodeLauncherOwnService),
		"another kind":   coded(assistantwire.CodeLauncherOtherKind),
		"unknown engine": coded(assistantwire.CodeBadRequest),
	} {
		for what, tc := range map[string]struct {
			setup      afterRemoval
			pin, fails string
			want       string
		}{
			"the pin, then the default":      {afterRemoval{def: "claude"}, "shell", "shell", "claude"},
			"the default, then a substitute": {afterRemoval{def: "claude", substitutes: []string{"gw-key"}}, "", "claude", "gw-key"},
		} {
			c := relayedAfterRemoval(t, tc.setup)
			r := &relayChecks{pin: tc.pin, fails: tc.fails, err: err}
			if p, got := r.relay(t, c); got != nil || p["launcher"] != tc.want {
				t.Errorf("%s, %s: asked about %v: relayed with %v (%v), want it on %s", name, what, r.asked, p, got, tc.want)
			}
		}
	}
	c := relayedAfterRemoval(t, afterRemoval{def: "claude"})
	if p, err := (&relayChecks{pin: "cx"}).relay(t, c); err != nil || p["launcher"] != "claude" {
		t.Errorf("a pin of another agent: relayed with %v (%v), want it on claude", p, err)
	}
}
