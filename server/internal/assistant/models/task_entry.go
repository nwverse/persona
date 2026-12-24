package models

import (
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskToolEntry identifies how an agent can reach its scoped Persona tools.
type TaskToolEntry uint8

const (
	NoTaskEntry TaskToolEntry = iota
	TaskMCP
	TaskCLI
)

func isAgyMCPSource(source, agent string) bool {
	return agent == "agy" && (source == proto.HostAgy || source == "antigravity" || source == "agy-remote")
}

// TaskEntry selects the scoped tools offered by the fitted launcher and its host.
func TaskEntry(fit StartAgent, host string) TaskToolEntry {
	source := compat.Source(fit.Source)
	// T3 runs Claude itself even when the fitted launcher came from the shell.
	if fit.Agent == "claude" && (host == proto.EngineT3Code || host == "" && source == proto.EngineT3Code) {
		return TaskCLI
	}
	// A runtime or app's same-family agent does not establish terminal caller identity.
	// Paseo injects the existing Persona MCP server into its Claude and Codex providers.
	// Antigravity ACP sessions mount mcp-proxy.mjs --agent with Persona MCP.
	if host == proto.HostAgy && fit.Agent == "agy" {
		return TaskMCP
	}
	forcedTerminal := host != "" && host != proto.HostAgy && !proto.RuntimeEngine(host)
	terminal := IsTerminalLauncherSource(source, fit.Agent) || forcedTerminal && fit.Agent == "agy"
	mcp := terminal && fit.Agent == "claude" || source == proto.EnginePaseo && (fit.Agent == "claude" || fit.Agent == "codex") || !forcedTerminal && isAgyMCPSource(source, fit.Agent)
	return taskEntryFor(fit.Agent, mcp, terminal)
}

// AdoptedTaskEntry uses the running session's provenance. A Codex app-server thread
// can identify its caller through CODEX_THREAD_ID even when it has no terminal pane.
func AdoptedTaskEntry(c proto.Session) TaskToolEntry {
	if c.Agent == "claude" && (c.Host == proto.EngineT3Code || c.Host == "" && c.SourceKind == proto.SourceRuntime && c.SourceInstanceID == proto.EngineT3Code) {
		return TaskCLI
	}
	paseo := c.Host == proto.EnginePaseo
	agyMCP := c.SourceKind == proto.SourceRuntime && isAgyMCPSource(c.SourceInstanceID, c.Agent)
	terminal := !proto.RuntimeEngine(c.Host) && (c.SourceKind == "" || c.SourceKind == proto.SourceClaudeTerminal ||
		c.Agent == "codex" && c.SourceThreadID != "" && (c.SourceKind == "codex_app_server" || c.SourceKind == "codex_history"))
	mcp := terminal && c.Agent == "claude" || paseo && (c.Agent == "claude" || c.Agent == "codex") || agyMCP
	return taskEntryFor(c.Agent, mcp, terminal)
}

func taskEntryFor(agent string, mcp, terminal bool) TaskToolEntry {
	if mcp {
		return TaskMCP
	}
	if terminal && (agent == "codex" || proto.IsWorkAgentType(agent) || proto.IsNoModeAgentType(agent)) {
		return TaskCLI
	}
	return NoTaskEntry
}
