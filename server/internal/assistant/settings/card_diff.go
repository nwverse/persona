package settings

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
)

// CardDiff is the optional presentation in a persona_settings approval's tool_input.
// It is never used as approval input or as the proposal's concurrency check.
type CardDiff struct {
	Version int             `json:"version"`
	Labels  CardDiffLabels  `json:"labels"`
	Groups  []CardDiffGroup `json:"groups"`
	Context string          `json:"context,omitempty"`
}

type CardDiffLabels struct {
	Order      string `json:"order"`
	Model      string `json:"model"`
	Effort     string `json:"effort"`
	Permission string `json:"permission"`
	Details    string `json:"details"`
}

type CardDiffGroup struct {
	Title      string          `json:"title"`
	Candidates []CandidateDiff `json:"candidates,omitempty"`
	Fields     []CardDiffField `json:"fields,omitempty"`
	Note       string          `json:"note,omitempty"`
}

type CandidateDiff struct {
	Change      string `json:"change"`
	ChangeLabel string `json:"change_label"`
	Order       string `json:"order"`
	Launcher    string `json:"launcher"`
	Model       string `json:"model"`
	ModelID     string `json:"model_id,omitempty"`
	Effort      string `json:"effort"`
	Permission  string `json:"permission"`
	Options     string `json:"options,omitempty"`
}

// An absent After shows a single value, for example an unchanged description.
type CardDiffField struct {
	Label  string  `json:"label"`
	Before string  `json:"before"`
	After  *string `json:"after,omitempty"`
}

func DiffLabel(l i18n.Lang, label string) string {
	return i18n.T(l, "assistant-settings_diff."+label)
}

func NewCardDiff(l i18n.Lang, groups []CardDiffGroup) *CardDiff {
	if len(groups) == 0 {
		return nil
	}
	return &CardDiff{Version: 1, Groups: groups, Labels: CardDiffLabels{
		Order: DiffLabel(l, "order"), Model: DiffLabel(l, "model_launcher"),
		Effort: DiffLabel(l, "effort"), Permission: DiffLabel(l, "permission"), Details: DiffLabel(l, "full_model_ids"),
	}}
}

func DiffField(label, before, after string) CardDiffField {
	return CardDiffField{Label: label, Before: before, After: &after}
}

func DiffDefault(l i18n.Lang, value string) string {
	if value == "" {
		return DiffLabel(l, "unspecified")
	}
	return value
}

func DiffPermission(l i18n.Lang, value string) string {
	if value == "bypassPermissions" {
		return DiffLabel(l, "bypass")
	}
	return DiffDefault(l, value)
}

func DiffEffort(l i18n.Lang, value string) string {
	switch value {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return DiffLabel(l, "effort_"+value)
	default:
		return DiffDefault(l, value)
	}
}

// WithCardDiff adds display data while retaining the existing text or set-value preview.
func WithCardDiff(p *Preview, diff *CardDiff, footer string) *Preview {
	if diff == nil {
		return p
	}
	var result Preview
	if p != nil {
		result = *p
	}
	shown := *diff
	shown.Context = strings.TrimSpace(footer)
	result.diff = &shown
	return &result
}

// CompactCardDiff reuses the short non-sensitive before/after text on existing settings.
// Long text keeps the existing text diff and detail paths.
func CompactCardDiff(l i18n.Lang, title, before, after, note string) *CardDiff {
	const maxRunes = 80
	if before == after || strings.ContainsAny(before+after, "\r\n") ||
		utf8.RuneCountInString(before) > maxRunes || utf8.RuneCountInString(after) > maxRunes {
		return nil
	}
	if before == "" {
		before = DiffLabel(l, "empty")
	}
	if after == "" {
		after = DiffLabel(l, "empty")
	}
	return NewCardDiff(l, []CardDiffGroup{{Title: title, Note: note, Fields: []CardDiffField{
		DiffField(DiffLabel(l, "value"), before, after),
	}}})
}

func cardDiffJSON(diff *CardDiff) json.RawMessage {
	if diff == nil {
		return nil
	}
	data, err := json.Marshal(diff)
	if err != nil || len(data) > maxSettingPreviewBytes {
		return nil
	}
	return data
}
