package desktop

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const claudeDesktopLauncher = claudedesktop.DesktopLauncherName

// DecorateSession gives a Claude Code row the same project identity live and
// offline. The original folder survives a desktop-created worktree or a later
// cwd change; the session's own working directory and transcript identity stay.
func (s *Service) DecorateSession(session *proto.Session, index claudedesktop.ClaudeDesktopIndex, projects map[string]string) {
	if s.sessionScoped || session.PaneID != "" || session.SpaceID != "" || session.Assistant ||
		(session.SourceKind != "" && session.SourceKind != proto.SourceClaudeDesktop) {
		return
	}
	about, indexed := index.About[session.SessionID]
	pendingImport := s.pendingImport(session.SessionID, index)
	if !indexed && !pendingImport && session.SourceKind == "" && session.AgentSurface == transcript.SurfaceDesktop {
		if launcher, configDir, ok := s.ports.SessionLauncher(session.SessionID); ok &&
			configDir != "" && launcher != claudeDesktopLauncher {
			// A fork of a Desktop transcript retains the historical entrypoint in its copied lines.
			session.AgentSurface = ""
			return
		}
	}
	if !indexed && !pendingImport && session.SourceKind != proto.SourceClaudeDesktop && session.AgentSurface != transcript.SurfaceDesktop {
		return
	}
	session.AgentName, session.AgentSurface, session.SourceKind = "Claude Desktop", transcript.SurfaceDesktop, proto.SourceClaudeDesktop
	if session.Capabilities == nil {
		// Resting desktop rows carry SourceKind: claude_desktop, and clients treat any sourced row with nil
		// capabilities as read-only / non-sendable. Populate explicit capabilities without touching live rows
		// whose Capabilities already came from outsideCapabilities.
		session.Capabilities = s.offlineCapabilities(session.SessionID, index, pendingImport)
	}
	if index.Scheduled[session.SessionID] {
		session.SetAgentIntroduced(true)
	}
	root := s.claudeProjectRoot(firstNonEmpty(about.OriginCwd, about.Cwd, session.Cwd), projects)
	if environment, saved := index.Environments[about.Environment]; saved {
		if root == "" {
			root = s.claudeProjectRoot(environment.Cwd, projects)
		}
		session.RepoRoot = root
		session.SpaceKind, session.SpaceID, session.SpaceName = proto.SourceClaudeDesktop, about.Environment, environment.Name
		return
	}
	if root == "" {
		return
	}
	// Older Desktop entries can lack their original folder. A transcript in an actual
	// worktree then identifies the repository even if the index only kept a plain directory.
	if about.OriginCwd == "" && about.Cwd != session.Cwd && filepath.IsAbs(session.Cwd) && !identity.InICloud(session.Cwd) &&
		!codexhierarchy.RepositoryMarker(root) && codexhierarchy.RepositoryMarker(session.Cwd) {
		root = s.claudeProjectRoot(session.Cwd, projects)
	}
	session.RepoRoot = root
	if id, name := s.directoryProject(root); id != "" {
		session.SpaceKind, session.SpaceID, session.SpaceName = proto.SourceClaudeDesktop, id, name
	}
}

// Capabilities returns baseline capabilities for a resting or newly started
// Claude Desktop row. Modes and pane queue controls stay explicitly false to
// match live Claude Desktop rows (#1843, #12789).
func Capabilities(canSend bool) *proto.SessionCapabilities {
	return &proto.SessionCapabilities{
		Read:         true,
		Send:         canSend,
		Modes:        proto.CanModes(false),
		QueueEdit:    proto.Bool(false),
		QueueSendNow: proto.Bool(false),
	}
}

// pendingImport reports whether session id is a persisted claude-desktop launch awaiting import
// that ensureDesktopImport will still accept (not deleted, archived, or already replaced).
func (s *Service) pendingImport(id string, index claudedesktop.ClaudeDesktopIndex) bool {
	if !s.desktopOpens || s.sessionScoped || index.About[id].Local != "" {
		return false
	}
	launcher, _, ok := s.ports.SessionLauncher(id)
	if !ok || launcher != claudeDesktopLauncher {
		return false
	}
	if !index.Named[id] && (index.Deleted[id] || index.DeletedFromEntry[id]) {
		return false
	}
	if visible, known := index.Visible[id]; known && !visible {
		return false
	}
	return len(index.Earlier[id]) == 0
}

// offlineCapabilities advertises Send only when this node can wake and deliver to the resting
// session through sendThroughDesktopApp or desktopWentOn.
func (s *Service) offlineCapabilities(id string, index claudedesktop.ClaudeDesktopIndex, pendingImport bool) *proto.SessionCapabilities {
	caps := Capabilities(false)
	if !s.desktopOpens || s.sessionScoped {
		return caps
	}
	if index.About[id].Local != "" || pendingImport {
		caps.Send = true
		return caps
	}
	for _, next := range index.Earlier[id] {
		if !next.Archived {
			caps.Send = true
			return caps
		}
	}
	return caps
}
