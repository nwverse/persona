package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
)

// setCompactInstructionsMode validates and saves the compact instruction delivery mode (#32648).
func (s *Service) setCompactInstructionsMode(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	mode, err := settings.ParseCompactInstructionsModeSetting(raw)
	if err != nil {
		return nil, err
	}
	before := settings.NormalizeCompactInstructionsMode(s.settings(ctx).CompactInstructionsMode)
	if mode == before {
		return &ownChange{summary: settings.CompactInstructionsModeKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_compact_instructions_mode", i18n.Args{"before": before, "after": mode})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.CompactInstructionsMode = mode
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return settings.CompactInstructionsModeKey + " is " + mode, nil
		},
	}, nil
}

// setCompactInstructionsCustom validates and saves the owner's custom compact instruction text.
func (s *Service) setCompactInstructionsCustom(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, errors.New("value must be a string")
	}
	text, err := settings.ValidateCompactInstructionsCustom(text)
	if err != nil {
		return nil, err
	}
	before := s.settings(ctx).CompactInstructionsCustom
	if text == before {
		return &ownChange{summary: settings.CompactInstructionsCustomKey + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	beforeExcerpt, afterExcerpt := changedExcerpt(before, text)
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_compact_instructions_custom",
				i18n.Args{"before": beforeExcerpt, "after": afterExcerpt})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.CompactInstructionsCustom = text
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return settings.CompactInstructionsCustomKey + " saved", nil
		},
	}, nil
}

// setCompactSummaryMaxBytes validates and saves the default template's size ceiling (0 = no cap).
func (s *Service) setCompactSummaryMaxBytes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setIntSetting(ctx, raw, settings.ValidCompactSummaryMaxBytes,
		"assistant-settings_tool.bad_compact_summary_max_bytes",
		settings.NormalizeCompactSummaryMaxBytes(s.settings(ctx).CompactSummaryMaxBytes), true,
		"assistant-settings_tool.compact_summary_max_bytes_unchanged",
		"assistant-settings_tool.change_compact_summary_max_bytes", false,
		func(v *Settings) **int { return &v.CompactSummaryMaxBytes },
		"assistant-settings_tool.saved_compact_summary_max_bytes")
}
