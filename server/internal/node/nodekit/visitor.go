package nodekit

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Visitor isolation refusal errors returned by the node on disallowed runtimes, operations, or hooks.
var (
	ErrVisitorAgent      = &rpc.Error{Code: "visitor_runtime_unsupported", Message: "Visitor sessions run only on Claude Code with restricted tools; this runtime or launcher is not supported."}
	ErrVisitorWarm       = &rpc.Error{Code: "visitor_unsupported", Message: "Visitor sessions cannot use warm spares."}
	ErrVisitorFork       = &rpc.Error{Code: "fork_unsupported", Message: "Visitor sessions cannot be forked."}
	ErrVisitorSwitch     = &rpc.Error{Code: "visitor_session", Message: "Visitor sessions cannot switch launchers or escalate permission modes."}
	ErrVisitorClear      = &rpc.Error{Code: "visitor_session", Message: "Visitor sessions cannot be cleared into a new session."}
	ErrVisitorAside      = &rpc.Error{Code: "aside_unsupported", Message: "Visitor sessions cannot open a side chat."}
	ErrVisitorSegment    = &rpc.Error{Code: "visitor_unsupported", Message: "Visitor sessions cannot prepare a conversation segment."}
	ErrVisitorRewind     = &rpc.Error{Code: "visitor_unsupported", Message: "Visitor sessions cannot be rewound."}
	ErrVisitorCheckpoint = &rpc.Error{Code: "visitor_unsupported", Message: "Visitor sessions cannot restore or fork checkpoints."}
	ErrVisitorTakeover   = errors.New("visitor sessions cannot be taken over")
	ErrVisitorBusy       = errors.New("visitor isolation changed while the previous assistant process is busy")
)

// VisitorToolDeniedMessage explains why a built-in or non-Persona tool hook call was denied for a visitor session.
const VisitorToolDeniedMessage = "Built-in file, shell, and local memory tools are disabled in visitor sessions; use only the Persona tools exposed to this session."

// VisitorSettingArgs disables all Claude Code user/project/local settings sources so only Persona's explicit
// --settings, --mcp-config, and --plugin-dir flags reach the process.
func VisitorSettingArgs() []string {
	return []string{"--setting-sources", ""}
}

// VisitorHookAllowsTool reports whether a PreToolUse / PermissionRequest hook tool name belongs to Persona's MCP
// namespace (either canonical mcp__persona__ or legacy alias when negotiated). Every built-in and third-party tool
// returns false so visitor hooks fail closed.
func VisitorHookAllowsTool(toolName string) bool {
	if toolName == "" {
		return false
	}
	for _, prefix := range []string{"mcp__persona__", "mcp__" + compat.MCPServer + "__"} {
		if strings.HasPrefix(toolName, prefix) {
			return true
		}
	}
	return false
}
