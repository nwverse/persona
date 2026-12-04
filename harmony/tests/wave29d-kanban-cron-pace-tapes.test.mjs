import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

import {
  buildCronPreviewPath,
  buildLocalCronPreview,
  buildScheduleTaskPayload,
  compileVisualCron,
  computeLocalNextRuns,
  CRON_PRESETS,
  isComplexCronExpression,
  parseCronPreviewResponse,
  parseVisualCron,
  validateCronExpression
} from '../entry/src/main/ets/core/CronSchedule.ts';

import {
  buildKanbanBoardData,
  buildReorganizePayload,
  buildTaskWorkspaceBoardPath,
  KANBAN_UNASSIGNED_COLUMN_KEY,
  kanbanStatusLabelKey
} from '../entry/src/main/ets/core/TodoKanban.ts';

import {
  buildStartSpaceConversationPayload,
  mergeSpaceConversations,
  parseSpaceAutoResumePref,
  resolveSpaceEntry,
  serializeSpaceAutoResumePref,
  SPACE_AUTO_RESUME_VIEW_KEY
} from '../entry/src/main/ets/core/SpacesWorkspace.ts';

import {
  adaptiveHeatmapWeeksForWidth,
  adaptiveUsageDaysForWidth,
  compactCardHeatmapWeeksForWidth,
  evaluateUsagePace,
  formatAgentDisplayName,
  parseUsageHoursResponse,
  parseUsagePace,
  parseUsageProjectsResponse,
  summarizeProjectGroupSplit,
  USAGE_DAYS_COMPACT,
  USAGE_DAYS_MAX,
  USAGE_DAYS_WIDE,
  usageDaysPathForWidth
} from '../entry/src/main/ets/core/TokenUsage.ts';

import {
  AUTH_PAIR_CODES_PATH,
  buildHubAddressEntries,
  buildPairCodeRequestBody,
  buildWebSignInBase,
  classifyHubAddressKind,
  formatPairCodeCountdown,
  isLoopbackHubUrl,
  maskAccessClientId,
  pairCodeSecondsLeft,
  parsePairCodeResponse,
  reorderAddressList,
  selectConnectDeviceQrPayload,
  validateCloudflareAccessDraft,
  validateHubAddressInput
} from '../entry/src/main/ets/core/PostPairingNetwork.ts';

import {
  advanceTapePosition,
  appendRollingSegment,
  buildDownloadRemoteTapeFilePath,
  buildListRemoteTapesPath,
  createBundledSampleMeetingTape,
  createRollingRecordingState,
  eraseTrailingRollingWindow,
  evaluateTapeFrameAt,
  formatTapeClock,
  formatTapeSpeedLabel,
  MEETING_TAPE_SPEEDS,
  parseMeetingTapeJson,
  parseRemoteTapeListing,
  ROLLING_ERASE_MS,
  ROLLING_WINDOW_MS,
  shouldPlayTapeSound,
  summarizeMeetingTape,
  totalRollingDurationSec
} from '../entry/src/main/ets/core/MeetingTapes.ts';

// Register lightweight hooks to test DemoRepository & KnowledgeRecording directly
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'w29d-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w29d-stub:local', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w29d-stub:mutation', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w29d-stub:arkts', shortCircuit: true };
    if (specifier === '../platform/NativeRecording') return { url: 'w29d-stub:native-rec', shortCircuit: true };
    if (specifier === './MeetingAudioNetwork') return { url: 'w29d-stub:audio-net', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const tsCandidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsCandidate)) return { url: tsCandidate.href, shortCircuit: true };
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w29d-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(baseUrl, hubId, token, pin, managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }
          export class HttpFailure extends Error { constructor(status, code) { super(code || 'failed'); this.status = status; this.code = code; } }
          export class HubTransport { constructor(config) { this.config = config; } close() {} }
        `
      };
    }
    if (url === 'w29d-stub:local') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'w29d-stub:mutation') return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } }' };
    if (url === 'w29d-stub:arkts') return { format: 'module', shortCircuit: true, source: 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };' };
    if (url === 'w29d-stub:native-rec') return { format: 'module', shortCircuit: true, source: 'export class NativeRecording {}' };
    if (url === 'w29d-stub:audio-net') return { format: 'module', shortCircuit: true, source: 'export const meetingAudioNetwork = {};' };
    if (url.endsWith('.ets') || (url.endsWith('.ts') && context.format !== 'module')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { KnowledgeRecording } = await import('../entry/src/main/ets/models/KnowledgeRecording.ets');
const { TODO_BOARD_SECTION_KEYS } = await import('../entry/src/main/ets/models/TodoBoardWire.ets');

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

// ============================================================================
// 1. Scheduled Cron Editor — strict wire contract & lossless round-trip
// ============================================================================
test('CronSchedule enforces strict 5-field server rules, rejects forbidden syntax, and preserves complex expressions losslessly', () => {
  // Valid standard 5-field expressions and aliases
  assert.equal(validateCronExpression('0 9 * * 1-5').valid, true);
  assert.equal(validateCronExpression('*/5 * * * *').valid, true);
  assert.equal(validateCronExpression('*/15 9-17 * * 1-5').valid, true);
  assert.equal(validateCronExpression('0 9 1 1,7 *').valid, true);
  assert.equal(validateCronExpression('0 9 * * 0').valid, true);
  assert.equal(validateCronExpression('0 9 * * 7').valid, true);
  assert.equal(validateCronExpression('0 9 * * MON-FRI').valid, true);
  assert.equal(validateCronExpression('@daily').valid, true);
  assert.equal(validateCronExpression('@hourly').valid, true);

  // Forbidden by server (schedule_cron.go)
  assert.equal(validateCronExpression('').errorCode, 'cron_err_empty');
  assert.equal(validateCronExpression('TZ=Asia/Shanghai 0 9 * * *').errorCode, 'cron_err_tz_forbidden');
  assert.equal(validateCronExpression('CRON_TZ=UTC 0 9 * * *').errorCode, 'cron_err_tz_forbidden');
  assert.equal(validateCronExpression('@every 10m').errorCode, 'cron_err_every_forbidden');
  assert.equal(validateCronExpression('0 0 9 * * 1-5').errorCode, 'cron_err_six_fields_forbidden');
  assert.equal(validateCronExpression('* * * * *').errorCode, 'cron_err_too_frequent');
  assert.equal(validateCronExpression('*/4 * * * *').errorCode, 'cron_err_too_frequent');
  assert.equal(validateCronExpression('0,3 * * * *').errorCode, 'cron_err_too_frequent');
  assert.equal(validateCronExpression('58,1 * * * *').errorCode, 'cron_err_too_frequent'); // wrap across adjacent hours = 3 min gap
  assert.equal(validateCronExpression('58,1 9 * * *').valid, true); // single hour only: gap is 3 min intra-hour? Wait: 58-1=57, 1..58 gap is 57 -> valid! Wait: 58-1 is 57 min!

  // Visual builder lossless parsing & compilation
  const weekdays = parseVisualCron('0 9 * * 1-5');
  assert.deepEqual(weekdays, { kind: 'weekdays', hour: 9, minute: 0, weekdays: [1, 2, 3, 4, 5], dayOfMonth: 1 });
  assert.equal(compileVisualCron(weekdays), '0 9 * * 1-5');

  const weekly = parseVisualCron('30 14 * * 1,3,5');
  assert.deepEqual(weekly, { kind: 'weekly', hour: 14, minute: 30, weekdays: [1, 3, 5], dayOfMonth: 1 });
  assert.equal(compileVisualCron(weekly), '30 14 * * 1,3,5');

  const monthly = parseVisualCron('15 8 1 * *');
  assert.deepEqual(monthly, { kind: 'monthly', hour: 8, minute: 15, weekdays: [1], dayOfMonth: 1 });
  assert.equal(compileVisualCron(monthly), '15 8 1 * *');

  // Complex expressions MUST return null from parseVisualCron so raw string is NEVER clobbered!
  assert.equal(parseVisualCron('*/15 9-17 * * 1-5'), null);
  assert.equal(parseVisualCron('0 9,18 * * 1-5'), null);
  assert.equal(parseVisualCron('0 9 1 1,7 *'), null);
  assert.equal(parseVisualCron('@hourly'), null);
  assert.equal(isComplexCronExpression('*/15 9-17 * * 1-5'), true);
  assert.equal(isComplexCronExpression('0 9 * * 1-5'), false);

  // Preview endpoint URL & parser + local next-runs fallback
  assert.equal(buildCronPreviewPath('0 9 * * 1-5'), '/api/v1/assistant/tasks/cron?cron=0%209%20*%20*%201-5');
  const parsedPreview = parseCronPreviewResponse({
    cron: '0 9 * * 1-5',
    text: 'At 09:00, Monday through Friday',
    timezone: 'Asia/Tokyo',
    next_runs: ['2026-11-30T00:00:00Z', '2026-12-01T00:00:00Z']
  });
  assert.equal(parsedPreview.fromServer, true);
  assert.equal(parsedPreview.timezone, 'Asia/Tokyo');
  assert.equal(parsedPreview.nextRuns.length, 2);

  const localRuns = computeLocalNextRuns('*/30 * * * *', 5, Date.UTC(2026, 10, 27, 8, 5, 0));
  assert.equal(localRuns.length, 5);
  assert.ok(Date.parse(localRuns[1]) - Date.parse(localRuns[0]) === 30 * 60 * 1000);
  const localPreview = buildLocalCronPreview('0 9 * * 1-5', Date.UTC(2026, 10, 27, 8, 0, 0));
  assert.equal(localPreview.fromServer, false);
  assert.equal(localPreview.nextRuns.length, 5);
  assert.ok(CRON_PRESETS.length >= 5);

  // Wire payload STRICTLY omits schedule_kind and tz, and preserves complex cron verbatim
  const payload = buildScheduleTaskPayload({
    id: 'task_123',
    title: 'Complex Check',
    prompt: 'Check build status',
    repeat: 'cron',
    at: '',
    time: '09:00',
    weekdays: [1, 2, 3],
    everyMinutes: 60,
    cron: '*/15 9-17 * * 1-5',
    enabled: true,
    sessionId: '',
    permissionMode: '',
    includePush: true,
    push: 'asked'
  });
  assert.equal(payload.repeat, 'cron');
  assert.equal(payload.cron, '*/15 9-17 * * 1-5');
  assert.equal('schedule_kind' in payload, false, 'MUST NEVER emit schedule_kind');
  assert.equal('tz' in payload, false, 'MUST NEVER emit tz');
});

// ============================================================================
// 2. Task Workspace v2 Kanban Board & Directions UI
// ============================================================================
test('TodoKanban builds Status (read-only) and Directions (movable) boards with optimistic moves and reorganize payloads', () => {
  assert.equal(
    buildTaskWorkspaceBoardPath({ direction: 'dir_1', repository: 'repo_a', includeOpenChildren: true, stale: true, staleHours: 48 }),
    '/api/v1/modules/task-workspace/board?direction=dir_1&repository=repo_a&include_open_children=true&stale=true&stale_hours=48'
  );

  const reorg = buildReorganizePayload(['t1', 't1', 't2'], 'dir_release', true);
  assert.deepEqual(reorg, { ids: ['t1', 't2'], direction_id: 'dir_release', include_children: true });
  const unassign = buildReorganizePayload(['t1'], '');
  assert.deepEqual(unassign, { ids: ['t1'], direction_id: '' });

  const serverBoard = {
    status_groups: [
      { key: 'needs_you', total_count: 1, visible_count: 1, entries: [{ todo_id: 't1', child_summary: { total: 2, open: 1, needs_you: 1, working: 0, done: 1 } }] },
      { key: 'in_progress', total_count: 1, visible_count: 1, entries: [{ todo_id: 't2' }] },
      { key: 'done', total_count: 1, visible_count: 1, entries: [{ todo_id: 't3' }] }
    ],
    direction_groups: [
      { direction_id: '', counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 }, todo_ids: ['t1'] },
      { direction_id: 'dir_release', label: 'Release Ops', counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 2 }, todo_ids: ['t2', 't3'] }
    ],
    pending_decisions: [{ todo_id: 't1', ask_id: 'ask_1', asked_at: '2026-11-27T08:00:00Z', ask: { verdict: 'decide', asked_at: '2026-11-27T08:00:00Z' } }],
    sidebar_tree: [],
    counts: { needs_you: 1, can_wait: 0, in_progress: 1, pending_review: 0, waiting: 0, todo: 0, someday: 0, done: 1, cancelled: 0, open_total: 2 }
  };

  const lookups = [
    { id: 't1', title: 'Approve cut', notes: 'Need sign-off', done: false, statusKey: 'needs_you', directionId: '', directionName: '', partOf: '', priority: 'high', dueLabel: '2026-11-28', updatedAt: '', hasPendingDecision: false },
    { id: 't2', title: 'Draft notes', notes: '', done: false, statusKey: 'in_progress', directionId: 'dir_release', directionName: 'Release Ops', partOf: '', priority: '', dueLabel: '', updatedAt: '', hasPendingDecision: false },
    { id: 't3', title: 'Done item', notes: '', done: true, statusKey: 'done', directionId: 'dir_release', directionName: 'Release Ops', partOf: '', priority: '', dueLabel: '', updatedAt: '', hasPendingDecision: false }
  ];

  // Optimistic move of t1 from Unassigned ("") into dir_release
  const visibleOrder = TODO_BOARD_SECTION_KEYS.slice(0, 8);
  const data = buildKanbanBoardData(
    serverBoard,
    visibleOrder,
    lookups,
    new Map([['dir_release', 'Release Ops']]),
    { t1: 'dir_release' },
    'Unassigned',
    (k) => kanbanStatusLabelKey(k)
  );

  assert.equal(data.fromServerBoard, true);
  assert.equal(data.statusColumns.length, visibleOrder.length);
  const needsCol = data.statusColumns.find((c) => c.key === 'needs_you');
  assert.equal(needsCol.visibleCount, 1);
  assert.equal(needsCol.cards[0].hasPendingDecision, true);
  assert.equal(needsCol.cards[0].childDone, 1);
  assert.equal(needsCol.cards[0].childTotal, 2);

  // Directions columns reflect optimistic move cleanly
  const unassignedCol = data.directionColumns.find((c) => c.key === KANBAN_UNASSIGNED_COLUMN_KEY);
  const releaseCol = data.directionColumns.find((c) => c.directionId === 'dir_release');
  assert.equal(unassignedCol.cards.length, 0);
  assert.equal(releaseCol.cards.length, 2);
  assert.equal(releaseCol.doneCount, 1);
});

// ============================================================================
// 3. Domain Spaces Home Composer & Auto-Resume
// ============================================================================
test('SpacesWorkspace builds space starter conversation payloads, merges conversations, and resolves auto-resume entry', () => {
  const payload = buildStartSpaceConversationPayload('release-ops', '  Check staging health  ');
  assert.deepEqual(payload, { main: false, space: 'release-ops', prompt: 'Check staging health' });

  const fetched = [
    { id: 'c1', session_id: 'c1', machine_id: 'm1', space: 'release-ops', updated_at: '2026-11-26T09:00:00Z', archived: false },
    { id: 'c2', session_id: 'c2', machine_id: 'm1', space: 'release-ops', updated_at: '2026-11-27T08:00:00Z', archived: true }
  ];
  const live = [
    { id: 'c3', session_id: 'c3', machine_id: 'm1', space: 'release-ops', updated_at: '2026-11-27T10:00:00Z', archived: false },
    { id: 'other', session_id: 'other', machine_id: 'm1', space: 'finance', updated_at: '2026-11-27T12:00:00Z', archived: false }
  ];

  const merged = mergeSpaceConversations(fetched, live, 'release-ops');
  assert.deepEqual(merged.map((c) => c.id), ['c3', 'c1']);

  const resumeDecision = resolveSpaceEntry(fetched, live, 'release-ops', true);
  assert.equal(resumeDecision.kind, 'resume');
  assert.equal(resumeDecision.sessionId, 'c3');

  const homeDecision = resolveSpaceEntry(fetched, live, 'release-ops', false);
  assert.equal(homeDecision.kind, 'home');

  assert.equal(parseSpaceAutoResumePref(serializeSpaceAutoResumePref(true)), true);
  assert.equal(parseSpaceAutoResumePref(serializeSpaceAutoResumePref(false)), false);
  assert.equal(SPACE_AUTO_RESUME_VIEW_KEY, 'space-home-auto-resume');
});

// ============================================================================
// 4. Token Calendar Card, Adaptive 20w/1y Ranges, #21811 Pace & Dev vs Non-Dev
// ============================================================================
test('TokenUsage handles adaptive 20w/1y ranges, #21811 Usual-Day Pace, exact development/other/unknown groups, and Not Split', () => {
  assert.equal(USAGE_DAYS_COMPACT, 140);
  assert.equal(USAGE_DAYS_WIDE, 364);
  assert.equal(USAGE_DAYS_MAX, 371);
  assert.equal(adaptiveUsageDaysForWidth(360), 140);
  assert.equal(adaptiveUsageDaysForWidth(840), 364);
  assert.equal(usageDaysPathForWidth(390), '/api/v1/usage/days?days=140');
  assert.equal(usageDaysPathForWidth(720), '/api/v1/usage/days?days=364');
  assert.equal(adaptiveHeatmapWeeksForWidth(360), 20);
  assert.equal(adaptiveHeatmapWeeksForWidth(720), 52);
  assert.equal(compactCardHeatmapWeeksForWidth(360), 16);
  assert.equal(compactCardHeatmapWeeksForWidth(720), 28);

  // Pace parsing + evaluation (#21811)
  const hoursWithPace = parseUsageHoursResponse({
    usage: {
      zone: 'UTC',
      stored: true,
      hours: [],
      machines: [],
      agents: [
        { agent: 'claude', in: 100, cache_write: 0, cache_read: 900, out: 50, req: 3 },
        { agent: '', in: 20, cache_write: 0, cache_read: 80, out: 10, req: 1 }
      ],
      total: { in: 120, cache_write: 0, cache_read: 980, out: 60, req: 4 },
      pace: {
        today: 1200000,
        usual_by_now: 1000000,
        usual_day: 3000000,
        projected: 3200000,
        days: 7,
        usual_hours: Array(24).fill(125000)
      }
    }
  });
  assert.ok(hoursWithPace.pace);
  assert.equal(hoursWithPace.pace.usualHours.length, 24);
  const aheadSummary = evaluateUsagePace(hoursWithPace.pace);
  assert.equal(aheadSummary.direction, 'ahead');
  assert.equal(aheadSummary.deltaPercent, 20);
  assert.equal(aheadSummary.projected, 3200000);

  // On-pace & lighter & omitted pace
  assert.equal(evaluateUsagePace(parseUsagePace({ today: 1020000, usual_by_now: 1000000, usual_day: 2000000, projected: 2020000, days: 7, usual_hours: [] })).direction, 'on_pace');
  assert.equal(evaluateUsagePace(parseUsagePace({ today: 700000, usual_by_now: 1000000, usual_day: 2000000, projected: 1700000, days: 7, usual_hours: [] })).direction, 'lighter');
  const hoursNoPace = parseUsageHoursResponse({ usage: { zone: 'UTC', stored: false, hours: [], machines: [], agents: [], total: {} } });
  assert.equal(hoursNoPace.pace, null);
  assert.equal(evaluateUsagePace(hoursNoPace.pace), null);

  // Empty agent "" maps cleanly to Not Split
  assert.equal(formatAgentDisplayName('', 'Not Split'), 'Not Split');

  // Exact server UsageProject.group enum ('development' vs 'other' vs 'unknown') + not_split
  const projectsResp = parseUsageProjectsResponse({
    usage: {
      zone: 'UTC',
      stored: true,
      ranges: [{
        days: 7,
        total: { in: 500, cache_write: 0, cache_read: 500, out: 0, req: 10 },
        not_split: { in: 100, cache_write: 0, cache_read: 0, out: 0, req: 2 },
        projects: [
          { key: 'git:github.com/nwverse/persona', kind: 'repo', group: 'development', name: 'persona', host: 'github.com', machines: 2, share: 0.6, tokens: { in: 300, cache_write: 0, cache_read: 300, out: 0, req: 5 } },
          { key: 'assistant', kind: 'assistant', group: 'other', name: '', host: '', machines: 1, share: 0.25, tokens: { in: 100, cache_write: 0, cache_read: 150, out: 0, req: 2 } },
          { key: 'unknown', kind: 'unknown', group: 'unknown', name: '', host: '', machines: 1, share: 0.05, tokens: { in: 0, cache_write: 0, cache_read: 50, out: 0, req: 1 } }
        ]
      }]
    }
  });
  const split = summarizeProjectGroupSplit(projectsResp, '7d');
  assert.equal(split.developmentTokens, 600);
  assert.equal(split.otherTokens, 250);
  assert.equal(split.unknownTokens, 50);
  assert.equal(split.notSplitTokens, 100);
  assert.equal(split.hasNotSplit, true);
  assert.equal(split.developmentProjects.length, 1);
  assert.equal(split.otherProjects.length, 1);
});

// ============================================================================
// 5. Post-Pairing CF Access, Hub Addresses & ConnectDevice QR
// ============================================================================
test('PostPairingNetwork validates addresses, reorders candidates, masks CF Access safely, and builds ConnectDevice QR payloads', () => {
  assert.equal(classifyHubAddressKind('https://my-hub.local:8443'), 'lan');
  assert.equal(classifyHubAddressKind('https://my-hub.ts.net'), 'relay');
  assert.equal(classifyHubAddressKind('https://hub.example.com', true), 'cloudflare');
  assert.equal(classifyHubAddressKind('https://hub.example.com', false), 'direct');
  assert.equal(isLoopbackHubUrl('http://127.0.0.1:8080'), true);
  assert.equal(isLoopbackHubUrl('https://hub.example.com'), false);

  assert.equal(validateHubAddressInput('hub.example.com', []).status, 'ready');
  assert.equal(validateHubAddressInput('hub.example.com', []).normalizedUrl, 'https://hub.example.com');
  assert.equal(validateHubAddressInput('ftp://hub.example.com', []).status, 'unsupported_scheme');
  assert.equal(validateHubAddressInput('https://hub.example.com', ['https://hub.example.com']).status, 'duplicate');
  assert.equal(validateHubAddressInput('not a url', []).status, 'invalid');

  assert.deepEqual(reorderAddressList(['a', 'b', 'c'], 2, -1), ['a', 'c', 'b']);
  const entries = buildHubAddressEntries('https://hub.example.com', ['https://my-hub.local:8443'], 'https://hub.example.com', 'https://hub.example.com');
  assert.equal(entries.length, 2);
  assert.equal(entries[0].isPrimary, true);
  assert.equal(entries[0].isInUse, true);
  assert.equal(entries[0].hasAccessToken, true);
  assert.equal(entries[1].routeKind, 'lan');

  // CF Access validation & secret safety
  assert.equal(validateCloudflareAccessDraft('https://hub.example.com', 'id123', '').valid, false);
  assert.equal(validateCloudflareAccessDraft('http://hub.example.com', 'id123', 'sec123').errorCode, 'credentials_require_https');
  assert.equal(validateCloudflareAccessDraft('https://hub.example.com', 'id123', 'sec123').valid, true);
  assert.equal(validateCloudflareAccessDraft('https://hub.example.com', '', '').clearing, true);
  assert.equal(maskAccessClientId('abcdef1234567890'), 'abcd••••7890');

  // Connect Another Device QR
  assert.equal(AUTH_PAIR_CODES_PATH, '/api/v1/auth/pair-codes');
  assert.equal(buildWebSignInBase('https://hub.example.com/sub'), 'https://hub.example.com/sub/');
  assert.deepEqual(buildPairCodeRequestBody('https://hub.example.com'), { web: 'https://hub.example.com/' });
  const now = Date.UTC(2026, 10, 27, 10, 0, 0);
  const code = parsePairCodeResponse({
    token: 'PAIR-42',
    pair_url: 'persona://pair?token=PAIR-42',
    web_url: 'https://hub.example.com/#token=PAIR-42',
    expires_at: new Date(now + 125000).toISOString()
  }, now);
  assert.equal(pairCodeSecondsLeft(code.expiresAtMs, now), 125);
  assert.equal(formatPairCodeCountdown(125), '2:05');
  assert.equal(selectConnectDeviceQrPayload(code, 'app'), 'persona://pair?token=PAIR-42');
  assert.equal(selectConnectDeviceQrPayload(code, 'web'), 'https://hub.example.com/#token=PAIR-42');
});

// ============================================================================
// 6. Debug Meeting Tapes Replay & All-Day Rolling Recording (Erase Last 10 Min)
// ============================================================================
test('MeetingTapes supports 1x/1.5x/2x/4x speeds, 4x mute, scrubbing, remote discovery, and 24h rolling buffer 10-min erase', async () => {
  assert.deepEqual(MEETING_TAPE_SPEEDS, [1, 1.5, 2, 4]);
  assert.equal(formatTapeSpeedLabel(1.5), '1.5×');
  assert.equal(shouldPlayTapeSound(1, true), true);
  assert.equal(shouldPlayTapeSound(2, true), true);
  assert.equal(shouldPlayTapeSound(4, true), false, '4x speed must mute audio automatically');
  assert.equal(shouldPlayTapeSound(1, false), false);

  const sample = createBundledSampleMeetingTape();
  const summary = summarizeMeetingTape(sample);
  assert.equal(summary.lineCount, 5);
  assert.equal(formatTapeClock(120), '02:00');

  const earlyFrame = evaluateTapeFrameAt(sample, 6);
  assert.equal(earlyFrame.lines.length, 0);
  assert.ok(earlyFrame.interimText.length > 0);
  const midFrame = evaluateTapeFrameAt(sample, 35);
  assert.equal(midFrame.lines.length, 2);
  assert.equal(midFrame.highlights.length, 1);

  const step = advanceTapePosition(sample, 10, 4, 1.5);
  assert.equal(step.position, 16);
  assert.equal(step.ended, false);

  // Invalid tape rejected cleanly
  assert.equal(parseMeetingTapeJson('{"format":"wrong"}'), null);

  // Remote ~/.persona/meeting-tapes listing
  assert.ok(buildListRemoteTapesPath('m1').includes(encodeURIComponent('~/.persona/meeting-tapes')));
  assert.ok(buildDownloadRemoteTapeFilePath('m1', '~/.persona/meeting-tapes/demo/tape.json').includes('file/download'));
  const remoteList = parseRemoteTapeListing({
    path: '~/.persona/meeting-tapes',
    entries: [{ name: 'sync-1', dir: true, mtime: '2026-11-27T09:00:00Z' }, { name: 'notes.txt', dir: false }]
  }, 'm1', 'My Mac');
  assert.equal(remoteList.length, 1);
  assert.equal(remoteList[0].path, '~/.persona/meeting-tapes/sync-1');

  // All-Day 24h rolling buffer + Erase Last 10 Minutes (pure + KnowledgeRecording integration)
  const now = Date.UTC(2026, 10, 27, 12, 0, 0);
  let roll = createRollingRecordingState(true, now - 25 * 3600 * 1000);
  // Old unkept segment (>24h ago) gets pruned automatically
  roll = appendRollingSegment(roll, { id: 'old', index: 1, startedAtMs: now - 25 * 3600 * 1000, endedAtMs: now - 24 * 3600 * 1000 - 1000, audioBytes: 32000, text: 'old', kept: false, filePath: '/rec/old.pcm' }, now).state;
  assert.equal(roll.segments.length, 0);

  // Kept segment 20 min ago + straddling segment (12 min ago -> 8 min ago) + trailing segment (5 min ago -> now)
  roll = appendRollingSegment(roll, { id: 's1', index: 2, startedAtMs: now - 20 * 60000, endedAtMs: now - 15 * 60000, audioBytes: 300000, text: 'earlier', kept: false, filePath: '/rec/s1.pcm' }, now).state;
  roll = appendRollingSegment(roll, { id: 's2', index: 3, startedAtMs: now - 12 * 60000, endedAtMs: now - 8 * 60000, audioBytes: 240000, text: 'straddle', kept: false, filePath: '/rec/s2.pcm' }, now).state;
  roll = appendRollingSegment(roll, { id: 's3', index: 4, startedAtMs: now - 5 * 60000, endedAtMs: now, audioBytes: 300000, text: 'recent', kept: false, filePath: '/rec/s3.pcm' }, now).state;
  assert.equal(roll.segments.length, 3);
  assert.equal(ROLLING_WINDOW_MS, 24 * 3600 * 1000);
  assert.equal(ROLLING_ERASE_MS, 10 * 60 * 1000);

  const erased = eraseTrailingRollingWindow(roll, now, ROLLING_ERASE_MS);
  assert.equal(erased.removedSegments.length, 1);
  assert.equal(erased.removedSegments[0].id, 's3');
  assert.equal(erased.state.segments.length, 2);
  // Straddling s2 trimmed to half its bytes (2 min kept of 4 min)
  assert.equal(erased.state.segments[1].audioBytes, 120000);
  assert.equal(erased.trimmedBytes, 300000 + 120000);
  assert.equal(totalRollingDurationSec(erased.state.segments), 420); // 5m + 2m = 7m

  // Verify KnowledgeRecording.eraseLastTenMinutes() truncates both memory and disk callback
  const diskCalls = [];
  const fakePlatform = {
    async truncateTrailingAudio(id, dropBytes, segmentFiles) {
      diskCalls.push({ id, dropBytes, segmentFiles });
      return Math.max(0, 600000 - dropBytes);
    }
  };
  const kr = new KnowledgeRecording(fakePlatform);
  try {
    kr.setRollingMode(true, now - 20 * 60000);
    await kr.recordRollingSegment(now - 20 * 60000, now - 15 * 60000, 300000, 'keep', false, '/rec/keep.pcm', now);
    await kr.recordRollingSegment(now - 4 * 60000, now, 240000, 'drop', false, '/rec/drop.pcm', now);
    assert.equal(kr.rollingSegments.length, 2);
    const res = await kr.eraseLastTenMinutes(now);
    assert.equal(res.removedSegments.length, 1);
    assert.equal(kr.rollingSegments.length, 1);
    assert.equal(diskCalls.length, 1);
    assert.deepEqual(diskCalls[0].segmentFiles, ['/rec/drop.pcm']);
  } finally {
    await kr.dispose();
  }
});

// ============================================================================
// 7. DemoRepository end-to-end Wave 29D routes
// ============================================================================
test('DemoRepository serves cron preview/CRUD, task-workspace board & reorganize, space starter chat, usage pace, pair-codes, and remote tapes', async () => {
  const repo = new DemoRepository();

  // 1. Cron preview & tasks CRUD (rejecting forbidden wire fields)
  const preview = await repo.call('/api/v1/assistant/tasks/cron?cron=' + encodeURIComponent('0 9 * * 1-5'));
  assert.equal(preview.cron, '0 9 * * 1-5');
  assert.equal(preview.next_runs.length, 5);
  await assert.rejects(() => repo.call('/api/v1/assistant/tasks/cron?cron=' + encodeURIComponent('TZ=UTC 0 9 * * *')));
  await assert.rejects(() => repo.call('/api/v1/assistant/tasks', 'POST', { title: 'Bad', prompt: 'p', repeat: 'cron', cron: '0 9 * * *', schedule_kind: 'cron' }));
  const createdTask = await repo.call('/api/v1/assistant/tasks', 'POST', { title: 'Weekday Cron', prompt: 'Check CI', repeat: 'cron', cron: '*/15 9-17 * * 1-5', enabled: true });
  assert.equal(createdTask.task.cron, '*/15 9-17 * * 1-5');

  // 2. Todos board & Task Workspace v2 Kanban + reorganize
  const todosRes = await repo.call('/api/v1/todos');
  assert.ok(Array.isArray(todosRes.board.status_groups));
  const boardRes = await repo.call('/api/v1/modules/task-workspace/board?include_open_children=true');
  assert.ok(Array.isArray(boardRes.direction_groups));
  const firstTodoId = todosRes.todos[0].id;
  const reorgRes = await repo.call('/api/v1/modules/task-workspace/reorganize', 'POST', { ids: [firstTodoId], direction_id: 'demo-main' });
  assert.equal(reorgRes.updated, 1);
  assert.equal(reorgRes.direction_id, 'demo-main');

  // 3. Space starter conversation
  const started = await repo.call('/api/v1/assistant/conversations', 'POST', { main: false, space: 'release-ops', prompt: 'Status check?' });
  assert.equal(started.session.space, 'release-ops');

  // 4. Token Usage pace & Not Split
  const hoursRes = await repo.call('/api/v1/usage/hours?days=7');
  assert.ok(hoursRes.usage.pace);
  assert.equal(hoursRes.usage.pace.usual_hours.length, 24);
  assert.equal(hoursRes.usage.agents.length, 2);
  const projectsRes = await repo.call('/api/v1/usage/projects');
  assert.ok(projectsRes.usage.ranges[2].not_split.in > 0);

  // 5. Connect Device QR pair-codes
  const pairRes = await repo.call('/api/v1/auth/pair-codes', 'POST', { web: 'https://demo.hub.local/' });
  assert.ok(pairRes.token);
  assert.ok(pairRes.pair_url.startsWith('persona://pair?'));
  assert.ok(pairRes.web_url.includes('#token='));

  // 6. Remote meeting tapes listing & download
  const tapesList = await repo.call('/api/v1/machines/demo-mac/files?path=' + encodeURIComponent('~/.persona/meeting-tapes') + '&cwd=~');
  assert.equal(tapesList.entries.length, 1);
  const tapeFile = await repo.call('/api/v1/machines/demo-mac/file/download?path=' + encodeURIComponent('~/.persona/meeting-tapes/release-sync-demo/tape.json') + '&cwd=~');
  assert.ok(parseMeetingTapeJson(tapeFile.content) !== null);
});

// ============================================================================
// 8. ArkUI V2 guardrails + 4-locale parity & zero collisions
// ============================================================================
test('Wave 29D ArkUI components obey V2 guardrails (0 hex literals, 0 bare fp on SymbolGlyph, 0 chained bindSheet, 0 bindMenu arrows) and 4-locale i18n parity', () => {
  const newComponents = [
    'components/CronScheduleEditor.ets',
    'components/TodoKanbanBoard.ets',
    'components/TokenCalendarCard.ets',
    'components/PostPairingNetworkSheet.ets',
    'components/MeetingTapesPage.ets'
  ];

  for (const rel of newComponents) {
    const src = readEts(rel);
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${rel} must have zero hardcoded hex literals`);
    assert.doesNotMatch(src, /SymbolGlyph\([^)]*\)[^\n;]*\.fontSize\(\s*\d+\s*\)/, `${rel} must not pass bare numeric fp to SymbolGlyph.fontSize`);
    assert.doesNotMatch(src, /\.bindMenu\(\s*\(/, `${rel} must not wrap bindMenu in arrow function`);
    assert.doesNotMatch(src, /\.bindSheet\([^)]*\)\s*\.bindSheet\(/, `${rel} must not chain bindSheet on one node`);
    assert.doesNotMatch(src, /Flex\(\{[^}]*wrap:\s*FlexWrap\.Wrap[^}]*\}\)[\s\S]{0,400}\.layoutWeight\(/, `${rel} must not use layoutWeight inside wrapping Flex`);
  }

  // Verify 4-locale parity & zero collisions against all existing string resources
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const localeMaps = new Map();
  const allTrKeys = new Set();
  for (const rel of [
    ...newComponents,
    'components/SettingsPage.ets',
    'components/TodoWorkspacePage.ets',
    'components/SpacesSheet.ets',
    'components/TokenUsageSheet.ets',
    'components/AssistantWelcome.ets',
    'components/DevicePage.ets',
    'components/KnowledgeRecordingView.ets'
  ]) {
    const src = readEts(rel);
    for (const m of src.matchAll(/\btr\('([a-z0-9_]+)'\)/g)) {
      if (/^(cron_|kanban_|space_home_|token_pace_|net_pair_|tapes_roll_)/.test(m[1])) {
        allTrKeys.add(m[1]);
      }
    }
  }

  for (const loc of locales) {
    const dir = new URL(`${loc}/element/`, resRoot);
    const existing = new Set();
    for (const f of readdirSync(dir)) {
      if (!f.endsWith('.json') || f === 'kanban_cron_pace_tapes.json') continue;
      const parsed = JSON.parse(readFileSync(new URL(f, dir), 'utf8'));
      for (const s of (parsed.string || [])) existing.add(s.name);
    }
    const mine = JSON.parse(readFileSync(new URL('kanban_cron_pace_tapes.json', dir), 'utf8')).string;
    const map = new Map();
    for (const s of mine) {
      assert.equal(existing.has(s.name), false, `Key collision in ${loc}: ${s.name}`);
      assert.equal(map.has(s.name), false, `Duplicate key in ${loc}: ${s.name}`);
      map.set(s.name, s.value);
    }
    localeMaps.set(loc, map);
  }

  const baseMap = localeMaps.get('base');
  for (const key of allTrKeys) {
    assert.equal(baseMap.has(key), true, `Missing tr() key in kanban_cron_pace_tapes.json: ${key}`);
  }
  const placeholders = (str) => [...str.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort().join(',');
  for (const loc of locales) {
    const map = localeMaps.get(loc);
    assert.equal(map.size, baseMap.size, `Locale ${loc} key count mismatch`);
    for (const [k, v] of baseMap.entries()) {
      assert.equal(map.has(k), true, `Locale ${loc} missing ${k}`);
      assert.equal(placeholders(map.get(k)), placeholders(v), `Placeholder mismatch for ${k} in ${loc}`);
    }
  }
});
