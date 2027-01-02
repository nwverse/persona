package node

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// markTaskTerminal runs only for a tab created by this start. Adopted panes
// and failed starts reused by a retry never get this marker.
func markTaskTerminal(ctx context.Context, launch host.Launcher, pane host.PaneRef) {
	mark := startflow.TaskFrom(ctx)
	h, ok := launch.(*herdrHost)
	if mark == nil || !ok || pane.ID == "" {
		return
	}
	token := mark.Token()
	if h.ReportMetadata(ctx, pane, "persona_task", map[string]*string{reclaim.TaskToken: &token}) == nil {
		mark.Bound(pane.String())
	}
}

// TaskActivity projects the transcript and local jobs into the observations a task can leave behind.
func (n *Node) TaskActivity(id, pane string) (bool, error) {
	p := n.TranscriptPath(id)
	fi, err := os.Stat(p)
	if err != nil {
		return false, err
	}
	m := n.metadata().Read(p, fi)
	return m.Pending() || len(m.Tail().Queue) > 0 || m.Tail().QueuedInternal > 0 || len(m.Background()) > 0 || m.Loop() != nil ||
		slices.ContainsFunc(n.subagentsInPass(id, nil), func(a proto.Subagent) bool { return a.Running }) ||
		slices.ContainsFunc(subagentlife.Workflows(subagentlife.Directory(n.TranscriptPath(id)), id, m.Workflows(), m.Scripts()), func(w proto.Workflow) bool { return w.Running }) ||
		len(n.ports.PanePorts(pane)) > 0, nil
}

// TaskEditor probes drafts under the session's write reservation. Do not
// touch the box while a dialog, a queued prompt or an approval owns input.
func (n *Node) TaskEditor(ctx context.Context, id, pane, agent string) (reclaim.Editor, error) {
	if agent == "codex" {
		v, err := n.composer().Screen(ctx, pane)
		return reclaim.CodexEditor(v), err
	}
	text, err := n.DialogScreen(ctx, pane)
	if err != nil {
		return reclaim.Editor{}, err
	}
	if screen.DialogHead(text) != "" || nodekit.OffersSendNow(text) || n.AllowDialog(id) != "" {
		return reclaim.PromptEditor(true, false), nil
	}
	// A plain screen cannot distinguish a grey suggestion from a user's draft.
	box, err := n.claudeBox(ctx, pane, true)
	return reclaim.PromptEditor(false, box.draft), err
}

func (n *Node) TerminalStatus(id string, a host.Agent) string {
	return n.liveStatusIn(id, a, time.Now(), nil)
}

// TaskProcesses supplies the process tree and terminal group from one host scan.
func (n *Node) TaskProcesses(ctx context.Context, pid int) (map[int]int, []int, error) {
	procs, err := portscan.ListProcs(ctx, doctor.ProcessArgv)
	if err != nil {
		return nil, nil, err
	}
	parents := make(map[int]int, len(procs))
	for p, v := range procs {
		parents[p] = v.PPID()
	}
	var group []int
	for p := range portscan.Owned([]int{pid}, procs) {
		group = append(group, p)
	}
	return parents, group, nil
}
