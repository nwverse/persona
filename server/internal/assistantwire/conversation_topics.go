package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// CapabilityConversationTopics is advertised by a manager that persists and serves conversation review boards.
const CapabilityConversationTopics = "conversation_topics"

var conversationTopicRoutes = []string{
	"GET /api/v1/assistant/conversations/{id}/topics",
	"POST /api/v1/assistant/conversations/{id}/topics/refresh",
	"POST /api/v1/assistant/conversations/{id}/topics/items",
	"PATCH /api/v1/assistant/conversations/{id}/topics/items/{item_id}",
}

func init() { Routes = append(Routes, conversationTopicRoutes...) }

// ConversationTopicsCapability distinguishes an older/unready manager from an empty board.
type ConversationTopicsCapability string

const (
	ConversationTopicsAvailable   ConversationTopicsCapability = "available"
	ConversationTopicsUnavailable ConversationTopicsCapability = "unavailable"
)

// ConversationTopicLabels localizes every user-facing enum label; state tokens remain stable.
type ConversationTopicLabels struct {
	NeedsAction     string `json:"needs_action"`
	HandedOff       string `json:"handed_off"`
	Resolved        string `json:"resolved"`
	Fresh           string `json:"fresh"`
	Stale           string `json:"stale"`
	Incomplete      string `json:"incomplete"`
	Error           string `json:"error"`
	Unknown         string `json:"unknown"`
	Unavailable     string `json:"unavailable"`
	PendingDelivery string `json:"pending_delivery"`
}

// ConversationTopicCounts is computed by the manager and includes live, non-deleted topics only.
type ConversationTopicCounts struct {
	NeedsAction int `json:"needs_action"`
	HandedOff   int `json:"handed_off"`
	Resolved    int `json:"resolved"`
	Total       int `json:"total"`
}

// ConversationTopicTodoProjection carries the canonical to-do view without changing its topic.
type ConversationTopicTodoProjection struct {
	State   string       `json:"state"` // available, missing, or unavailable
	Summary *TodoSummary `json:"summary,omitempty"`
}

// ConversationTopicID identifies one topic on a logical conversation's board.
type ConversationTopicID string

// ConversationItemID identifies one public item in a logical conversation's history.
type ConversationItemID string

// ConversationTopic is one live topic on the board.
type ConversationTopic struct {
	ID                   ConversationTopicID              `json:"id"`
	Title                string                           `json:"title"`
	Status               string                           `json:"status"`
	Resolution           string                           `json:"resolution,omitempty"`
	TodoID               wireids.TodoID                   `json:"todo_id,omitempty"`
	TargetConversationID wireids.ConversationID           `json:"target_conversation_id,omitempty"`
	SourceItemID         ConversationItemID               `json:"source_item_id,omitempty"`
	SourcePath           string                           `json:"source_path,omitempty"`
	SourceState          string                           `json:"source_state"` // available, missing, or unknown
	UserOverride         bool                             `json:"user_override"`
	Todo                 *ConversationTopicTodoProjection `json:"todo,omitempty"`
	UpdatedAt            time.Time                        `json:"updated_at"`
}

// ConversationTopicBoard is the authoritative thin-client projection.
type ConversationTopicBoard struct {
	LogicalConversationID wireids.ConversationID  `json:"logical_conversation_id"`
	Goal                  string                  `json:"goal"`
	Version               int64                   `json:"version"`
	CoveredThroughItemID  ConversationItemID      `json:"covered_through_item_id,omitempty"`
	Freshness             string                  `json:"freshness"`
	LastError             string                  `json:"last_error,omitempty"`
	Persistent            bool                    `json:"persistent"`
	UpdatedAt             time.Time               `json:"updated_at"`
	Counts                ConversationTopicCounts `json:"counts"`
	Topics                []ConversationTopic     `json:"topics"`
}

// ConversationTopicsRead has no zero counts when the capability or board is unavailable.
type ConversationTopicsRead struct {
	Capability ConversationTopicsCapability `json:"capability"`
	Board      *ConversationTopicBoard      `json:"board"`
	Labels     ConversationTopicLabels      `json:"labels"`
}

// ConversationTopicAddInput adds an owner-authored topic without a model call. Version zero creates the first board.
type ConversationTopicAddInput struct {
	ExpectedVersion      int64                  `json:"expected_version"`
	ID                   ConversationTopicID    `json:"id,omitempty"`
	Title                string                 `json:"title"`
	Status               string                 `json:"status"`
	Resolution           string                 `json:"resolution,omitempty"`
	TodoID               wireids.TodoID         `json:"todo_id,omitempty"`
	TargetConversationID wireids.ConversationID `json:"target_conversation_id,omitempty"`
	SourceItemID         ConversationItemID     `json:"source_item_id,omitempty"`
}

// ConversationTopicPatchInput is an owner's partial correction. Nil fields keep their stored values.
type ConversationTopicPatchInput struct {
	ExpectedVersion      int64                   `json:"expected_version"`
	Title                *string                 `json:"title,omitempty"`
	Status               *string                 `json:"status,omitempty"`
	Resolution           *string                 `json:"resolution,omitempty"`
	TodoID               *wireids.TodoID         `json:"todo_id,omitempty"`
	TargetConversationID *wireids.ConversationID `json:"target_conversation_id,omitempty"`
	SourceItemID         *ConversationItemID     `json:"source_item_id,omitempty"`
	Deleted              *bool                   `json:"deleted,omitempty"`
}

// ConversationTopicsEventType names the invalidation event for one conversation's board.
type ConversationTopicsEventType string

const ConversationTopicsChanged ConversationTopicsEventType = "conversation_topics"

// ConversationTopicsEvent tells clients to reread the authoritative board at version.
type ConversationTopicsEvent struct {
	Conversation wireids.ConversationID      `json:"conversation"`
	Type         ConversationTopicsEventType `json:"type"`
	Version      int64                       `json:"version"`
}
