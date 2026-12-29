package portscan

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// PortSweep is the steady-state interval between port scans while agents are live.
	PortSweep = 15 * time.Second
	// PortKickGap is the minimum delay between a previous scan and a transcript-kicked scan.
	PortKickGap = 4 * time.Second
	// PortQuiet is how long after a new owned process appears a kicked scan still lists sockets on macOS.
	PortQuiet = 30 * time.Second
)

// PaneRoots is a pane's foreground processes and what the process table said of each then (seen[0]
// is the first one: claude / codex itself). They are used again while the first is still there
// unchanged, each other one only while its own entry is (a pid that exited may be reused by an
// unrelated process).
type PaneRoots struct {
	pids []int
	seen []Proc
}

// NewPaneRoots snapshots pids against procs for future reuse checks.
func NewPaneRoots(pids []int, procs map[int]Proc) PaneRoots {
	seen := make([]Proc, len(pids))
	for i, pid := range pids {
		seen[i] = procs[pid]
	}
	return PaneRoots{pids: slices.Clone(pids), seen: seen}
}

// PIDs returns the cached foreground process ids.
func (r PaneRoots) PIDs() []int { return r.pids }

// Reuse returns r's pids still in procs as they were, or ok false when the first is not (ask the
// host again). Dropping a changed non-lead process loses nothing: foreground processes are on the
// first one's terminal or under it.
func (r PaneRoots) Reuse(procs map[int]Proc) (kept PaneRoots, ok bool) {
	if len(r.pids) == 0 {
		return PaneRoots{}, false
	}
	if p, in := procs[r.pids[0]]; !in || p != r.seen[0] {
		return PaneRoots{}, false
	}
	for i, pid := range r.pids {
		if p, in := procs[pid]; in && p == r.seen[i] {
			kept.pids, kept.seen = append(kept.pids, pid), append(kept.seen, p)
		}
	}
	return kept, true
}

// ScanListeners finds, for each pane, the listeners of the processes it owns in procs. On Windows,
// where Git Bash breaks the process tree, also those of a process whose environment names the pane
// (panesOf). Elsewhere lsof lists them.
func ScanListeners(ctx context.Context, procs map[int]Proc, roots map[string][]int,
	panesOf func(pid int) []string, lsof func(ctx context.Context, pids []int) ([]Listener, error)) (map[string][]Listener, error) {
	var err error
	owners := map[int]string{} // pid -> pane
	var all []int
	ch := children(procs)
	var byTTY map[string][]int
	for pid, p := range procs {
		if p.tty != "" {
			if byTTY == nil {
				byTTY = map[string][]int{}
			}
			byTTY[p.tty] = append(byTTY[p.tty], pid)
		}
	}
	for pane, pids := range roots {
		if len(pids) == 0 {
			continue
		}
		agent := pids[0]
		// A cached foreground group may contain only the wrapper. Resolve its
		// nearest Agent each scan, without searching unrelated processes on the tty.
		if lead, ok := procs[agent]; ok && host.AgentProgram(lead.cmd) == "" && !host.ClaudeVersionName(lead.cmd) {
			if pid := agentBelow(procs, ch, agent); pid != 0 {
				agent = pid
				// Windows also excludes the first PID during environment attribution.
				if runtime.GOOS == "windows" {
					roots[pane] = append([]int{pid}, pids...)
				}
			}
		}
		for pid := range ownedWithIndex(pids, procs, ch, byTTY) {
			if pid == agent {
				continue
			}
			if _, dup := owners[pid]; !dup {
				owners[pid] = pane
				all = append(all, pid)
			}
		}
	}
	// Windows reads every listener anyway, and a server whose process tree Git Bash broke is in none of roots' trees.
	if len(all) == 0 && runtime.GOOS != "windows" {
		return nil, nil
	}
	var ls []Listener
	switch runtime.GOOS {
	case "windows":
		ls, err = winListeners(owners, roots, panesOf) // adds to owners the processes it finds by their environment
	default:
		ls, err = lsof(ctx, all)
	}
	if err != nil {
		return nil, err
	}
	out := map[string][]Listener{}
	for _, l := range ls {
		if pane, ok := owners[l.pid]; ok {
			if l.cmd == "" {
				l.cmd = procs[l.pid].cmd
			}
			out[pane] = append(out[pane], l)
		}
	}
	return out, nil
}

// agentBelow is the nearest supported agent process below pid, breadth first; 0 when there is none.
// It never descends through a nested classic herdr client.
func agentBelow(procs map[int]Proc, ch map[int][]int, pid int) int {
	seen := map[int]bool{pid: true}
	queue := slices.Clone(ch[pid])
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		cmd := procs[p].cmd
		if strings.EqualFold(strings.TrimSuffix(filepath.Base(cmd), ".exe"), "herdr") {
			continue
		}
		if host.AgentProgram(cmd) != "" || host.ClaudeVersionName(cmd) {
			return p
		}
		queue = append(queue, ch[p]...)
	}
	return 0
}

// PortsKey builds a deterministic change-detection key for a pane-to-ports map.
func PortsKey(m map[string][]proto.Port) string {
	panes := make([]string, 0, len(m))
	for p := range m {
		panes = append(panes, p)
	}
	slices.Sort(panes)
	var b strings.Builder
	for _, pane := range panes {
		b.WriteString(pane)
		for _, p := range m[pane] {
			fmt.Fprintf(&b, "|%d/%d/%s/%s", p.Port, p.PID, p.Process, p.Title)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
