package sessionlist

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agysubagent"
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Projection supplies CLI and workspace evidence for a merged list.
type Projection interface {
	LinkParents([]proto.Session) map[string]string
	Show(*proto.Session, bool) bool
	Workspace(*proto.Session, *gitops.PassMemo)
	FinishLive([]proto.Session) (claudedesktop.Listing, func() map[string]bool)
	FinishInventory([]proto.Session, claudedesktop.Listing)
}
type DesktopRows interface {
	EligibleAgyCompact(*runtimeowner.Conn, proto.Session) bool
	DesktopArchived(*proto.Session) bool
}

// Finish keeps the order of ties, compacts rows in place and publishes a nil
// list for an empty inventory. Linking sees the complete set of parents.
func (p Publisher) Finish(out []proto.Session, claims map[string]runtimewire.AgyClaim, view Projection, desktop DesktopRows) []proto.Session {
	agyRuntimeIDs := view.LinkParents(out)
	reparentClaimedAgy(out, claims, agyRuntimeIDs)
	codexhierarchy.ResolveSessions(out)
	// A conversation that moved between Claude Code and Codex is one row, the session running it now: the sessions it
	// ran in before are left out (sessionexec/switchflow/move.go).
	var earlier map[string]bool
	if chains := p.state.EngineHistories(); chains != nil {
		earlier = modelswitch.JoinStretches(out, chains)
	}
	// The rows kept move down over the dropped ones, in order.

	var gitMemo gitops.PassMemo
	j := 0
	for i := range out {
		s := &out[i]
		if !view.Show(s, earlier[s.SessionID]) {
			continue
		}
		s.Title = transcript.ListTitle(s.Title)
		view.Workspace(s, &gitMemo)
		if j != i {
			out[j] = *s
		}
		j++
	}
	clear(out[j:])
	if j == 0 {
		view.FinishInventory(nil, claudedesktop.Listing{})
		return nil
	}
	out = out[:j]
	listing, keep := view.FinishLive(out)
	if out = listing.Fold(out, keep); len(out) == 0 {
		view.FinishInventory(nil, listing)
		return nil
	}
	for i := range out {
		s := &out[i]
		if s.Capabilities != nil && s.Capabilities.IdleCompactIfFull && !desktop.EligibleAgyCompact(p.runtimes.OwnerOf(s.SessionID), *s) {
			caps := *s.Capabilities // runtime rows share immutable capabilities
			caps.IdleCompactIfFull = false
			s.Capabilities = &caps
		}
		if !s.Assistant && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) &&
			(s.SourceKind == proto.SourceClaudeDesktop || s.AgentSurface == transcript.SurfaceDesktop) &&
			desktop.DesktopArchived(s) {
			runtimeextras.SettleDownstreamArchived(s)
		}
	}
	listing.LinkSides(out)                             // the desktop app's side sessions under the sessions that started them (#5935)
	nodekit.LinkPersonaSides(out, p.state.SideLinks()) // and the side chats opened here under theirs (fork_side.go, #19005)

	view.FinishInventory(out, listing)
	runtimeextras.SortNewestFirst(out)
	return out
}

// reparentClaimedAgy redirects Antigravity subagent links (ParentSessionID, RootSessionID, and AskingParentSessionID)
// from a suppressed agy-<conversation> row to the live herdr pane or runtime session owning that conversation, before
// hierarchy resolution propagates RootSessionID and space metadata.
func reparentClaimedAgy(sessions []proto.Session, claims map[string]runtimewire.AgyClaim, agyRuntimeIDs map[string]string) {
	if (len(claims) == 0 && len(agyRuntimeIDs) == 0) || len(sessions) == 0 {
		return
	}
	var mapped map[string]agysubagent.Claim
	if len(claims) > 0 {
		mapped = make(map[string]agysubagent.Claim, len(claims))
		for conv, claim := range claims {
			mapped[conv] = agysubagent.NewClaim(claim.Session, claim.Live)
		}
	}
	agysubagent.ReparentSessions(sessions, mapped, agyRuntimeIDs)
}
