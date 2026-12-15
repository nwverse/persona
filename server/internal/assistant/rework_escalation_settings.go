package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
)

// getReworkEscalation returns the stored ladder document as JSON. An unset or empty document is "{}", matching the
// dedicated Web route: the ladder's master switch then resolves to the off default.
func (s *Service) getReworkEscalation(ctx context.Context) (string, error) {
	raw, err := s.reworkEscalationRaw(ctx)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// reworkEscalationRaw reads the stored document, normalizing a missing value to an empty object.
func (s *Service) reworkEscalationRaw(ctx context.Context) (json.RawMessage, error) {
	if s.store() == nil {
		return json.RawMessage(`{}`), nil
	}
	var raw json.RawMessage
	found, err := s.store().Setting(ctx, settings.ReworkEscalationKey, &raw)
	if err != nil {
		return nil, err
	}
	if !found || len(strings.TrimSpace(string(raw))) == 0 || string(raw) == "null" {
		return json.RawMessage(`{}`), nil
	}
	return raw, nil
}

// setReworkEscalation validates the document with the same parser the ladder uses and persists it through the same
// settings store reworkescalation.Load reads. A write is a full document replacement, exactly like the Web PUT route.
func (s *Service) setReworkEscalation(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, errors.New("assistant.rework_escalation must be a JSON object")
	}
	afterCfg, err := reworkescalation.Parse(raw)
	if err != nil {
		return nil, err
	}
	beforeRaw, err := s.reworkEscalationRaw(ctx)
	if err != nil {
		return nil, err
	}
	beforeCfg, err := reworkescalation.Parse(beforeRaw)
	if err != nil {
		return nil, err
	}
	if reworkescalation.Equal(beforeCfg, afterCfg) {
		return &ownChange{summary: "assistant.rework_escalation is unchanged"}, nil
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_rework_escalation", i18n.Args{
				"before": reworkEscalationOnOff(l, beforeCfg.Enabled()),
				"after":  reworkEscalationOnOff(l, afterCfg.Enabled()),
			})
		},
		preview: &settingChangePreview{before: string(beforeRaw), after: string(raw)},
		apply: func(ctx context.Context) (string, error) {
			if s.store() == nil {
				return "", errors.New("no database on this hub")
			}
			if err := s.store().PutSetting(ctx, settings.ReworkEscalationKey, raw); err != nil {
				return "", err
			}
			return "assistant.rework_escalation saved; the ladder applies to subsequent task reviews", nil
		},
	}, nil
}

func reworkEscalationOnOff(l i18n.Lang, on bool) string {
	if on {
		return i18n.T(l, "assistant-settings_tool.on")
	}
	return i18n.T(l, "assistant-settings_tool.off")
}
