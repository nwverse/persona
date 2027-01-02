#!/usr/bin/env python3
"""Check that Android Release variants exclude debug/test projections and sync exports without a device."""
from __future__ import annotations

import argparse
import subprocess
from pathlib import Path

# Storage uses dispatch/drain, not its own JNI entry point. Pin the entire reviewed surface so a new
# observer or a device instrumentation method cannot enter the app under a different name.
RELEASE_JNI = {"Java_persona_core_rustcore_NativeBridge_" + name for name in (
    "create", "dispatch", "drain", "drainLaunch", "flush", "destroy", "projectTurns",
    "projectStreamChunks", "projectStreamRepair", "projectPlainOpenFence", "projectTaskIndex", "projectViewedImages",
)}

SHADOW_SYMBOLS = {
    "Java_persona_core_rustcore_NativeBridge_projectSort": "sort shadow",
    "Java_persona_core_rustcore_NativeBridge_projectNeedsYou": "Needs You replay",
    "Java_persona_core_rustcore_NativeBridge_projectState": "state replay",
    "Java_persona_core_rustcore_NativeBridge_projectEntries": "Assistant entries replay",
    "persona_core_project_entries": "Assistant entries C replay",
    "Java_persona_core_rustcore_NativeBridge_projectTriage": "To-do triage replay",
    "persona_core_project_triage": "To-do triage C replay",
    "Java_persona_core_rustcore_NativeBridge_projectSidebarChats": "sidebar chats replay",
    "persona_core_project_sidebar_chats": "sidebar chats C replay",
    "Java_persona_core_rustcore_NativeBridge_projectFoldChanges": "changed files replay",
    "persona_core_project_fold_changes": "changed files C replay",
    "Java_persona_core_rustcore_NativeBridge_projectFoldSources": "web sources replay",
    "persona_core_project_fold_sources": "web sources C replay",
    "Java_persona_core_rustcore_NativeBridge_projectBackgroundFold": "background fold replay",
    "persona_core_project_background_fold": "background fold C replay",
    "Java_persona_core_rustcore_NativeBridge_projectSessionSearch": "session search replay",
    "persona_core_project_session_search": "session search C replay",
    "Java_persona_core_rustcore_NativeBridge_projectChatSearch": "chat search replay",
    "persona_core_project_chat_search": "chat search C replay",
    "Java_persona_core_rustcore_NativeBridge_projectInbox": "Inbox replay",
    "persona_core_project_inbox": "Inbox C replay",
    "Java_persona_core_rustcore_NativeBridge_projectDeepLinks": "deep links replay",
    "persona_core_project_deep_links": "deep links C replay",
    "Java_persona_core_rustcore_NativeBridge_projectSideFold": "side-session replay",
    "persona_core_project_side_fold": "side-session C replay",
    "Java_persona_core_rustcore_NativeBridge_projectCardActions": "pending card replay",
    "persona_core_project_card_actions": "pending card C replay",
    "Java_persona_core_rustcore_NativeBridge_projectLinkRouting": "link classification replay",
    "persona_core_project_link_routing": "link classification C replay",
    "Java_persona_core_rustcore_NativeBridge_projectPermissionTitle": "permission title replay",
    "persona_core_project_permission_title": "permission title C replay",
    "Java_persona_core_rustcore_NativeBridge_projectInjected": "injected replay",
    "persona_core_project_injected": "injected C replay",
    "Java_persona_core_rustcore_NativeBridge_projectStarPrompt": "star prompt replay",
    "persona_core_project_star_prompt": "star prompt C replay",
    "Java_persona_core_rustcore_NativeBridge_projectModelNames": "model name replay",
    "persona_core_project_model_names": "model name C replay",
    "Java_persona_core_rustcore_NativeBridge_projectFileKinds": "file kind replay",
    "persona_core_project_file_kinds": "file kind C replay",
    "Java_persona_core_rustcore_NativeBridge_projectCountsViews": "kept counts replay",
    "persona_core_project_counts_views": "kept counts C replay",
    "Java_persona_core_rustcore_NativeBridge_projectTokenCount": "token count replay",
    "persona_core_project_token_count": "token count C replay",
    "Java_persona_core_rustcore_NativeBridge_projectToolNames": "tool names replay",
    "persona_core_project_tool_names": "tool names C replay",
    "Java_persona_core_rustcore_NativeBridge_projectReplyLanguage": "reply language replay",
    "persona_core_project_reply_language": "reply language C replay",
    "Java_persona_core_rustcore_NativeBridge_projectLookColors": "avatar seed replay",
    "persona_core_project_look_colors": "avatar seed C replay",
    "Java_persona_core_rustcore_NativeBridge_projectNavigation": "navigation replay",
    "persona_core_project_navigation": "navigation C replay",
    "Java_persona_core_rustcore_NativeBridge_projectUsageWindows": "usage windows replay",
    "persona_core_project_usage_windows": "usage windows C replay",
    "Java_persona_core_rustcore_NativeBridge_projectAgentNames": "agent names replay",
    "persona_core_project_agent_names": "agent names C replay",
    "Java_persona_core_rustcore_NativeBridge_projectForward": "forward replay",
    "persona_core_project_forward": "forward C replay",
    "Java_persona_core_rustcore_NativeBridge_projectTimeRule": "relative time replay",
    "persona_core_project_time_rule": "relative time C replay",
    "Java_persona_core_rustcore_NativeBridge_projectInputClip": "tool input replay",
    "persona_core_project_input_clip": "tool input C replay",
    "Java_persona_core_rustcore_NativeBridge_projectRewindEdit": "rewind and edit replay",
    "persona_core_project_rewind_edit": "rewind and edit C replay",
    "Java_persona_core_rustcore_NativeBridge_projectGraphLayout": "graph layout replay",
    "persona_core_project_graph_layout": "graph layout C replay",
    "Java_persona_core_rustcore_NativeBridge_projectMinutesWait": "minutes wait replay",
    "persona_core_project_minutes_wait": "minutes wait C replay",
    "Java_persona_core_rustcore_NativeBridge_projectPromptCache": "prompt cache replay",
    "persona_core_project_prompt_cache": "prompt cache C replay",
    "Java_persona_core_rustcore_NativeBridge_projectSessionInfo": "session info replay",
    "persona_core_project_session_info": "session info C replay",
    "Java_persona_core_rustcore_NativeBridge_projectProviderImportLink": "provider import link replay",
    "persona_core_project_provider_import_link": "provider import link C replay",
    "Java_persona_core_rustcore_NativeBridge_projectInboxSources": "Inbox sources replay",
    "persona_core_project_inbox_sources": "Inbox sources C replay",
    "Java_persona_core_rustcore_NativeBridge_projectBotSessions": "bot session replay",
    "persona_core_project_bot_sessions": "bot session C replay",
    "Java_persona_core_rustcore_NativeBridge_projectPassedUpCards": "passed-up card replay",
    "persona_core_project_passed_up_cards": "passed-up card C replay",
    "Java_persona_core_rustcore_NativeBridge_projectChatExport": "chat export replay",
    "persona_core_project_chat_export": "chat export C replay",
    "Java_persona_core_rustcore_NativeBridge_projectDueGroups": "due groups replay",
    "persona_core_project_due_groups": "due groups C replay",
    "Java_persona_core_rustcore_NativeBridge_projectAttentionDecay": "attention decay replay",
    "persona_core_project_attention_decay": "attention decay C replay",
    "Java_persona_core_rustcore_NativeBridge_projectScreenInput": "pixel scroll replay",
    "persona_core_project_screen_input": "pixel scroll C replay",
    "Java_persona_core_rustcore_NativeBridge_projectApprovalPolicy": "approval policy replay",
    "persona_core_project_approval_policy": "approval policy C replay",
    "Java_persona_core_rustcore_NativeBridge_projectScreenLink": "link frame replay",
    "persona_core_project_screen_link": "link frame C replay",
    "Java_persona_core_rustcore_NativeBridge_projectScreenVideo": "video frame replay",
    "persona_core_project_screen_video": "video frame C replay",
    "Java_persona_core_rustcore_NativeBridge_projectScreenTierLadder": "tier ladder replay",
    "persona_core_project_screen_tier_ladder": "tier ladder C replay",
    "Java_persona_core_rustcore_NativeBridge_projectScreenTierSignals": "tier measurements replay",
    "persona_core_project_screen_tier_signals": "tier measurements C replay",
    "Java_persona_core_rustcore_NativeBridge_projectScreenTierPolicy": "tier policy replay",
    "persona_core_project_screen_tier_policy": "tier policy C replay",
    "Java_persona_core_rustcore_NativeBridge_projectTodoWrites": "to-do writes replay",
    "persona_core_project_todo_writes": "to-do writes C replay",
    "Java_persona_core_rustcore_NativeBridge_projectComments": "comment blocks replay",
    "persona_core_project_comments": "comment blocks C replay",
    "Java_persona_core_rustcore_NativeBridge_projectMapTiles": "map tiles replay",
    "persona_core_project_map_tiles": "map tiles C replay",
    "Java_persona_core_rustcore_NativeMeetingReplay_projectMeetingEcho": "echo replay",
    "persona_core_project_meeting_echo": "echo C replay",
    "Java_persona_core_rustcore_NativeMeetingReplay_projectMeetingTranscriptionProblems": "transcription problems replay",
    "persona_core_project_meeting_transcription_problems": "transcription problems C replay",
    "Java_persona_core_rustcore_NativeMeetingReplay_projectCapabilityMatrix": "capability matrix replay",
    "persona_core_project_capability_matrix": "capability matrix C replay",
    "Java_persona_core_rustcore_NativeBridge_projectSpeakersAlign": "speaker alignment replay",
    "persona_core_project_speakers_align": "speaker alignment C replay",
    "Java_persona_core_rustcore_NativeBridge_projectAgentHighlights": "agent highlights replay",
    "persona_core_project_agent_highlights": "agent highlights C replay",
    "Java_persona_core_rustcore_NativeBridge_projectTodoPush": "to-do push replay",
    "persona_core_project_todo_push": "to-do push C replay",
    "Java_persona_core_rustcore_NativeLookupReplay_projectPeopleLookupBounds": "people lookup replay",
    "persona_core_project_people_lookup_bounds": "people lookup C replay",
    "Java_persona_core_rustcore_NativeLookupReplay_projectMainChatBackground": "background detachment replay",
    "persona_core_project_main_chat_background": "background detachment C replay",
    "Java_persona_core_rustcore_NativeLookupReplay_projectOnboardPresets": "preset preview replay",
    "persona_core_project_onboard_presets": "preset preview C replay",
    "Java_persona_core_rustcore_NativeBridge_projectPreviewHandoff": "preview handoff replay",
    "persona_core_project_preview_handoff": "preview handoff C replay",
    "Java_persona_core_rustcore_NativeBridge_projectPlanContinuation": "plan continuation replay",
    "persona_core_project_plan_continuation": "plan continuation C replay",
    "Java_persona_core_rustcore_NativeBridge_projectPersonaCards": "pending cards replay",
    "persona_core_project_persona_cards": "pending cards C replay",
    "Java_persona_core_rustcore_NativeHandoffReplay_projectPortHalfclose": "port half-close replay",
    "persona_core_project_port_halfclose": "port half-close C replay",
    "Java_persona_core_rustcore_NativeHandoffReplay_projectHandoffTodoSync": "handoff to-do sync replay",
    "persona_core_project_handoff_todo_sync": "handoff to-do sync C replay",
    "Java_persona_core_rustcore_NativeHandoffReplay_projectPlanSnapshot": "plan snapshot replay",
    "persona_core_project_plan_snapshot": "plan snapshot C replay",
    "Java_persona_core_rustcore_NativeTaskReviewReplay_projectTaskRepositories": "task repositories replay",
    "persona_core_project_task_repositories": "task repositories C replay",
    "Java_persona_core_rustcore_NativeTaskReviewReplay_projectQuestionReview": "question review replay",
    "persona_core_project_question_review": "question review C replay",
    "Java_persona_core_rustcore_NativeTaskReviewReplay_projectRuntimePolicyRotation": "runtime policy rotation replay",
    "persona_core_project_runtime_policy_rotation": "runtime policy rotation C replay",
    "Java_persona_core_rustcore_NativeBridge_projectTodoCounts": "filed to-do counts replay",
    "persona_core_project_todo_counts": "filed to-do counts C replay",
    "Java_persona_core_rustcore_NativeBridge_projectPrefScope": "preference scope replay",
    "persona_core_project_pref_scope": "preference scope C replay",
    "Java_persona_core_rustcore_NativeBridge_projectFileTypesExt": "file extension replay",
    "persona_core_project_file_types_ext": "file extension C replay",
    "Java_persona_core_rustcore_NativeBridge_projectFileTypes": "byte probe replay",
    "persona_core_project_file_types": "byte probe C replay",
    "Java_persona_core_rustcore_NativeBridge_projectAnswer": "answer shadow",
    "Java_persona_core_rustcore_NativeBridge_displayAnswer": "answer shadow",
    "Java_persona_core_rustcore_NativeBridge_sync": "sync shadow",
    "persona_core_sync": "sync C entry point",
    "Java_persona_core_rustcore_NativeBridge_projectAgentBots": "agent bots replay",
    "persona_core_project_agent_bots": "agent bots C replay",
    "Java_persona_core_rustcore_NativeBridge_projectAttention": "attention replay",
    "persona_core_project_attention": "attention C replay",
}


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("root", type=Path, help="Directory holding <variant>/<abi>/libpersona_core.so")
    parser.add_argument("readelf", type=Path)
    args = parser.parse_args()
    found = False
    libraries = sorted(args.root.glob("*/libpersona_core.so"))
    if {library.parent.name for library in libraries} != {"arm64-v8a", "x86_64"}:
        raise SystemExit("Release native guard requires exactly arm64-v8a and x86_64")
    for abi in ("arm64-v8a", "x86_64"):
        if not (args.root / abi / "libpersona_core.so").is_file():
            raise SystemExit(f"Release native guard missing library for {abi}")
    for library in libraries:
        output = subprocess.check_output([str(args.readelf), "--dyn-syms", "--wide", str(library)], text=True)
        exported = sorted(symbol for symbol in SHADOW_SYMBOLS if symbol in output)
        jni = {word for word in output.split() if word.startswith("Java_")}
        print(f"{library}: reviewed JNI={len(jni)}, DEBUG-only exports={exported or 'none'}")
        if jni != RELEASE_JNI:
            raise SystemExit(f"{library}: unexpected JNI={sorted(jni - RELEASE_JNI)}, missing={sorted(RELEASE_JNI - jni)}")
        found |= bool(exported)
    if found:
        raise SystemExit("Release Android native libraries must not export debug/test projections or sync symbols")
    print("PASS: Release Android native libraries have no debug/test projection or sync exports")


if __name__ == "__main__":
    main()
