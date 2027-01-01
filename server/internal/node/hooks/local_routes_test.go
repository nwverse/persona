package hooks

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestRouteDecisionWithdrawsOnlyMatchingLiveCall(t *testing.T) {
	var auth Authorizer
	in := hookwire.Input{HookEventName: "PermissionRequest", SessionID: "33333333-3333-4333-8333-333333333333", ToolName: "Bash", ToolUseID: "first", ToolInput: hookwire.Payload(`{"command":"example"}`)}
	live, answered, stop := auth.Watch(t.Context(), in)
	defer stop()
	send := func(in hookwire.Input) {
		t.Helper()
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		r, handled := RouteHook(t.Context(), nodeclient.Request{Kind: "hook.decided", Input: raw}, nil, &auth)
		if !handled || !r.OK || r.Output != nil || r.Retry {
			t.Fatalf("decision routed to live handler: %+v", r)
		}
	}
	other := in
	other.ToolUseID = "other"
	send(other)
	if answered() || live.Err() != nil {
		t.Fatal("canceled the wrong call")
	}
	send(in)
	if !answered() || live.Err() == nil {
		t.Fatal("matching call still waiting")
	}
}
