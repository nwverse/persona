package settings

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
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

// NormalizeCompactSummaryMaxBytes resolves a stored pointer to the effective ceiling: nil or an out-of-range value
// falls back to the historical default; an explicit 0 stays 0 (no ceiling).
func NormalizeCompactSummaryMaxBytes(n *int) int {
	if n == nil {
		return DefaultCompactSummaryMaxBytes
	}
	if *n == 0 {
		return 0
	}
	if !ValidCompactSummaryMaxBytes(*n) {
		return DefaultCompactSummaryMaxBytes
	}
	return *n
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
