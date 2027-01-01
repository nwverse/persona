package hooks

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
)

// holdStop holds an agent's stop once when its turn did work and either its last reply has no closeout
// (docs/assistant/agent-work.md "Closeout") or produced/updated files carry pending-approval markers missing from the
// closeout (#32651). Never twice in a row (stop_hook_active), never for an assistant conversation or a subagent, and
// never when the reply or the turn cannot be read.
func holdStop(parent context.Context, peer *rpc.Peer, facts CloseoutFacts, req nodeclient.Request, in hookwire.Input) *stopReply {
	if req.ReportOnly || in.HookEventName != "Stop" || in.AgentID != "" || in.StopHookActive || peer == nil {
		return nil
	}
	reply := in.LastAssistantMessage
	if trimmed := strings.TrimSpace(reply); trimmed == "" || strings.HasPrefix(trimmed, "API Error") || facts.IsAssistant(in) {
		return nil
	}
	worked, hasCloseout, pendingFiles := closeout.PendingApprovalPaths(reply, in.TranscriptPath, in.Cwd)
	if !worked || hasCloseout && len(pendingFiles) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	result, err := buswire.Call(ctx, peer, assistantwire.CloseoutCheckMethod, assistantwire.CloseoutCheckRequest{
		SessionID:            string(in.SessionID),
		PendingApprovalFiles: pendingFiles,
	})
	if err != nil || result.Reason == "" {
		return nil
	}
	return &stopReply{"block", result.Reason}
}

type stopReply struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}
