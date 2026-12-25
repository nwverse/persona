package settings

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
)

// TaskWorkspacePreferenceKey is the own-setting key for task_workspace_preference.
const TaskWorkspacePreferenceKey = "assistant.task_workspace_preference"

// TaskWorkspacePreference values.
const (
	TaskWorkspacePreferExisting = "prefer-existing"
	TaskWorkspacePreferNew      = "prefer-new"
)

// ValidTaskWorkspacePreference reports whether v is a supported preference.
func ValidTaskWorkspacePreference(v string) bool {
	return v == TaskWorkspacePreferExisting || v == TaskWorkspacePreferNew
}

// PrepareTaskWorkspacePreference validates the preference and builds its
// card, apply and restore image. The root owns persistence and notification.
func PrepareTaskWorkspacePreference[S any](
	ctx context.Context,
	raw json.RawMessage,
	current string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
	currentValue func(S) any,
	write func(*S, string) error,
) (PreparedChange[S], error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !ValidTaskWorkspacePreference(value) {
		return PreparedChange[S]{}, errors.New("value must be prefer-existing or prefer-new")
	}
	if current == value {
		return PreparedChange[S]{summary: TaskWorkspacePreferenceKey + " is unchanged"}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this manager")
	}
	summary := TaskWorkspacePreferenceKey + " is " + value + " for new task plans"
	assign := func(v *S) error { return write(v, value) }
	return PreparedChange[S]{
		summary: summary,
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_task_workspace_preference", i18n.Args{"before": current, "after": value})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return summary, nil
		},
		reversible: &PreparedReversible[S]{
			before:  current,
			after:   value,
			current: currentValue,
			assign:  assign,
			applied: summary,
		},
	}, nil
}
