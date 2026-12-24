package assistantwire

// Private ask channel modes for in-meeting private questions.
const (
	PrivateAskModeDirect   = "direct"
	PrivateAskModeMainChat = "main_chat"
)

// MeetingCompanionSettings is the persisted configuration for real-time auto-explanations
// and in-meeting private questions. Embedded in assistant.Settings so JSON keys stay flat.
type MeetingCompanionSettings struct {
	MeetingLiveExplainer        *bool   `json:"meeting_live_explainer,omitempty"`
	MeetingLiveExplainerContext *string `json:"meeting_live_explainer_context,omitempty"`
	MeetingPrivateAskEnabled    *bool   `json:"meeting_private_ask_enabled,omitempty"`
	MeetingPrivateAskMode       *string `json:"meeting_private_ask_mode,omitempty"`
}

// MeetingCompanionView is the effective, non-pointer projection sent to clients.
type MeetingCompanionView struct {
	MeetingLiveExplainer        bool   `json:"meeting_live_explainer"`
	MeetingLiveExplainerContext string `json:"meeting_live_explainer_context"`
	MeetingPrivateAskEnabled    bool   `json:"meeting_private_ask_enabled"`
	MeetingPrivateAskMode       string `json:"meeting_private_ask_mode"`
}
