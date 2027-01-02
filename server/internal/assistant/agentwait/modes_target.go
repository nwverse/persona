package agentwait

import "github.com/nwverse/persona/server/internal/proto"

// StoppedClaudeModesTarget reports whether a stopped session is a Claude Code terminal session that can save modes
// for next start.
func StoppedClaudeModesTarget(c proto.Session) bool {
	return !c.Assistant && c.SourceKind == "" && c.AgentSurface != "desktop" && (c.Agent == "" || c.Agent == "claude")
}
