package scan

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Processes remembers when a pane first appeared and the identity read from
// its process. The caller's connection lock also serializes scan commits.
type Processes struct {
	paneSeen        map[string]time.Time
	processSessions map[string]string
}

// FreshPaneGrace: how long a claude pane that appeared after node started goes without a guessed session. A claude
// writes its sessions/<pid>.json a few seconds after it starts (four or five on Windows), and until its first prompt it
// has no transcript of its own: a guess then is the newest transcript in the directory, an older session, which the
// pane showed for those seconds (2026-11-04, #1980). Past the grace a claude that never writes the file (older Claude
// Code) is guessed as before.
const FreshPaneGrace = 20 * time.Second

// ObserveLocked remembers when each claude pane without a host session id was first seen, and forgets the panes gone. The
// panes of the first call are there since before node started: zero, never fresh. Callers hold mu.
func (n *Processes) ObserveLocked(unknown []host.Agent, now time.Time) {
	first := n.paneSeen == nil
	if first {
		n.paneSeen = map[string]time.Time{}
	}
	here := make(map[string]bool, len(unknown))
	for _, a := range unknown {
		here[a.PaneID] = true
		if _, ok := n.paneSeen[a.PaneID]; !ok && !first {
			n.paneSeen[a.PaneID] = now
		} else if !ok {
			n.paneSeen[a.PaneID] = time.Time{}
		}
	}
	for p := range n.paneSeen {
		if !here[p] {
			delete(n.paneSeen, p)
		}
	}
}

// Fresh: the pane's claude appeared after node started, less than FreshPaneGrace ago.
func (n *Processes) Fresh(mu *sync.Mutex, pane string) bool {
	mu.Lock()
	defer mu.Unlock()
	t, ok := n.paneSeen[pane]
	return ok && !t.IsZero() && time.Since(t) < FreshPaneGrace
}

// Remember remembers the session the pane's own claude process named (sessions/<pid>.json).
// A later look that cannot read the process keeps this instead of a stale start/hook binding or the newest
// transcript. A new process file replaces it. Callers do not hold mu.
func (n *Processes) Remember(mu *sync.Mutex, pane, id string) {
	if pane == "" || !nodeclient.ValidSessionID(id) {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if n.processSessions == nil {
		n.processSessions = map[string]string{}
	}
	n.processSessions[pane] = id
}

// processSession is the session Remember remembers for pane, "" when none.
func (n *Processes) Session(mu *sync.Mutex, pane string) string {
	mu.Lock()
	defer mu.Unlock()
	return n.processSessions[pane]
}

// ResetLocked forgets process identities on engine change.
func (n *Processes) ResetLocked() { n.processSessions = nil }

// PruneLocked retires the last process identities of panes missing from a committed scan.
func (n *Processes) PruneLocked(book *panes.PaneBook) {
	if n.processSessions != nil {
		liveClaudePane := map[string]bool{}
		for _, a := range book.View().Agents() {
			if a.Agent == "claude" && a.PaneID != "" {
				liveClaudePane[a.PaneID] = true
			}
		}
		for pane := range n.processSessions {
			if !liveClaudePane[pane] {
				delete(n.processSessions, pane) // its claude is gone: the next one is not this session
			}
		}
	}
}
