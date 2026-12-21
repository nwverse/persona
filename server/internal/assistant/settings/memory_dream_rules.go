package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
)

// MemoryDreamRulesKey is the opt-in switch that lets memory dreaming induce structured rulebook candidates from the
// owner's explicit corrections. It is one independent settings-table row (like RecordingDayAudioUploadKey), not a
// field of the assistant profile: the memorydream component reads the same row through its Store. Default is false.
// The value must stay byte-identical to memorydream.RulesSwitchKey.
const MemoryDreamRulesKey = "assistant.memory_dreaming_rules"

// MemoryDreamRules reads the switch. A missing row and a nil store both mean false.
func MemoryDreamRules(ctx context.Context, st platform.Store) (bool, error) {
	if st == nil {
		return false, nil
	}
	var enabled bool
	if _, err := st.Setting(ctx, MemoryDreamRulesKey, &enabled); err != nil {
		return false, err
	}
	return enabled, nil
}

// SetMemoryDreamRules prepares a change to the switch. raw must be exactly a JSON boolean. onChanged runs after a
// changed row is saved; the root uses it to publish assistant_settings_changed.
func SetMemoryDreamRules(ctx context.Context, raw json.RawMessage, st platform.Store, onChanged ...func(context.Context)) (summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	trimmed := bytes.TrimSpace(raw)
	if !bytes.Equal(trimmed, []byte("true")) && !bytes.Equal(trimmed, []byte("false")) {
		return "", nil, nil, errors.New("memory_dreaming_rules must be true or false")
	}
	next, _ := strconv.ParseBool(string(trimmed))
	before, err := MemoryDreamRules(ctx, st)
	if err != nil {
		return "", nil, nil, err
	}
	if before == next {
		return MemoryDreamRulesKey + " is unchanged", nil, nil, nil
	}
	if st == nil {
		return "", nil, nil, errors.New("no database on this hub")
	}
	cardText = func(lang i18n.Lang) string {
		return i18n.T(lang, "assistant-settings_tool.change_memory_dreaming_rules", i18n.Args{
			"before": strconv.FormatBool(before), "after": strconv.FormatBool(next),
		})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := st.PutSetting(ctx, MemoryDreamRulesKey, next); err != nil {
			return "", err
		}
		for _, changed := range onChanged {
			if changed != nil {
				changed(ctx)
				break
			}
		}
		return MemoryDreamRulesKey + " saved.", nil
	}
	return "", cardText, apply, nil
}

// MemoryDreamRulesGet is persona_settings' get over the store the root returns.
func MemoryDreamRulesGet(store func() platform.Store) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		enabled, err := MemoryDreamRules(ctx, store())
		return strconv.FormatBool(enabled), err
	}
}

// MemoryDreamRulesSet is persona_settings' set over the store the root returns, adapted by the root.
func MemoryDreamRulesSet[C any](store func() platform.Store, adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error), onChanged ...func(context.Context)) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		return adapt(SetMemoryDreamRules(ctx, raw, store(), onChanged...))
	}
}
