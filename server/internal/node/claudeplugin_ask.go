package node

import (
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) pluginAskKeeper() claude.PluginAskKeeper {
	if k := n.pluginKeeper; k != nil {
		return k
	}
	if k := claudePluginKeeper.Load(); k != nil { // concrete nil must not become a non-nil interface
		return k
	}
	return nil
}

func (n *Node) seePluginAsk(id, pane, text string) {
	claude.SeePluginAskFlow(id, pane, text, n.pluginAskKeeper(),
		n.pluginAsks.Begin, n.pluginAsks.End, n.logf, n.answerPluginAsk)
}

func (n *Node) answerPluginAsk(id, pane, rev string, keys []string, k claude.PluginAskKeeper, plugin string) {
	claude.AnswerPluginAskFlow(id, pane, rev, plugin, keys, k,
		n.pluginAskSession, n.DialogScreen, n.paneIO().SendKeys, n.ForgetDialog,
		func() {
			if n.events != nil {
				n.events.Poke(true)
			}
		},
		n.logf, n.pluginAsks.End)
}

// pluginAskSession resolves the listed polled Claude pane, its live pid and config dir; the decision body is in the sink.
func (n *Node) pluginAskSession(id string) (pane string, pid int, dir, why string) {
	return claude.PluginAskSessionFlow(id,
		func() (string, string, bool, bool) {
			v := n.panes.View()
			a, ok := v.AgentOK(id)
			return a.Agent, a.PaneID, ok, v.OnAgentsList(id)
		},
		n.personaStartedSessionsOnly.Load,
		func() bool { return n.publisher().StartedByPersona(&proto.Session{SessionID: id}) },
		func() (int, string, bool) {
			run, ok := n.claudeDirsOwner().SessionRun(id)
			return run.RunPID(), run.RunStart(), ok
		},
		procStartMark, n.pluginAskConfigDir)
}

// pluginAskConfigDir is pid's CLAUDE_CONFIG_DIR or ~/.claude; false when its environment was not read.
func (n *Node) pluginAskConfigDir(pid int) (string, bool) {
	if f := n.pluginConfigDir; f != nil {
		return f(pid)
	}
	pe, ok := machineops.ScanClaudeProcesses()[pid]
	if !ok {
		return "", false
	}
	if pe.ConfigDir == "" {
		return filepath.Join(n.home, ".claude"), true
	}
	return proto.ExpandHome(pe.ConfigDir, n.home), true
}

func (n *Node) lookForPluginAsk(id string, a host.Agent) {
	claude.LookForPluginAskFlow(id, a, n.pluginAskKeeper() != nil,
		func(pane string, now time.Time) bool { return n.pluginAsks.Due(pane, now, paneDialogEvery) }, n.pluginAsks.DoneLooking, n.DialogScreen, n.seePluginAsk)
}

// pluginAskNode is the serving resident Node whose panes the keeper's InUse asks about.
var pluginAskNode sessionexec.ConnectionRef[func(int) bool]

func answersPluginAsk(pid int) bool {
	n := pluginAskNode.Load()
	return n != nil && n(pid)
}

func (n *Node) answersPluginAskFor(pid int) bool {
	var ids []string
	for id, a := range n.panes.View().Agents() {
		if a.Agent == "claude" {
			ids = append(ids, id)
		}
	}
	return claude.PluginAskAnswersFor(pid, ids, func(id string) (int, bool) {
		run, ok := n.claudeDirsOwner().SessionRun(id)
		return run.RunPID(), ok
	}, n.pluginAskSession)
}

var _ claude.PluginAskKeeper = (*claudeplugin.Keeper)(nil)
