package settings

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AgentReplyWakeKey is the own-setting key for the omitted reply_wake default.
const AgentReplyWakeKey = "assistant.agent_reply_wake_default"

// AgentReplyWakeHost is what the root Service provides to validate and save
// the omitted reply_wake default.
type AgentReplyWakeHost interface {
	AgentReplyWakeDefault(ctx context.Context) string
	SaveAgentReplyWakeDefault(ctx context.Context, after string) error
}

// SetAgentReplyWakeDefault validates the setting and returns the resolved value,
// unchanged summary and card/apply closures, mirroring SetCodeMode. The root
// owns persistence, reversibility and settings-change notifications through
// the host.
func SetAgentReplyWakeDefault(ctx context.Context, raw json.RawMessage, host AgentReplyWakeHost) (
	after string, summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error,
) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", "", nil, nil, errors.New("value must be immediate, deferred or none")
	}
	mode, known := agentwait.ParseReplyWakeMode(value)
	if !known || value == "" {
		return "", "", nil, nil, errors.New("value must be immediate, deferred or none")
	}
	after = mode.String()
	before := host.AgentReplyWakeDefault(ctx)
	if before == after {
		return after, AgentReplyWakeKey + " is unchanged", nil, nil, nil
	}
	summary = AgentReplyWakeKey + " is " + after + " for agent_send without reply_wake on supervised tasks"
	cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_agent_reply_wake_default", i18n.Args{"before": before, "after": after})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := host.SaveAgentReplyWakeDefault(ctx, after); err != nil {
			return "", err
		}
		return summary, nil
	}
	return after, summary, cardText, apply, nil
}

// FormatAgentReplyWakeDefault projects the stored raw value onto a valid mode.
func FormatAgentReplyWakeDefault(raw string) string {
	return agentwait.DefaultPolicy(raw).Mode().String()
}
