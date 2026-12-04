package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// ModelPurposeID names one model configuration purpose (e.g. "assistant", "agent.new", "kb", "meeting.room").
type ModelPurposeID string

// ModelProviderID names one model configuration provider (e.g. "launcher.claude", "launcher.openai-api").
type ModelProviderID string

// ModelTierName names one Agent preset tier inside a model profile (e.g. "core", "dev", "economy").
type ModelTierName string

// ModelProfileID names a saved model profile.
type ModelProfileID string

// ModelRollbackID names a rollback point in the model profile rollback stack.
type ModelRollbackID string

// ModelBulkSkipCode explains why one purpose or tier was skipped during a bulk model switch.
type ModelBulkSkipCode string

const (
	ModelBulkSkipAlreadyMatches   ModelBulkSkipCode = "already_matches"
	ModelBulkSkipIncompatible     ModelBulkSkipCode = "incompatible"
	ModelBulkSkipReadOnly         ModelBulkSkipCode = "read_only"
	ModelBulkSkipTriageInUse      ModelBulkSkipCode = "triage_in_use"
	ModelBulkSkipNoActiveProfile  ModelBulkSkipCode = "no_active_profile"
	ModelBulkSkipLauncherRequired ModelBulkSkipCode = "launcher_required"
	ModelBulkSkipInvalidModel     ModelBulkSkipCode = "invalid_model"
)

// ModelBindingSummary is a compact display summary of a provider/model/effort choice.
type ModelBindingSummary struct {
	Provider     ModelProviderID `json:"provider,omitempty"`
	ProviderName string          `json:"provider_name,omitempty"`
	Model        string          `json:"model,omitempty"`
	Effort       string          `json:"effort,omitempty"`
}

// ModelSwitchAllRequest is the payload for POST /api/v1/model-config/switch-all.
type ModelSwitchAllRequest struct {
	Provider               ModelProviderID `json:"provider"`
	Model                  string          `json:"model,omitempty"`
	Effort                 string          `json:"effort,omitempty"`
	IncludeSubPurposes     bool            `json:"include_sub_purposes"`
	IncludeTiers           bool            `json:"include_tiers"`
	ClearConversationPicks bool            `json:"clear_conversation_picks"`
	ClearRoutineOverrides  bool            `json:"clear_routine_overrides"`
	DryRun                 bool            `json:"dry_run"`
}

// ModelBulkPurposeChange describes one purpose whose configuration will change (or changed).
type ModelBulkPurposeChange struct {
	PurposeID  ModelPurposeID      `json:"purpose_id"`
	Name       string              `json:"name"`
	SubPurpose bool                `json:"sub_purpose,omitempty"`
	Before     ModelBindingSummary `json:"before"`
	After      ModelBindingSummary `json:"after"`
}

// ModelBulkTierChange describes one active-profile Agent preset tier that will change (or changed).
type ModelBulkTierChange struct {
	Tier   ModelTierName       `json:"tier"`
	Before ModelBindingSummary `json:"before"`
	After  ModelBindingSummary `json:"after"`
}

// ModelBulkSkippedItem describes a purpose or tier skipped during bulk switch with a user-readable reason.
type ModelBulkSkippedItem struct {
	PurposeID  ModelPurposeID    `json:"purpose_id,omitempty"`
	Tier       ModelTierName     `json:"tier,omitempty"`
	Name       string            `json:"name"`
	SubPurpose bool              `json:"sub_purpose,omitempty"`
	Code       ModelBulkSkipCode `json:"code"`
	Reason     string            `json:"reason"`
}

// ModelConversationPickOverride is a conversation that currently pins its own model override.
type ModelConversationPickOverride struct {
	SessionID wireids.SessionID   `json:"session_id"`
	MachineID wireids.MachineID   `json:"machine_id,omitempty"`
	Title     string              `json:"title"`
	Current   ModelBindingSummary `json:"current"`
	Logical   bool                `json:"logical,omitempty"`
}

// ModelRoutineOverride is a scheduled task that currently pins its own model override.
type ModelRoutineOverride struct {
	TaskID  ScheduledTaskID     `json:"task_id"`
	Title   string              `json:"title"`
	Current ModelBindingSummary `json:"current"`
}

// ModelOverridesSummary is the response for GET /api/v1/model-config/overrides.
type ModelOverridesSummary struct {
	ConversationPicks []ModelConversationPickOverride `json:"conversation_picks"`
	RoutineOverrides  []ModelRoutineOverride          `json:"routine_overrides"`
}

// ModelSwitchAllResponse is the response for POST /api/v1/model-config/switch-all (both preview and apply).
type ModelSwitchAllResponse struct {
	DryRun            bool                            `json:"dry_run"`
	Applied           bool                            `json:"applied"`
	Target            ModelBindingSummary             `json:"target"`
	ActiveProfileID   ModelProfileID                  `json:"active_profile_id,omitempty"`
	ActiveProfileName string                          `json:"active_profile_name,omitempty"`
	Purposes          []ModelBulkPurposeChange        `json:"purposes"`
	Tiers             []ModelBulkTierChange           `json:"tiers"`
	Skipped           []ModelBulkSkippedItem          `json:"skipped"`
	ConversationPicks []ModelConversationPickOverride `json:"conversation_picks"`
	RoutineOverrides  []ModelRoutineOverride          `json:"routine_overrides"`
	RollbackAvailable bool                            `json:"rollback_available"`
	RollbackID        ModelRollbackID                 `json:"rollback_id,omitempty"`
}

// ModelResetOverridesRequest is the payload for POST /api/v1/model-config/reset-overrides.
type ModelResetOverridesRequest struct {
	ClearConversationPicks bool `json:"clear_conversation_picks"`
	ClearRoutineOverrides  bool `json:"clear_routine_overrides"`
	DryRun                 bool `json:"dry_run"`
}

// ModelResetOverridesResponse is the response for POST /api/v1/model-config/reset-overrides.
type ModelResetOverridesResponse struct {
	DryRun            bool                            `json:"dry_run"`
	Applied           bool                            `json:"applied"`
	ConversationPicks []ModelConversationPickOverride `json:"conversation_picks"`
	RoutineOverrides  []ModelRoutineOverride          `json:"routine_overrides"`
}

// ModelBulkTierSnapshot is a read-only summary of one tier in the active model profile used by modelbulk planning.
type ModelBulkTierSnapshot struct {
	Tier           ModelTierName       `json:"tier"`
	Launcher       string              `json:"launcher"`
	Current        ModelBindingSummary `json:"current"`
	MultiCandidate bool                `json:"multi_candidate,omitempty"`
}

// ModelBulkPurposeWrite is one planned purpose mutation handed by modelbulk to the assistant store.
type ModelBulkPurposeWrite struct {
	PurposeID     ModelPurposeID  `json:"purpose_id"`
	Provider      ModelProviderID `json:"provider,omitempty"`
	Model         string          `json:"model,omitempty"`
	Effort        string          `json:"effort,omitempty"`
	ClearOverride bool            `json:"clear_override,omitempty"`
}

// ModelBulkTierWrite is one planned active-profile tier mutation handed by modelbulk to the assistant store.
type ModelBulkTierWrite struct {
	Tier     ModelTierName `json:"tier"`
	Launcher string        `json:"launcher"`
	Model    string        `json:"model,omitempty"`
	Effort   string        `json:"effort,omitempty"`
}
