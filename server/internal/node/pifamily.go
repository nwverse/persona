package node

// The pi/omp family identity and the node's per-pane memory of omp panes. The pure family rules live in
// server/internal/node/agentexec/light (family.go); this file keeps the node-backed pane bookkeeping that decides whether a
// stopped session's file may still be one a live omp pane is writing (omp_history.go).

import (
	"strings"
	"time"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
)

const (
	piAgent  = light.AgentPi
	ompAgent = light.AgentOmp
)

// piFamilyIDGrace is how long a start of the family waits for the extension to report the new session's id after the
// host has reported its pane: without one the pane's fallback id (omp-w1-p2) is returned instead.
var piFamilyIDGrace = 8 * time.Second

// resolveAlias turns a fallback row id a client opened (or sent to) into the session its pane turned out to run.
func (n *Node) ResolveAlias(id string) string {
	if resolved, ok := n.panes.View().Alias(id); ok {
		return resolved
	}
	return id
}

// resolveSessionAlias extends resolveAlias for gone agy pane placeholder rows (agy-<workspace>-<pane>): once the pane
// is no longer a live row, reads/sends/watch/info resolve via the agy owner to the companion's agy-<conversation>
// row. Close/retire/stop stay on the gone pane id so they never archive the companion conversation by accident.
func (n *Node) ResolveSessionAlias(method, id string) string {
	if resolved := n.ResolveAlias(id); resolved != id {
		return resolved
	}
	if !strings.HasPrefix(id, agyAgent+"-") {
		return id
	}
	switch method {
	case "session.close", "session.retire", "session.retire_guarded", "session.stop":
		return id
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, live := n.panes.View().AgentOK(id); live {
		return id
	}
	if shown, ok := n.agyLocal.Shown(id); ok && shown.Conversation() != "" {
		return agyAgent + "-" + shown.Conversation()
	}
	return id
}
