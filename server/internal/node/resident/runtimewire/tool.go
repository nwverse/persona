package runtimewire

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ToolCall is the request body of mcp.call.
type ToolCall struct {
	Name      string            `json:"name"`
	Args      ToolArguments     `json:"args"`
	SessionID wireids.SessionID `json:"session_id"`
	Assistant bool              `json:"assistant"`
	OpID      proto.MCPCallOpID `json:"op_id"` // the caller's; one is made when it sends none
}

// ToolArguments preserves the tool's own JSON document until its authorized
// handler decodes it. The host does not interpret or rebuild this payload.
type ToolArguments json.RawMessage

func (a *ToolArguments) UnmarshalJSON(b []byte) error {
	return (*json.RawMessage)(a).UnmarshalJSON(b)
}

func (a ToolArguments) MarshalJSON() ([]byte, error) {
	return json.RawMessage(a).MarshalJSON()
}
