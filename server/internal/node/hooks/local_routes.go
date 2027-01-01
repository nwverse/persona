package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

type reply struct {
	Output *any `json:"output,omitempty"`
	Retry  bool `json:"retry,omitempty"`
	OK     bool `json:"ok,omitempty"`
}

// RouteHook keeps external decision receipts out of the live authorization path.
func RouteHook(ctx context.Context, req nodeclient.Request, live func(context.Context, nodeclient.Request) (any, error), auth *Authorizer) (reply, bool) {
	switch req.Kind {
	case "hook":
		out, err := live(ctx, req)
		if errors.Is(err, ErrDisconnected) {
			return reply{Retry: true}, true
		}
		return reply{Output: &out}, true
	case "hook.decided":
		var in hookwire.Input
		if json.Unmarshal(req.Input, &in) == nil && in.HookEventName == "PermissionRequest" && nodeclient.ValidSessionID(string(in.SessionID)) {
			auth.Decide(in, time.Now())
		}
		return reply{OK: true}, true
	}
	return reply{}, false
}
