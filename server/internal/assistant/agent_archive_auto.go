package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
)

// Archiving closed sessions by themselves (docs/assistant/todos.md "Closed sessions archive themselves", #3618). A
// finished task's agent is closed a few minutes after the task (tasks_close.go) and an idle one after half a day
// (tasks_idle.go), but the closed session stays in the lists as stopped, and the few agents that matter get lost among
// them. A closed session that has been idle for archive_closed_days, and is on no to-do or only on done ones, is
// archived with the archive the apps use (agent_archives.go): reversible, nothing is deleted, it is listed under
// Archived, and a message to it restores and resumes it as ever.
//
// PR-aware auto-archive (#44352): when keep_open_pr_sessions is enabled (default true), any session whose locally
// observed associated PR is still open is exempted from automatic archiving without issuing extra forge API calls.
// When archive_merged_pr_hours is non-zero (default 2h), a closed session whose associated delivery PRs are all
// observed merged—and that passes all protection invariants—auto-archives on that shorter post-merge grace window.
//
// Never archived (autoArchivable): a session still in a host (a pane or an engine host, whatever state the host
// reads), or working, starting or with background work; one
// with a card waiting or queued input; one the manager is to wake or continue (session_work); one linked to an open
// to-do; one the owner pinned or actively snoozed; one the owner filed under a current direction
// (direction_sessions_keep.go, #11515); an assistant
// conversation; a review's reviewer; a subagent's row; a session another tool lists live (an app-server's row); any
// desktop app's session (agent_surface "desktop", Claude Desktop or the Codex App), whose sidebar keeps it until
// archived there or by the user here (#8408, #40213); with no to-do, one whose last words ask the user something.
//
// A closed non-desktop Codex thread (codex_history) or runtime session is archived like the rest. Every automatic
// archive is Persona's alone (personaOnly): the tool that owns it is not asked to archive it (#25036,
// internal/assistant/nativearchive), nor to restore it when the archive is lifted. Only the user's archive changes
// another tool.

const (
	// defaultArchiveClosedDays is archive_closed_days when unset; 0 turns the pass off.
	defaultArchiveClosedDays = 3
	maxArchiveClosedDays     = 3650
	// defaultArchiveMergedPRHours is archive_merged_pr_hours when unset; 0 turns fast post-merge archiving off.
	defaultArchiveMergedPRHours = 2
	maxArchiveMergedPRHours     = 8760
)

var (
	// autoArchiveEvery is how often closed sessions are looked at (the loop's own tick is taskCloseEvery).
	autoArchiveEvery = 5 * time.Minute
	// autoArchiveBatch bounds one pass: each archive is a write of the archive records and a list refresh.
	autoArchiveBatch = 20
)

// archiveClosedAfter is how long a closed session must be idle before it is archived; 0 when the pass is off.
func (s *Service) archiveClosedAfter(ctx context.Context) time.Duration {
	d := defaultArchiveClosedDays
	if v := s.settings(ctx).ArchiveClosedDays; v != nil && *v >= 0 && *v <= maxArchiveClosedDays {
		d = *v
	}
	return time.Duration(d) * 24 * time.Hour
}

// keepOpenPRSessions reports whether sessions with locally observed open PRs are exempted from auto-archive.
func (s *Service) keepOpenPRSessions(ctx context.Context) bool {
	if v := s.settings(ctx).KeepOpenPRSessions; v != nil {
		return *v
	}
	return true
}

// archiveMergedPRAfter is the shorter post-merge grace window for closed sessions whose delivery PRs have all merged;
// 0 turns fast post-merge archiving off.
func (s *Service) archiveMergedPRAfter(ctx context.Context) time.Duration {
	h := defaultArchiveMergedPRHours
	if v := s.settings(ctx).ArchiveMergedPRHours; v != nil && *v >= 0 && *v <= maxArchiveMergedPRHours {
		h = *v
	}
	return time.Duration(h) * time.Hour
}

func (s *Service) autoArchivePolicy(ctx context.Context) archiveread.AutoArchivePolicy {
	idle := s.archiveClosedAfter(ctx)
	if idle <= 0 {
		// archive_closed_days == 0 turns the entire automatic archive pass off.
		return archiveread.AutoArchivePolicy{}
	}
	return archiveread.AutoArchivePolicy{
		Idle:          idle,
		KeepOpenPRs:   s.keepOpenPRSessions(ctx),
		MergedPRGrace: s.archiveMergedPRAfter(ctx),
	}
}

// todoLocalPRState summarizes locally observed PR facts on t without calling any external forge API.
func todoLocalPRState(t Todo) archiveread.SessionPRState {
	var out archiveread.SessionPRState
	seen := map[string]bool{}
	noteFact := func(f TodoPRStatus) {
		key := normalizePRKey(f.URL)
		if key != "" {
			seen[key] = true
		}
		switch strings.ToLower(strings.TrimSpace(f.State)) {
		case "open":
			out.HasOpenPR = true
			out.HasUnmergedPR = true
		case "merged":
			out.HasMergedPR = true
			if f.MergedAt != nil && f.MergedAt.After(out.LatestMergedAt) {
				out.LatestMergedAt = *f.MergedAt
			} else if f.MergedAt == nil && f.CheckedAt.After(out.LatestMergedAt) {
				out.LatestMergedAt = f.CheckedAt
			}
		case "closed":
			out.HasUnmergedPR = true
		default:
			out.HasUnmergedPR = true
		}
	}
	if t.PRStatus != nil {
		noteFact(*t.PRStatus)
	}
	for _, f := range t.OtherPRs {
		noteFact(f)
	}
	checkURL := func(u string) {
		key := normalizePRKey(u)
		if key == "" || seen[key] {
			return
		}
		if f, ok := todoObservedPRState(t, u); ok {
			noteFact(f)
			return
		}
		// A known PR URL whose status has never been observed cannot be assumed merged.
		out.HasUnmergedPR = true
	}
	if t.PRURL != "" {
		checkURL(t.PRURL)
	}
	for _, u := range t.PRs {
		checkURL(u)
	}
	return out
}

// sessionLinks reads the to-dos' links and locally observed PR facts into the pure archiveread index. A link that was
// released or dismissed no longer holds its session for an open to-do; for a done one it still dates the session's last
// use and supplies its observed PR status.
func (s *Service) sessionLinks() archiveread.SessionLinks {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	l := archiveread.SessionLinks{
		Open:      map[[2]string]bool{},
		Done:      map[[2]string]time.Time{},
		Reviewers: map[[2]string]bool{},
		PRs:       map[[2]string]archiveread.SessionPRState{},
	}
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		prState := todoLocalPRState(*t)
		hasPR := prState.HasOpenPR || prState.HasUnmergedPR || prState.HasMergedPR
		for _, a := range t.Agents {
			key := [2]string{a.MachineID, a.SessionID}
			if a.Source == sourceReview {
				l.Reviewers[key] = true
			}
			if hasPR && a.DismissedAt == nil {
				l.PRs[key] = archiveread.MergeSessionPRState(l.PRs[key], prState)
			}
			switch {
			case t.DoneAt == nil:
				if a.ReleasedAt == nil && a.DismissedAt == nil {
					l.Open[key] = true
				}
			case t.DoneAt.After(l.Done[key]):
				l.Done[key] = *t.DoneAt
			}
		}
	}
	for key := range s.todos.activeBySession { // the open to-do each agent works for, as the rest of the manager reads it
		l.Open[key] = true
	}
	return l
}

func (s *Service) sessionPinned(machine string, c proto.Session) bool {
	matcher := s.agentPrefs().PinnedMatcher(machine)
	if matcher == nil {
		return false
	}
	if matcher(c.SessionID) {
		return true
	}
	for _, id := range c.Aliases() {
		if matcher(id) {
			return true
		}
	}
	return false
}

func (s *Service) autoArchiveFacts(machine string, c proto.Session, now time.Time, links archiveread.SessionLinks, filed map[[2]string]bool) archiveread.AutoArchiveFacts {
	open, isFiled, onTodo, reviewer, lastDone := links.Row(machine, s.canonical(machine), c, filed)
	return archiveread.AutoArchiveFacts{
		OnOpenTodo: open,
		Filed:      isFiled,
		OnTodo:     onTodo,
		Reviewer:   reviewer,
		Pinned:     s.sessionPinned(machine, c),
		Snoozed:    s.agentPrefs().IsSnoozed(machine, c, now),
		LastDone:   lastDone,
		PR:         links.RowPR(machine, c),
	}
}

// autoArchiveCandidates are the sessions on reachable machines that may be archived now (archiveread.AutoArchivableWithPolicy),
// by machine and session id.
func (s *Service) autoArchiveCandidates(ctx context.Context, now time.Time) [][2]string {
	policy := s.autoArchivePolicy(ctx)
	if (policy.Idle <= 0 && policy.MergedPRGrace <= 0) || !s.todosLoaded() { // without the to-dos nothing says which sessions open ones count on
		return nil
	}
	links := s.sessionLinks()
	filed, err := s.directionFiledSessions(ctx, s.settings(ctx))
	if err != nil { // nor without the filing book which ones a direction holds
		s.logf("auto archive: %v", err)
		return nil
	}
	var out [][2]string
	for _, d := range s.devices(ctx) {
		if !d.Reachable {
			continue
		}
		list, err := s.sessions(ctx, d.ID)
		if err != nil {
			continue
		}
		for _, c := range list {
			facts := s.autoArchiveFacts(d.ID, c, now, links, filed)
			if archiveread.AutoArchivableWithPolicy(c, now, policy, facts) {
				out = append(out, [2]string{d.ID, c.SessionID})
			}
		}
	}
	return out
}

// archiveClosedSessions archives the closed sessions that are due, at most autoArchiveBatch of them, and answers how
// many it took. Each is looked at again as the archive sees it just before, with the to-dos and the filing book read
// anew: a message, a card, a to-do, a snooze, a pin, or a filing that came meanwhile keeps it.
func (s *Service) archiveClosedSessions(ctx context.Context, now time.Time) int {
	policy := s.autoArchivePolicy(ctx)
	took := 0
	changed := map[string]bool{}
	for _, key := range s.autoArchiveCandidates(ctx, now) {
		if took >= autoArchiveBatch || ctx.Err() != nil {
			break
		}
		row, err := s.agentArchiveTarget(ctx, key[0], key[1])
		if err != nil {
			continue // gone, or an assistant conversation after all
		}
		filed, err := s.directionFiledSessions(ctx, s.settings(ctx))
		if err != nil {
			break // the book could not be read: the next pass tries again
		}
		facts := s.autoArchiveFacts(key[0], row, now, s.sessionLinks(), filed)
		if !archiveread.AutoArchivableWithPolicy(row, now, policy, facts) {
			continue
		}
		actx := withArchiveSource(ctx, &proto.ArchiveSource{
			Kind:   proto.ArchiveSourceAutoClosed,
			Action: proto.ArchiveActionAutoClosed,
		})
		if err := s.noteAgentArchive(actx, row, true); err != nil {
			s.logf("auto archive %s/%s: %v", row.MachineID, short(row.SessionID), err)
			break // the records could not be written: the next pass tries again
		}
		took++
		changed[row.MachineID] = true
		s.logf("auto archive: archived closed session %s/%s, idle since %s (restores on the next message)",
			row.MachineID, short(row.SessionID), row.UpdatedAt.UTC().Format(time.RFC3339))
	}
	for machine := range changed {
		s.publishList(machine)
	}
	return took
}
