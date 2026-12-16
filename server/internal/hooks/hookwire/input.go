// Package hookwire describes the local hook input shared by the socket and plugin adapters.
//
//persona:layer contract
package hookwire

import "encoding/json"

type SessionID string
type AgentID string
type ToolUseID string
type PromptID string
type ElicitationID string

type Input struct {
	HookEventName        string          `json:"hook_event_name"`
	Source               string          `json:"source"`
	SessionID            SessionID       `json:"session_id"`
	TranscriptPath       string          `json:"transcript_path"`
	Cwd                  string          `json:"cwd"`
	PermissionMode       string          `json:"permission_mode"`
	ToolName             string          `json:"tool_name"`
	ToolInput            json.RawMessage `json:"tool_input"`
	ToolUseID            ToolUseID       `json:"tool_use_id"`
	Message              string          `json:"message"`
	LastAssistantMessage string          `json:"last_assistant_message"`
	StopHookActive       bool            `json:"stop_hook_active"`
	Prompt               string          `json:"prompt"`
	PromptID             PromptID        `json:"prompt_id"` // the turn's user line (its promptId in the transcript)
	AgentID              AgentID         `json:"agent_id"`
	AgentType            string          `json:"agent_type"`
	MCPServerName        string          `json:"mcp_server_name"`
	MCPConfigSource      string          `json:"mcp_config_source"`
	MCPServer            *struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	} `json:"mcp_server"`
	Mode            string          `json:"mode"`
	URL             string          `json:"url"`
	ElicitationID   ElicitationID   `json:"elicitation_id"`
	RequestedSchema json.RawMessage `json:"requested_schema"`
}
