package node

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ccplugin"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/resident"
)

// ccPluginServes reports whether the node hands the owner's messages to outside claudes and manual claudes without
// Persona hooks. Tests may set n.pluginServeOverride to admit a stream-json claude.
func (n *Node) ccPluginServes(c claudeProc) bool {
	if n.pluginServeOverride != nil {
		return n.pluginServeOverride(c)
	}
	if !ccplugin.Candidate(c.SessionID, c.Kind, c.Spare, c.ParkedJobID != "") {
		return false
	}
	if n.outsideSource(c) != "" {
		return true
	}
	return !n.hasPersonaHooks(c) && !n.isAssistantSession(c.SessionID)
}

// ccPluginStatusNow is claude-plugin.status's answer.
func (n *Node) ccPluginStatusNow() map[string]any {
	live := map[string]int{}
	for _, c := range n.liveClaudes() {
		live[c.SessionID] = c.pid
	}
	return map[string]any{"protocol": peer.PluginProtocol, "sessions": n.ccPlugins.Status(live)}
}

// servePlugin routes requests only after confirming the kernel peer still owns the session.
func (n *Node) servePlugin(ctx context.Context, req ccplugin.Request) (int, any) {
	pid := req.PID()
	c, ok := n.liveClaudeOf(pid)
	if !req.Matches(c.SessionID, ok) && ccplugin.ClaimRefresh(&n.ccPlugins, time.Now()) {
		n.claudeDirsOwner().RefreshForce()
		c, ok = n.liveClaudeOf(pid)
	}
	if !req.Matches(c.SessionID, ok) {
		return ccplugin.WrongSession()
	}
	switch req.Route() {
	case "ack":
		return req.Ack(&n.ccPlugins)
	case "compact":
		status, recorded := req.Compact(&n.ccPlugins, claudeFileStart(c.ProcStart), func() bool {
			return n.ccPluginServes(c) && outsidePane(c) == "" && n.livePane(c.SessionID) == ""
		})
		if status != http.StatusOK {
			return status, map[string]string{"error": "invalid"}
		}
		if recorded {
			n.wakeCompactionLive(c.SessionID)
		}
		return status, map[string]bool{"ok": recorded}
	case "permission", "elicitation":
		return n.startPluginReview(ctx, c, req)
	case "permission-done":
		return n.completePluginRequest(req)
	}
	if !n.ccPluginServes(c) {
		return ccplugin.Unserved()
	}
	poll, withdraw, changed := req.Begin(&n.ccPlugins, c.Entrypoint, func() bool { return n.ccPluginServesPermissions(c) })
	if withdraw {
		n.approvalLedger().Withdraw(req.Session(), pid)
	}
	if changed {
		n.notifySessionsSoon()
	}
	return http.StatusOK, poll.Wait(ctx)
}

// liveClaudeOf is the running claude whose process is pid.
func (n *Node) liveClaudeOf(pid int) (claudeProc, bool) {
	for _, c := range n.liveClaudes() {
		if c.pid == pid {
			return c, true
		}
	}
	return claudeProc{}, false
}

// approvalLedger binds standalone sessions lazily. Resident connections use the
// process ledger installed at attach time, before serving the first request.
func (n *Node) approvalLedger() *resident.PermLedger {
	n.ccPlugins.Mu.Lock()
	defer n.ccPlugins.Mu.Unlock()
	if n.pluginApprovals == nil {
		n.pluginApprovals = resident.NewPermLedger()
	}
	return n.pluginApprovals
}

func (n *Node) notePersonaHook(sessionID string, pid int) {
	n.ccPlugins.NotePersonaHook(sessionID, pid, time.Now())
	n.approvalLedger().Withdraw(sessionID, pid)
}
