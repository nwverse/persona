package permissionmodel

import "sort"

// BuiltinToolCapabilities returns the declarative capability descriptors for every built-in and dispatch
// tool. Each tool appears in exactly one explicit category: its category fixes the capability track, sub-domain,
// side-effect class, target kind and target extractor, and the tool name fixes whether it is a built-in or a
// dispatch tool. New tools must be added here; the completeness test fails when a prompt-catalog tool is missing.
func BuiltinToolCapabilities() []ToolCapability {
	out := make([]ToolCapability, 0, 320)
	for _, name := range builtinReadToolNames {
		out = append(out, builtinReadCapability(name))
	}
	for _, name := range builtinWriteToolNames {
		out = append(out, builtinWriteCapability(name))
	}
	for _, name := range builtinOutwardToolNames {
		out = append(out, builtinOutwardCapability(name))
	}
	for _, item := range builtinHighRiskToolNames {
		out = append(out, builtinHighRiskCapability(item.name, item.kind))
	}
	for _, item := range builtinCredentialToolNames {
		out = append(out, builtinCredentialCapability(item.name, item.sub))
	}
	for _, name := range builtinPolicyMutationToolNames {
		out = append(out, builtinPolicyMutationCapability(name))
	}
	return out
}

// BuiltinToolNames returns every exact built-in, alias and dispatch tool name registered in the capability table,
// sorted. It includes host aliases and prompt-catalog extras so extension name reservation covers every built-in.
func BuiltinToolNames() []string {
	caps := BuiltinToolCapabilities()
	names := make([]string, 0, len(caps))
	for _, cap := range caps {
		names = append(names, cap.Descriptor.Name)
	}
	sort.Strings(names)
	return names
}

// builtinPhoneFamilyCapability is the canonical family capability for dynamic phone_* device tools that the phone
// reports at runtime. Known read-only phone tools register exact read capabilities; any other phone_* tool is a
// conservative high-risk device action, and phone_runtime_cli stays excluded from the family.
func builtinPhoneFamilyCapability() ToolCapability {
	return ToolCapability{
		Source: ToolSourceBuiltin,
		Descriptor: ActionDescriptor{
			Name:            "phone_*",
			Tracks:          []CapabilityTrack{TrackWorkspaceDevice},
			SubDomains:      []SubDomain{SubWorkspaceDevice},
			SideEffect:      SideEffectHighRisk,
			TargetKind:      TargetKindGeneric,
			TargetExtractor: GenericTargetExtractor,
		},
	}
}

// builtinReadToolNames are read-only built-in tools and the read-only extras outside the prompt catalog.
var builtinReadToolNames = []string{
	"a2a_get",
	"a2a_read",
	"a2a_sessions",
	"agent_autoname_receipt",
	"agent_browser_look",
	"agent_browser_machines",
	"agent_read",
	"agents_list",
	"ask_persona",
	"bgjob_status",
	"browser_look",
	"cloud_hosts",
	"computer_state",
	"connector_inbox_things",
	"conversation_read",
	"conversations_list",
	"decisions_query",
	"direction_get",
	"dispatch_read",
	"expand_event",
	"extension_discover",
	"external_sources_read",
	"github_checks",
	"github_diff",
	"github_read",
	"github_search",
	"health_devices_query",
	"health_tell_list",
	"health_workout_receipt",
	"home_terminal_read",
	"imessage_chats",
	"imessage_inbox_things",
	"imessage_read",
	"imessage_search",
	"inbox_folders",
	"inbox_get",
	"inbox_list",
	"iphone_look",
	"iphone_status",
	"kb_agent_read",
	"kb_agent_search",
	"kb_folder_read",
	"kb_folder_search",
	"kb_get",
	"kb_graph",
	"kb_history_status",
	"kb_list",
	"kb_relations",
	"kb_search",
	"lark_image",
	"larkcli_chats",
	"larkcli_messages",
	"larkcli_search",
	"list_agents",
	"list_followups",
	"list_places",
	"machines_list",
	"mail_accounts",
	"mail_mailboxes",
	"mail_read",
	"mail_search",
	"meeting_artifacts",
	"meeting_bookings",
	"meeting_earlier",
	"meeting_lines",
	"meeting_read_doc",
	"meeting_upcoming",
	"model_probe",
	"model_profile_get",
	"model_profiles_list",
	"orca_bot_list",
	"orca_bot_read",
	"outbound_doc_prepare",
	"owner_messages",
	"persona_tools_search",
	"personal_todo_list",
	"phone_write_queue_list",
	"repositories_list",
	"repository_get",
	"resource_get",
	"resource_lane",
	"resource_status",
	"rulebook_read",
	"search_knowledge",
	"subscription_dry_run",
	"subscription_get",
	"subscription_list",
	"subscription_sources",
	"task_decisions",
	"task_gates",
	"task_get",
	"task_links",
	"task_list",
	"task_start_screen",
	"todo_decisions",
	"todo_get",
	"todo_list",
	"todo_repositories_get",
	"view_get",
	"voice_get_status",
	"voice_kb_get",
	"voice_schedule_list",
	"voice_todo_list",
	"workspace_decision_groups",
	"workspace_directions",
	"workspace_hierarchy_get",
	"workspace_merge_train",
	"workspace_okr_get",
	"workspace_profiles",
	"workspace_progress_read",
	"workspace_sorting_items",
	"workspace_task_trace",
	"workspace_write_conflicts",
	"review_shares_list",
	"review_comments_get",
	"club_agent_read",
	"club_agents_list",
	"second_opinion",
	"phone_contacts_search",
	"phone_calendar_events",
	"phone_reminders_list",
	"phone_location_current",
	"phone_location_search",
	"phone_maps_search_nearby",
	"phone_maps_route",
	"phone_health_summary",
	"phone_workouts_recent",
	"phone_workout_detail",
	"phone_health_types",
	"phone_health_samples",
	"phone_health_sources",
	"phone_medications",
	"phone_photos_recent",
	"phone_photo_get",
	"phone_photos_albums",
	"phone_photos_contact_sheet",
	"phone_photos_review_status",
	"phone_device_info",
	"phone_clipboard_get",
	"phone_alarms_list",
	"phone_shortcuts_list",
	"phone_music_snapshot",
	"phone_home_list",
	"phone_notifications_list",
	"phone_notes_read",
	"phone_link_status",
}

// builtinWriteToolNames are mutating workspace/device tools.
var builtinWriteToolNames = []string{
	"a2a_cancel",
	"a2a_report",
	"a2a_send",
	"agent_archive",
	"agent_autoname",
	"agent_browser_fetch_download",
	"agent_communication",
	"agent_interrupt",
	"agent_modes",
	"agent_send",
	"agent_send_advanced",
	"agent_start",
	"agent_supervise",
	"agent_switch",
	"agent_transfer",
	"agent_unarchive",
	"agents_switch",
	"ask_escalate",
	"ask_user",
	"ask_user_withdraw",
	"avatar_expression",
	"avatar_motion",
	"bgjob_ack",
	"bgjob_register",
	"bgjob_update",
	"browser_fetch_download",
	"cancel_followup",
	"change_look",
	"club_agent_send",
	"club_agent_start",
	"code_exec",
	"command_input",
	"concern_report",
	"conversation_archive",
	"conversation_new",
	"conversation_rename",
	"conversation_tags_set",
	"conversation_unarchive",
	"conversations_switch",
	"decision_record",
	"delegate_task",
	"direction_name",
	"dispatch_start",
	"external_sources_write",
	"file_transfer",
	"health_intake",
	"health_strength",
	"health_tell_receive",
	"health_workout_report",
	"inbox_move",
	"inbox_reconcile",
	"inbox_replay",
	"interaction_answer",
	"kb_history_plan",
	"kb_history_resume",
	"kb_history_stop",
	"kb_update",
	"launcher_import",
	"leader_progress",
	"leader_task_plan",
	"leader_task_review",
	"mail_move",
	"mail_save_attachment",
	"meeting_book",
	"meeting_cancel",
	"meeting_delegate_task",
	"meeting_highlights_set",
	"meeting_photo_note",
	"meeting_topics_set",
	"memory_remember",
	"model_profile_capture",
	"model_profile_deactivate",
	"model_profile_rollback",
	"model_profile_switch",
	"notify_user",
	"owner_action_batch",
	"owner_action_prepare",
	"page",
	"persona_tool_call",
	"persona_triage",
	"personal_todo_complete",
	"personal_todo_create",
	"personal_todo_delegate",
	"personal_todo_update",
	"phone_write_queue_cancel",
	"phone_notify",
	"remain_silent",
	"report_to_supervisor",
	"repository_add",
	"resource_acquire",
	"resource_cancel",
	"resource_lane_control",
	"resource_release",
	"resource_renew",
	"save_place",
	"schedule_followup",
	"schedule_routine",
	"schedule_run_quiet",
	"schedule_state_set",
	"scheduled_script",
	"send_to_agent",
	"skill_import",
	"skydive_mode",
	"space_local_review",
	"space_state_update",
	"subscription_run",
	"subscription_save",
	"supervision_finish",
	"task_complete",
	"task_create",
	"task_decided",
	"task_dispatch",
	"task_external_run",
	"task_plan",
	"task_plan_withdraw",
	"task_reopen",
	"task_retry",
	"task_review",
	"task_scope",
	"task_spawn",
	"task_start_keys",
	"task_update",
	"todo_bind_thread",
	"todo_complete",
	"todo_create",
	"todo_decision_add",
	"todo_evidence_add",
	"todo_external_run",
	"todo_merge",
	"todo_reopen",
	"todo_repositories_set",
	"todo_repository_links_add",
	"todo_repository_links_set",
	"todo_split",
	"todo_update",
	"todo_visual",
	"todo_workspace",
	"urgent_call",
	"view_show",
	"view_update",
	"voice_answer_card",
	"voice_stop_target",
	"wait_until",
	"watch_source",
	"workspace_attention_prefs",
	"workspace_decisions_batch",
	"workspace_fork",
	"workspace_hierarchy_set",
	"workspace_merge",
	"workspace_metrics_record",
	"workspace_metrics_save",
	"workspace_okr_note",
	"workspace_okr_save",
	"workspace_progress",
	"workspace_progress_done",
	"workspace_progress_write",
	"workspace_reorganize",
	"workspace_retitle",
	"workspace_sorting_apply",
	"workspace_sorting_done",
	"workspace_split",
}

// builtinOutwardToolNames are tools that send, post, publish or react as the owner to people or external accounts.
var builtinOutwardToolNames = []string{
	"larkx_guest_reply",
	"bot_group_reply",
	"channel_reply",
	"conversation_send",
	"github_comment",
	"github_review",
	"inbox_draft",
	"inbox_post",
	"inbox_suggest",
	"mail_send",
	"message_react",
	"message_send",
	"orca_bot_send",
	"propose_external_actions",
	"web_publish",
}

// builtinHighRiskToolNames are tools whose side effect needs the high-risk confirmation.
var builtinHighRiskToolNames = []struct {
	name string
	kind HighRiskKind
}{
	{"agent_browser_run", HighRiskNone},
	{"browser_run", HighRiskNone},
	{"cloud_host_action", HighRiskNone},
	{"computer_run", HighRiskNone},
	{"delete_routine", HighRiskIrreversibleDelete},
	{"iphone_do", HighRiskNone},
	{"machine_redeploy", HighRiskProductionDeploy},
	{"model_profile_clear", HighRiskIrreversibleDelete},
	{"skydive_control", HighRiskNone},
	{"task_delete", HighRiskIrreversibleDelete},
	{"todo_delete", HighRiskIrreversibleDelete},
}

// builtinCredentialToolNames are tools that act with or expose owner credentials.
var builtinCredentialToolNames = []struct {
	name string
	sub  SubDomain
}{
	{"secret_run", SubPasswordsLogin},
	{"secret_store", SubPasswordsLogin},
	{"secret_handoff", SubPasswordsLogin},
}

// builtinPolicyMutationToolNames are tools that can change Persona policy or settings.
var builtinPolicyMutationToolNames = []string{
	"persona_settings",
}

// dispatchToolNames are the dispatch operations, which belong to the dispatch source class.
var dispatchToolNames = map[string]bool{
	"agent_send":            true,
	"agent_send_advanced":   true,
	"agent_start":           true,
	"delegate_task":         true,
	"dispatch_read":         true,
	"dispatch_start":        true,
	"meeting_delegate_task": true,
	"send_to_agent":         true,
	"task_dispatch":         true,
	"task_spawn":            true,
}

func toolSourceFor(name string) ToolSourceClass {
	if dispatchToolNames[name] {
		return ToolSourceDispatch
	}
	return ToolSourceBuiltin
}

func builtinReadCapability(name string) ToolCapability {
	return ToolCapability{
		Source: toolSourceFor(name),
		Descriptor: ActionDescriptor{
			Name:            name,
			Tracks:          []CapabilityTrack{TrackWorkspaceDevice},
			SubDomains:      []SubDomain{SubWorkspaceDevice},
			SideEffect:      SideEffectRead,
			TargetKind:      TargetKindGeneric,
			TargetExtractor: GenericTargetExtractor,
		},
	}
}

func builtinWriteCapability(name string) ToolCapability {
	return ToolCapability{
		Source: toolSourceFor(name),
		Descriptor: ActionDescriptor{
			Name:            name,
			Tracks:          []CapabilityTrack{TrackWorkspaceDevice},
			SubDomains:      []SubDomain{SubWorkspaceDevice},
			SideEffect:      SideEffectWrite,
			TargetKind:      TargetKindWorkspacePath,
			TargetExtractor: WorkspacePathTargetExtractor,
		},
	}
}

func builtinOutwardCapability(name string) ToolCapability {
	return ToolCapability{
		Source: toolSourceFor(name),
		Descriptor: ActionDescriptor{
			Name:            name,
			Tracks:          []CapabilityTrack{TrackWorkspaceDevice, TrackOutwardPersonal},
			SubDomains:      []SubDomain{SubWorkspaceDevice, SubSpeakingAsOwner},
			SideEffect:      SideEffectOutward,
			TargetKind:      TargetKindMessage,
			TargetExtractor: MessageTargetExtractor,
		},
	}
}

func builtinHighRiskCapability(name string, kind HighRiskKind) ToolCapability {
	return ToolCapability{
		Source: toolSourceFor(name),
		Descriptor: ActionDescriptor{
			Name:            name,
			Tracks:          []CapabilityTrack{TrackWorkspaceDevice},
			SubDomains:      []SubDomain{SubWorkspaceDevice},
			SideEffect:      SideEffectHighRisk,
			HighRiskKind:    kind,
			TargetKind:      TargetKindWorkspacePath,
			TargetExtractor: WorkspacePathTargetExtractor,
		},
	}
}

func builtinCredentialCapability(name string, sub SubDomain) ToolCapability {
	return ToolCapability{
		Source: toolSourceFor(name),
		Descriptor: ActionDescriptor{
			Name:            name,
			Tracks:          []CapabilityTrack{TrackWorkspaceDevice, TrackCredentialsSovereignty},
			SubDomains:      []SubDomain{SubWorkspaceDevice, sub},
			SideEffect:      SideEffectCredential,
			TargetKind:      TargetKindCredential,
			TargetExtractor: CredentialTargetExtractor,
		},
	}
}

func builtinPolicyMutationCapability(name string) ToolCapability {
	return ToolCapability{
		Source: toolSourceFor(name),
		Descriptor: ActionDescriptor{
			Name:            name,
			Tracks:          []CapabilityTrack{TrackCredentialsSovereignty},
			SubDomains:      []SubDomain{SubPolicySettingsMutation},
			SideEffect:      SideEffectPolicyMutation,
			TargetKind:      TargetKindSettings,
			TargetExtractor: SettingsTargetExtractor,
		},
	}
}
