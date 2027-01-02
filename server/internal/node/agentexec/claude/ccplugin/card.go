package ccplugin

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Card binds the plugin request to a stable interaction across renewals.
func Card(in hookwire.Input, pid int, reqID string, created, now time.Time) proto.Interaction {
	ix := proto.Interaction{
		ID:              hooks.InteractionID(in, peer.PermAttempt(pid, reqID)),
		SessionID:       string(in.SessionID),
		Agent:           "claude",
		Cwd:             in.Cwd,
		CreatedAt:       created.UTC(),
		ExpiresAt:       now.Add(nodeclient.HookTimeout).UTC(),
		ToolName:        in.ToolName,
		ToolUseID:       string(in.ToolUseID),
		ToolInput:       json.RawMessage(in.ToolInput),
		Resumable:       true,
		AgentID:         string(in.AgentID),
		AgentType:       string(in.AgentType),
		MCPServerName:   in.MCPServerName,
		MCPConfigSource: in.MCPConfigSource,
		ContextText:     hooks.ApprovalContextText(in.LastAssistantMessage),
	}
	if in.MCPServer != nil {
		ix.MCPServerName, ix.MCPConfigSource = in.MCPServer.Name, in.MCPServer.Source
	}
	return ix
}
func CompleteTitle(ix *proto.Interaction, nameSource, name string) {
	if ix.SessionTitle == "" && nameSource != "derived" {
		ix.SessionTitle = name
	}
	if ix.SessionTitle == "" && ix.Cwd != "" {
		ix.SessionTitle = filepath.Base(ix.Cwd)
	}
}

// await returns false when the next poll must renew an unanswered request.
func await(ctx context.Context, ready <-chan struct{}, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ready:
		return true
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}
