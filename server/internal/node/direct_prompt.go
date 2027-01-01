package node

import (
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// The manager's direct prompt profile (assistant.prompt_direct = true, docs/assistant/assistant.md "Prompt
// profiles") as this node applies it to the roles nodekit.DirectRole names: the complete supervision
// policy is kept beside the instructions (nodekit.WriteSupervisionReference), their Claude process gets Claude Code's whole
// built-in tool set and bundled skills (claudeAssistantMCPFlags, assistantCompactionSettings), and the command gate
// leaves a program name only an expansion supplies to the usual permission flow when nothing in the command names a
// gate or lark-cli (larkgate.DirectDynamicName). Hooks, MCP servers, allow rules, the health directory's denials, credential and
// privacy refusals and every other conversation stay as they are. Only the manager says which profile a directory has:
// a directory it has not prepared since this node started is standard.

// directBuiltinTools is --tools under the direct profile: every Claude Code built-in tool.
const directBuiltinTools = "default"

// Shorten only the copy used to launch a local main conversation.
func (n *Node) localSystemLayer(cwd string, m modelExecution) string {
	if !m.OpeningFrozen && m.IsMain && m.Origin != originInbox && m.External == nil && !n.preparations.Direct(cwd) {
		_, guided, _ := n.preparations.OpeningReferences(cwd)
		m.SupervisionInstructions = nodekit.GuidedMainPolicy(cwd, guided, m.SupervisionRole, m.SupervisionInstructions)
	}
	return m.systemLayer()
}

// directSession reports whether session runs a process started with the direct launch (ProcessStart.Direct: the roles
// nodekit.DirectRole names, never a guest's or a supervision round's) in a directory the manager still prepares as direct.
func (n *Node) DirectSession(session string) bool {
	if session == "" {
		return false
	}
	ref, ok := n.Assistants().Current(session)
	if !ok {
		return false
	}
	idn, _ := n.Assistants().Read(ref)
	if !idn.Direct {
		return false
	}
	return n.preparations.Direct(idn.Cwd)
}
