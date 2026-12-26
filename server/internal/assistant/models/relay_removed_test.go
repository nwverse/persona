package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// relayedHost has the switched conversation a relayed message is for.
type relayedHost struct{ segmentHost }

func (h relayedHost) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return h.conv, nil
}

// relayed is the component with conversation "chat" still switched to launcher; own is the one that was deleted.
func (tc afterRemoval) relayed(t *testing.T, launcher string) *Component {
	t.Helper()
	c := tc.component(t)
	h := c.host.(segmentHost)
	h.conv = switchedLogicalConversation("server", "chat", launcher, "claude", "claude", launcher, tc.model, "high")
	h.conv.Segments[1].PermissionMode = "plan"
	c.host = relayedHost{h}
	return c
}

// Whatever is set up, what is relayed to a conversation whose launcher was deleted goes where a message typed there goes,
// with the same model, effort and permission mode. Where that is refused it waits as for any missing launcher: with that
// code, and certain not to have arrived.
func TestRelayAfterRemovalGoesWhereATypedMessageGoes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tc := drawAfterRemoval(rt)
		supervision := rapid.Bool().Draw(rt, "supervision") && !tc.limited // that also waits for the model's limit
		c := tc.relayed(t, "own")
		want, typed := tc.next(t, c, "own", tc.model, "high")
		p := map[string]any{"text": "continue"}
		err := c.ApplyRelay(t.Context(), "server", "chat", "assistant", supervision, tc.follows, p)
		if want == "" {
			var refusal *rpc.Error
			if !errors.As(err, &refusal) || refusal.Code != proto.CodeLauncherMissing || callerror.Delivered(err) != "none" || errors.Is(err, rpc.ErrNotSent) || len(p) != 1 {
				rt.Fatalf("%+v: relayed with %v (%v), want launcher_missing", tc, p, err)
			}
			return
		}
		if err != nil {
			rt.Fatalf("%+v: refused (%v), typed it goes to %s", tc, err, want)
		}
		for _, key := range []string{"text", "launcher", "model", "effort", "permission_mode"} {
			if fmt.Sprint(cmp.Or(p[key], any(""))) != fmt.Sprint(cmp.Or(typed[key], any(""))) {
				rt.Fatalf("%+v: relayed with %v, typed with %v", tc, p, typed)
			}
		}
	})
}

// A pinned direction lead goes on with its pin, as a message typed there does; with a model of its own, or when the pin
// runs another agent, by the rules for a deleted launcher.
func TestRelayAfterRemovalInAPinnedLead(t *testing.T) {
	for _, tc := range []struct{ pin, model, launcher, with string }{
		{pin: "shell", launcher: "shell", with: "m-pin"},
		{pin: "shell", model: "m", launcher: "gw-key"},
		{pin: "cx", launcher: "gw-key"},
	} {
		c := afterRemoval{def: "gw-key", model: tc.model}.relayed(t, "own")
		c.directions = dirLeadHost{leads: map[string]bool{"chat": true}}
		if err := c.PutSetting(t.Context(), DirectionPinsKey, map[string]assistantwire.ModelDirectionPin{"chat": {DirectionID: "chat", Provider: "launcher." + tc.pin, Model: "m-pin"}}); err != nil {
			t.Fatal(err)
		}
		p := map[string]any{"text": "continue"}
		if err := c.ApplyRelay(t.Context(), "server", "chat", "assistant", false, true, p); err != nil || p["launcher"] != tc.launcher || tc.with != "" && p["model"] != tc.with {
			t.Errorf("%+v: relayed with %v (%v)", tc, p, err)
		}
	}
}

// One whose launcher was not deleted, or is back, is relayed to as before.
func TestRelayToALauncherThatIsThere(t *testing.T) {
	p := map[string]any{"text": "continue"}
	if err := (afterRemoval{def: "claude"}).relayed(t, "shell").ApplyRelay(t.Context(), "server", "chat", "assistant", false, true, p); err != nil || p["launcher"] != "shell" || p["effort"] != "high" {
		t.Fatalf("relayed with %v (%v), want it on shell", p, err)
	}
}
