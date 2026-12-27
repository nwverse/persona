package archiveread

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// SessionLinks is the pure in-memory index of what the to-dos say of sessions: the ones an open to-do counts on, when
// the latest to-do of each was done, the reviews' reviewers, and locally observed pull request facts. The root builds
// it from s.todos under its lock; this type only answers the queries.
// The exported name is an alias so the domain-layer rule sees an unexported record (same pattern as Record).
type SessionLinks = sessionLinks

type sessionLinks struct {
	Open      map[[2]string]bool
	Done      map[[2]string]time.Time
	Reviewers map[[2]string]bool
	PRs       map[[2]string]SessionPRState
}

// SessionPRState summarizes locally observed pull request state for a session's linked to-dos without making any live
// forge calls during the auto-archive sweep (#44352).
// The exported name is an alias so the domain-layer rule sees an unexported record.
type SessionPRState = sessionPRState

type sessionPRState struct {
	HasOpenPR      bool
	HasUnmergedPR  bool
	HasMergedPR    bool
	LatestMergedAt time.Time
}

// AutoArchivePolicy holds the auto-archive durations and PR-linking flags for AutoArchivableWithPolicy.
// The exported name is an alias so the domain-layer rule sees an unexported record.
type AutoArchivePolicy = autoArchivePolicy

type autoArchivePolicy struct {
	Idle          time.Duration
	KeepOpenPRs   bool
	MergedPRGrace time.Duration
}

// AutoArchiveFacts holds per-session links and protection flags evaluated by AutoArchivableWithPolicy.
// The exported name is an alias so the domain-layer rule sees an unexported record.
type AutoArchiveFacts = autoArchiveFacts

type autoArchiveFacts struct {
	OnOpenTodo bool
	Filed      bool
	OnTodo     bool
	Reviewer   bool
	Pinned     bool
	Snoozed    bool
	LastDone   time.Time
	PR         SessionPRState
}

// MergeSessionPRState combines two SessionPRState summaries across multiple to-dos or session aliases.
func MergeSessionPRState(a, b SessionPRState) SessionPRState {
	out := SessionPRState{
		HasOpenPR:      a.HasOpenPR || b.HasOpenPR,
		HasUnmergedPR:  a.HasUnmergedPR || b.HasUnmergedPR,
		HasMergedPR:    a.HasMergedPR || b.HasMergedPR,
		LatestMergedAt: a.LatestMergedAt,
	}
	if b.LatestMergedAt.After(out.LatestMergedAt) {
		out.LatestMergedAt = b.LatestMergedAt
	}
	return out
}

// AllMerged reports whether the session has at least one locally observed merged delivery PR and no open or unmerged PR.
func (p sessionPRState) AllMerged() bool {
	return p.HasMergedPR && !p.HasOpenPR && !p.HasUnmergedPR
}

// Link is what the to-dos say of machine's session.
func (l sessionLinks) Link(machine, session string) (open, onTodo, reviewer bool, lastDone time.Time) {
	key := [2]string{machine, session}
	lastDone, onTodo = l.Done[key]
	return l.Open[key], onTodo || l.Open[key], l.Reviewers[key], lastDone
}

// Row is what the to-dos say of row: of its id and of every id it is also known by (an agy conversation a to-do or a
// filing names by its pane's row, agyaliases.go). Filed is the filing book by canonical machine and session.
func (l sessionLinks) Row(machine, canonical string, c proto.Session, filed map[[2]string]bool) (open, isFiled, onTodo, reviewer bool, lastDone time.Time) {
	for _, id := range append([]string{c.SessionID}, c.Aliases()...) {
		o, t, r, d := l.Link(machine, id)
		open, onTodo, reviewer = open || o, onTodo || t, reviewer || r
		if d.After(lastDone) {
			lastDone = d
		}
		isFiled = isFiled || filed[[2]string{canonical, id}]
	}
	return open, isFiled, onTodo, reviewer, lastDone
}

// RowPR merges locally observed PR state across c's own session ID and all of its aliases.
func (l sessionLinks) RowPR(machine string, c proto.Session) SessionPRState {
	if len(l.PRs) == 0 {
		return SessionPRState{}
	}
	var out SessionPRState
	for _, id := range append([]string{c.SessionID}, c.Aliases()...) {
		if pr, ok := l.PRs[[2]string{machine, id}]; ok {
			out = MergeSessionPRState(out, pr)
		}
	}
	return out
}

// SessionClosed reports c's tab is gone: it runs in no host (no pane, no engine host), is not working or starting, and
// only its transcript is listed.
//
// The status does not say so. A closed session often reads `interrupted`, not `offline`: when a node restarts, it
// marks the offline rows Persona had started in a pane before that boot as interrupted, so the apps offer "Continue"
// (node interrupted.go), and the mark stays until a message resumes the session. The unified state has no case for
// that status, so those rows read `unknown` (agentState, fleet.go). A row can also keep the `idle` or `unknown` its
// host last said after the pane went. So `unknown` means "the host cannot tell" only while there is a host or a pane.
//
// A session another tool lists (SourceKind) never has a pane of ours: it is closed only when that tool says offline.
func SessionClosed(c proto.Session) bool {
	if c.PaneID != "" || c.Host != "" || c.Starting {
		return false
	}
	if c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.State == proto.StateWorking {
		return false
	}
	return c.SourceKind == "" || c.Status == proto.StatusOffline
}

// WakePending reports the manager is to act on c by itself (a wake to check, a "Continue"), or c waits on something the
// manager follows for it (the user's answer, another agent, CI, a moment's model failure).
func WakePending(c proto.Session) bool {
	return c.Work != nil && (c.Work.Phase == proto.WorkBlocked || !c.Work.WakeAt.IsZero())
}

// DesktopSidebarOwned reports a session whose active list and archive lifecycle are owned by a desktop app's sidebar
// (such as Claude Desktop or the Codex App). Automatic archiving never hides such a session behind a Persona-only
// archive regardless of SourceKind: only an archive in that desktop app (which the node honors) or an explicit archive
// by the user in Persona (which syncs natively where supported) removes it from the list (#8408, #40213).
func DesktopSidebarOwned(c proto.Session) bool {
	return c.AgentSurface == transcript.SurfaceDesktop
}

// AutoArchivable says whether c may be archived by itself now under the base idle window: closed, idle for idle since
// its last step, since its latest to-do was done (lastDone) and since its archive state last changed (a session the
// user restored is not taken straight back), and none of the protected cases below.
func AutoArchivable(c proto.Session, now time.Time, idle time.Duration, onOpenTodo, filed, onTodo, reviewer bool, lastDone time.Time) bool {
	return AutoArchivableWithPolicy(c, now, AutoArchivePolicy{Idle: idle}, AutoArchiveFacts{
		OnOpenTodo: onOpenTodo,
		Filed:      filed,
		OnTodo:     onTodo,
		Reviewer:   reviewer,
		LastDone:   lastDone,
	})
}

// AutoArchivableWithPolicy extends AutoArchivable with pinned/snoozed protection, open-PR exemption, and the shorter
// merged-PR auto-archive grace window (#44352).
func AutoArchivableWithPolicy(c proto.Session, now time.Time, policy AutoArchivePolicy, facts AutoArchiveFacts) bool {
	switch {
	case (policy.Idle <= 0 && policy.MergedPRGrace <= 0) || c.Archived || facts.OnOpenTodo || facts.Filed || facts.Reviewer:
		return false
	case facts.Pinned || facts.Snoozed || c.IsSnoozedAt(now):
		return false
	case c.Assistant || c.IsSubagent || !AutoArchiveSource(c.SourceKind):
		return false
	case DesktopSidebarOwned(c):
		return false
	case !SessionClosed(c) || c.UpdatedAt.IsZero():
		return false
	case CloseBusy(c):
		return false // working, starting, a card waiting, queued input, background work
	case WakePending(c):
		return false
	case policy.KeepOpenPRs && facts.PR.HasOpenPR:
		return false
	case !facts.OnTodo && c.AwaitsReply:
		return false // nobody answered what it asked, and no to-do says the matter is over
	}
	last := c.UpdatedAt
	if facts.LastDone.After(last) {
		last = facts.LastDone
	}
	if at := c.ArchiveChangedAt; at != nil && at.After(last) {
		last = *at
	}
	if policy.MergedPRGrace > 0 && facts.PR.AllMerged() && !c.AwaitsReply {
		mergedLast := last
		if facts.PR.LatestMergedAt.After(mergedLast) {
			mergedLast = facts.PR.LatestMergedAt
		}
		if now.Sub(mergedLast) >= policy.MergedPRGrace {
			return true
		}
	}
	return policy.Idle > 0 && now.Sub(last) >= policy.Idle
}

// AutoArchiveSource reports whether non-desktop rows of sourceKind may archive themselves: Persona's own (none), a
// Codex CLI thread the node reads from Codex's records, or a runtime's session. Desktop-surface sessions are always
// excluded by DesktopSidebarOwned regardless of SourceKind; eligible automatic archives stay Persona's (Record.PersonaOnly).
func AutoArchiveSource(kind string) bool {
	return kind == "" || kind == "codex_history" || kind == proto.SourceRuntime
}
