package assistantwire

import (
	"context"
	"encoding/json"
)

// PersonaSettingsID is the remove target identifier the hub's own settings route accepts.
type PersonaSettingsID string

// PersonaSettingsInput is the complete built-in persona_settings tool call, shared by direct and
// exact-batch execution. It is a wire/contract shape so the assistant root and settings component
// can share it without either declaring an application record.
type PersonaSettingsInput struct {
	Action string            `json:"action"`
	Key    string            `json:"key"`
	Value  RawPayload        `json:"value"`
	ID     PersonaSettingsID `json:"id"` // remove's, as the hub's own settings take it
	// Reason and UserQuote are what the approval card shows besides the change (settingcard): why the
	// assistant asks, and the owner's own words that asked for it. Optional; never the setting's value.
	Reason    string `json:"reason,omitempty"`
	UserQuote string `json:"user_quote,omitempty"`
}

// personaSettingsGetInputKey carries a get call's raw value selector to the
// registered read entry, so a component getter can narrow a large catalog
// without the assistant root interpreting the selector.
type personaSettingsGetInputKey struct{}

// WithPersonaSettingsGetInput attaches the raw get value (the optional exact
// selector) to ctx. The assistant root calls it before invoking a registered
// getter; nil/empty means the full read.
func WithPersonaSettingsGetInput(ctx context.Context, value json.RawMessage) context.Context {
	return context.WithValue(ctx, personaSettingsGetInputKey{}, value)
}

// PersonaSettingsGetInput returns the raw get value attached by
// WithPersonaSettingsGetInput, or nil when the call carried no selector.
func PersonaSettingsGetInput(ctx context.Context) json.RawMessage {
	raw, _ := ctx.Value(personaSettingsGetInputKey{}).(json.RawMessage)
	return raw
}
