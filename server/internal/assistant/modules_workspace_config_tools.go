package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

func (p workspaceConfigPort) ProposeDirectionNotes(ctx context.Context, call modapi.ToolCall, tool string, id modapi.WorkspaceDirectionID, notes string) (string, error) {
	a := personaSettingsInput{Action: "set", Key: directionPromptSettingKey(string(id))}
	caller := ToolCall{MachineID: call.Machine.String(), SessionID: call.Session.String()}
	if err := p.s.checkPersonaSettingLocation(ctx, caller, a); err != nil {
		return "", err
	}
	d, err := p.Direction(ctx, id)
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(notes)
	return p.proposeConfigSetting(ctx, call, ownSetting{
		Setting: Setting{Key: a.Key}, toolName: tool,
		cardTitle: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.title_direction_prompt", i18n.Args{"name": d.Name})
		},
		set: func(ctx context.Context, v json.RawMessage) (*ownChange, error) {
			return p.s.setDirectionPromptSetting(ctx, string(id), d.Name, v)
		},
	}, raw)
}

func (p workspaceConfigPort) ProposeDirectionProject(ctx context.Context, call modapi.ToolCall, tool string, id modapi.WorkspaceDirectionID, project string) (string, error) {
	key := settings.DirectionProjectKey(string(id))
	caller := ToolCall{MachineID: call.Machine.String(), SessionID: call.Session.String()}
	if err := p.s.checkPersonaSettingLocation(ctx, caller, personaSettingsInput{Action: "set", Key: key}); err != nil {
		return "", err
	}
	view, err := p.Direction(ctx, id)
	if err != nil {
		return "", err
	}
	if view.External {
		return "", modapi.ErrWorkspaceConfigInvalid
	}
	host := convProjectHost{p.s}
	raw, _ := json.Marshal(project)
	return p.proposeConfigSetting(ctx, call, ownSetting{
		Setting:  Setting{Key: key, Actions: []string{"set"}},
		toolName: tool,
		cardTitle: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.title_direction_project", i18n.Args{"name": view.Name})
		},
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			var wanted string
			if err := json.Unmarshal(raw, &wanted); err != nil {
				return nil, modapi.ErrWorkspaceConfigInvalid
			}
			slug, err := convproject.Resolve(ctx, host, wanted)
			if err != nil {
				return nil, err
			}
			before := p.s.convProjects.Project(ctx, p.s.store(), string(id))
			if before == "" {
				if d := p.s.directions().Of(string(id)); d != nil {
					before = d.Project
				}
			}
			if slug == before {
				if slug == "" {
					return &ownChange{summary: "The direction is already in no project."}, nil
				}
				return &ownChange{summary: "The direction is already in project " + slug + "."}, nil
			}
			names, _ := p.s.projectNames(ctx, before, slug)
			label := func(l i18n.Lang, projectSlug string) string {
				if projectSlug == "" {
					return i18n.T(l, "assistant-settings_tool.none")
				}
				if name := oneLine(names[projectSlug]); name != "" {
					return name
				}
				return projectSlug
			}
			rawLabel := func(projectSlug string) string {
				if projectSlug == "" {
					return ""
				}
				if name := oneLine(names[projectSlug]); name != "" {
					return name
				}
				return projectSlug
			}
			applyFn := func(ctx context.Context) (string, error) {
				current := p.s.convProjects.Project(ctx, p.s.store(), string(id))
				if current == "" {
					if d := p.s.directions().Of(string(id)); d != nil {
						current = d.Project
					}
				}
				if current != before {
					return "", fmt.Errorf("%w: the direction project changed since this card was prepared", approvalops.ErrStale)
				}
				machine, _, err := host.Conversation(ctx, string(id))
				if err != nil {
					return "", err
				}
				if machine == "" {
					return "", convproject.ErrNoConversation
				}
				if _, _, err := p.s.convProjects.Bind(ctx, host, machine, string(id), slug, "assistant"); err != nil {
					return "", err
				}
				if slug == "" {
					return "The direction's knowledge-base project was cleared.", nil
				}
				return "The direction's knowledge-base project is now " + slug + ".", nil
			}
			return &ownChange{
				applyChecksProposal: true,
				proposalDigest:      settingProposalDigest(key, "set", before, slug),
				preview:             &settingChangePreview{before: rawLabel(before), after: rawLabel(slug)},
				cardText: func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_direction_project", i18n.Args{
						"name": view.Name, "before": label(l, before), "after": label(l, slug),
					})
				},
				apply: applyFn,
			}, nil
		},
	}, raw)
}

func (p workspaceConfigPort) ProposeProfile(ctx context.Context, call modapi.ToolCall, tool string, edit modapi.WorkspaceProfileEdit) (string, error) {
	raw, err := json.Marshal(edit)
	if err != nil {
		return "", err
	}
	return p.proposeConfigSetting(ctx, call, ownSetting{
		Setting: Setting{Key: "assistant.workspace_profile"}, toolName: tool,
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_workspace_profile") },
		set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			before, ok := p.s.savedSettings(ctx)
			if !ok {
				return nil, errAssistantSettingsUnread
			}
			after := before
			if err := editWorkspaceProfile(&after, edit); err != nil {
				return nil, err
			}
			beforeJSON, _ := json.Marshal(workspaceProfile(p.Manager(), before))
			afterJSON, _ := json.Marshal(workspaceProfile(p.Manager(), after))
			if before.Workspaces == after.Workspaces && before.TaskWorkspacePreference == after.TaskWorkspacePreference {
				return &ownChange{summary: string(afterJSON)}, nil
			}
			return &ownChange{
				cardText:            func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.change_workspace_profile") },
				preview:             &settingChangePreview{before: string(beforeJSON), after: string(afterJSON)},
				applyChecksProposal: true,
				apply: func(ctx context.Context) (string, error) {
					cfg, err := p.s.updateSettingsChecked(ctx, func(v *Settings) error {
						v.Workspaces = after.Workspaces
						v.TaskWorkspacePreference = after.TaskWorkspacePreference
						return nil
					}, func(v Settings) error {
						if v.Workspaces != before.Workspaces || v.TaskWorkspacePreference != before.TaskWorkspacePreference {
							return approvalops.ErrStale
						}
						return nil
					})
					if err != nil {
						return "", err
					}
					p.s.settingsChanged(ctx)
					return encodeWorkspaceConfig(workspaceProfile(p.Manager(), cfg))
				},
			}, nil
		},
	}, raw)
}

func (p workspaceConfigPort) ProposeAttentionPrefs(ctx context.Context, call modapi.ToolCall, tool string, minutes int) (string, error) {
	if !slices.Contains(todosV2DigestWindowOptions, minutes) {
		return "", modapi.ErrWorkspaceConfigInvalid
	}
	raw, _ := json.Marshal(minutes)
	return p.proposeConfigSetting(ctx, call, ownSetting{
		Setting: Setting{Key: todosV2DigestWindowMinutesSettingKey}, toolName: tool,
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_workspace_digest") },
		set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			before, err := p.AttentionPrefs(ctx)
			if err != nil {
				return nil, err
			}
			if before.DigestWindowMinutes == minutes {
				text, err := encodeWorkspaceConfig(before)
				return &ownChange{summary: text}, err
			}
			return &ownChange{
				cardText: func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_workspace_digest", i18n.Args{
						"before": before.DigestWindowMinutes, "after": minutes,
					})
				},
				applyChecksProposal: true,
				apply: func(ctx context.Context) (string, error) {
					cfg, err := p.saveAttentionPrefs(ctx, minutes, &before.DigestWindowMinutes)
					if err != nil {
						return "", err
					}
					return encodeWorkspaceConfig(cfg)
				},
			}, nil
		},
	}, raw)
}

func (p workspaceConfigPort) proposeConfigSetting(ctx context.Context, call modapi.ToolCall, setting ownSetting, raw json.RawMessage) (string, error) {
	if call.Machine == "" || call.Session == "" {
		return "", i18n.Err("assistant-settings_tool.workspace_calling_conversation")
	}
	caller := ToolCall{MachineID: call.Machine.String(), SessionID: call.Session.String()}
	return p.s.ownSettingAction(ctx, caller, setting, "set", raw)
}

func encodeWorkspaceConfig(value any) (string, error) {
	raw, err := json.Marshal(value)
	return string(raw), err
}
