package node

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

func isOnePasswordReadTool(name string) bool {
	return slices.Contains(nodekit.OnePasswordReadTools, name)
}

var callerTools = slices.Concat(assistantwire.AgentToolNames, assistantwire.A2AToolNames, nodekit.OnePasswordReadTools, []string{
	"resource_status", "resource_acquire", "resource_get", "resource_renew", "resource_release", "resource_cancel", assistantwire.ResourceLaneTool, assistantwire.ResourceLaneControlTool,
	"dispatch_start", "dispatch_read", "task_plan", "task_review", "task_spawn", "secret_store", "file_transfer", larkgateport.OutboundDocPrepareToolName,
	assistantwire.KBAgentSearch, assistantwire.KBAgentRead, assistantwire.ExpandEventTool, assistantwire.AgentCommunicationTool, assistantwire.ArtifactToolName,
})

// mcpCaller is the session an MCP call of tool name goes to the hub with: the one it names, else, for an agent's
// tools that need to know whose call it is (callerTools), the session its pane runs. The rest go on as before, with
// none (a connector's card is not hung on the agent).
func (n *Node) mcpCaller(name, session, pane string, assistant bool) string {
	if session == "" && !assistant && slices.Contains(callerTools, name) {
		return n.PaneCaller(pane)
	}
	return session
}

// PaneCaller is the agent session running in pane (a hook's PaneRef): the one the host shows there now, else the one
// its hooks bound it to (an agent the host does not recognise); "" when none is known.
func (n *Node) PaneCaller(pane string) string {
	if pane == "" {
		return ""
	}
	if id := n.sessionOfPane(pane); id != "" {
		return id
	}
	return n.panes.View().Session(pane)
}
