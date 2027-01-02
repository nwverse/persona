// Synchronous projection bridges using the same host_replay framing as core-host/host.mjs.
// Set PERSONA_CORE_HOST_REPLAY to
// native/app-core/target/debug/examples/host_replay (`cargo build -p persona-core-ohos --example host_replay`).
import { spawnSync } from 'node:child_process';

export const coreHelper = process.env.PERSONA_CORE_HOST_REPLAY;

export function hostAgentViews(input) {
  return project(11, 'agent_view', input);
}

export function hostNeedsYou(input) {
  return project(12, 'needs_you', input);
}

export function hostEntries(input) {
  return project(12, 'entries', input);
}

export function hostTriage(input) {
  return project(12, 'triage', input);
}

export function hostSidebarChats(input) {
  return project(12, 'sidebar_chats', input);
}

export function hostFoldChanges(input) {
  return project(12, 'fold_changes', input);
}

export function hostFoldSources(input) {
  return project(12, 'fold_sources', input);
}

export function hostBackgroundFold(input) {
  return project(12, 'background_fold', input);
}

export function hostSessionSearch(input) {
  return project(12, 'session_search', input);
}

export function hostChatSearch(input) {
  return project(12, 'chat_search', input);
}

export function hostInbox(input) {
  return project(12, 'inbox', input);
}

export function hostDeepLinks(input) {
  return project(12, 'deep_links', input);
}

export function hostSideFold(input) {
  return project(12, 'side_fold', input);
}

export function hostCardActions(input) {
  return project(12, 'card_actions', input);
}

// Transport the original NAPI string, so the Rust decoder sees malformed and duplicate fields.
export function hostLinkRouting(input) {
  return project(12, 'link_routing_raw', JSON.stringify(input));
}

export function hostPermissionTitle(input) {
  return project(12, 'permission_title_raw', JSON.stringify(input));
}

export function hostInjected(input) {
  return project(12, 'injected_raw', JSON.stringify(input));
}

export function hostStarPrompt(input) {
  return project(12, 'star_prompt_raw', JSON.stringify(input));
}

export function hostModelNames(input) {
  return project(12, 'model_names', input);
}

export function hostFileKinds(input) {
  return project(12, 'file_kinds', input);
}

export function hostCountsViews(input) {
  return project(12, 'counts_views', input);
}

export function hostTokenCount(input) {
  return project(12, 'token_count', input);
}

export function hostToolNames(input) {
  return project(12, 'tool_names', input);
}

export function hostReplyLanguage(input) {
  return project(12, 'reply_language', input);
}

export function hostForward(input) {
  return project(12, 'forward', input);
}

export function hostTimeRule(input) {
  return project(12, 'time_rule', input);
}

export function hostInputClip(input) {
  return project(12, 'input_clip', input);
}

export function hostRewindEdit(input) {
  return project(12, 'rewind_edit', input);
}

export function hostGraphLayout(input) {
  return project(12, 'graph_layout', input);
}

export function hostMinutesWait(input) {
  return project(12, 'minutes_wait', input);
}

export function hostPromptCache(input) {
  return project(12, 'prompt_cache', input);
}

export function hostSessionInfo(input) {
  return project(12, 'session_info', input);
}

export function hostProviderImportLink(input) {
  return project(12, 'provider_import_link', input);
}

export function hostInboxSources(input) {
  return project(12, 'inbox_sources', input);
}

export function hostBotSessions(input) {
  return project(12, 'bot_sessions', input);
}

export function hostPassedUpCards(input) {
  return project(12, 'passed_up_cards', input);
}

export function hostChatExport(input) {
  return project(12, 'chat_export', input);
}

export function hostDueGroups(input) {
  return project(12, 'due_groups', input);
}

export function hostAttentionDecay(input) {
  return project(12, 'attention_decay', input);
}

export function hostScreenInput(input) {
  return project(12, 'screen_input', input);
}

export function hostTodoWrites(input) {
  return project(12, 'todo_writes', input);
}

export function hostComments(input) {
  return project(12, 'comments', input);
}

export function hostMapTiles(input) {
  return project(12, 'map_tiles', input);
}

export function hostMeetingEcho(input) {
  return project(12, 'meeting_echo', input);
}

export function hostMeetingTranscriptionProblems(input) {
  return project(12, 'meeting_transcription_problems', input);
}

export function hostCapabilityMatrix(input) {
  return project(12, 'capability_matrix', input);
}

export function hostSpeakersAlign(input) {
  return project(12, 'speakers_align', input);
}

export function hostAgentHighlights(input) {
  return project(12, 'agent_highlights', input);
}

export function hostTodoPush(input) {
  return project(12, 'todo_push', input);
}

export function hostPeopleLookupBounds(input) {
  return project(12, 'people_lookup_bounds', input);
}

export function hostMainChatBackground(input) {
  return project(12, 'main_chat_background', input);
}

export function hostOnboardPresets(input) {
  return project(12, 'onboard_presets', input);
}

export function hostPortHalfclose(input) {
  return project(12, 'port_halfclose', input);
}

export function hostHandoffTodoSync(input) {
  return project(12, 'handoff_todo_sync', input);
}

export function hostPlanSnapshot(input) {
  return project(12, 'plan_snapshot', input);
}

export function hostLookColors(rgba) {
  if (!(rgba instanceof Uint8Array)) throw new TypeError('expected straight RGBA8');
  return send(15, rgba);
}

export function hostNavigation(input) {
  return project(12, 'navigation', input);
}

export function hostApprovalPolicy(input) {
  return project(12, 'approval_policy', input);
}

export function hostScreenLink(input) {
  return project(12, 'screen_link', input);
}

export function hostScreenVideo(input) {
  return project(12, 'screen_video', input);
}

export function hostScreenTierLadder(input) {
  return project(12, 'screen_tier_ladder_raw', JSON.stringify(input));
}

export function hostScreenTierSignals(input) {
  return project(12, 'screen_tier_signals_raw', JSON.stringify(input));
}

export function hostScreenTierPolicy(input) {
  return project(12, 'screen_tier_policy_raw', JSON.stringify(input));
}

export function hostUsageWindows(input) {
  return project(12, 'usage_windows', input);
}

export function hostAgentNames(input) {
  return project(12, 'agent_names', input);
}

export function hostTodoCounts(input) {
  return project(12, 'todo_counts', input);
}

export function hostPrefScope(input) {
  return project(12, 'pref_scope', input);
}

export function hostFileTypesExt(input) {
  return project(12, 'file_types_ext', input);
}

export function hostPreviewHandoff(input) {
  return project(12, 'preview_handoff', input);
}

export function hostPlanContinuation(input) {
  return project(12, 'plan_continuation', input);
}

export function hostPersonaCards(input) {
  return project(12, 'persona_cards', input);
}

export function hostTaskRepositories(input) {
  return project(12, 'task_repositories', input);
}

export function hostQuestionReview(input) {
  return project(12, 'question_review', input);
}

export function hostRuntimePolicyRotation(input) {
  return project(12, 'runtime_policy_rotation', input);
}

export function hostFileTypes(head) {
  if (!(head instanceof Uint8Array)) throw new TypeError('expected a byte probe');
  return send(16, head);
}

function project(command, kind, input) {
  // Validate a single JSON document without discarding duplicate keys in the raw host replay.
  JSON.parse(input);
  return send(command, Buffer.from(`{"kind":${JSON.stringify(kind)},"input":${input}}`));
}

function send(command, payload) {
  if (!coreHelper) throw new Error('PERSONA_CORE_HOST_REPLAY is required for the host projection');
  const frame = Buffer.alloc(5);
  frame.writeUInt32LE(payload.length + 1, 0);
  frame[4] = command;
  const result = spawnSync(coreHelper, [], {input: Buffer.concat([frame, payload]), encoding: 'buffer', timeout: 10000,
    maxBuffer: 32 * 1024 * 1024});
  if (result.error || result.status !== 0) throw new Error('core helper failed');
  const size = result.stdout.readUInt32LE(0);
  const body = result.stdout.subarray(5, 4 + size).toString('utf8');
  if (size < 1 || result.stdout[4] !== 1) throw new Error('core rejected the input: ' + body);
  return body;
}

export function hostAgentBots(input) {
  return project(12, 'agent_bots', input);
}

export function hostAttention(input) {
  return project(12, 'attention', input);
}
