/** Pure headless XiaoYi business logic shared by Intents Kit, On-Device A2A, and AgentUI cards. No platform imports. */

export interface XiaoYiMachine {
  id: string;
  name: string;
  online: boolean;
  trusted: boolean;
  manager: string;
}

export interface XiaoYiSession {
  id: string;
  machineId: string;
  title: string;
  status: string;
  state: string;
  updatedAt: string;
  assistant: boolean;
  quiet: boolean;
  muted: boolean;
  spaceName: string;
  unreadCount: number;
  canSend: boolean;
}

export interface XiaoYiInteraction {
  id: string;
  machineId: string;
  sessionId: string;
  kind: string;
  status: string;
  summary: string;
  toolName: string;
  createdAt: string;
  delegating: boolean;
  muted: boolean;
  quiet: boolean;
  planThen: string;
  hasRequiredFields: boolean;
  hasSenderOptions?: boolean;
  hasEditableText?: boolean;
  hasVoiceLintHardBlocks?: boolean;
}

export interface XiaoYiMuteRules {
  spaces: string[];
  sessions: string[];
  allowed: string[];
}

export interface XiaoYiMachineSelection {
  ok: boolean;
  machine?: XiaoYiMachine;
  errorCode: string;
  target: string;
}

export interface XiaoYiSessionSelection {
  ok: boolean;
  session?: XiaoYiSession;
  errorCode: string;
  target: string;
}

export interface XiaoYiApprovalPayload {
  kind: 'resolve' | 'needs_screen';
  reason: string;
  body?: Record<string, Object>;
}

export interface XiaoYiStatusSummary {
  workingCount: number;
  pendingCount: number;
  unreadPersonalCount: number;
  topPending?: XiaoYiInteraction;
  headline: string;
  detail: string;
  spokenText: string;
  profileId?: string;
  managerId?: string;
}

export interface XiaoYiPushItem {
  key: string;
  title: string;
  body: string;
  app: string;
  link?: string;
  time: string;
  createdAtMs: number;
}

export interface XiaoYiTranscriptEntry {
  seq: number;
  kind: string;
  role: string;
  text: string;
}

export interface XiaoYiAssistantAnswer {
  text: string;
  maxSeq: number;
  hasReply: boolean;
  segments: string[];
}

export interface XiaoYiErrorDescriptor {
  key: string;
  host: string;
  target: string;
}

export interface XiaoYiWatchRule {
  id: string;
  title: string;
  status: string;
  triggerCount: number;
  sourceLabel: string;
}

export interface XiaoYiWatchSelection {
  ok: boolean;
  watch?: XiaoYiWatchRule;
  targetAction?: 'pause' | 'resume';
  errorCode: string;
  target: string;
}

export interface XiaoYiWatchesSummary {
  totalCount: number;
  activeCount: number;
  pausedCount: number;
  matchTotal: number;
  headline: string;
  spokenText: string;
}

export interface XiaoYiMeetingOccurrence {
  id: string;
  bookingId: string;
  title: string;
  provider: string;
  startMs: number;
  endMs: number;
  status: string;
  autoJoinEnabled: boolean;
  canJoin: boolean;
  canSkip: boolean;
  isPrivate: boolean;
}

export interface XiaoYiMeetingSummary {
  totalCount: number;
  upcomingCount: number;
  liveCount: number;
  nextMeeting?: XiaoYiMeetingOccurrence;
  headline: string;
  detail: string;
  spokenText: string;
  redacted: boolean;
  recordingAllowed: boolean;
  deepLinkUri: string;
}

export interface XiaoYiMeetingTargetSelection {
  ok: boolean;
  meeting?: XiaoYiMeetingOccurrence;
  action: 'join' | 'skip' | '';
  errorCode:
    | 'xiaoyi_meeting_not_found'
    | 'xiaoyi_meeting_ambiguous'
    | 'xiaoyi_meeting_not_skippable'
    | 'xiaoyi_meeting_not_joinable'
    | 'xiaoyi_invalid_meeting_action'
    | '';
  target: string;
}

export interface XiaoYiSwarmItem {
  machine: string;
  session: string;
  swarmId: string;
  title: string;
  active: boolean;
  workingCount: number;
  waitingCount: number;
  totalCount: number;
  doneThreads: number;
  totalThreads: number;
}

export interface XiaoYiSwarmSummary {
  activeCount: number;
  workingCount: number;
  waitingCount: number;
  totalWorkers: number;
  doneThreads: number;
  totalThreads: number;
  progressPercent: number;
  primaryTitle: string;
  primaryMachine: string;
  primarySession: string;
  redacted: boolean;
  headline: string;
  detail: string;
  spokenText: string;
  deepLinkUri: string;
}

export interface XiaoYiVoiceCapturePlan {
  ok: boolean;
  errorCode: 'xiaoyi_empty_capture' | 'xiaoyi_unlock_required' | '';
  target: 'todo' | 'draft';
  title: string;
  notes: string;
  draftText: string;
  deepLinkUri: string;
  autoSend: boolean;
  redacted: boolean;
}

export const XIAOYI_OUTBOX_MAX_ITEMS: number = 200;
export const XIAOYI_OUTBOX_TTL_MS: number = 7 * 24 * 3600 * 1000;
export const XIAOYI_OUTBOX_BATCH_SIZE: number = 20;
export const XIAOYI_PUSH_BODY_MAX: number = 8000;

import {
  HUB_MODULES_MARKER,
  HUB_MODULE_PREFIX,
  RECORDING_MODULE_FEATURE,
  extractPublishedModules,
  isHubModuleAllowed
} from './HubModules.ts';
import { sha256Hex } from './DraftSha256.ts';

export { HUB_MODULES_MARKER, HUB_MODULE_PREFIX, RECORDING_MODULE_FEATURE, extractPublishedModules };

/** Serialize remembered Hub module flags for LocalStore persistence (`xiaoyi:<scope>:hub-modules`). */
export function serializeStoredHubModules(published: readonly string[] | null): string {
  const payload: Record<string, Object> = {};
  payload['published'] = published === null ? '' : published.slice();
  payload['hasMarker'] = published !== null;
  return JSON.stringify(payload);
}

/** Decode remembered Hub module flags from LocalStore. Returns `null` when never heard or older hub. */
export function parseStoredHubModules(raw: string): string[] | null {
  if (!raw || !raw.trim()) return null;
  try {
    const parsed = JSON.parse(raw) as Record<string, Object>;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
    if (parsed['hasMarker'] !== true) return null;
    const list = parsed['published'];
    if (!Array.isArray(list)) return [];
    const out: string[] = [];
    for (let i = 0; i < list.length; i++) {
      const item = list[i];
      if (typeof item === 'string' && item.startsWith(HUB_MODULE_PREFIX)) out.push(item);
    }
    return out;
  } catch (_) {
    return null;
  }
}

/**
 * Fail-closed recording module check matching upstream iOS `RecordingModule.allowance` (#15978 / #15985):
 * off ONLY when the Hub announces `modules` and lacks `module.recording` (live `features` takes precedence over
 * remembered `storedPublished`; an older Hub without `modules` or a Hub never heard from remains on).
 */
export function isRecordingModuleAllowed(
  features?: readonly string[],
  storedPublished?: readonly string[] | null
): boolean {
  return isHubModuleAllowed(RECORDING_MODULE_FEATURE, features ?? [], storedPublished);
}

/** Plain-language recording refusal matching iOS `MeetingRecorder.startRefusal` (#15985) across en/zh-Hans/ja. */
export function recordingModuleRefusalText(locale: string = 'en'): string {
  const lang = normalizeLocale(locale);
  if (lang === 'zh-Hans') return '这台 hub 关闭了会议录音。';
  if (lang === 'ja') return 'このhubでは会議の録音がオフです。';
  return 'Meeting recording is off on this hub.';
}

function parseTimestampMs(raw: string): number {
  if (!raw) return Number.POSITIVE_INFINITY;
  const ms = Date.parse(raw);
  if (!Number.isFinite(ms)) return Number.POSITIVE_INFINITY;
  const frac = /:\d{2}\.\d{3}(\d+)/.exec(raw);
  return frac ? ms + Number('0.' + frac[1]) : ms;
}

function isInteractionClosed(status: string): boolean {
  const s = (status || '').toLowerCase();
  return s !== '' && s !== 'open' && s !== 'pending';
}

function isSessionMutedByRules(session: XiaoYiSession | undefined, machineId: string, sessionId: string, mutes: XiaoYiMuteRules): boolean {
  const sessionKey = machineId && sessionId ? machineId + '/' + sessionId : '';
  if (sessionKey && mutes.allowed.includes(sessionKey)) return false;
  if (sessionKey && mutes.sessions.includes(sessionKey)) return true;
  if (session && session.spaceName && machineId) {
    const spaceKey = machineId + '/' + session.spaceName;
    if (mutes.spaces.includes(spaceKey)) return true;
  }
  return session ? session.muted : false;
}

/**
 * Filter and order pending approvals oldest-first, matching the badge and iOS IntentPicker rule
 * so CheckPersonaStatus and ApproveFirstPending ALWAYS agree on the exact same top item.
 */
export function selectPendingApprovals(
  interactions: readonly XiaoYiInteraction[],
  sessions: readonly XiaoYiSession[],
  mutes: XiaoYiMuteRules = { spaces: [], sessions: [], allowed: [] }
): XiaoYiInteraction[] {
  const sessionMap = new Map<string, XiaoYiSession>();
  for (let i = 0; i < sessions.length; i++) {
    const s = sessions[i];
    sessionMap.set(s.machineId + '/' + s.id, s);
  }

  const eligible: XiaoYiInteraction[] = [];
  for (let i = 0; i < interactions.length; i++) {
    const item = interactions[i];
    if (!item.id || isInteractionClosed(item.status)) continue;
    // Delegated non-question approvals belong to the task supervisor unless escalated.
    if (item.delegating && item.kind !== 'question') continue;
    if (item.quiet || item.muted) continue;

    const session = item.machineId && item.sessionId ? sessionMap.get(item.machineId + '/' + item.sessionId) : undefined;
    if (session && session.quiet) continue;
    if (isSessionMutedByRules(session, item.machineId, item.sessionId, mutes)) continue;
    eligible.push(item);
  }

  return eligible.sort((a: XiaoYiInteraction, b: XiaoYiInteraction): number => {
    const ta = parseTimestampMs(a.createdAt);
    const tb = parseTimestampMs(b.createdAt);
    if (ta !== tb) return ta < tb ? -1 : 1;
    if (a.id === b.id) return 0;
    return a.id < b.id ? -1 : 1;
  });
}

/**
 * Build the safe Hub resolution payload for a background/card approval.
 * Plans ONLY approve with `acceptEdits` (NEVER `bypassPermissions`); questions/screens defer to the app.
 */
export function buildApprovalPayload(decision: XiaoYiInteraction): XiaoYiApprovalPayload {
  if (decision.kind === 'permission') {
    if (decision.hasRequiredFields || decision.toolName === 'secret_run' || decision.toolName === 'secret_handoff') {
      return { kind: 'needs_screen', reason: 'secret_fields' };
    }
    if (decision.hasSenderOptions || decision.hasEditableText || decision.hasVoiceLintHardBlocks) {
      return { kind: 'needs_screen', reason: 'outbound_review_required' };
    }
    const body: Record<string, Object> = {};
    body['allow'] = true;
    return { kind: 'resolve', reason: 'permission_allow', body: body };
  }
  if (decision.kind === 'plan') {
    if (decision.planThen === 'bypassPermissions') {
      return { kind: 'needs_screen', reason: 'bypass_requires_app' };
    }
    const body: Record<string, Object> = {};
    body['approve'] = true;
    body['mode'] = decision.planThen && ['default', 'acceptEdits', 'auto'].includes(decision.planThen)
      ? decision.planThen
      : 'acceptEdits';
    return { kind: 'resolve', reason: 'plan_accept_edits', body: body };
  }
  return { kind: 'needs_screen', reason: decision.kind || 'unsupported' };
}

/**
 * Machine selection rule matching iOS IntentPicker:
 * explicit request (fuzzy match; fail if offline or missing, never silently switch) -> remembered -> first online trusted.
 */
export function selectMachine(
  machines: readonly XiaoYiMachine[],
  requestedName: string = '',
  rememberedMachineId: string = ''
): XiaoYiMachineSelection {
  const trusted = machines.filter((m: XiaoYiMachine): boolean => m.trusted && !!m.id);
  const query = requestedName.trim();
  if (query) {
    const lowered = query.toLowerCase();
    let matched = trusted.find((m: XiaoYiMachine): boolean => m.id === query);
    if (!matched) matched = trusted.find((m: XiaoYiMachine): boolean => m.name.toLowerCase() === lowered);
    if (!matched) {
      matched = trusted.find((m: XiaoYiMachine): boolean =>
        m.name.toLowerCase().includes(lowered) || m.id.toLowerCase().includes(lowered)
      );
    }
    if (!matched) {
      return { ok: false, errorCode: 'xiaoyi_machine_not_found', target: query };
    }
    if (!matched.online) {
      return { ok: false, errorCode: 'xiaoyi_machine_offline', target: matched.name || matched.id };
    }
    return { ok: true, machine: matched, errorCode: '', target: matched.name || matched.id };
  }

  const online = trusted.filter((m: XiaoYiMachine): boolean => m.online);
  if (rememberedMachineId) {
    const remembered = online.find((m: XiaoYiMachine): boolean => m.id === rememberedMachineId);
    if (remembered) {
      return { ok: true, machine: remembered, errorCode: '', target: remembered.name || remembered.id };
    }
  }
  if (online.length > 0) {
    const first = online[0];
    return { ok: true, machine: first, errorCode: '', target: first.name || first.id };
  }
  return { ok: false, errorCode: 'xiaoyi_no_online_machine', target: '' };
}

/** Select an active non-offline sendable agent session on the chosen machine. */
export function selectLiveSession(
  sessions: readonly XiaoYiSession[],
  machineId: string,
  requestedName: string = ''
): XiaoYiSessionSelection {
  const live = sessions.filter((s: XiaoYiSession): boolean =>
    s.machineId === machineId &&
    !s.assistant &&
    s.canSend !== false &&
    s.status.toLowerCase() !== 'offline' &&
    s.state.toLowerCase() !== 'offline'
  );
  const ordered = live.slice().sort((a: XiaoYiSession, b: XiaoYiSession): number => {
    const ta = Date.parse(a.updatedAt);
    const tb = Date.parse(b.updatedAt);
    const va = Number.isFinite(ta) ? ta : 0;
    const vb = Number.isFinite(tb) ? tb : 0;
    if (va !== vb) return vb - va;
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
  });

  const query = requestedName.trim();
  if (query) {
    const lowered = query.toLowerCase();
    let matched = ordered.find((s: XiaoYiSession): boolean => s.id === query);
    if (!matched) matched = ordered.find((s: XiaoYiSession): boolean => s.title.toLowerCase() === lowered);
    if (!matched) {
      matched = ordered.find((s: XiaoYiSession): boolean =>
        s.title.toLowerCase().includes(lowered) || s.id.toLowerCase().includes(lowered)
      );
    }
    if (!matched) {
      return { ok: false, errorCode: 'xiaoyi_no_live_session', target: query };
    }
    return { ok: true, session: matched, errorCode: '', target: matched.title || matched.id };
  }

  if (ordered.length > 0) {
    const latest = ordered[0];
    return { ok: true, session: latest, errorCode: '', target: latest.title || latest.id };
  }
  return { ok: false, errorCode: 'xiaoyi_no_live_session', target: machineId };
}

function normalizeLocale(locale: string): 'zh-Hans' | 'ja' | 'en' {
  const lowered = (locale || '').toLowerCase();
  if (lowered.startsWith('zh')) return 'zh-Hans';
  if (lowered.startsWith('ja')) return 'ja';
  return 'en';
}

function truncateClip(text: string, maxChars: number): string {
  const clean = text.replace(/\s+/g, ' ').trim();
  const chars = Array.from(clean);
  return chars.length <= maxChars ? clean : chars.slice(0, maxChars - 1).join('') + '…';
}

/** Build a crisp spoken and display summary for XiaoYi voice & cards. */
export function formatStatusSummary(
  sessions: readonly XiaoYiSession[],
  pendingApprovals: readonly XiaoYiInteraction[],
  unreadPersonalAgents: number = 0,
  locale: string = 'en'
): XiaoYiStatusSummary {
  const lang = normalizeLocale(locale);
  const workingCount = sessions.filter((s: XiaoYiSession): boolean =>
    !s.assistant && (s.state === 'working' || s.status === 'working' || s.status === 'running')
  ).length;
  const pendingCount = pendingApprovals.length;
  const top = pendingCount > 0 ? pendingApprovals[0] : undefined;
  const topLabel = top ? truncateClip(top.summary || top.toolName || top.kind, 120) : '';

  let headline: string;
  let detail: string = '';

  if (lang === 'zh-Hans') {
    if (workingCount === 0 && pendingCount === 0 && unreadPersonalAgents === 0) {
      headline = '目前一切空闲，没有待处理事项。';
    } else {
      const parts: string[] = [];
      if (workingCount > 0) parts.push(`${workingCount} 个任务进行中`);
      if (pendingCount > 0) parts.push(`${pendingCount} 项需要你确认`);
      if (unreadPersonalAgents > 0) parts.push(`${unreadPersonalAgents} 条未读消息`);
      headline = parts.join('，') + '。';
    }
    if (topLabel) detail = `首项待确认：${topLabel}`;
  } else if (lang === 'ja') {
    if (workingCount === 0 && pendingCount === 0 && unreadPersonalAgents === 0) {
      headline = '現在実行中のタスクや確認待ちはありません。';
    } else {
      const parts: string[] = [];
      if (workingCount > 0) parts.push(`${workingCount} 件実行中`);
      if (pendingCount > 0) parts.push(`${pendingCount} 件の確認待ち`);
      if (unreadPersonalAgents > 0) parts.push(`${unreadPersonalAgents} 件の未読`);
      headline = parts.join('、') + '。';
    }
    if (topLabel) detail = `最初の確認待ち: ${topLabel}`;
  } else {
    if (workingCount === 0 && pendingCount === 0 && unreadPersonalAgents === 0) {
      headline = 'All clear. Nothing is running or needs your attention right now.';
    } else {
      const parts: string[] = [];
      if (workingCount > 0) parts.push(`${workingCount} working`);
      if (pendingCount > 0) parts.push(`${pendingCount} need you`);
      if (unreadPersonalAgents > 0) parts.push(`${unreadPersonalAgents} unread`);
      headline = parts.join(', ') + '.';
    }
    if (topLabel) detail = `First pending: ${topLabel}`;
  }

  const spokenText = detail ? headline + ' ' + detail : headline;
  return {
    workingCount: workingCount,
    pendingCount: pendingCount,
    unreadPersonalCount: unreadPersonalAgents,
    topPending: top,
    headline: headline,
    detail: detail,
    spokenText: spokenText
  };
}

function sha256HexPrefix16(input: string): string {
  return sha256Hex(input).slice(0, 32);
}

/** Deterministic 1-minute bucket dedup key matching iOS ShortcutItem.key. */
export function buildPushDedupKey(app: string, title: string, body: string, timestampMs: number): string {
  const minute = Math.floor(timestampMs / 60000);
  return sha256HexPrefix16([app, title, body, String(minute)].join('\u0000'));
}

export function buildPushItem(
  title: string,
  body: string,
  app: string = '',
  link: string = '',
  timestampMs: number = Date.now()
): XiaoYiPushItem | undefined {
  const cleanBodyChars = Array.from((body || '').trim());
  const cleanBody = cleanBodyChars.length > XIAOYI_PUSH_BODY_MAX
    ? cleanBodyChars.slice(0, XIAOYI_PUSH_BODY_MAX).join('')
    : cleanBodyChars.join('');
  let cleanTitle = (title || '').trim();
  if (!cleanTitle && cleanBody) {
    cleanTitle = cleanBody.split('\n')[0].trim().slice(0, 120);
  }
  if (!cleanTitle && !cleanBody) return undefined;
  const cleanApp = (app || '').trim();
  const cleanLink = (link || '').trim();
  const safeLink = /^https?:\/\/[^\s]+$/i.test(cleanLink) ? cleanLink : undefined;
  const key = buildPushDedupKey(cleanApp, cleanTitle, cleanBody, timestampMs);
  return {
    key: key,
    title: cleanTitle,
    body: cleanBody,
    app: cleanApp,
    link: safeLink,
    time: new Date(timestampMs).toISOString(),
    createdAtMs: timestampMs
  };
}

/** Drop expired items (> 7 days) and enforce the 200-item FIFO cap. */
export function pruneOutboxItems(items: readonly XiaoYiPushItem[], nowMs: number = Date.now()): XiaoYiPushItem[] {
  const fresh = items.filter((item: XiaoYiPushItem): boolean =>
    !!item.key && (nowMs - item.createdAtMs) < XIAOYI_OUTBOX_TTL_MS && item.createdAtMs <= nowMs + 86400000
  );
  if (fresh.length <= XIAOYI_OUTBOX_MAX_ITEMS) return fresh;
  return fresh.slice(fresh.length - XIAOYI_OUTBOX_MAX_ITEMS);
}

/** Enqueue an item while deduplicating by `key`, pruning expired entries, and capping at 200. */
export function enqueueOutboxItem(
  existing: readonly XiaoYiPushItem[],
  item: XiaoYiPushItem,
  nowMs: number = Date.now()
): XiaoYiPushItem[] {
  const kept = pruneOutboxItems(existing, nowMs).filter((entry: XiaoYiPushItem): boolean => entry.key !== item.key);
  kept.push(item);
  if (kept.length <= XIAOYI_OUTBOX_MAX_ITEMS) return kept;
  return kept.slice(kept.length - XIAOYI_OUTBOX_MAX_ITEMS);
}

export function takeOutboxBatch(items: readonly XiaoYiPushItem[], limit: number = XIAOYI_OUTBOX_BATCH_SIZE): XiaoYiPushItem[] {
  const cap = Math.max(1, Math.min(limit, XIAOYI_OUTBOX_MAX_ITEMS));
  return items.slice(0, cap);
}

/**
 * Extract clean assistant answer text from `/api/v1/sessions/{m}/{s}/items` after `afterSeq`.
 * Skips thinking/tool/fold/user items and preserves ordered assistant text segments for streaming or final display.
 */
export function extractLatestAssistantAnswer(
  items: readonly XiaoYiTranscriptEntry[],
  afterSeq: number
): XiaoYiAssistantAnswer {
  let maxSeq = afterSeq;
  const segments: string[] = [];
  for (let i = 0; i < items.length; i++) {
    const entry = items[i];
    if (entry.seq > maxSeq) maxSeq = entry.seq;
    if (entry.seq <= afterSeq) continue;
    if (entry.kind === 'text' && entry.role === 'assistant') {
      const text = (entry.text || '').trim();
      if (text) segments.push(text);
    }
  }
  return {
    text: segments.join('\n\n'),
    maxSeq: maxSeq,
    hasReply: segments.length > 0,
    segments: segments
  };
}

/** Map internal failure codes or HTTP status categories into actionable localized string keys. */
export function formatXiaoYiError(code: string, host: string = '', target: string = ''): XiaoYiErrorDescriptor {
  const normalized = (code || '').trim();
  const known: readonly string[] = [
    'xiaoyi_not_paired',
    'xiaoyi_auth_expired',
    'xiaoyi_already_handled',
    'xiaoyi_ssh_open_app',
    'xiaoyi_unlock_required',
    'xiaoyi_offline',
    'xiaoyi_machine_offline',
    'xiaoyi_machine_not_found',
    'xiaoyi_no_online_machine',
    'xiaoyi_no_live_session',
    'xiaoyi_hub_update_required',
    'xiaoyi_need_app_for_new_session',
    'xiaoyi_nothing_pending',
    'xiaoyi_needs_screen',
    'xiaoyi_nothing_to_send',
    'xiaoyi_water_not_enabled',
    'xiaoyi_recording_module_off',
    'xiaoyi_timeout',
    'xiaoyi_rate_limited',
    'xy2_watch_not_found',
    'xy2_watch_not_toggleable',
    'xy2_watch_invalid_action',
    'xiaoyi_meeting_not_found',
    'xiaoyi_meeting_ambiguous',
    'xiaoyi_meeting_not_skippable',
    'xiaoyi_meeting_not_joinable',
    'xiaoyi_invalid_meeting_action',
    'xiaoyi_empty_capture'
  ];
  for (let i = 0; i < known.length; i++) {
    if (known[i] === normalized) {
      return { key: normalized, host: host, target: target };
    }
  }
  if (normalized === 'offline' || normalized === 'network_error') {
    return { key: 'xiaoyi_offline', host: host, target: target };
  }
  if (normalized === 'timeout') {
    return { key: 'xiaoyi_timeout', host: host, target: target };
  }
  return { key: 'xiaoyi_failed', host: host, target: target };
}

/** Select an explicit non-destructive watch rule by ID or title with fail-closed validation. */
export function selectWatchRule(
  watches: readonly XiaoYiWatchRule[],
  query: string,
  requestedAction: string = 'toggle'
): XiaoYiWatchSelection {
  const cleanQuery = (query || '').trim();
  const cleanAction = (requestedAction || 'toggle').trim().toLowerCase();
  if (cleanAction !== 'pause' && cleanAction !== 'resume' && cleanAction !== 'toggle') {
    return { ok: false, errorCode: 'xy2_watch_invalid_action', target: cleanQuery };
  }
  if (!cleanQuery) {
    return { ok: false, errorCode: 'xy2_watch_not_found', target: '' };
  }
  const lowered = cleanQuery.toLowerCase();
  let matched = watches.find((w: XiaoYiWatchRule): boolean => w.id === cleanQuery);
  if (!matched) matched = watches.find((w: XiaoYiWatchRule): boolean => w.title.toLowerCase() === lowered);
  if (!matched) {
    const partial = watches.filter((w: XiaoYiWatchRule): boolean =>
      w.title.toLowerCase().includes(lowered) || w.id.toLowerCase().includes(lowered)
    );
    if (partial.length === 1) matched = partial[0];
  }
  if (!matched) {
    return { ok: false, errorCode: 'xy2_watch_not_found', target: cleanQuery };
  }
  const st = (matched.status || 'active').trim().toLowerCase();
  if (st === 'completed') {
    return { ok: false, errorCode: 'xy2_watch_not_toggleable', target: matched.title || matched.id };
  }
  const targetAction: 'pause' | 'resume' = cleanAction === 'pause'
    ? 'pause'
    : cleanAction === 'resume'
      ? 'resume'
      : st === 'paused'
        ? 'resume'
        : 'pause';
  return {
    ok: true,
    watch: matched,
    targetAction: targetAction,
    errorCode: '',
    target: matched.title || matched.id
  };
}

/** Build a localized, privacy-safe summary of autonomous "Watching for you" rules. */
export function formatWatchesSummary(
  watches: readonly XiaoYiWatchRule[],
  locale: string = 'en'
): XiaoYiWatchesSummary {
  const lang = normalizeLocale(locale);
  let activeCount = 0;
  let pausedCount = 0;
  let matchTotal = 0;
  for (let i = 0; i < watches.length; i++) {
    const w = watches[i];
    const st = (w.status || 'active').toLowerCase();
    if (st === 'paused') pausedCount++;
    else if (st !== 'completed') activeCount++;
    if (w.triggerCount > 0) matchTotal += w.triggerCount;
  }
  const names = watches
    .filter((w: XiaoYiWatchRule): boolean => (w.status || 'active').toLowerCase() !== 'completed')
    .slice(0, 3)
    .map((w: XiaoYiWatchRule): string => truncateClip(w.title || w.id, 48))
    .filter((name: string): boolean => name.length > 0);

  let headline: string;
  if (lang === 'zh-Hans') {
    if (watches.length === 0) {
      headline = '当前没有设置监控规则。';
    } else {
      headline = `${activeCount} 条监控进行中，${pausedCount} 条已暂停。`;
    }
  } else if (lang === 'ja') {
    if (watches.length === 0) {
      headline = '現在設定されているウォッチはありません。';
    } else {
      headline = `監視中 ${activeCount} 件、一時停止 ${pausedCount} 件。`;
    }
  } else {
    if (watches.length === 0) {
      headline = 'No watch rules configured right now.';
    } else {
      headline = `${activeCount} watching, ${pausedCount} paused.`;
    }
  }
  const spokenText = names.length > 0 ? headline + ' ' + names.join(', ') + '.' : headline;
  return {
    totalCount: watches.length,
    activeCount: activeCount,
    pausedCount: pausedCount,
    matchTotal: matchTotal,
    headline: headline,
    spokenText: spokenText
  };
}

const XIAOYI_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bBearer\s+[A-Za-z0-9._\-]{8,}/i,
  /\bsk-[A-Za-z0-9_\-]{8,}/i,
  /\b(?:ghp|gho|github_pat)_[A-Za-z0-9_]{8,}/i,
  /["']?(?:token|password|pwd|passcode|secret|apikey|api_key|access_token|refresh_token|client_secret|cookie)["']?\s*[:=]\s*\S+/i,
  /https?:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /-----BEGIN [A-Z ]*PRIVATE KEY-----/i
];

const XIAOYI_MEETING_UNKNOWN_DURATION_MS: number = 60 * 60 * 1000;
const XIAOYI_CAPTURE_TITLE_MAX: number = 240;
const XIAOYI_CAPTURE_BODY_MAX: number = 2000;

/** Unified credential detector aligned with Wave 72 LiveView and Wave 73 Form Widgets. */
export function hasSensitiveXiaoYiText(raw: string): boolean {
  if (!raw) return false;
  for (let i = 0; i < XIAOYI_SENSITIVE_PATTERNS.length; i++) {
    if (XIAOYI_SENSITIVE_PATTERNS[i].test(raw)) return true;
  }
  return false;
}

function sanitizeXiaoYiId(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed || trimmed.length > 256 || /[\u0000-\u001f\u007f]/.test(trimmed)) return '';
  if (hasSensitiveXiaoYiText(trimmed)) return '';
  return trimmed;
}

function sanitizeXiaoYiLabel(raw: string, maxChars: number): string {
  const cleaned = (raw || '').replace(/[\u0000-\u001f\u007f]/g, ' ').replace(/\s+/g, ' ').trim();
  if (!cleaned) return '';
  return truncateClip(cleaned, maxChars);
}

function sanitizeXiaoYiMultiline(raw: string, maxChars: number): string {
  const cleaned = (raw || '').replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '').trim();
  if (!cleaned) return '';
  return truncateClip(cleaned, maxChars);
}

function extractSafeXiaoYiProvider(raw: string): string {
  const lower = (raw || '').toLowerCase();
  if (!lower) return '';
  if (lower.includes('zoom.us') || /\bzoom\b/.test(lower)) return 'Zoom';
  if (lower.includes('teams.microsoft.com') || /\bteams\b/.test(lower)) return 'Teams';
  if (lower.includes('meet.google.com') || lower.includes('google meet')) return 'Google Meet';
  if (lower.includes('feishu.cn') || lower.includes('larksuite.com') || /\bfeishu\b/.test(lower)) return 'Feishu';
  if (lower.includes('webex.com') || /\bwebex\b/.test(lower)) return 'Webex';
  if (lower.includes('meeting.tencent.com') || lower.includes('tencent meeting')) return 'Tencent Meeting';
  if (lower.includes('dingtalk.com') || /\bdingtalk\b/.test(lower)) return 'DingTalk';
  return '';
}

function buildXiaoYiScopedDeepLink(
  dest: 'recording' | 'agents' | 'session' | 'todos' | 'share',
  profileId: string = '',
  managerId: string = '',
  machine: string = '',
  session: string = '',
  text: string = ''
): string {
  const params: string[] = ['dest=' + encodeURIComponent(dest)];
  const safeProfile = sanitizeXiaoYiId(profileId);
  const safeManager = sanitizeXiaoYiId(managerId);
  if (safeProfile) {
    params.push('profile=' + encodeURIComponent(safeProfile));
    if (safeManager) params.push('manager=' + encodeURIComponent(safeManager));
  }
  if (dest === 'session') {
    const safeMachine = sanitizeXiaoYiId(machine);
    const safeSession = sanitizeXiaoYiId(session);
    if (safeMachine && safeSession) {
      params.push('machine=' + encodeURIComponent(safeMachine));
      params.push('session=' + encodeURIComponent(safeSession));
    }
  }
  if (dest === 'share' && text) {
    params.push('text=' + encodeURIComponent(text));
  }
  return 'persona://open?' + params.join('&');
}

function formatMeetingMinutesLabel(deltaMs: number, locale: string): string {
  const lang = normalizeLocale(locale);
  const totalMin = Math.max(0, Math.floor(deltaMs / 60000));
  if (deltaMs <= 0) {
    if (lang === 'zh-Hans') return '进行中';
    if (lang === 'ja') return '開催中';
    return 'In progress';
  }
  if (totalMin < 1) {
    if (lang === 'zh-Hans') return '不到 1 分钟后';
    if (lang === 'ja') return 'まもなく';
    return 'in <1m';
  }
  if (totalMin < 60) {
    if (lang === 'zh-Hans') return `${totalMin} 分钟后`;
    if (lang === 'ja') return `${totalMin} 分後`;
    return `in ${totalMin}m`;
  }
  const h = Math.floor(totalMin / 60);
  const m = totalMin % 60;
  if (lang === 'zh-Hans') return m > 0 ? `${h} 小时 ${m} 分钟后` : `${h} 小时后`;
  if (lang === 'ja') return m > 0 ? `${h} 時間 ${m} 分後` : `${h} 時間後`;
  return m > 0 ? `in ${h}h ${m}m` : `in ${h}h`;
}

function effectiveMeetingEndMs(m: XiaoYiMeetingOccurrence): number {
  const startMs = Math.floor(m.startMs);
  if (Number.isFinite(m.endMs) && Math.floor(m.endMs) > startMs) {
    return Math.floor(m.endMs);
  }
  return startMs + XIAOYI_MEETING_UNKNOWN_DURATION_MS;
}

/**
 * Summarize upcoming and live meetings for XiaoYi Intents & A2A with fail-closed lock-screen
 * redaction, conflicting duplicate canonical-ID pre-scan, and recording-module refusal notice.
 */
export function summarizeXiaoYiNextMeetings(
  meetings: readonly XiaoYiMeetingOccurrence[],
  nowMs: number,
  locked: boolean,
  recordingAllowed: boolean,
  locale: string = 'en',
  profileId: string = '',
  managerId: string = ''
): XiaoYiMeetingSummary {
  const lang = normalizeLocale(locale);
  const effectiveNow = Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : Date.now();
  const deepLinkUri = buildXiaoYiScopedDeepLink('recording', profileId, managerId);

  // Pre-scan duplicate IDs before filtering invalid/past entries so a private copy always restricts.
  const restrictedIds = new Set<string>();
  for (let i = 0; i < meetings.length; i++) {
    const entry = meetings[i];
    const canonicalId = sanitizeXiaoYiId(entry.id);
    if (!canonicalId) continue;
    if (entry.isPrivate !== false) {
      restrictedIds.add(canonicalId);
    }
  }

  let liveCount = 0;
  let upcomingCount = 0;
  let livePick: XiaoYiMeetingOccurrence | undefined;
  let upcomingPick: XiaoYiMeetingOccurrence | undefined;

  for (let i = 0; i < meetings.length; i++) {
    const m = meetings[i];
    if (!Number.isFinite(m.startMs) || m.startMs < 1) continue;
    const startMs = Math.floor(m.startMs);
    const hasExplicitBadEnd = m.endMs !== 0 && (!Number.isFinite(m.endMs) || Math.floor(m.endMs) <= startMs);
    if (hasExplicitBadEnd) continue;
    const endMs = effectiveMeetingEndMs(m);
    if (endMs <= effectiveNow) continue;
    if (startMs <= effectiveNow) {
      liveCount++;
      if (!livePick || startMs > Math.floor(livePick.startMs)) livePick = m;
    } else {
      upcomingCount++;
      if (!upcomingPick || startMs < Math.floor(upcomingPick.startMs)) upcomingPick = m;
    }
  }

  const totalCount = liveCount + upcomingCount;
  const pick = livePick || upcomingPick;
  if (!pick) {
    let emptyHeadline = 'No upcoming meetings right now.';
    if (lang === 'zh-Hans') emptyHeadline = '近期没有已安排的会议。';
    else if (lang === 'ja') emptyHeadline = '予定されている次の会議はありません。';
    const detail = recordingAllowed ? '' : recordingModuleRefusalText(locale);
    return {
      totalCount: 0,
      upcomingCount: 0,
      liveCount: 0,
      headline: emptyHeadline,
      detail: detail,
      spokenText: detail ? emptyHeadline + ' ' + detail : emptyHeadline,
      redacted: false,
      recordingAllowed: recordingAllowed,
      deepLinkUri: deepLinkUri
    };
  }

  const canonicalId = sanitizeXiaoYiId(pick.id);
  const rawTitle = typeof pick.title === 'string' ? pick.title : '';
  const rawProvider = typeof pick.provider === 'string' ? pick.provider : '';
  const redacted =
    locked === true ||
    pick.isPrivate !== false ||
    canonicalId.length === 0 ||
    restrictedIds.has(canonicalId) ||
    hasSensitiveXiaoYiText(rawTitle) ||
    hasSensitiveXiaoYiText(rawProvider);

  const safeTitle = redacted ? '' : sanitizeXiaoYiLabel(rawTitle, 120);
  const safeProvider = redacted ? '' : extractSafeXiaoYiProvider(rawProvider);
  const isLive = Math.floor(pick.startMs) <= effectiveNow;
  const whenText = formatMeetingMinutesLabel(Math.floor(pick.startMs) - effectiveNow, locale);
  const finalRedacted = redacted || !safeTitle;

  let headline: string;
  if (finalRedacted) {
    if (lang === 'zh-Hans') headline = isLive ? '有一场会议正在进行中（解锁查看详情）。' : `下一场会议${whenText}（解锁查看详情）。`;
    else if (lang === 'ja') headline = isLive ? '進行中の会議があります（ロック解除で詳細表示）。' : `次の会議は${whenText}です（ロック解除で詳細表示）。`;
    else headline = isLive ? 'Meeting in progress (unlock for details).' : `Next meeting ${whenText} (unlock for details).`;
  } else {
    const provSuffix = safeProvider ? ` (${safeProvider})` : '';
    if (lang === 'zh-Hans') headline = isLive ? `正在进行：${safeTitle}${provSuffix}` : `下一场会议：${safeTitle}${provSuffix}，${whenText}`;
    else if (lang === 'ja') headline = isLive ? `開催中：${safeTitle}${provSuffix}` : `次の会議：${safeTitle}${provSuffix}（${whenText}）`;
    else headline = isLive ? `Live now: ${safeTitle}${provSuffix}` : `Next meeting: ${safeTitle}${provSuffix}, ${whenText}`;
  }

  const detailParts: string[] = [];
  if (!recordingAllowed) detailParts.push(recordingModuleRefusalText(locale));
  if (totalCount > 1) {
    if (lang === 'zh-Hans') detailParts.push(`共 ${totalCount} 场待开或进行中会议`);
    else if (lang === 'ja') detailParts.push(`合計 ${totalCount} 件の会議`);
    else detailParts.push(`${totalCount} live or upcoming meetings`);
  }
  const detail = detailParts.join(' · ');

  const sanitizedPick: XiaoYiMeetingOccurrence = {
    id: canonicalId,
    bookingId: finalRedacted ? '' : sanitizeXiaoYiId(pick.bookingId),
    title: finalRedacted ? '' : safeTitle,
    provider: finalRedacted ? '' : safeProvider,
    startMs: Math.floor(pick.startMs),
    endMs: effectiveMeetingEndMs(pick),
    status: isLive ? 'live' : 'upcoming',
    autoJoinEnabled: pick.autoJoinEnabled === true,
    canJoin: pick.canJoin !== false,
    canSkip: pick.canSkip === true && sanitizeXiaoYiId(pick.bookingId).length > 0,
    isPrivate: pick.isPrivate !== false
  };

  return {
    totalCount: totalCount,
    upcomingCount: upcomingCount,
    liveCount: liveCount,
    nextMeeting: sanitizedPick,
    headline: headline,
    detail: detail,
    spokenText: detail ? headline + ' ' + detail : headline,
    redacted: finalRedacted,
    recordingAllowed: recordingAllowed,
    deepLinkUri: deepLinkUri
  };
}

/**
 * Select a single meeting occurrence for explicit `join` or `skip` actions.
 * Ambiguous matches fail closed with `xiaoyi_meeting_ambiguous`.
 */
export function selectXiaoYiMeetingTarget(
  meetings: readonly XiaoYiMeetingOccurrence[],
  rawAction: string,
  targetQuery: string = '',
  nowMs: number = Date.now()
): XiaoYiMeetingTargetSelection {
  const cleanAction = (rawAction || '').trim().toLowerCase();
  if (cleanAction !== 'join' && cleanAction !== 'skip') {
    return { ok: false, action: '', errorCode: 'xiaoyi_invalid_meeting_action', target: (targetQuery || '').trim() };
  }
  const action: 'join' | 'skip' = cleanAction === 'skip' ? 'skip' : 'join';
  const effectiveNow = Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : Date.now();
  const cleanQuery = (targetQuery || '').trim();

  const eligible: XiaoYiMeetingOccurrence[] = [];
  for (let i = 0; i < meetings.length; i++) {
    const m = meetings[i];
    if (!Number.isFinite(m.startMs) || m.startMs < 1) continue;
    const startMs = Math.floor(m.startMs);
    if (m.endMs !== 0 && (!Number.isFinite(m.endMs) || Math.floor(m.endMs) <= startMs)) continue;
    if (effectiveMeetingEndMs(m) <= effectiveNow) continue;
    eligible.push(m);
  }

  let matched: XiaoYiMeetingOccurrence | undefined;
  if (!cleanQuery) {
    if (eligible.length === 0) {
      return { ok: false, action: action, errorCode: 'xiaoyi_meeting_not_found', target: '' };
    }
    const sorted = eligible.slice().sort((a: XiaoYiMeetingOccurrence, b: XiaoYiMeetingOccurrence): number => {
      const aLive = Math.floor(a.startMs) <= effectiveNow ? 0 : 1;
      const bLive = Math.floor(b.startMs) <= effectiveNow ? 0 : 1;
      if (aLive !== bLive) return aLive - bLive;
      return Math.floor(a.startMs) - Math.floor(b.startMs);
    });
    matched = sorted[0];
  } else {
    const exactMatches = eligible.filter((m: XiaoYiMeetingOccurrence): boolean =>
      m.id === cleanQuery || (m.bookingId.length > 0 && m.bookingId === cleanQuery)
    );
    if (exactMatches.length === 1) {
      matched = exactMatches[0];
    } else if (exactMatches.length > 1) {
      return { ok: false, action: action, errorCode: 'xiaoyi_meeting_ambiguous', target: cleanQuery };
    } else {
      const lowered = cleanQuery.toLowerCase();
      const titleMatches = eligible.filter((m: XiaoYiMeetingOccurrence): boolean =>
        m.isPrivate === false && m.title.toLowerCase().includes(lowered)
      );
      if (titleMatches.length === 1) matched = titleMatches[0];
      else if (titleMatches.length > 1) {
        return { ok: false, action: action, errorCode: 'xiaoyi_meeting_ambiguous', target: cleanQuery };
      }
    }
  }

  if (!matched) {
    return { ok: false, action: action, errorCode: 'xiaoyi_meeting_not_found', target: cleanQuery };
  }

  const displayTarget = matched.isPrivate === false && !hasSensitiveXiaoYiText(matched.title)
    ? (matched.title || matched.id)
    : matched.id;

  if (action === 'skip') {
    if (!matched.bookingId || !matched.bookingId.trim() || matched.canSkip === false) {
      return { ok: false, action: 'skip', errorCode: 'xiaoyi_meeting_not_skippable', target: displayTarget };
    }
  } else {
    if (!matched.id || !matched.id.trim() || matched.canJoin === false) {
      return { ok: false, action: 'join', errorCode: 'xiaoyi_meeting_not_joinable', target: displayTarget };
    }
  }

  return {
    ok: true,
    meeting: matched,
    action: action,
    errorCode: '',
    target: displayTarget
  };
}

/**
 * Summarize active Swarm teams for XiaoYi Intents & A2A with uncapped counting,
 * lock-screen credential redaction, and single-swarm-only deep-link fencing.
 */
export function summarizeXiaoYiSwarmStatus(
  swarms: readonly XiaoYiSwarmItem[],
  locked: boolean,
  locale: string = 'en',
  profileId: string = '',
  managerId: string = ''
): XiaoYiSwarmSummary {
  const lang = normalizeLocale(locale);
  let activeCount = 0;
  let workingCount = 0;
  let waitingCount = 0;
  let totalWorkers = 0;
  let doneThreads = 0;
  let totalThreads = 0;
  let primary: XiaoYiSwarmItem | undefined;

  for (let i = 0; i < swarms.length; i++) {
    const sw = swarms[i];
    const w = Math.max(0, Math.floor(Number.isFinite(sw.workingCount) ? sw.workingCount : 0));
    const wait = Math.max(0, Math.floor(Number.isFinite(sw.waitingCount) ? sw.waitingCount : 0));
    if (!sw.active && w === 0 && wait === 0) continue;
    activeCount++;
    workingCount += w;
    waitingCount += wait;
    const tc = Math.max(0, Math.floor(Number.isFinite(sw.totalCount) ? sw.totalCount : 0));
    totalWorkers += Math.max(tc, w + wait);
    doneThreads += Math.max(0, Math.floor(Number.isFinite(sw.doneThreads) ? sw.doneThreads : 0));
    totalThreads += Math.max(0, Math.floor(Number.isFinite(sw.totalThreads) ? sw.totalThreads : 0));
    if (!primary || (w > 0 && Math.max(0, Math.floor(primary.workingCount)) === 0)) {
      primary = sw;
    }
  }

  const clampedDone = Math.min(doneThreads, totalThreads);
  const progressPercent = activeCount === 0 || totalThreads === 0
    ? 0
    : Math.min(100, Math.round((clampedDone / totalThreads) * 100));

  const rawTitle = primary && typeof primary.title === 'string' ? primary.title : '';
  const redacted = activeCount > 0 && (locked === true || hasSensitiveXiaoYiText(rawTitle));
  const primaryTitle = redacted ? '' : sanitizeXiaoYiLabel(rawTitle, 120);
  const safeMachine = activeCount === 1 && !locked && primary ? sanitizeXiaoYiId(primary.machine) : '';
  const safeSession = activeCount === 1 && !locked && primary ? sanitizeXiaoYiId(primary.session) : '';
  const deepLinkUri = safeMachine && safeSession
    ? buildXiaoYiScopedDeepLink('session', profileId, managerId, safeMachine, safeSession)
    : buildXiaoYiScopedDeepLink('agents', profileId, managerId);

  let headline: string;
  if (activeCount === 0) {
    if (lang === 'zh-Hans') headline = '当前没有活跃的 Swarm 协作团队。';
    else if (lang === 'ja') headline = '現在アクティブな Swarm チームはありません。';
    else headline = 'No active Swarm teams right now.';
  } else if (lang === 'zh-Hans') {
    headline = `${activeCount} 个 Swarm 团队活跃，${workingCount}/${totalWorkers} 个成员工作中。`;
  } else if (lang === 'ja') {
    headline = `${activeCount} 件の Swarm が稼働中、メンバー ${workingCount}/${totalWorkers} 名が実行中。`;
  } else {
    headline = `${activeCount} active Swarm${activeCount === 1 ? '' : 's'}, ${workingCount}/${totalWorkers} workers active.`;
  }

  const detailParts: string[] = [];
  if (activeCount > 0 && primaryTitle && !redacted) detailParts.push(primaryTitle);
  if (totalThreads > 0) detailParts.push(`${clampedDone}/${totalThreads} (${progressPercent}%)`);
  const detail = detailParts.join(' · ');

  return {
    activeCount: activeCount,
    workingCount: workingCount,
    waitingCount: waitingCount,
    totalWorkers: totalWorkers,
    doneThreads: clampedDone,
    totalThreads: totalThreads,
    progressPercent: progressPercent,
    primaryTitle: primaryTitle,
    primaryMachine: safeMachine,
    primarySession: safeSession,
    redacted: redacted,
    headline: headline,
    detail: detail,
    spokenText: detail ? headline + ' ' + detail : headline,
    deepLinkUri: deepLinkUri
  };
}

/**
 * Plan a quick voice capture into either a personal to-do or a non-auto-sending draft handoff.
 * Rejects empty text and credential-bearing captures while the device is locked.
 */
export function planXiaoYiVoiceCapture(
  rawText: string,
  rawTarget: string = 'todo',
  rawNotes: string = '',
  locked: boolean = false,
  profileId: string = '',
  managerId: string = ''
): XiaoYiVoiceCapturePlan {
  const loweredTarget = (rawTarget || 'todo').trim().toLowerCase();
  const target: 'todo' | 'draft' = loweredTarget === 'draft' || loweredTarget === '草稿' || loweredTarget === '下書き'
    ? 'draft'
    : 'todo';
  const cleanedText = sanitizeXiaoYiMultiline(rawText, target === 'todo' ? XIAOYI_CAPTURE_TITLE_MAX : XIAOYI_CAPTURE_BODY_MAX);
  const cleanedNotes = sanitizeXiaoYiMultiline(rawNotes, XIAOYI_CAPTURE_BODY_MAX);
  if (!cleanedText) {
    return {
      ok: false,
      errorCode: 'xiaoyi_empty_capture',
      target: target,
      title: '',
      notes: '',
      draftText: '',
      deepLinkUri: buildXiaoYiScopedDeepLink(target === 'draft' ? 'share' : 'todos', profileId, managerId),
      autoSend: false,
      redacted: false
    };
  }
  const hasSecret = hasSensitiveXiaoYiText(cleanedText) || hasSensitiveXiaoYiText(cleanedNotes);
  if (locked && hasSecret) {
    return {
      ok: false,
      errorCode: 'xiaoyi_unlock_required',
      target: target,
      title: '',
      notes: '',
      draftText: '',
      deepLinkUri: buildXiaoYiScopedDeepLink(target === 'draft' ? 'share' : 'todos', profileId, managerId),
      autoSend: false,
      redacted: true
    };
  }
  if (target === 'draft') {
    return {
      ok: true,
      errorCode: '',
      target: 'draft',
      title: '',
      notes: '',
      draftText: cleanedText,
      deepLinkUri: buildXiaoYiScopedDeepLink('share', profileId, managerId, '', '', cleanedText),
      autoSend: false,
      redacted: hasSecret
    };
  }
  return {
    ok: true,
    errorCode: '',
    target: 'todo',
    title: cleanedText,
    notes: cleanedNotes,
    draftText: '',
    deepLinkUri: buildXiaoYiScopedDeepLink('todos', profileId, managerId),
    autoSend: false,
    redacted: hasSecret
  };
}
