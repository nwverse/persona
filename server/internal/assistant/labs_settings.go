package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// uiLabs uses null for an unset preference. Older hubs omit the fields entirely.
type uiLabs struct {
	TodoDetailLayout *bool `json:"todo_detail_layout"`
	VerifyDrawer     *bool `json:"verify_drawer"`
	ReviewReport     *bool `json:"review_report"`
	SidebarKeepPlace *bool `json:"sidebar_keep_place"`
	CodeProjects     *bool `json:"code_projects"`
	SidebarMainTasks *bool `json:"sidebar_main_tasks"`
}

var uiLabFields = []struct {
	id    string
	field func(*uiLabs) **bool
}{
	{"todo_detail_layout", func(v *uiLabs) **bool { return &v.TodoDetailLayout }},
	{"verify_drawer", func(v *uiLabs) **bool { return &v.VerifyDrawer }},
	{"review_report", func(v *uiLabs) **bool { return &v.ReviewReport }},
	{"sidebar_keep_place", func(v *uiLabs) **bool { return &v.SidebarKeepPlace }},
	{"code_projects", func(v *uiLabs) **bool { return &v.CodeProjects }},
	{"sidebar_main_tasks", func(v *uiLabs) **bool { return &v.SidebarMainTasks }},
}

func patchUILabs(current *uiLabs, patch uiLabs, expected map[string]*bool) error {
	for _, lab := range uiLabFields {
		next := *lab.field(&patch)
		if next == nil {
			continue
		}
		field := lab.field(current)
		if want, ok := expected[lab.id]; ok && !sameOptionalBool(*field, want) {
			return fmt.Errorf("%w: %s setting changed", settings.ErrLabsConflict, lab.id)
		}
		*field = next
	}
	return nil
}

func sameOptionalBool(a, b *bool) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func uiLabsChanged(before, after uiLabs) bool {
	for _, lab := range uiLabFields {
		if !sameOptionalBool(*lab.field(&before), *lab.field(&after)) {
			return true
		}
	}
	return false
}

func (s *Service) reversibleSettingsEnabled(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && s.autoApproveReversibleSettings(ctx, v)
}

func (s *Service) autoApproveReversibleSettings(ctx context.Context, v Settings) bool {
	if v.AutoApproveReversibleSettings != nil {
		return *v.AutoApproveReversibleSettings
	}
	return s.hello(ctx).Assistant.AutoApproveReversibleSettings
}

// publishLabsSettingsChange keeps profile writes and tool writes on the same live update path.
func (s *Service) publishLabsSettingsChange(ctx context.Context, before, after Settings) {
	settingsV2Changed := before.SettingsV2.enabled() != after.SettingsV2.enabled()
	kernelChanged := before.tasksKernelOn() != after.tasksKernelOn()
	if settingsV2Changed || kernelChanged {
		s.mcpChanges.Notify()
	}
	todoProjectionChanged := todoRevisionPrefsOf(after) != todoRevisionPrefsOf(before)
	if todoProjectionChanged {
		s.todoRevisionChanged()
	}
	if todoProjectionChanged || after.todosV2AutoSeenMode() != before.todosV2AutoSeenMode() ||
		after.todosV2QuietHours() != before.todosV2QuietHours() ||
		after.todosV2DigestWindowMinutes() != before.todosV2DigestWindowMinutes() ||
		kernelChanged || settingsV2Changed ||
		after.agentsHighlightsOn() != before.agentsHighlightsOn() ||
		after.timelineHighlightsOn() != before.timelineHighlightsOn() ||
		settings.VisualAnswersChanged(before.VisualAnswersDensity, after.VisualAnswersDensity, before.IntelligentUIV1, after.IntelligentUIV1, before.VisualAnswersLane2B, after.VisualAnswersLane2B) ||
		after.supervisedTasksQuietUnreadOn() != before.supervisedTasksQuietUnreadOn() ||
		uiLabsChanged(before.uiLabs, after.uiLabs) ||
		!sameOptionalBool(before.AutoApproveReversibleSettings, after.AutoApproveReversibleSettings) {
		s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
			Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(s.managerIdentity()),
		})
	}
}

func (s *Service) labsOwnSettings() []ownSetting {
	entries := make([]ownSetting, 0, len(uiLabFields)+9)
	for _, lab := range uiLabFields {
		entries = append(entries, s.boolLab(lab.id, func(v *Settings) **bool { return lab.field(&v.uiLabs) }, false))
	}
	return append(entries,
		s.boolLab("todos_v2", func(v *Settings) **bool { return &v.TodosV2 }, true),
		s.boolLab("timeline_highlights", func(v *Settings) **bool { return &v.TimelineHighlights }, false),
		s.boolLab("agents_highlights", func(v *Settings) **bool { return &v.AgentsHighlights }, false),
		labEntry(s, "labs.settings_v2", func(v *Settings) *labsPreference { return &v.SettingsV2 },
			labsPreference.enabled, false, "true, false or null", nil),
		labEntry(s, "labs.visual_answers_density", func(v *Settings) *string { return &v.VisualAnswersDensity },
			settings.VisualAnswersDensityMode, settings.VisualAnswersDensityAuto, `"auto", "compact" or "text_only"`, validateDensityLab),
		s.boolLab("intelligent_ui_v1", func(v *Settings) **bool { return &v.IntelligentUIV1 }, false),
		s.boolLab("visual_answers_lane2b", func(v *Settings) **bool { return &v.VisualAnswersLane2B }, false),
		labEntry(s, "labs.tasks_kernel", func(v *Settings) *labsPreference { return &v.TasksKernel },
			labsPreference.enabled, false, "true or false", nil),
		s.autoApproveSetting(),
	)
}

func (s *Service) boolLab(id string, field func(*Settings) **bool, fallback bool) ownSetting {
	key := "labs." + id
	input := "true or false"
	if reversibleSettingAutoApproved(key) {
		input = "true, false or null"
	}
	return labEntry(s, key, field, func(v *bool) bool {
		if v == nil {
			return fallback
		}
		return *v
	}, fallback, input, nil)
}

func validateDensityLab(raw json.RawMessage, density string) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || !settings.ValidVisualAnswersDensity(density) {
		return errors.New("value must be auto, compact or text_only (an empty string restores the unset value)")
	}
	return nil
}

func labEntry[T any, V comparable](s *Service, key string, field func(*Settings) *T, effective func(T) V, defaultValue V,
	input string, validate func(json.RawMessage, T) error) ownSetting {
	reversible := reversibleSettingAutoApproved(key)
	tier := 2
	if reversible {
		tier = 1
	}
	title := labSettingTitle(key)
	valueInfo := func(v V) string {
		return fmt.Sprintf("Current: %s. Default: %s. Tier: %d. Reversible: %t.",
			reversibleSettingJSON(v), reversibleSettingJSON(defaultValue), tier, reversible)
	}
	return ownSetting{
		Setting:      Setting{Key: key, Category: "labs", Title: title(i18n.Default), About: "Set with " + input, Actions: []string{"get", "set"}},
		catalogValue: func(v Settings) string { return valueInfo(effective(*field(&v))) },
		cardTitle:    title,
		get: func(ctx context.Context) (string, error) {
			v, ok := s.settingsLastGood(ctx)
			if !ok {
				return "", errAssistantSettingsUnread
			}
			return valueInfo(effective(*field(&v))), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			var next T
			if err := json.Unmarshal(raw, &next); err != nil {
				return nil, fmt.Errorf("value must be %s", input)
			}
			if !reversible && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return nil, fmt.Errorf("value must be %s", input)
			}
			if validate != nil {
				if err := validate(raw, next); err != nil {
					return nil, err
				}
			}
			v, ok := s.savedSettings(ctx)
			if !ok {
				return nil, errAssistantSettingsUnread
			}
			return s.prepareLabsChange(key, v, next, fieldValue(field), func(v *Settings) { *field(v) = next },
				effective(*field(&v)), effective(next), reversible, title)
		},
	}
}

func fieldValue[T any](field func(*Settings) *T) func(Settings) json.RawMessage {
	return func(v Settings) json.RawMessage { return reversibleSettingJSON(*field(&v)) }
}

func labSettingTitle(key string) func(i18n.Lang) string {
	return func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool."+key)
	}
}

func (s *Service) autoApproveSetting() ownSetting {
	const key = autoApproveReversibleSettingsKey
	title := labSettingTitle(key)
	field := func(v *Settings) **bool { return &v.AutoApproveReversibleSettings }
	return ownSetting{
		Setting:   Setting{Key: key, Title: title(i18n.Default), About: "Defaults to false. Every change requires explicit owner approval", Value: "true or false", Actions: []string{"get", "set"}},
		cardTitle: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := s.settingsLastGood(ctx)
			if !ok {
				return "", errAssistantSettingsUnread
			}
			return fmt.Sprint(s.autoApproveReversibleSettings(ctx, v)), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			var next *bool
			if err := json.Unmarshal(raw, &next); err != nil || next == nil {
				return nil, errors.New("value must be true or false")
			}
			v, ok := s.savedSettings(ctx)
			if !ok {
				return nil, errAssistantSettingsUnread
			}
			return s.prepareLabsChange(key, v, next, fieldValue(field),
				func(v *Settings) { v.AutoApproveReversibleSettings = next }, s.autoApproveReversibleSettings(ctx, v), *next, false, title)
		},
	}
}

// prepareLabsChange binds both approval paths to the same exact stored value and change notification.
func (s *Service) prepareLabsChange(key string, v Settings, next any, current func(Settings) json.RawMessage,
	assign func(*Settings), beforeEffective, afterEffective any, reversible bool, title func(i18n.Lang) string) (*ownChange, error) {
	before, after := current(v), reversibleSettingJSON(next)
	if bytes.Equal(before, after) {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	applied := fmt.Sprintf("Saved %s = %s.", key, reversibleSettingJSON(afterEffective))
	change := &ownChange{
		decisionClass:       proto.DecisionInPerson,
		applyChecksProposal: true,
		proposalDigest:      settingProposalDigest(key, "set", string(before), string(after)),
		preview: &settingChangePreview{
			before: string(reversibleSettingJSON(beforeEffective)),
			after:  string(reversibleSettingJSON(afterEffective)),
		},
		cardText: func(l i18n.Lang) string {
			return fmt.Sprintf("%s: %s → %s", title(l), labsValueLabel(l, beforeEffective), labsValueLabel(l, afterEffective))
		},
		apply: func(ctx context.Context) (string, error) {
			var previous Settings
			saved, err := s.updateSettingsChecked(ctx, func(v *Settings) error {
				previous = *v
				assign(v)
				return nil
			}, func(v Settings) error {
				if !bytes.Equal(current(v), before) {
					return fmt.Errorf("%w: %s changed concurrently", approvalops.ErrStale, key)
				}
				return nil
			})
			if err != nil {
				return "", err
			}
			s.publishLabsSettingsChange(ctx, previous, saved)
			s.settingsChanged(ctx)
			return applied, nil
		},
	}
	if reversible {
		change.decisionClass = proto.DecisionOwnerKnows
		change.reversible = &reversibleSetting{before: before, after: after, current: current, assign: assign,
			applied: applied, changed: s.publishLabsSettingsChange}
	}
	return change, nil
}

func labsValueLabel(l i18n.Lang, value any) string {
	switch value {
	case true:
		return i18n.T(l, "assistant-settings_tool.on")
	case false:
		return i18n.T(l, "assistant-settings_tool.off")
	case settings.VisualAnswersDensityAuto, settings.VisualAnswersDensityCompact, settings.VisualAnswersDensityTextOnly:
		return i18n.T(l, "assistant-settings_tool.labs_density_"+fmt.Sprint(value))
	default:
		return fmt.Sprint(value)
	}
}
