package readonlyreport

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/hooks"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/proto"
)

type SocketOwner[B any] interface {
	Binding(string) *B
	WithBinding(context.Context, *B, func(string) error) error
}
type DefaultHome interface{ DefaultHome() string }
type ProcessSource interface {
	PaneCaller(string) string
	ProcessStart(int) string
}
type ThreadSource interface {
	CodexSessionMatchesThread(string, string) bool
	TaskCodexCaller(string) string
}
type AssistantSessions interface{ IsAssistantSession(string) bool }
type Workers interface {
	AcceptWorkerReport(context.Context, string, string, string, string, json.RawMessage) proto.ToolResult
}
type Processes struct {
	pool       *codexdaemon.Registry
	panes      ProcessSource
	threads    ThreadSource
	assistants AssistantSessions
}

func NewProcesses(pool *codexdaemon.Registry, panes ProcessSource, threads ThreadSource, assistants AssistantSessions) Processes {
	return Processes{pool, panes, threads, assistants}
}

// Ownership comes from the kernel peer and a discovered, still-current Codex
// process for the same pane and thread, never from the request's environment.
func (n Processes) Binding(pid int, req nodeclient.Request) (session, pane, thread string) {
	if pid <= 1 || n.pool == nil {
		return "", "", ""
	}
	type root struct {
		pane, start string
		pid         int
	}
	var roots []root
	pids, starts := n.pool.PaneProcesses()
	for pane, pid := range pids {
		roots = append(roots, root{pane, starts[pane], pid})
	}
	for _, ancestor := range ProcessLineage(pid, n.panes.ProcessStart) {
		for _, root := range roots {
			if root.pid != ancestor || root.start == "" || n.panes.ProcessStart(root.pid) != root.start {
				continue
			}
			id := n.panes.PaneCaller(root.pane)
			if id == "" || n.assistants.IsAssistantSession(id) ||
				(req.CodexThreadID != "" && !n.threads.CodexSessionMatchesThread(id, req.CodexThreadID)) ||
				(req.Pane != "" && req.Pane != root.pane) {
				return "", "", ""
			}
			if req.CodexThreadID != "" && n.threads.TaskCodexCaller(req.CodexThreadID) == id {
				return id, "", req.CodexThreadID
			}
			return id, root.pane, ""
		}
	}
	return "", "", ""
}

func ProcessLineage(pid int, start func(int) string) []int {
	parent := hooks.ParentLookup(start, localrpc.ErrNoPeer)
	if parent == nil {
		return nil
	}
	return toolgate.Lineage(pid, parent)
}
