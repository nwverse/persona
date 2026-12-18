package dispatchcontrol

// Conversation class names for dispatch policy rules. These mirror the root
// policy vocabulary.
const (
	ClassMain                 = "main"
	ClassLeader               = "leader"
	ClassBackgroundSupervisor = "background_supervisor"
	ClassScheduled            = "scheduled"
	ClassOther                = "other"
)

// ClassInput are the root-owned classification facts.
type ClassInput struct {
	SessionID          string
	MainID             string
	IsLeader           bool
	IsBackground       bool
	IsTaskConversation bool
	// OriginTask already applies the origin book's machine match.
	OriginTask bool
}

// ConversationClass resolves the dispatch class most specific first. A task's
// own conversation keeps its class even when schedule/task reads fail, so the
// origin book facts are supplied by the host.
func ConversationClass(in ClassInput) string {
	if in.SessionID == "" {
		return ClassOther
	}
	if in.MainID != "" && in.MainID == in.SessionID {
		return ClassMain
	}
	if in.IsLeader {
		return ClassLeader
	}
	if in.IsBackground {
		return ClassBackgroundSupervisor
	}
	if in.IsTaskConversation || in.OriginTask {
		return ClassScheduled
	}
	return ClassOther
}
