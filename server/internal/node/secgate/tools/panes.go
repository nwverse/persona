package tools

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

type PaneProcesses interface {
	PanesForPID(int) []string
	PaneProcesses(context.Context, string) ([]int, error)
	PaneObservations(int) PaneObservations
}

type TerminalSessions interface {
	SessionOfPane(string) string
	PaneSession(string) string
	LiveTerminals() []string
	ShellLineage(context.Context, string, []int, []int) bool
}

type Terminals struct {
	panes       *panes.PaneBook
	sources     PaneProcesses
	bindings    TerminalSessions
	hasHosts    bool
	dirs        *machineops.ClaudeDirs
	nodeLineage func() []int
}

func NewTerminals(book *panes.PaneBook, sources PaneProcesses, bindings TerminalSessions, hasHosts bool, dirs *machineops.ClaudeDirs, ancestors func() []int) Terminals {
	return Terminals{book, sources, bindings, hasHosts, dirs, ancestors}
}

type checkedPane struct{ pane, start string }
type PaneObservations struct {
	foreground []string
	codex      []checkedPane
	claude     []string
}

func (p *PaneObservations) Foreground(pane string) { p.foreground = append(p.foreground, pane) }
func (p *PaneObservations) Codex(pane, start string) {
	p.codex = append(p.codex, checkedPane{pane, start})
}

func (p *PaneObservations) Claude(pane string) { p.claude = append(p.claude, pane) }

// panesForKnownPID returns known panes whose verified live process PID equals pid, without
// reading process environments (for example on macOS where SIP shells or Hardened Runtime
// binaries hide environment blocks from kern.procargs2 / ps -E).
func (n Agents[H]) PanesForKnownPID(pid int) []string {
	if pid <= 1 || slices.Contains(n.terminals.nodeLineage(), pid) {
		return nil
	}
	var out []string
	add := func(pane string) {
		if pane != "" && !slices.Contains(out, pane) {
			out = append(out, pane)
		}
	}
	seen := n.terminals.sources.PaneObservations(pid)
	for _, p := range seen.foreground {
		add(p)
	}
	if len(seen.codex) > 0 {
		mark := n.workers.startMark(pid)
		for _, c := range seen.codex {
			if c.start == "" || (mark != "" && mark == c.start) {
				add(c.pane)
			}
		}
	}
	if len(seen.claude) > 0 && nodeclient.ReadClaudeSessionID(n.terminals.dirs.SessionFile(pid)) != "" {
		for _, pane := range seen.claude {
			add(pane)
		}
	}
	return out
}

// paneMatchesHostProcesses asks the pane's terminal engine for its live foreground PIDs and checks
// whether at least one belongs to the kernel-verified caller lineage.
func (n Agents[H]) PaneMatchesHostProcesses(ctx context.Context, pane string, line []int) bool {
	if pane == "" || len(line) == 0 || !n.terminals.hasHosts {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	pids, err := n.terminals.sources.PaneProcesses(lookupCtx, pane)
	if err != nil || len(pids) == 0 {
		return false
	}
	nodeAncestors := n.terminals.nodeLineage()
	for _, p := range pids {
		if p > 1 && slices.Contains(line, p) && !slices.Contains(nodeAncestors, p) {
			return true
		}
	}
	return false
}
