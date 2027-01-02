package node

// OMP stopped-session disk resolution and sessions.history projection. The scan, catalog and transcript caches live in
// server/internal/node/agentexec/light; this file keeps the node-owned lookup wiring: the live-pane guard, ownership,
// scope and blocked-session rules.

import (
	"path/filepath"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// ompSessions returns the recent stopped sessions, newest first: the zero-value DiskStore handle caches the scan for
// its TTL, and a scan that runs out of time keeps the last result.
func (n *Node) ompSessions() []light.DiskSession {
	dir := filepath.Join(light.AgentDir(n.home), "sessions")
	return n.ompDisk.Sessions(dir)
}

// ompDiskSession is the recent session id on disk, live or not.
func (n *Node) ompDiskSession(id string) (light.DiskSession, bool) {
	if id == "" {
		return light.DiskSession{}, false
	}
	for _, s := range n.ompSessions() {
		if s.ID == id {
			return s, true
		}
	}
	return light.DiskSession{}, false
}

// ompSession is the stopped session id, false when it is not one of the recent ones (a live session has a row of its
// own and is not listed from disk), or when a live family pane may be writing its file.
func (n *Node) ompSession(id string) (light.DiskSession, bool) {
	if _, live := n.agent(id); id == "" || live {
		return light.DiskSession{}, false
	}
	s, ok := n.ompDiskSession(id)
	if !ok || n.ompDiskWrittenByLivePane(s) {
		return light.DiskSession{}, false
	}
	return s, true
}

// ompDiskWrittenByLivePane reports whether an omp pane the node knows only by its fallback id runs in the session's
// directory, so its file may be the one omp is still writing. The pane snapshot is read under the node lock; the
// directory comparison itself is the light owner's pure rule and never scans with the lock held.
func (n *Node) ompDiskWrittenByLivePane(s light.DiskSession) bool {
	live := n.ompFallbackPanes()
	return len(live) > 0 && light.DiskWrittenByLivePane(s, live)
}

// OmpOfflineRows are the stopped sessions no live row covers, as the list wants them.
func (source piCLI) OmpOfflineRows(seen map[string]bool) []proto.Session {
	n := source.n
	var out []proto.Session
	for _, d := range n.ompSessions() {
		if seen[d.ID] || d.ID == "" || n.ompDiskWrittenByLivePane(d) {
			continue // a live row covers it, or a live pane may be writing it
		}
		out = append(out, light.OfflineSessionRow(d))
	}
	return out
}

// ompDiskAny resolves an omp session id to its file: the recent bounded scan first (its cache is warm on list
// passes), then the uncapped catalog for sessions older than the 7-day / 80-row live window.
func (n *Node) ompDiskAny(id string) (light.DiskSession, bool) {
	if id == "" {
		return light.DiskSession{}, false
	}
	if s, ok := n.ompDiskSession(id); ok {
		return s, true
	}
	return n.ompLocal.FullFind(n.home, id)
}

// ompHistory lists every stopped omp session updated in the window, whatever its age or count. It is the uncapped
// counterpart of OmpOfflineRows. runtimeIDs names session ids a connected omp-family runtime already serves through
// its own listHistory (the omp extension runs as runtime omp-<pid>); those rows are not duplicated here. A session
// a live omp pane may still be writing is left to the live row, exactly as the live list does.
func (source piCLI) OmpHistory(q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	n := source.n
	keep := n.listPolicy.KeepSnapshot()
	var out []sessionhistory.Item[historywire.Row]
	for _, d := range n.ompLocal.FullSessions(n.home) {
		if d.ID == "" || runtimeIDs[d.ID] || n.ompDiskWrittenByLivePane(d) {
			continue
		}
		if ownedOnly && !n.state.OwnsLaunch(d.ID) {
			continue
		}
		updated := d.Modified
		if !q.In(updated) {
			continue
		}
		if !n.sessionScopeAllows(d.Cwd) || n.restBlocked(d.ID, d.Cwd, keep) {
			continue
		}
		s := proto.Session{
			SessionID: d.ID, Agent: ompAgent, Launcher: ompAgent, Status: proto.StatusOffline,
			Title: d.Title, Cwd: d.Cwd, UpdatedAt: updated, Rev: updated.UnixMilli(),
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		var r historywire.Row
		r.Session = s
		r.Source = sessionexec.HistorySourceOmp
		r.ActiveAt = updated
		out = append(out, n.publisher().HistoryItem(r))
	}
	return sessionhistory.Sorted(out)
}
