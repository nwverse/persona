// Package settings hosts the ST1 tool-folding setting change builders. The root assistant package owns the
// approval change type and the Service persistence; this file keeps the pure validation, localized card text,
// apply messages and the tool-watch refresh for the two assistant.tool_folding* settings out of the assistant root
// package (whose line count is ratcheted shrink-only, #23568 ST1).
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// Change is a settings change the root adapter wraps into its own approval change. A nil CardText with a Summary
// is a no-op change; otherwise CardText builds the localized approval card and Apply performs the save and wakes
// the tool watch.
type Change struct {
	Summary  string
	CardText func(l i18n.Lang) string
	Apply    func(ctx context.Context) (string, error)
}

// ToolFoldingHost is the root Service surface the ST1 folding settings need. The root Service provides the getters,
// the persistence saves and the tool-watch notification.
type ToolFoldingHost interface {
	ToolFoldingOn(ctx context.Context) bool
	ToolFoldingSensitiveMode(ctx context.Context) string
	SaveToolFolding(ctx context.Context, on bool) error
	SaveToolFoldingSensitive(ctx context.Context, mode string) error
	NotifyMCPChanges()
}

// SetToolFolding builds the change for assistant.tool_folding (boolean, default off).
func SetToolFolding(ctx context.Context, raw json.RawMessage, h ToolFoldingHost) (*Change, error) {
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return nil, errors.New("value must be true or false")
	}
	before := h.ToolFoldingOn(ctx)
	if on == before {
		return &Change{Summary: "assistant.tool_folding is unchanged"}, nil
	}
	card := func(l i18n.Lang) string {
		word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
		return i18n.T(l, "assistant-settings_tool.change_tool_folding",
			i18n.Args{"before": i18n.T(l, word[before]), "after": i18n.T(l, word[on])})
	}
	return &Change{CardText: card, Apply: func(ctx context.Context) (string, error) {
		if err := h.SaveToolFolding(ctx, on); err != nil {
			return "", err
		}
		h.NotifyMCPChanges()
		return fmt.Sprintf("assistant.tool_folding is %v: running conversations are sent their new tool list now.", on), nil
	}}, nil
}

// SetToolFoldingSensitive builds the change for assistant.tool_folding_sensitive (exclude|fold, default exclude).
func SetToolFoldingSensitive(ctx context.Context, raw json.RawMessage, h ToolFoldingHost) (*Change, error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil {
		return nil, errors.New("value must be exclude or fold")
	}
	mode, ok := toolfold.NormalizeSensitiveMode(mode)
	if !ok {
		return nil, errors.New("value must be exclude or fold")
	}
	before := h.ToolFoldingSensitiveMode(ctx)
	if mode == before {
		return &Change{Summary: "assistant.tool_folding_sensitive is unchanged"}, nil
	}
	card := func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_tool_folding_sensitive", i18n.Args{
			"before": i18n.T(l, "assistant-settings_tool.tool_folding_sensitive_"+before),
			"after":  i18n.T(l, "assistant-settings_tool.tool_folding_sensitive_"+mode)})
	}
	return &Change{CardText: card, Apply: func(ctx context.Context) (string, error) {
		if err := h.SaveToolFoldingSensitive(ctx, mode); err != nil {
			return "", err
		}
		h.NotifyMCPChanges()
		return fmt.Sprintf("assistant.tool_folding_sensitive is %s now.", mode), nil
	}}, nil
}
