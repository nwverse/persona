package settings

import "github.com/nwverse/persona/server/internal/i18n"

// AgentKnowledgePreferences holds the saved preferences and the optional fields of a profile update.
type AgentKnowledgePreferences struct {
	AgentNotesDispatch      *bool `json:"agent_notes_dispatch,omitempty"`
	AgentNotesDispatchBytes *int  `json:"agent_notes_dispatch_bytes,omitempty"`
	AgentBackgroundSearch   *bool `json:"agent_background_search,omitempty"`
}

// AgentKnowledgeView exposes the effective preferences in the Assistant profile.
type AgentKnowledgeView struct {
	AgentNotesDispatch      bool `json:"agent_notes_dispatch"`
	AgentNotesDispatchBytes int  `json:"agent_notes_dispatch_bytes"`
	AgentBackgroundSearch   bool `json:"agent_background_search"`
}

func ValidAgentNotesDispatchBytes(value int) bool {
	return value >= 1024 && value <= 32768
}

func (p AgentKnowledgePreferences) NotesEnabled() bool {
	return BoolOn(p.AgentNotesDispatch)
}

func (p AgentKnowledgePreferences) NotesBudget() int {
	if p.AgentNotesDispatchBytes != nil && ValidAgentNotesDispatchBytes(*p.AgentNotesDispatchBytes) {
		return *p.AgentNotesDispatchBytes
	}
	return 8192
}

func (p AgentKnowledgePreferences) View() AgentKnowledgeView {
	return AgentKnowledgeView{
		AgentNotesDispatch:      p.NotesEnabled(),
		AgentNotesDispatchBytes: p.NotesBudget(),
		AgentBackgroundSearch:   BoolOn(p.AgentBackgroundSearch),
	}
}

func (p AgentKnowledgePreferences) Touched() bool {
	return p.AgentNotesDispatch != nil || p.AgentNotesDispatchBytes != nil || p.AgentBackgroundSearch != nil
}

func (p AgentKnowledgePreferences) Validate() error {
	if p.AgentNotesDispatchBytes != nil && !ValidAgentNotesDispatchBytes(*p.AgentNotesDispatchBytes) {
		return i18n.Err("assistant-settings_tool.bad_agent_notes_dispatch_bytes")
	}
	return nil
}

func (p *AgentKnowledgePreferences) Apply(update AgentKnowledgePreferences) {
	if update.AgentNotesDispatch != nil {
		p.AgentNotesDispatch = update.AgentNotesDispatch
	}
	if update.AgentNotesDispatchBytes != nil {
		p.AgentNotesDispatchBytes = update.AgentNotesDispatchBytes
	}
	if update.AgentBackgroundSearch != nil {
		p.AgentBackgroundSearch = update.AgentBackgroundSearch
	}
}
