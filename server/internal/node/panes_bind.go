package node

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// sessionFromProcess reads the session a pane's claude runs from ~/.claude/sessions/<pid>.json, which Claude Code
// keeps current (a /clear moves it to a new session id). The pane's pid is cached for a minute; not finding it only
// for a few seconds: right after node starts the claudes' config directories are not all known yet, and a minute of
// "no pid file" let a stale pane binding show another session after every redeploy (2026-10-31).
func (n *Node) sessionFromProcess(pane string) string {
	return n.sessionFromProcessIn(pane, nil)
}

func (n *Node) sessionFromProcessIn(pane string, liveByPID map[int]claudeProc) string {
	fresh := n.observations.Fresh(&n.mu, pane)
	n.mu.Lock()
	c := n.panePIDs[pane]
	n.mu.Unlock()
	pid, checked := scan.New(n.hosts, &n.panes).ProbePID(pane, c.pid, c.checked, fresh, n.claudeDirsOwner(), func(id int) bool { return liveByPID[id].SessionID != "" })
	if !checked.IsZero() {
		n.mu.Lock()
		n.panePIDs[pane] = panePID{pid: pid, checked: checked}
		n.mu.Unlock()
	}
	return n.sessionOfPIDIn(pane, pid, liveByPID)
}

// sessionFromKnownProcess is sessionFromProcess without asking the pane's host: from the pid an earlier look found,
// however long ago ("" when none was found).
func (n *Node) sessionFromKnownProcess(pane string) string {
	return n.sessionFromKnownProcessIn(pane, nil)
}

func (n *Node) sessionFromKnownProcessIn(pane string, liveByPID map[int]claudeProc) string {
	n.mu.Lock()
	c := n.panePIDs[pane]
	n.mu.Unlock()
	return n.sessionOfPIDIn(pane, c.pid, liveByPID)
}

// SessionOfPID is the session the claude with pid runs, from its sessions/<pid>.json; with the file gone the pane's pid
// is forgotten, and the next look at the pane finds it again.
func (n *Node) SessionOfPID(pane string, pid int) string {
	return n.sessionOfPIDIn(pane, pid, nil)
}

func (n *Node) sessionOfPIDIn(pane string, pid int, liveByPID map[int]claudeProc) string {
	if pid == 0 {
		return ""
	}
	if p, hit := liveByPID[pid]; hit && p.SessionID != "" {
		return p.SessionID
	}
	f, st, ok := n.claudeDirsOwner().SessionFileInfo(pid)
	if !ok {
		n.mu.Lock()
		if c, exists := n.panePIDs[pane]; exists && c.pid == pid { // not a newer pid a concurrent look just found
			delete(n.panePIDs, pane) // claude exited / restarted: look again next time
		}
		n.mu.Unlock()
		return ""
	}
	if st != nil && st.Size() <= claude.FileMaxBytes {
		if p, decoded := n.cfiles.parse(f, st); decoded {
			return p.SessionID
		}
		return ""
	}
	return nodeclient.ReadClaudeSessionID(f)
}

func (n *Node) bindings() scan.Bindings {
	return scan.NewBindings(&n.mu, &n.panes, &n.terminals, n.state, readonlyreport.NewPaneGrants(&n.reportGrants), n.processes.Has)
}

type panePID struct {
	pid     int
	checked time.Time
}

// A handoff also invalidates the previous session's Orca creation receipt.
func (n *Node) BindPaneSeen(pane, id string, seen func() time.Time) {
	previous := n.bindings().Bind(pane, id, seen)
	if ref := host.ParsePane(pane); previous != "" && previous != id && ref.Kind == host.Orca {
		if h, ok := n.hosts.Get(host.Orca).(*orcaHost); ok {
			h.agentTabs.Rebound(&h.mu, ref.ID, previous)
		}
		n.state.DropOrcaReceipt(previous, pane)
	}
}

func (n *Node) ReissueReadonlyGrant(token, pane, session string, grace time.Duration) bool {
	return n.bindings().Reissue(token, pane, session, grace, time.Now)
}

// guessSession picks a transcript for an agent herdr could not identify. Claude sets the terminal title to the
// session's AI title, so a title match wins; otherwise the newest unclaimed transcript in the project directory.
func (n *Node) guessSession(a host.Agent, taken map[string]host.Agent) string {
	if a.Cwd == "" {
		return ""
	}
	files := n.globProjects(nonAlnum.ReplaceAllString(a.Cwd, "-"), "*.jsonl")
	title := strings.TrimSpace(a.Title)
	best, bestT := "", time.Time{}
	for _, p := range files {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if _, used := taken[id]; used || !validID(id) {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if title != "" && n.meta(p, st).title == title {
			return id
		}
		if st.ModTime().After(bestT) {
			best, bestT = id, st.ModTime()
		}
	}
	return best
}
