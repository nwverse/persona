package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ViewStopCheckTimeout bounds the hub view-repair check invoked on an assistant Stop hook.
const ViewStopCheckTimeout = 5 * time.Second

// ViewStopCheck checks whether an assistant Stop hook output contains a persona-view block that needs one repair turn
// before completion is reported. It returns the hook block response or nil when no repair is required.
func ViewStopCheck(
	parent context.Context,
	peer *rpc.Peer,
	isAssistant func(sessionID string) bool,
	reportOnly bool,
	hookEventName, agentID string,
	stopHookActive bool,
	sessionID, lastAssistantMessage string,
) any {
	if reportOnly || hookEventName != "Stop" || agentID != "" || stopHookActive || peer == nil || !wire.HasAssistantView(lastAssistantMessage) || isAssistant == nil || !isAssistant(sessionID) {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, ViewStopCheckTimeout)
	defer cancel()
	input := assistantwire.ViewCheckRequest{SessionID: sessionID, Message: lastAssistantMessage}
	result, err := buswire.Call(ctx, peer, assistantwire.ViewCheckMethod, input)
	if err != nil || result.Reason == "" {
		return nil
	}
	return map[string]any{"decision": "block", "reason": result.Reason}
}
