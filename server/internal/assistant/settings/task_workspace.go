package settings

import (
	"context"
	"encoding/json"
	"fmt"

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

// TaskWorkspacePreferenceHost is what the root Service provides to read and save
// the task workspace preference.
type TaskWorkspacePreferenceHost interface {
	TaskWorkspacePreference(ctx context.Context) string
	SaveTaskWorkspacePreference(ctx context.Context, value string) error
}

// SetTaskWorkspacePreference validates and returns the unchanged summary and
// card/apply closures, mirroring SetCodeMode. The root owns persistence,
// reversibility and settings-change notifications.
func SetTaskWorkspacePreference(ctx context.Context, raw json.RawMessage, host TaskWorkspacePreferenceHost) (
	after, summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error,
) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !ValidTaskWorkspacePreference(value) {
		return "", "", nil, nil, fmt.Errorf("value must be prefer-existing or prefer-new")
	}
	before := host.TaskWorkspacePreference(ctx)
	after = value
	if before == value {
		return after, TaskWorkspacePreferenceKey + " is unchanged", nil, nil, nil
	}
	summary = TaskWorkspacePreferenceKey + " is " + value + " for new task plans"
	cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_task_workspace_preference", i18n.Args{"before": before, "after": value})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := host.SaveTaskWorkspacePreference(ctx, value); err != nil {
			return "", err
		}
		return summary, nil
	}
	return after, summary, cardText, apply, nil
}
