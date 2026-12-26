package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

var errCompactNoStore = errors.New("no database on this manager")

// Compact instructions owner settings (#32648, #42266). By default Persona adds no compaction instruction and lets each
// runtime use its native compaction:
//
//   - CompactInstructionsModeDefault: no additional instruction; each runtime uses its native compaction.
//   - CompactInstructionsModeCustom: the owner's own instruction text (CompactInstructionsCustom), used verbatim.
//   - CompactInstructionsModeNone: accepted alias for default.
const (
	CompactInstructionsModeKey       = "assistant.compact_instructions_mode"
	CompactInstructionsCustomKey     = "assistant.compact_instructions_custom"
	RetiredCompactSummaryMaxBytesKey = "assistant.compact_summary_max_bytes"

	CompactInstructionsModeDefault = "default"
	CompactInstructionsModeCustom  = "custom"
	CompactInstructionsModeNone    = "none"

	// MaxCompactInstructionsCustomBytes bounds the owner-supplied instruction text.
	MaxCompactInstructionsCustomBytes = 16384

	// CompactSummaryMaxBytesRetiredNote is returned by persona_settings when an older caller accesses the retired size ceiling.
	CompactSummaryMaxBytesRetiredNote = "assistant.compact_summary_max_bytes was retired and is ignored: Persona now uses each runtime's native compaction by default."
)

// ValidCompactInstructionsMode reports whether mode is an accepted value ("", default, custom or none).
func ValidCompactInstructionsMode(mode string) bool {
	switch mode {
	case "", CompactInstructionsModeDefault, CompactInstructionsModeCustom, CompactInstructionsModeNone:
		return true
	default:
		return false
	}
}

// NormalizeCompactInstructionsMode resolves stored or input mode values to canonical "default", "custom" or "none".
func NormalizeCompactInstructionsMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case CompactInstructionsModeCustom:
		return CompactInstructionsModeCustom
	case CompactInstructionsModeNone:
		return CompactInstructionsModeNone
	default:
		return CompactInstructionsModeDefault
	}
}

// CompactStore is the subset of the manager settings store the compact keys need.
type CompactStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// legacySettingsKey is the monolithic assistant profile blob the pre-sink builds stored these fields in.
const legacySettingsKey = "assistant"

// legacyCompactSettings reads the active compact fields from the old assistant profile blob (#32666). Pointer fields
// distinguish an absent field from an explicit empty value; retired compact_summary_max_bytes is ignored.
type legacyCompactSettings struct {
	Mode   *string `json:"compact_instructions_mode"`
	Custom *string `json:"compact_instructions_custom"`
}

func readLegacyCompact(ctx context.Context, st CompactStore) legacyCompactSettings {
	var legacy legacyCompactSettings
	if st == nil {
		return legacy
	}
	if ok, err := st.Setting(ctx, legacySettingsKey, &legacy); err != nil || !ok {
		return legacyCompactSettings{}
	}
	return legacy
}

// ReadCompact loads the active compact keys into the prompts config, applying defaults. A nil store yields defaults.
// When an independent key is absent it falls back to the same field in the legacy assistant profile blob. Any stored
// assistant.compact_summary_max_bytes value is ignored.
func ReadCompact(ctx context.Context, st CompactStore) prompts.CompactInstructionsConfig {
	v := prompts.CompactInstructionsConfig{Mode: CompactInstructionsModeDefault}
	if st == nil {
		return v
	}
	legacy := readLegacyCompact(ctx, st)
	var mode string
	if ok, _ := st.Setting(ctx, CompactInstructionsModeKey, &mode); ok {
		v.Mode = NormalizeCompactInstructionsMode(mode)
	} else if legacy.Mode != nil {
		v.Mode = NormalizeCompactInstructionsMode(*legacy.Mode)
	}
	var custom string
	if ok, _ := st.Setting(ctx, CompactInstructionsCustomKey, &custom); ok {
		v.Custom = custom
	} else if legacy.Custom != nil {
		v.Custom = *legacy.Custom
	}
	return v
}

// CompactInstructions returns the non-nil wire instruction for context answers. Default and none return a pointer to
// the empty string so nodes clear any previously cached instruction.
func CompactInstructions(ctx context.Context, st CompactStore) *string {
	return CompactStringPtr(prompts.RenderConfiguredCompactInstructions(ReadCompact(ctx, st)))
}

// CompactStringPtr is the presence marker used by the wire result.
func CompactStringPtr(s string) *string { return &s }

// compactSet is the validated intent of one write. It stays unexported so the domain layer gains no new exported
// record; callers receive it from PrepareCompactSet and use the exported accessors.
type compactSet struct {
	key, after, cardKey string
	cardArgs            map[string]any
	changed             bool
}

func (c compactSet) Changed() bool            { return c.changed }
func (c compactSet) After() string            { return c.after }
func (c compactSet) CardKey() string          { return c.cardKey }
func (c compactSet) CardArgs() map[string]any { return c.cardArgs }

// CardText is the approval-card text in l. It matches ownChange.cardText's signature.
func (c compactSet) CardText(l i18n.Lang) string { return i18n.T(l, c.cardKey, i18n.Args(c.cardArgs)) }

// UnchangedText is the no-op summary in l.
func (c compactSet) UnchangedText(_ i18n.Lang, key string) string { return key + " is unchanged" }

// SavedText is the post-apply result line in l.
func (c compactSet) SavedText(_ i18n.Lang, key string) string { return key + " is " + c.after }

// PrepareCompactSet validates raw JSON for one of the active compact keys and resolves before/after and card localization.
func PrepareCompactSet(ctx context.Context, st CompactStore, key string, raw json.RawMessage) (compactSet, error) {
	cur := ReadCompact(ctx, st)
	switch key {
	case CompactInstructionsModeKey:
		mode, err := ParseCompactInstructionsModeSetting(raw)
		if err != nil {
			return compactSet{}, err
		}
		return compactSet{key: key, after: mode, changed: mode != cur.Mode,
			cardKey: "assistant-settings_tool.change_compact_instructions_mode", cardArgs: map[string]any{"before": cur.Mode, "after": mode}}, nil
	case CompactInstructionsCustomKey:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return compactSet{}, i18n.Err("assistant-settings_tool.bad_compact_instructions_custom")
		}
		text, err := ValidateCompactInstructionsCustom(text)
		if err != nil {
			return compactSet{}, err
		}
		b, a := ChangedExcerpt(cur.Custom, text)
		return compactSet{key: key, after: text, changed: text != cur.Custom,
			cardKey: "assistant-settings_tool.change_compact_instructions_custom", cardArgs: map[string]any{"before": b, "after": a}}, nil
	default:
		return compactSet{}, fmt.Errorf("unknown compact setting: %s", key)
	}
}

// PersistCompactSet writes the validated value through the independent settings key.
func PersistCompactSet(ctx context.Context, st CompactStore, cs compactSet) error {
	return st.PutSetting(ctx, cs.key, cs.after)
}

// CompactWrite prepares a persona_settings write for one compact key. It returns a no-op summary when unchanged
// (card is nil); otherwise card renders the approval text and apply persists and runs afterWrite. The root layer
// wraps these in its ownChange; no exported record type is added to the application package.
func CompactWrite(ctx context.Context, st CompactStore, key string, raw json.RawMessage, lang i18n.Lang, afterWrite func(context.Context)) (summary string, card func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	if st == nil {
		return "", nil, nil, errCompactNoStore
	}
	cs, err := PrepareCompactSet(ctx, st, key, raw)
	if err != nil {
		return "", nil, nil, err
	}
	if !cs.Changed() {
		return cs.UnchangedText(lang, key), nil, nil, nil
	}
	return "", cs.CardText, func(ctx context.Context) (string, error) {
		if err := PersistCompactSet(ctx, st, cs); err != nil {
			return "", err
		}
		if afterWrite != nil {
			afterWrite(ctx)
		}
		return cs.SavedText(lang, key), nil
	}, nil
}

// ValidateCompactInstructionsCustom trims and validates owner text.
func ValidateCompactInstructionsCustom(text string) (string, error) {
	text = strings.TrimSpace(text)
	if len(text) > MaxCompactInstructionsCustomBytes {
		return "", i18n.Err("assistant-settings_tool.bad_compact_instructions_custom")
	}
	return text, nil
}

// ParseCompactInstructionsModeSetting parses a persona_settings JSON string value.
func ParseCompactInstructionsModeSetting(raw json.RawMessage) (string, error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil {
		return "", i18n.Err("assistant-settings_tool.bad_compact_instructions_mode")
	}
	mode = strings.TrimSpace(mode)
	if !ValidCompactInstructionsMode(mode) {
		return "", i18n.Err("assistant-settings_tool.bad_compact_instructions_mode")
	}
	return NormalizeCompactInstructionsMode(mode), nil
}
