package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

// setHideDispatchedAgents changes the display preference directly and records a reversible change:
// the decision history offers a restore of the previous value instead of an owner approval card.
func (s *Service) setHideDispatchedAgents(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	ch, err := settings.HideDispatchedAgentsSet(s.agentPrefs, adaptSettingsChange)(ctx, raw)
	if err != nil || ch == nil {
		return ch, err
	}
	var next bool
	if err := json.Unmarshal(raw, &next); err != nil {
		return ch, nil // the shared setter already reported the invalid value
	}
	display, err := s.agentPrefs().ReadDisplay(ctx)
	if err != nil || display.HideDispatchedAgents == next || ch.apply == nil {
		return ch, nil
	}
	before := display.HideDispatchedAgents
	ch.reversible = &reversibleSetting{
		before:      reversibleSettingJSON(before),
		after:       reversibleSettingJSON(next),
		customSave:  ch.apply,
		restoreTool: settings.ToolName,
		restoreArgs: reversibleSettingJSON(map[string]any{
			"action": "set",
			"key":    settings.HideDispatchedAgentsKey,
			"value":  before,
		}),
	}
	return ch, nil
}
