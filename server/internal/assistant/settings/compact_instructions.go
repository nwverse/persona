package settings

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Compact instructions owner settings (#32648). The additional instruction appended to /compact (and the equivalent
// Codex/Antigravity compact prompts) is configurable without changing the upstream default:
//
//   - CompactInstructionsModeDefault: the shipped Persona template. Its size clause is rendered from
//     CompactSummaryMaxBytes, whose default is the historical 4096 bytes, so the default text is byte-identical to
//     the upstream template.
//   - CompactInstructionsModeCustom: the owner's own instruction text (CompactInstructionsCustom), used verbatim.
//   - CompactInstructionsModeNone: no additional instruction; the runtime's built-in compact prompt is used.
const (
	CompactInstructionsModeKey   = "assistant.compact_instructions_mode"
	CompactInstructionsCustomKey = "assistant.compact_instructions_custom"
	CompactSummaryMaxBytesKey    = "assistant.compact_summary_max_bytes"

	CompactInstructionsModeDefault = "default"
	CompactInstructionsModeCustom  = "custom"
	CompactInstructionsModeNone    = "none"

	// DefaultCompactSummaryMaxBytes is the historical 4 KB ceiling rendered by the shipped template.
	DefaultCompactSummaryMaxBytes = 4096
	// MinCompactSummaryMaxBytes bounds a non-zero ceiling; 0 means no ceiling.
	MinCompactSummaryMaxBytes = 256
	MaxCompactSummaryMaxBytes = 65536
	// MaxCompactInstructionsCustomBytes bounds the owner-supplied instruction text.
	MaxCompactInstructionsCustomBytes = 16384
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

// ValidCompactSummaryMaxBytes reports whether n is an accepted ceiling: 0 (no ceiling) or [Min, Max].
func ValidCompactSummaryMaxBytes(n int) bool {
	return n == 0 || n >= MinCompactSummaryMaxBytes && n <= MaxCompactSummaryMaxBytes
}

// NormalizeCompactSummaryMaxBytes resolves a stored ceiling. Absent or an out-of-range non-zero value falls back to
// the historical default; an explicit 0 stays 0 (no ceiling).
func NormalizeCompactSummaryMaxBytes(n int, present bool) int {
	if !present {
		return DefaultCompactSummaryMaxBytes
	}
	if n == 0 {
		return 0
	}
	if !ValidCompactSummaryMaxBytes(n) {
		return DefaultCompactSummaryMaxBytes
	}
	return n
}

// CompactStore is the subset of the manager settings store the compact keys need.
type CompactStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// CompactValues is the resolved owner configuration for the additional compact instruction.
type CompactValues struct {
	Mode     string
	Custom   string
	MaxBytes int
}

// ReadCompact loads the three independent keys, applying the upstream defaults. A nil store yields defaults.
func ReadCompact(ctx context.Context, st CompactStore) CompactValues {
	v := CompactValues{Mode: CompactInstructionsModeDefault, MaxBytes: DefaultCompactSummaryMaxBytes}
	if st == nil {
		return v
	}
	var mode string
	if ok, _ := st.Setting(ctx, CompactInstructionsModeKey, &mode); ok {
		v.Mode = NormalizeCompactInstructionsMode(mode)
	}
	var custom string
	if ok, _ := st.Setting(ctx, CompactInstructionsCustomKey, &custom); ok {
		v.Custom = custom
	}
	var maxBytes int
	if ok, _ := st.Setting(ctx, CompactSummaryMaxBytesKey, &maxBytes); ok {
		v.MaxBytes = NormalizeCompactSummaryMaxBytes(maxBytes, true)
	}
	return v
}

// RenderCompact renders the configured additional instruction for a language.
func RenderCompact(ctx context.Context, st CompactStore, language string) string {
	v := ReadCompact(ctx, st)
	return prompts.RenderConfiguredCompactInstructions(prompts.CompactInstructionsConfig{
		Language: language, Mode: v.Mode, Custom: v.Custom, MaxBytes: v.MaxBytes,
	})
}

// RenderCompactPtr returns the instruction as a non-nil pointer so the wire distinguishes an intentional empty
// value ("none" mode) from a field an older hub omitted.
func RenderCompactPtr(ctx context.Context, st CompactStore, language string) *string {
	s := RenderCompact(ctx, st, language)
	return &s
}

// CompactStringPtr is the presence marker used by the wire result.
func CompactStringPtr(s string) *string { return &s }

// CompactSet is the validated intent of one compact setting write, ready for the root approval card and store.
type CompactSet struct {
	Key          string
	Before       string
	After        string
	Changed      bool
	CardKey      string
	CardArgs     map[string]any
	SavedKey     string
	UnchangedKey string
	IsInt        bool
	IntValue     int
}

// PrepareCompactSet validates raw JSON for one of the three keys and resolves before/after and card localization.
func PrepareCompactSet(ctx context.Context, st CompactStore, key string, raw json.RawMessage) (CompactSet, error) {
	cur := ReadCompact(ctx, st)
	switch key {
	case CompactInstructionsModeKey:
		mode, err := ParseCompactInstructionsModeSetting(raw)
		if err != nil {
			return CompactSet{}, err
		}
		return CompactSet{Key: key, Before: cur.Mode, After: mode, Changed: mode != cur.Mode,
			CardKey: "assistant-settings_tool.change_compact_instructions_mode", CardArgs: map[string]any{"before": cur.Mode, "after": mode}}, nil
	case CompactInstructionsCustomKey:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return CompactSet{}, i18n.Err("assistant-settings_tool.bad_compact_instructions_custom")
		}
		text, err := ValidateCompactInstructionsCustom(text)
		if err != nil {
			return CompactSet{}, err
		}
		b, a := ChangedExcerpt(cur.Custom, text)
		return CompactSet{Key: key, Before: cur.Custom, After: text, Changed: text != cur.Custom,
			CardKey: "assistant-settings_tool.change_compact_instructions_custom", CardArgs: map[string]any{"before": b, "after": a}}, nil
	default:
		var n int
		if err := json.Unmarshal(raw, &n); err != nil || !ValidCompactSummaryMaxBytes(n) {
			return CompactSet{}, i18n.Err("assistant-settings_tool.bad_compact_summary_max_bytes")
		}
		return CompactSet{Key: key, Before: strconv.Itoa(cur.MaxBytes), After: strconv.Itoa(n), Changed: n != cur.MaxBytes,
			CardKey:      "assistant-settings_tool.change_compact_summary_max_bytes",
			CardArgs:     map[string]any{"before": strconv.Itoa(cur.MaxBytes), "after": strconv.Itoa(n)},
			SavedKey:     "assistant-settings_tool.saved_compact_summary_max_bytes",
			UnchangedKey: "assistant-settings_tool.compact_summary_max_bytes_unchanged", IsInt: true, IntValue: n}, nil
	}
}

// PersistCompactSet writes the validated value through the independent settings key.
func PersistCompactSet(ctx context.Context, st CompactStore, cs CompactSet) error {
	if cs.IsInt {
		return st.PutSetting(ctx, cs.Key, cs.IntValue)
	}
	return st.PutSetting(ctx, cs.Key, cs.After)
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
