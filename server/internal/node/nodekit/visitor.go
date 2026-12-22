package nodekit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Visitor isolation refusal errors returned by the node on disallowed operations or hooks.
var (
	ErrVisitorMismatch   = &rpc.Error{Code: "visitor_session_mismatch", Message: "Cannot apply visitor isolation to an existing non-visitor session."}
	ErrVisitorWarm       = &rpc.Error{Code: "visitor_unsupported", Message: "Visitor sessions cannot use warm spares."}
	ErrVisitorSecret     = &rpc.Error{Code: "visitor_unsupported", Message: "Visitor sessions cannot use owner secret tickets."}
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

type visitorCtxKey struct{}

// WithVisitor marks ctx as carrying a hub-endorsed visitor session into runtime start/send helpers.
func WithVisitor(ctx context.Context) context.Context {
	return context.WithValue(ctx, visitorCtxKey{}, true)
}

// VisitorFrom reports whether ctx carries a hub-endorsed visitor mark.
func VisitorFrom(ctx context.Context) bool {
	v, _ := ctx.Value(visitorCtxKey{}).(bool)
	return v
}

// VisitorUnisolatedLog formats the single-line node log emitted when a visitor session starts on a runtime that
// offers no built-in isolation.
func VisitorUnisolatedLog(sessionID, runtime string) string {
	return fmt.Sprintf("visitor session runs without isolation: runtime %s has none (session %s)",
		cmp.Or(strings.TrimSpace(runtime), "unknown"), cmp.Or(strings.TrimSpace(sessionID), "unknown"))
}

// FilterVisitorRuntimeTools canonicalizes hub-discovered visitor MCP tool names for guest_policy.tools, dropping
// memory tools and any invalid name, and falling back to larkx_guest_reply when the hub catalog is unavailable.
func FilterVisitorRuntimeTools(names []string, valid func(string) bool) []string {
	out := make([]string, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(compat.MCPToolIdentity(raw))
		if name == "" || name == "memory_read" || name == "memory_write" {
			continue
		}
		if valid != nil && !valid(name) {
			continue
		}
		out = append(out, name)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) == 0 {
		return []string{"larkx_guest_reply"}
	}
	return out
}

// VisitorToolDeniedMessage explains why a built-in or non-Persona tool hook call was denied for a visitor session.
const VisitorToolDeniedMessage = "Built-in file, shell, and local memory tools are disabled in visitor sessions; use only the Persona tools exposed to this session."

// VisitorSettingArgs disables all Claude Code user/project/local settings sources so only Persona's explicit
// --settings, --mcp-config, and --plugin-dir flags reach the process.
func VisitorSettingArgs() []string {
	return []string{"--setting-sources", ""}
}

// ApplyGuestIsolation adds claudeMdExcludes and CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 to a Claude --settings map.
func ApplyGuestIsolation(s map[string]any, excludes []string) {
	s["claudeMdExcludes"] = excludes
	env, _ := s["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	s["env"] = env
}

// ApplyVisitorIsolation removes autoMemoryDirectory, excludes owner CLAUDE.md/rules paths, and disables auto-memory
// and tool search in a visitor Claude --settings map.
func ApplyVisitorIsolation(s map[string]any, excludes []string) {
	delete(s, "autoMemoryDirectory")
	s["claudeMdExcludes"] = excludes
	env, _ := s["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	env["ENABLE_TOOL_SEARCH"] = "false"
	s["env"] = env
}

// KeepGuestSettings copies allowlisted auth/env/model keys from from into s, merging env by name.
func KeepGuestSettings(s, from map[string]any, keys []string) {
	for _, k := range keys {
		v, ok := from[k]
		if !ok {
			continue
		}
		if env, isEnv := v.(map[string]any); isEnv && k == "env" {
			merged, _ := s["env"].(map[string]any)
			if merged == nil {
				merged = map[string]any{}
			}
			for name, value := range env {
				merged[name] = value
			}
			v = merged
		}
		s[k] = v
	}
}

// AwaitStateChannels waits for hub state load readiness or failure signals without blocking on already-closed channels.
func AwaitStateChannels(ctx context.Context, ready, missed <-chan struct{}) error {
	if ready == nil {
		return nil
	}
	select {
	case <-ready:
		return nil
	default:
	}
	if missed != nil {
		select {
		case <-missed:
			return errors.New("session state unavailable while reloading from hub")
		default:
		}
	}
	select {
	case <-ready:
		return nil
	case <-missed:
		return errors.New("session state unavailable while reloading from hub")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ParseGuestPrepare validates and extracts an assistant.guest_prepare request payload.
func ParseGuestPrepare(params json.RawMessage, guestMeeting string, validRoomDir func(string) bool) (dir, claudeMD, kind string, err error) {
	var a struct {
		Dir      string `json:"dir"`
		ClaudeMD string `json:"claude_md"`
		Kind     string `json:"kind"`
	}
	if err := json.Unmarshal(params, &a); err != nil || a.Dir == "" || strings.Contains(a.Dir, "..") || strings.HasPrefix(a.Dir, "/") || strings.Contains(a.Dir, ":") {
		return "", "", "", errors.New("bad guest dir")
	}
	switch a.Kind {
	case "":
	case guestMeeting:
		if !validRoomDir(a.Dir) {
			return "", "", "", errors.New("bad guest dir")
		}
	default:
		return "", "", "", errors.New("unknown guest kind " + a.Kind)
	}
	return a.Dir, a.ClaudeMD, a.Kind, nil
}

// GuestPrepareReply builds the assistant.guest_prepare response map.
func GuestPrepareReply(dir, kind, guestMeeting string, maxMeetingTools int) map[string]any {
	if kind == guestMeeting {
		return map[string]any{"cwd": dir, "kind": guestMeeting, "start_ids": true, "max_tools": maxMeetingTools, "web_read": true}
	}
	return map[string]any{"cwd": dir}
}

// MarshalIsolatedSettings merges allowlisted launcher/profile settings, optional Persona hooks, and guest or visitor
// isolation into a JSON settings payload.
func MarshalIsolatedSettings(user, start, ours map[string]any, guestKeys, excludes []string, visitor bool) ([]byte, error) {
	s := map[string]any{}
	if user != nil {
		KeepGuestSettings(s, user, guestKeys)
	}
	if start != nil {
		KeepGuestSettings(s, start, guestKeys)
	}
	if ours != nil && ours["hooks"] != nil {
		s["hooks"] = ours["hooks"]
	}
	if visitor {
		ApplyVisitorIsolation(s, excludes)
	} else {
		ApplyGuestIsolation(s, excludes)
	}
	return json.Marshal(s)
}

// IsolatedSettingsName returns the settings filename for a visitor, meeting room, or guest conversation.
func IsolatedSettingsName(id string, visitor, isMeeting bool) string {
	switch {
	case visitor:
		return "assistant-visitor-" + id + ".json"
	case isMeeting:
		return "assistant-room-" + id + ".json"
	default:
		return "assistant-guest-" + id + ".json"
	}
}

// GuestMCPFlags builds the Claude CLI MCP and tool flags for a guest or meeting-room conversation.
func GuestMCPFlags(bin string, env map[string]string, kind, defaultBuiltins, webReadBuiltins string, tools []string, webRead, isMeeting, legacyMCP bool) []string {
	env["PERSONA_GUEST"] = "1"
	mcp, _ := json.Marshal(map[string]any{"mcpServers": compat.MCPRegistrationServers(map[string]any{"persona": map[string]any{
		"command": bin, "args": []string{"mcp"}, "env": env,
	}}, legacyMCP)})
	allowed := compat.MCPAllowedToolNames(tools, legacyMCP)
	builtins := ""
	if isMeeting {
		if webRead {
			builtins = webReadBuiltins
			allowed = append(allowed, "WebSearch", "WebFetch")
		} else {
			builtins = defaultBuiltins
			allowed = append(allowed, "WebSearch")
		}
	}
	return []string{"--mcp-config", string(mcp), "--strict-mcp-config", "--tools", builtins, "--allowedTools", strings.Join(allowed, ",")}
}

// VisitorMCPFlags builds the Claude CLI MCP and tool flags for a visitor conversation: Persona's MCP server alone,
// --strict-mcp-config, --tools "" (zero built-ins), and --allowedTools restricted to Persona MCP.
func VisitorMCPFlags(bin string, env map[string]string, allowed string, legacyMCP bool) []string {
	mcp, _ := json.Marshal(map[string]any{"mcpServers": compat.MCPRegistrationServers(map[string]any{"persona": map[string]any{
		"command": bin, "args": []string{"mcp"}, "env": env,
	}}, legacyMCP)})
	return []string{"--mcp-config", string(mcp), "--strict-mcp-config", "--tools", "", "--allowedTools", allowed}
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
