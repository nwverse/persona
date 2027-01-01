package acp

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ClientInfo identifies the ACP client during initialize.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// AgentInfo identifies the ACP peer returned by initialize.
type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// InitializeParams is the request payload for ACP initialize.
type InitializeParams struct {
	ProtocolVersion    int             `json:"protocolVersion"`
	ClientInfo         *ClientInfo     `json:"clientInfo,omitempty"`
	ClientCapabilities json.RawMessage `json:"clientCapabilities,omitempty"`
}

// InitializeResult is the response payload for ACP initialize.
type InitializeResult struct {
	ProtocolVersion   int             `json:"protocolVersion"`
	AgentInfo         AgentInfo       `json:"agentInfo,omitempty"`
	AgentCapabilities json.RawMessage `json:"agentCapabilities,omitempty"`
	AuthMethods       json.RawMessage `json:"authMethods,omitempty"`
}

// NewSessionParams is the request payload for ACP session/new.
type NewSessionParams struct {
	CWD        string          `json:"cwd,omitempty"`
	MCPServers json.RawMessage `json:"mcpServers,omitempty"`
	Meta       json.RawMessage `json:"_meta,omitempty"`
}

// NewSessionResult is the response payload for ACP session/new.
type NewSessionResult struct {
	SessionID     string          `json:"sessionId"`
	Modes         *ModesState     `json:"modes,omitempty"`
	Models        *ModelsState    `json:"models,omitempty"`
	ConfigOptions []ConfigOption  `json:"configOptions,omitempty"`
	Meta          json.RawMessage `json:"_meta,omitempty"`
}

// ModesState describes the session's current and available modes.
type ModesState struct {
	CurrentModeID  string     `json:"currentModeId"`
	AvailableModes []ModeInfo `json:"availableModes,omitempty"`
}

// ModeInfo describes one available session mode.
type ModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ModelsState describes the session's current and available models.
type ModelsState struct {
	CurrentModelID  string      `json:"currentModelId"`
	AvailableModels []ModelInfo `json:"availableModels,omitempty"`
}

// ModelInfo describes one available model.
type ModelInfo struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigOption describes a configurable session option advertised by an ACP peer.
// In ACP v1, CurrentValue is a string for "select" options or a boolean for
// "boolean" options.
type ConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Category     string              `json:"category,omitempty"`
	Type         string              `json:"type,omitempty"`
	CurrentValue ConfigValue         `json:"currentValue"`
	Options      []ConfigOptionValue `json:"options,omitempty"`
}

// ConfigOptionValue is one selectable value for a ConfigOption.
type ConfigOptionValue struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

// ConfigValue holds the typed currentValue of an ACP ConfigOption, which may be
// either a JSON string (select option) or a JSON boolean (boolean option).
type ConfigValue struct {
	strVal  string
	boolVal bool
	isBool  bool
	set     bool
}

// StringConfigValue constructs a string-typed ConfigValue.
func StringConfigValue(v string) ConfigValue {
	return ConfigValue{strVal: v, set: true}
}

// BoolConfigValue constructs a boolean-typed ConfigValue.
func BoolConfigValue(v bool) ConfigValue {
	return ConfigValue{boolVal: v, isBool: true, set: true}
}

// IsZero reports whether the value is unset.
func (v ConfigValue) IsZero() bool {
	return !v.set
}

// IsString reports whether the value holds a string.
func (v ConfigValue) IsString() bool {
	return v.set && !v.isBool
}

// IsBool reports whether the value holds a boolean.
func (v ConfigValue) IsBool() bool {
	return v.set && v.isBool
}

// StringValue returns the underlying string value and true if the value is a string.
func (v ConfigValue) StringValue() (string, bool) {
	if !v.IsString() {
		return "", false
	}
	return v.strVal, true
}

// Bool returns the underlying boolean value and true if the value is a boolean.
func (v ConfigValue) Bool() (bool, bool) {
	if !v.IsBool() {
		return false, false
	}
	return v.boolVal, true
}

// String returns the string form of the value ("true"/"false" for booleans,
// the raw string for strings, or "" when unset).
func (v ConfigValue) String() string {
	if !v.set {
		return ""
	}
	if v.isBool {
		if v.boolVal {
			return "true"
		}
		return "false"
	}
	return v.strVal
}

// MarshalJSON encodes a string or boolean ConfigValue (or null when unset).
func (v ConfigValue) MarshalJSON() ([]byte, error) {
	if !v.set {
		return []byte("null"), nil
	}
	if v.isBool {
		if v.boolVal {
			return []byte("true"), nil
		}
		return []byte("false"), nil
	}
	return json.Marshal(v.strVal)
}

// UnmarshalJSON decodes either a JSON string, a JSON boolean, or JSON null into v.
func (v *ConfigValue) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*v = ConfigValue{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*v = ConfigValue{strVal: s, set: true}
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		*v = ConfigValue{boolVal: b, isBool: true, set: true}
		return nil
	}
	return fmt.Errorf("acp: configOption currentValue must be string or boolean, got %s", string(trimmed))
}

// ContentBlock represents one ACP content block in prompts, updates, or permissions.
type ContentBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Data     string          `json:"data,omitempty"`
	MimeType string          `json:"mimeType,omitempty"`
	URI      string          `json:"uri,omitempty"`
	Name     string          `json:"name,omitempty"`
	Resource json.RawMessage `json:"resource,omitempty"`
	Path     string          `json:"path,omitempty"`
	OldText  *string         `json:"oldText,omitempty"`
	NewText  string          `json:"newText,omitempty"`
	Content  *ContentBlock   `json:"content,omitempty"`
}

// PromptParams is the request payload for ACP session/prompt.
type PromptParams struct {
	SessionID string          `json:"sessionId"`
	Prompt    []ContentBlock  `json:"prompt"`
	Meta      json.RawMessage `json:"_meta,omitempty"`
}

// PromptUsage reports optional token usage returned with a PromptResult.
type PromptUsage struct {
	InputTokens  int `json:"inputTokens,omitempty"`
	OutputTokens int `json:"outputTokens,omitempty"`
}

// PromptResult is the response payload for ACP session/prompt.
type PromptResult struct {
	StopReason string          `json:"stopReason"`
	Usage      *PromptUsage    `json:"usage,omitempty"`
	Meta       json.RawMessage `json:"_meta,omitempty"`
}

// CancelParams is the notification payload for ACP session/cancel.
type CancelParams struct {
	SessionID string `json:"sessionId"`
}

// SessionUpdateParams is the notification payload for ACP session/update.
type SessionUpdateParams struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

// SessionUpdate carries one incremental update inside a session/update notification.
type SessionUpdate struct {
	SessionUpdate string          `json:"sessionUpdate"`
	Content       json.RawMessage `json:"content,omitempty"`
	ToolCallID    string          `json:"toolCallId,omitempty"`
	Title         string          `json:"title,omitempty"`
	Kind          string          `json:"kind,omitempty"`
	Status        string          `json:"status,omitempty"`
	RawInput      json.RawMessage `json:"rawInput,omitempty"`
	RawOutput     json.RawMessage `json:"rawOutput,omitempty"`
	Locations     []Location      `json:"locations,omitempty"`
	Entries       []PlanEntry     `json:"entries,omitempty"`
	CurrentModeID string          `json:"currentModeId,omitempty"`
	ConfigOptions []ConfigOption  `json:"configOptions,omitempty"`
}

// Location references a file path and optional line number in a tool call.
type Location struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// PlanEntry describes one item in an ACP plan update.
type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status,omitempty"`
}

// RequestPermissionParams is the peer → client request payload for
// session/request_permission.
type RequestPermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  PermissionToolCall `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// PermissionToolCall describes the tool call requesting permission.
type PermissionToolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
	Locations  []Location      `json:"locations,omitempty"`
	Content    []ContentBlock  `json:"content,omitempty"`
}

// PermissionOption describes one choice offered in a permission request.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionOutcome is the client → peer response outcome for
// session/request_permission.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// RequestPermissionResult is the client → peer response payload for
// session/request_permission.
type RequestPermissionResult struct {
	Outcome PermissionOutcome `json:"outcome"`
}
