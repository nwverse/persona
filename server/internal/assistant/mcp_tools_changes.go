package assistant

import (
	"context"
	"time"
)

// mcpToolsHeartbeat is a discovery heartbeat, not a legacy startup wait. Revision-aware calls never use leaderListWait.
var mcpToolsHeartbeat = 30 * time.Second

// mcpToolsWatchEvent is a test-only observation hook. Production leaves it nil.
var mcpToolsWatchEvent func(string)

func noteMCPWatchEvent(event string) {
	if mcpToolsWatchEvent != nil {
		mcpToolsWatchEvent(event)
	}
}

// extensionToolsChanged is the extmgr Manager's Options.MCPToolsChanged callback (wired in main.go beside
// TracksChanged): an extension install, upgrade, switch or market change altered the offered mcp_tools set, so
// running personad mcp discovery watches must rotate their cursor and relist.
func (s *Service) extensionToolsChanged() { s.mcpChanges.Notify() }

func (s *Service) mcpDiscoveryContext(ctx context.Context, machine, session string, assistant bool) context.Context {
	if assistant && machine != "" && session != "" {
		row, known := s.session(ctx, machine, session)
		ctx = context.WithValue(ctx, callerSpaceSnapshotKey{}, callerSpaceSnapshot{machine, session, row, known})
	}
	return context.WithValue(ctx, guardDecisionKey{}, &guardDecisionCapture{})
}
