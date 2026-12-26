package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// NodeToolErrorRecall requests at most one bounded first-error antidote from a
// memory source after a local shell or CLI tool failure on a node.
const NodeToolErrorRecall = "assistant.memory.tool_error_recall"

// ToolErrorRecallItemID is an opaque memory recall item identifier returned to
// a node for per-session deduplication.
type ToolErrorRecallItemID string

// ToolErrorRecallQuery carries only normalized local tool failure metadata;
// it never carries raw secrets or full command transcripts.
type ToolErrorRecallQuery struct {
	SessionID wireids.SessionID `json:"session_id"`
	ToolName  string            `json:"tool_name,omitempty"`
	ToolScope string            `json:"tool_scope"`
	ErrorSig  string            `json:"error_sig"`
	Cwd       string            `json:"cwd,omitempty"`
}

// ToolErrorRecallReply carries at most one bounded (<= 256 B) antidote for the
// failed local tool call. Empty Antidote means no hint is attached.
type ToolErrorRecallReply struct {
	ItemID   ToolErrorRecallItemID `json:"item_id,omitempty"`
	Antidote string                `json:"antidote,omitempty"`
}
