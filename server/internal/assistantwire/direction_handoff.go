package assistantwire

const (
	// RouteDirectionHandoff hands off or replaces a direction (leader) conversation with a new or existing conversation,
	// carrying over compaction summary + recent turns, direction metadata, active leader slot, and open supervised todos.
	RouteDirectionHandoff = "POST /api/v1/assistant/directions/{id}/handoff"
)

func init() {
	Routes = append(Routes, RouteDirectionHandoff)
}

// Retain the original names used by the handoff policy and existing callers.
// The generated enums describe explicit choices. Omission keeps the default
// of carrying the summary and archiving the old conversation.
const (
	DirectionHandoffOldArchive = DirectionHandoffOldPolicyArchive
	DirectionHandoffOldKeep    = DirectionHandoffOldPolicyKeep
)
