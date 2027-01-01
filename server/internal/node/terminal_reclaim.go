package node

import (
	"log"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// agentTerminalGraceEnv accepts a Go duration. "off" and "0" keep finished terminals.
const agentTerminalGraceEnv = "PERSONA_AGENT_TERMINAL_GRACE"

func terminalGrace() (grace time.Duration, override bool) {
	v := strings.TrimSpace(os.Getenv(agentTerminalGraceEnv))
	d, err := reclaim.TerminalGrace(v)
	if err != nil {
		log.Printf("%s=%q is not a duration: using %s", agentTerminalGraceEnv, v, d)
	}
	return d, v != ""
}

type keptTabs map[string]keptStart

// Kept reports a failed start's reservation under the connection lock.
func (k *keptTabs) Kept(pane string) bool {
	_, kept := (*k)[pane]
	return kept
}

// reclaimer assembles the connection's terminal state and the existing
// session reservations. Only automatic operations need a retention policy.
func (n *Node) reclaimer() reclaim.Flow {
	view := reclaim.NewLocal(&n.mu, &n.terminals, &n.panes, n.state, &n.terms, switchSessions{n}, &n.keptStarts, &n.settings, scan.PanePrefix)
	return reclaim.New(view, n.hosts, n.execution(), n.switching(), readonlyreport.NewPaneGrants(&n.reportGrants), n, n, switchConnection{n}, n.peer, n.dir, n.boot.node)
}

// TerminalConversation is the pane's surest Claude-like foreground process and the conversation its own session file
// names ("" when it has none: not Claude Code, or not written yet).
func (n *Node) TerminalConversation(pids []int) (int, string) {
	for _, pid := range pids {
		if pid <= 0 || !processAlive(pid, "") {
			continue
		}
		if s := nodeclient.ReadClaudeSessionID(n.claudeDirsOwner().SessionFile(pid)); s != "" {
			return pid, s
		}
	}
	for _, pid := range pids {
		if pid > 0 {
			return pid, ""
		}
	}
	return 0, ""
}

// TerminalAssistant identifies conversations reserved for the assistant.
func (n *Node) TerminalAssistant(id string, includeRuntime bool) bool {
	return n.isAssistantSession(id) || includeRuntime && n.runtimeAssistant(id)
}
