import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const w76 = {
  // LiveViewKit mock
  liveViews: new Map(),
  liveStarted: [],
  liveUpdated: [],
  liveStopped: [],
  // WorkScheduler mock
  workStarted: [],
  workStopped: [],
  walTables: new Map(),
  localMutationRows: new Map(),
  formUpdates: [],
  formErrorsById: new Map(),
  // PushKit mock
  pushToken: 'w76-push-tok-123456',
  // Backup mock
  prefStores: new Map(),
  fsFiles: new Map(),
  fsOpenSeq: 1,
  fsOpenMap: new Map(),
  // HealthKit mock
  healthAuthorized: true,
  healthDailySamples: [],
  healthWorkouts: []
};

globalThis.canIUse = () => true;

const moduleMap = new Map([
  ['@kit.LiveViewKit', `
    const s = globalThis.__w76;
    export const liveViewManager = {
      LayoutType: { LAYOUT_TYPE_PROGRESS: 1, LAYOUT_TYPE_PICKUP: 2, LAYOUT_TYPE_CUSTOM: 100 },
      LineType: { LINE_TYPE_NORMAL_SOLID_LINE: 0 },
      IndicatorType: { INDICATOR_TYPE_UNDISPLAYED: 0 },
      CapsuleType: { CAPSULE_TYPE_TEXT: 1, CAPSULE_TYPE_TIMER: 2, CAPSULE_TYPE_PROGRESS: 3 },
      ExtensionType: { EXTENSION_TYPE_CAPSULE_TEXT: 1 },
      LifeCycleMode: { AUTO_STOP_WHEN_APP_TERMINATE: 0 },
      async isLiveViewEnabled() { return true; },
      async startLiveView(view) {
        s.liveStarted.push(structuredClone(view));
        s.liveViews.set(view.id, structuredClone(view));
      },
      async updateLiveView(view) {
        s.liveUpdated.push(structuredClone(view));
        s.liveViews.set(view.id, structuredClone(view));
      },
      async stopLiveView(view) {
        s.liveStopped.push(structuredClone(view));
        s.liveViews.delete(view.id);
      }
    };
  `],
  ['@kit.AbilityKit', `
    export const bundleManager = {
      BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
      getBundleInfoForSelfSync() { return { name: 'com.example.persona.harmony' }; }
    };
    export const wantAgent = {
      OperationType: { START_ABILITY: 1 },
      WantAgentFlags: { UPDATE_PRESENT_FLAG: 1 },
      async getWantAgent(info) { return info; }
    };
    export const common = {};
  `],
  ['@ohos.wantAgent', 'export {};'],
  ['@kit.BackgroundTasksKit', `
    const s = globalThis.__w76;
    export class WorkSchedulerExtensionAbility {}
    export const workScheduler = {
      NetworkType: { NETWORK_TYPE_ANY: 0 },
      BatteryStatus: { BATTERY_STATUS_LOW: 0, BATTERY_STATUS_OKAY: 1, BATTERY_STATUS_LOW_OR_OKAY: 2 },
      StorageRequest: { STORAGE_LEVEL_LOW: 0, STORAGE_LEVEL_OKAY: 1, STORAGE_LEVEL_LOW_OR_OKAY: 2 },
      startWork(info) { s.workStarted.push(structuredClone(info)); },
      stopWork(info, cancel) { s.workStopped.push({ info: structuredClone(info), cancel }); },
      stopAndClearWorks() { s.workStopped.push({ clearAll: true }); }
    };
  `],
  ['@kit.FormKit', `
    const s = globalThis.__w76;
    export const formBindingData = { createFormBindingData(obj) { return obj; } };
    export const formProvider = {
      async updateForm(formId, data) {
        const err = s.formErrorsById.get(formId);
        if (err) throw err;
        s.formUpdates.push({ formId, data });
      }
    };
  `],
  ['@kit.PushKit', `
    const s = globalThis.__w76;
    export class RemoteNotificationExtensionAbility {}
    export const pushService = {
      async getToken() { return s.pushToken; },
      on() {},
      off() {},
      receiveMessage() {}
    };
  `],
  ['@kit.PerformanceAnalysisKit', `
    export const hilog = { info() {}, warn() {}, error() {}, debug() {} };
  `],
  ['@kit.CoreFileKit', `
    const s = globalThis.__w76;
    export class BackupExtensionAbility {}
    export class BundleVersion {}
    export const fileIo = {
      OpenMode: { CREATE: 1, READ_WRITE: 2, TRUNC: 4 },
      openSync(path, _mode) {
        const fd = s.fsOpenSeq++;
        s.fsOpenMap.set(fd, { path, buf: '' });
        return { fd };
      },
      writeSync(fd, content) {
        const h = s.fsOpenMap.get(fd);
        if (!h) throw new Error('bad_fd');
        h.buf = String(content);
      },
      closeSync(file) {
        const h = s.fsOpenMap.get(file.fd);
        if (h) {
          s.fsFiles.set(h.path, h.buf);
          s.fsOpenMap.delete(file.fd);
        }
      },
      renameSync(src, dst) {
        if (!s.fsFiles.has(src)) throw new Error('ENOENT');
        s.fsFiles.set(dst, s.fsFiles.get(src));
        s.fsFiles.delete(src);
      },
      accessSync(path) { return s.fsFiles.has(path); },
      statSync(path) {
        if (!s.fsFiles.has(path)) throw new Error('ENOENT');
        return { size: Buffer.byteLength(s.fsFiles.get(path), 'utf8') };
      },
      readTextSync(path) {
        if (!s.fsFiles.has(path)) throw new Error('ENOENT');
        return s.fsFiles.get(path);
      },
      unlinkSync(path) { s.fsFiles.delete(path); }
    };
  `],
  ['@kit.ArkData', `
    const s = globalThis.__w76;
    function getMap(name) {
      if (!s.prefStores.has(name)) s.prefStores.set(name, new Map());
      return s.prefStores.get(name);
    }
    export const preferences = {
      async getPreferences(_ctx, name) {
        const m = getMap(name);
        return {
          async get(k, def) { return m.has(k) ? m.get(k) : def; },
          async put(k, v) { m.set(k, v); },
          async getAll() { return Object.fromEntries(m.entries()); },
          async flush() {}
        };
      }
    };
    export const relationalStore = {
      SecurityLevel: { S2: 2, S3: 3 },
      async getRdbStore(_ctx, cfg) {
        if (!s.walTables.has(cfg.name)) s.walTables.set(cfg.name, new Map());
        const tbl = s.walTables.get(cfg.name);
        return {
          async executeSql(sql, args) {
            if (typeof sql === 'string' && sql.includes('INSERT OR REPLACE') && Array.isArray(args) && args.length >= 2) {
              tbl.set(String(args[0]), String(args[1]));
            }
          },
          beginTransaction() {},
          commit() {},
          rollBack() {},
          async querySql(_sql, args) {
            const rows = [];
            if (args && args.length === 1) {
              if (tbl.has(args[0])) rows.push(tbl.get(args[0]));
            } else {
              for (const [k, v] of tbl.entries()) rows.push({ k, v });
            }
            let idx = -1;
            return {
              goToFirstRow() { idx = 0; return rows.length > 0; },
              goToNextRow() { idx++; return idx < rows.length; },
              getString(col) {
                const row = rows[idx];
                if (typeof row === 'string') return row;
                return col === 0 ? row.k : row.v;
              },
              close() {}
            };
          },
          async insert(_t, row) { tbl.set(row.key, row.value); }
        };
      }
    };
  `],
  ['@kit.HealthServiceKit', `
    const s = globalThis.__w76;
    export const healthStore = {
      samplePointHelper: { dailyActivities: { DATA_TYPE: { id: 1 } } },
      exerciseSequenceHelper: { DATA_TYPE: { id: 2 } },
      async init() {},
      async getAuthorizations() {
        return { readDataTypes: s.healthAuthorized ? [{ id: 1 }, { id: 2 }] : [] };
      },
      async requestAuthorizations() {
        return { readDataTypes: s.healthAuthorized ? [{ id: 1 }, { id: 2 }] : [] };
      },
      async readData(req) {
        if (req.samplePointDataType) return s.healthDailySamples;
        return s.healthWorkouts;
      },
      async saveData() {}
    };
  `],
  ['w76:strings', 'export const tr = (k) => k;'],
  ['w76:local-store', `
    const s = globalThis.__w76;
    export class LocalStore {
      async open() {}
      async close() {}
      async keys(prefix, contains) {
        const out = [];
        for (const [k, v] of s.localMutationRows.entries()) {
          if (k.startsWith(prefix) && (!contains || v.includes(contains))) out.push(k);
        }
        return out;
      }
      async get(key) { return s.localMutationRows.get(key) || ''; }
    }
  `],
  ['w76:wire', `
    export class ResourceRow { data() { return {}; } }
    export const Wire = {
      text: (o, k) => (o && typeof o[k] === 'string' ? o[k] : ''),
      bool: (o, k, d = false) => (o && typeof o[k] === 'boolean' ? o[k] : d),
      number: (o, k, d = 0) => (o && typeof o[k] === 'number' && Number.isFinite(o[k]) ? o[k] : d),
      object: (o, k) => (o && typeof o[k] === 'object' && !Array.isArray(o[k]) ? o[k] : undefined),
      rows: (o, k) => (o && Array.isArray(o[k]) ? o[k] : []),
      record: (o) => (o && typeof o === 'object' ? o : {}),
      has: (o, k) => Boolean(o && Object.prototype.hasOwnProperty.call(o, k)),
      parse: (s) => JSON.parse(s)
    };
  `]
]);

globalThis.__w76 = w76;

registerHooks({
  resolve(specifier, context, next) {
    if (moduleMap.has(specifier)) {
      return { url: 'w76-mod:' + specifier, shortCircuit: true };
    }
    if (specifier.endsWith('/design/Strings')) {
      return { url: 'w76-mod:w76:strings', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/PersonaWorkSchedulerAbility.ets') && specifier === '../platform/LocalStore') {
      return { url: 'w76-mod:w76:local-store', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/NativeLiveView.ets') && specifier === '../models/Wire') {
      return { url: 'w76-mod:w76:wire', shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (/\.(?:ets|ts)$/.test(base.pathname)) return { url: base.href, shortCircuit: true };
      const tsUrl = new URL(base.href + '.ts');
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      const etsUrl = new URL(base.href + '.ets');
      if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w76-mod:')) {
      const key = url.slice('w76-mod:'.length);
      return { format: 'module', shortCircuit: true, source: moduleMap.get(key) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/^@ObservedV2\s*$/gm, '')
        .replace(/^(\s*)@Trace\s+/gm, '$1')
        .replace(/^@Concurrent\s*$/gm, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const {
  MAX_MEETING_ROLLOVER_ENTRIES,
  MEETING_LIVE_VIEW_ID,
  MEETING_ROLLOVER_HORIZON_MS,
  emptyMeetingLiveState,
  nextMeetingScheduleTransitionDelayMs,
  normalizeMeetingRolloverSchedule
} = await import('../entry/src/main/ets/core/FleetLiveState.ts');
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const {
  WIDGET_MAX_UPCOMING_MEETINGS,
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  buildWidgetCardsSnapshot,
  parseWidgetCardsSnapshot,
  reconcileWidgetMeetingAtTime,
  serializeWidgetCardsSnapshot
} = await import('../entry/src/main/ets/core/WidgetCards.ts');
const {
  WIDGET_STORE_BG_HEALTH_KEY,
  WORK_SCHEDULER_MAX_CYCLE_MS,
  WORK_SCHEDULER_MAX_MUTATION_SCAN,
  WORK_SCHEDULER_MIN_CYCLE_MS,
  computeAdaptiveWorkCycleMs,
  parseWorkSchedulerHealth,
  recordWorkSchedulerOutcome,
  serializeWorkSchedulerHealth,
  shouldSkipBackgroundRefresh
} = await import('../entry/src/main/ets/core/WorkSchedulerPolicy.ts');
const { NativeWorkSchedulerController, buildWidgetRefreshWorkInfo } =
  await import('../entry/src/main/ets/platform/NativeWorkScheduler.ets');
const { default: PersonaWorkSchedulerAbility } =
  await import('../entry/src/main/ets/workscheduler/PersonaWorkSchedulerAbility.ets');
const { widgetSharedStore, WIDGET_SHARED_DB_NAME } =
  await import('../entry/src/main/ets/platform/WidgetSharedStore.ets');
const {
  PushDedupeCache,
  classifyPushIntent,
  containsSensitivePushSecret,
  normalizePushBadgeNumber,
  sanitizePushDisplayText,
  sanitizePushLink,
  sanitizePushRouteField
} = await import('../entry/src/main/ets/core/PushNotificationPolicy.ts');
const { NativePushKit, parsePushPayload } =
  await import('../entry/src/main/ets/platform/NativePushKit.ets');
const { default: PersonaRemoteNotificationAbility } =
  await import('../entry/src/main/ets/push/PersonaRemoteNotificationAbility.ets');
const {
  BACKUP_MANIFEST_FILENAME,
  BACKUP_MANIFEST_MAX_BYTES,
  BACKUP_MANIFEST_TMP_FILENAME,
  BACKUP_SAFE_PREF_STORES,
  isAllowlistedBackupStore,
  isSafeBackupRelativePath,
  isSensitiveBackupKey,
  parseAndValidateBackupManifestForRestore,
  resolveSafeBackupFilePath,
  sanitizeBackupManifestForExport
} = await import('../entry/src/main/ets/core/BackupMigrationPolicy.ts');
const { default: EntryBackupAbility } =
  await import('../entry/src/main/ets/entrybackupability/EntryBackupAbility.ets');
const {
  MAX_DAILY_ACTIVE_MINUTES,
  MAX_DAILY_CALORIES_KCAL,
  MAX_DAILY_PROTEIN_GRAMS,
  MAX_DAILY_STEPS,
  MAX_DAILY_WATER_ML,
  MAX_DAILY_WORKOUT_COUNT,
  buildHealthKitDailySummary,
  dedupeAndSortWatchedSamples,
  isDemoHealthScope,
  isHealthSnapshotRefreshDue,
  isValidHealthCalendarDate,
  normalizeDailyActivitySample,
  sanitizeHealthScopeKey,
  toHealthKitWorkoutPayload
} = await import('../entry/src/main/ets/core/HealthKitBridge.ts');
const { nativeHealthSync } = await import('../entry/src/main/ets/platform/NativeHealthSync.ets');

function withFakeTimers(startMs, fn) {
  const origNow = Date.now;
  const origSet = globalThis.setTimeout;
  const origClear = globalThis.clearTimeout;
  let fakeNow = startMs;
  let nextId = 1;
  const timers = new Map();
  Date.now = () => fakeNow;
  globalThis.setTimeout = (cb, delay = 0) => {
    const id = nextId++;
    timers.set(id, { cb, at: fakeNow + Math.max(0, delay) });
    return id;
  };
  globalThis.clearTimeout = (id) => { timers.delete(id); };
  const flushMicro = async () => {
    for (let i = 0; i < 8; i++) await Promise.resolve();
  };
  const advanceBy = async (deltaMs) => {
    const target = fakeNow + deltaMs;
    let safety = 0;
    while (safety++ < 50) {
      let dueId = null;
      let dueAt = Infinity;
      for (const [id, entry] of timers.entries()) {
        if (entry.at <= target && entry.at < dueAt) {
          dueAt = entry.at;
          dueId = id;
        }
      }
      if (dueId === null) break;
      fakeNow = dueAt;
      const entry = timers.get(dueId);
      timers.delete(dueId);
      entry.cb();
      await flushMicro();
    }
    fakeNow = target;
    await flushMicro();
  };
  return Promise.resolve().then(() => fn({ getNow: () => fakeNow, advanceBy, timers })).finally(() => {
    Date.now = origNow;
    globalThis.setTimeout = origSet;
    globalThis.clearTimeout = origClear;
  });
}

function resetW76() {
  w76.liveViews.clear();
  w76.liveStarted = [];
  w76.liveUpdated = [];
  w76.liveStopped = [];
  w76.workStarted = [];
  w76.workStopped = [];
  w76.walTables.clear();
  w76.localMutationRows.clear();
  w76.formUpdates = [];
  w76.formErrorsById.clear();
  w76.prefStores.clear();
  w76.fsFiles.clear();
  w76.fsOpenMap.clear();
  w76.healthAuthorized = true;
  w76.healthDailySamples = [];
  w76.healthWorkouts = [];
  widgetSharedStore.resetForTests();
  nativeHealthSync.resetMemoryCache();
}

// ---------------------------------------------------------------------------
// 1. Multi-Meeting Rollover (Wave 72 P2-R20-01)
// ---------------------------------------------------------------------------
test('Multi-meeting rollover normalizes schedule, fails closed on conflicts, and caps entries', () => {
  const base = 1_790_000_000_000;
  const entries = [
    { id: 'm-ended', title: 'Old', provider: 'Zoom', startMs: base - 7_200_000, endMs: base - 1000, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-allday', title: 'Holiday', provider: '', startMs: base, endMs: base + 86_400_000, allDay: true, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-far', title: 'Tomorrow', provider: 'Zoom', startMs: base + MEETING_ROLLOVER_HORIZON_MS + 60_000, endMs: base + MEETING_ROLLOVER_HORIZON_MS + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-dup', title: 'DupSecret', provider: 'Zoom', startMs: base + 1000, endMs: base + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-dup', title: 'DupSecret', provider: 'Zoom', startMs: base + 5_000, endMs: base + 4_000_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
  ];
  for (let i = 0; i < 20; i++) {
    entries.push({
      id: `m-extra-${i}`,
      title: `Extra ${i}`,
      provider: 'Feishu',
      startMs: base + 10_000 + i * 60_000,
      endMs: base + 70_000 + i * 60_000,
      allDay: false,
      autoJoinEnabled: false,
      isPrivate: false
    });
  }
  const normalized = normalizeMeetingRolloverSchedule(entries, base);
  assert.equal(normalized.length, MAX_MEETING_ROLLOVER_ENTRIES);
  assert.ok(!normalized.some((e) => e.id === 'm-ended' || e.id === 'm-allday' || e.id === 'm-far'));
  assert.equal(normalized.find((e) => e.id === 'm-dup')?.isPrivate, true, 'duplicate-ID privacy conflict must fail closed');
  assert.equal(nextMeetingScheduleTransitionDelayMs(emptyMeetingLiveState(false), [], base), -1);
});

test('NativeLiveView rolls over back-to-back, overlapping, and gap meetings without network sync', async () => {
  const base = 1_790_000_000_000;
  await withFakeTimers(base, async ({ advanceBy, timers }) => {
    // 1a. Back-to-back: A ends at +30m, B starts at +30m and ends at +60m
    resetW76();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    await lv.syncMeetingsFromSchedule([
      { id: 'm-a', title: 'Standup A', provider: 'Zoom', startMs: base - 60_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'm-b', title: 'Design B', provider: 'Feishu', startMs: base + 30 * 60_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    assert.equal(lv.meetingState.meetingId, 'm-a');
    await advanceBy(30 * 60_000);
    assert.equal(lv.meetingActive, true);
    assert.equal(lv.meetingState.meetingId, 'm-b');
    assert.equal(lv.meetingState.phase, 'live');
    assert.match(JSON.stringify(w76.liveViews.get(MEETING_LIVE_VIEW_ID)), /Design B/);

    // 1b. Overlapping: A (0..+60m), B starts at +15m -> preempts to B at +15m
    resetW76();
    timers.clear();
    const lvOv = new NativeLiveView();
    lvOv.enabled = true;
    lvOv.lockDetails = true;
    await lvOv.syncMeetingsFromSchedule([
      { id: 'ov-a', title: 'Long A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'ov-b', title: 'Private Overlap B', provider: 'Teams', startMs: base + 15 * 60_000, endMs: base + 45 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
    ], base, 'hub-a', 'mgr-a');
    assert.equal(lvOv.meetingState.meetingId, 'ov-a');
    await advanceBy(15 * 60_000);
    assert.equal(lvOv.meetingState.meetingId, 'ov-b');
    assert.equal(lvOv.meetingState.lockDetails, false, 'private rollover meeting must be redacted');
    assert.doesNotMatch(JSON.stringify(w76.liveViews.get(MEETING_LIVE_VIEW_ID)), /Private Overlap B|Teams/);

    // 1c. Gap rollover: A ends at +10m, B starts at +90m -> stops at +10m, wakes at +30m (60m before B)
    resetW76();
    timers.clear();
    const lvGap = new NativeLiveView();
    lvGap.enabled = true;
    lvGap.lockDetails = true;
    await lvGap.syncMeetingsFromSchedule([
      { id: 'gap-a', title: 'Quick A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 10 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'gap-b', title: 'Later B', provider: 'Feishu', startMs: base + 90 * 60_000, endMs: base + 120 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    await advanceBy(10 * 60_000);
    assert.equal(lvGap.meetingActive, false, 'gap should end LiveView until upcoming window');
    assert.equal(timers.size, 1, 'wake timer must be armed for gap meeting');
    await advanceBy(20 * 60_000);
    assert.equal(lvGap.meetingActive, true);
    assert.equal(lvGap.meetingState.meetingId, 'gap-b');
    assert.equal(lvGap.meetingState.phase, 'upcoming');

    // 1d. Explicit stopNow cancels rollover wake timer (zero ghost resurrection)
    await lvGap.stopMeeting('hub-a');
    await advanceBy(70 * 60_000);
    assert.equal(lvGap.meetingActive, false, 'stopped hub must never resurrect via rollover timer');
  });
});

test('WidgetCards persists bounded redacted upcomingMeetings and rolls over cleanly', () => {
  const base = 1_790_000_000_000;
  const snap = buildWidgetCardsSnapshot({
    profileId: 'h1',
    managerId: 'm1',
    nowMs: base,
    meetings: [
      { id: 'w-a', title: 'Morning Standup', provider: 'Zoom', startMs: base - 10_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'w-b', title: 'Confidential 1:1', provider: 'Teams', startMs: base + 30 * 60_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: true },
      { id: 'w-c', title: 'token=sk-secretvalue123456', provider: 'Zoom', startMs: base + 60 * 60_000, endMs: base + 90 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'w-d', title: 'Demo Sync', provider: 'Feishu', startMs: base + 90 * 60_000, endMs: base + 120 * 60_000, allDay: false, autoJoinEnabled: true, isPrivate: false },
      { id: 'w-e', title: 'Overflow', provider: 'Zoom', startMs: base + 150 * 60_000, endMs: base + 180 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ]
  });
  assert.equal(snap.upcomingMeetings.length, WIDGET_MAX_UPCOMING_MEETINGS);
  const rawJson = serializeWidgetCardsSnapshot(snap);
  assert.doesNotMatch(rawJson, /Confidential 1:1|sk-secretvalue123456/);
  const parsed = parseWidgetCardsSnapshot(rawJson);
  const afterA = reconcileWidgetMeetingAtTime(parsed, base + 31 * 60_000);
  assert.equal(afterA.nextMeetingId, 'w-b');
  assert.equal(afterA.nextMeetingPhase, 'live');
  assert.equal(afterA.nextMeetingRedacted, true);

  // Backward compatible with legacy snapshots omitting upcomingMeetings
  const legacyObj = JSON.parse(rawJson);
  delete legacyObj.upcomingMeetings;
  const legacyParsed = parseWidgetCardsSnapshot(JSON.stringify(legacyObj));
  assert.deepEqual(legacyParsed.upcomingMeetings, []);
  assert.equal(reconcileWidgetMeetingAtTime(legacyParsed, base + 31 * 60_000).nextMeetingPhase, 'none');
});

// ---------------------------------------------------------------------------
// 2. WorkScheduler 2.0
// ---------------------------------------------------------------------------
test('WorkScheduler 2.0 adapts cycle, enforces cooldown/clock-skew, caps scans, and rolls widget meetings', async () => {
  resetW76();
  assert.equal(computeAdaptiveWorkCycleMs({ baseCycleMs: 30 * 60_000, hasPendingWork: true }), WORK_SCHEDULER_MIN_CYCLE_MS);
  assert.equal(computeAdaptiveWorkCycleMs({ baseCycleMs: 30 * 60_000, consecutiveFailures: 2 }), 120 * 60_000);
  assert.equal(computeAdaptiveWorkCycleMs({ baseCycleMs: 30 * 60_000, lowBattery: true }), 60 * 60_000);
  assert.equal(computeAdaptiveWorkCycleMs({ baseCycleMs: 99 * 60 * 60_000, consecutiveFailures: 8, lowBattery: true }), WORK_SCHEDULER_MAX_CYCLE_MS);

  const now = 1_790_000_000_000;
  assert.equal(shouldSkipBackgroundRefresh({ lastSuccessAt: now - 60_000, nowMs: now }), true);
  assert.equal(shouldSkipBackgroundRefresh({ lastSuccessAt: now + 60_000, nowMs: now }), false, 'backward clock skew must not skip');
  assert.equal(shouldSkipBackgroundRefresh({ lastSuccessAt: now - 60_000, nowMs: now, meetingNeedsRollover: true }), false);

  const ctx = { applicationInfo: { name: 'com.example.persona.harmony' } };
  const workInfo = buildWidgetRefreshWorkInfo(ctx, 30 * 60_000, { lowBattery: true });
  assert.equal(workInfo.batteryStatus, 1);
  assert.equal(workInfo.storageRequest, 1);
  assert.equal(workInfo.repeatCycleTime, 60 * 60_000);

  // Seed > MAX_MUTATION_SCAN unknown mutations -> capped cleanly at 256
  for (let i = 0; i < WORK_SCHEDULER_MAX_MUTATION_SCAN + 40; i++) {
    w76.localMutationRows.set(`mutations:h1:p:op-${i}`, '{"state":"unknown"}');
  }
  const snap = buildWidgetCardsSnapshot({ profileId: 'h1', managerId: 'p', nowMs: now });
  await widgetSharedStore.putMany(ctx, {
    [WIDGET_STORE_CARDS_KEY]: serializeWidgetCardsSnapshot(snap),
    [WIDGET_STORE_SNAPSHOT_KEY]: JSON.stringify({ openTodos: 0 }),
    [WIDGET_STORE_FORM_IDS_KEY]: JSON.stringify(['f1']),
    [WIDGET_STORE_FORM_DIMS_KEY]: JSON.stringify({ f1: '2*4' }),
    [WIDGET_STORE_FORM_NAMES_KEY]: JSON.stringify({ f1: 'AgentsPulseWidget' })
  });
  const ability = new PersonaWorkSchedulerAbility();
  ability.context = ctx;
  assert.equal(await ability.runBackgroundMaintenance(), 1);
  assert.equal(w76.formUpdates[0].data.reconcilePendingCount, WORK_SCHEDULER_MAX_MUTATION_SCAN);

  // Cooldown skip when no pending work and no meeting rollover
  w76.localMutationRows.clear();
  const prevHealth = recordWorkSchedulerOutcome(parseWorkSchedulerHealth(''), { nowMs: Date.now(), ok: true, refreshedForms: 1 });
  await widgetSharedStore.putMany(ctx, { [WIDGET_STORE_BG_HEALTH_KEY]: serializeWorkSchedulerHealth(prevHealth) });
  w76.formUpdates = [];
  assert.equal(await ability.runBackgroundMaintenance(), 0);
  assert.equal(w76.formUpdates.length, 0);

  // Failure streak increments when all forms hit transient errors
  w76.formErrorsById.set('f1', Object.assign(new Error('ipc'), { code: 16500060 }));
  await widgetSharedStore.putMany(ctx, { [WIDGET_STORE_BG_HEALTH_KEY]: serializeWorkSchedulerHealth({ ...prevHealth, lastSuccessAt: 0 }) });
  assert.equal(await ability.runBackgroundMaintenance(), 0);
  const scheduler = new NativeWorkSchedulerController();
  const healthAfterFail = await scheduler.readBackgroundHealth(ctx);
  assert.equal(healthAfterFail.consecutiveFailures, 1);
  await scheduler.clearOnForget('h1', ctx, true);
  assert.equal((await scheduler.readBackgroundHealth(ctx)).consecutiveFailures, 0);
});

// ---------------------------------------------------------------------------
// 3. PushKit 2.0
// ---------------------------------------------------------------------------
test('PushKit 2.0 redacts secrets, blocks unsafe links, classifies silent invalidations, and dedupes', async () => {
  assert.equal(containsSensitivePushSecret('Bearer eyJhbGciOiJIUzI1NiJ9.abcdef1234'), true);
  assert.equal(containsSensitivePushSecret('ghp_1234567890abcdef'), true);
  assert.equal(containsSensitivePushSecret('-----BEGIN PRIVATE KEY-----'), true);
  assert.equal(containsSensitivePushSecret('token%3Dsk-1234567890abcdef'), true);
  assert.equal(sanitizePushDisplayText('B\u200be\u200bar\u200ber secret_token_12345', 'Safe Title', 120), 'Safe Title');
  assert.equal(sanitizePushLink('javascript:alert(1)'), '');
  assert.equal(sanitizePushLink('https://evil.example/phish'), '');
  assert.equal(sanitizePushLink('//evil.example/phish'), '');
  assert.equal(sanitizePushLink('/meetings/../admin'), '');
  assert.equal(sanitizePushLink('/meetings?token=secret123'), '');
  assert.equal(sanitizePushLink('/meetings'), '/meetings');
  assert.equal(sanitizePushLink('persona://open?tab=inbox'), 'persona://open?tab=inbox');
  assert.equal(sanitizePushRouteField('ok_id-1', 64), 'ok_id-1');
  assert.equal(sanitizePushRouteField('../bad', 64), '');
  assert.equal(normalizePushBadgeNumber(5), 5);
  assert.equal(normalizePushBadgeNumber(-1), undefined);
  assert.equal(normalizePushBadgeNumber(1000), undefined);
  assert.equal(normalizePushBadgeNumber(NaN), undefined);

  const ext = new PersonaRemoteNotificationAbility();
  ext.context = {
    resourceManager: {
      getStringByNameSync(name) {
        if (name === 'push_remote_notification_title') return 'Persona Safe';
        if (name === 'push_remote_notification_body') return 'Open Persona for details';
        return '';
      }
    }
  };
  const redactedContent = await ext.onReceiveMessage({
    type: 'DEFAULT',
    data: JSON.stringify({
      title: 'Alert: sk-secretvalue1234567890',
      body: 'password=hunter2',
      link: 'javascript:alert(1)',
      badge: 7
    })
  });
  assert.equal(redactedContent.title, 'Persona Safe');
  assert.equal(redactedContent.text, 'Open Persona for details');
  assert.equal(redactedContent.wantAgent.parameters.link, undefined);
  assert.equal(redactedContent.badgeNumber, 7);

  const parsedInv = parsePushPayload('BACKGROUND', {
    type: 'BACKGROUND',
    data: JSON.stringify({ type: 'meetings_updated', profile: 'hub-1', related_key: 'rel-1' })
  });
  assert.equal(parsedInv.actionKind, 'silent_invalidate');
  assert.equal(parsedInv.silent, true);
  assert.equal(parsedInv.invalidationScope, 'meetings');
  assert.equal(classifyPushIntent({ channel: 'DEFAULT', kind: 'swarm_updated', hasFleet: false, hasSessionRoute: false }).invalidationScope, 'swarm');

  // Dedupe cache handles duplicates, expiry, and backward clock skew
  const cache = new PushDedupeCache(8);
  assert.equal(cache.isDuplicateAndRecord('k1', 10_000, 5_000), false);
  assert.equal(cache.isDuplicateAndRecord('k1', 12_000, 5_000), true);
  assert.equal(cache.isDuplicateAndRecord('k1', 16_000, 5_000), false);
  assert.equal(cache.isDuplicateAndRecord('k1', 5_000, 5_000), false, 'clock skew must treat old entry as stale');

  const push = new NativePushKit();
  const seen = [];
  await push.initialize({}, { onMessage: (m) => seen.push(m) });
  push.handleIncoming('DEFAULT', { data: JSON.stringify({ message_id: 'dup-1', title: 'Hi' }) }, 1000);
  push.handleIncoming('DEFAULT', { data: JSON.stringify({ message_id: 'dup-1', title: 'Hi' }) }, 2000);
  push.handleIncoming('DEFAULT', { data: JSON.stringify({ message_id: 'dup-2', title: 'Hi2' }) }, 2500);
  assert.equal(seen.length, 2);
  push.shutdown();

  // Structural check for EntryAbility scope fencing & demo guard
  const entrySrc = readFileSync(new URL('../entry/src/main/ets/entryability/EntryAbility.ets', import.meta.url), 'utf8');
  assert.ok(entrySrc.includes('if (this.destroyed || client.demo) return;'));
  assert.ok(entrySrc.includes("message.actionKind === 'silent_invalidate'"));
  assert.ok(entrySrc.includes('message.profile !== client.profile.id'));
});

// ---------------------------------------------------------------------------
// 4. Privacy-Safe Backup & Restore Migration
// ---------------------------------------------------------------------------
test('BackupMigrationPolicy & EntryBackupAbility enforce allowlist, secret scrubbing, and path safety', async () => {
  resetW76();
  const backupCfg = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/profile/backup_config.json', import.meta.url), 'utf8'));
  assert.equal(backupCfg.allowToBackupRestore, true);
  assert.ok(backupCfg.excludes.some((p) => p.includes('/database/')));
  assert.ok(backupCfg.excludes.some((p) => p.includes('attachments')));
  assert.ok(backupCfg.excludes.some((p) => p.includes('recordings')));
  assert.ok(backupCfg.excludes.some((p) => p.includes('persona_health_kit_sync')));

  const moduleJson = JSON.parse(readFileSync(new URL('../entry/src/main/module.json5', import.meta.url), 'utf8'));
  const backupExt = moduleJson.module.extensionAbilities.find((e) => e.name === 'EntryBackupAbility');
  assert.ok(backupExt);
  assert.equal(backupExt.type, 'backup');
  assert.equal(backupExt.exported, false);

  assert.equal(isAllowlistedBackupStore('persona_phone_text_size'), true);
  assert.equal(isAllowlistedBackupStore('persona_health_kit_sync'), false);
  assert.equal(isSafeBackupRelativePath(BACKUP_MANIFEST_FILENAME), true);
  assert.equal(isSafeBackupRelativePath('../escape.json'), false);
  assert.equal(isSafeBackupRelativePath('%2e%2e/escape.json'), false);
  assert.equal(resolveSafeBackupFilePath('/data/backup', BACKUP_MANIFEST_FILENAME), `/data/backup/${BACKUP_MANIFEST_FILENAME}`);
  assert.equal(resolveSafeBackupFilePath('/data/backup', '../x'), '');
  assert.equal(isSensitiveBackupKey('api_token'), true);
  assert.equal(isSensitiveBackupKey('__proto__'), true);
  assert.equal(isSensitiveBackupKey('font_choice'), false);

  // Reject oversized & unsupported version & prototype pollution manifests
  assert.equal(parseAndValidateBackupManifestForRestore('{"version":2,"stores":{}}').reason, 'unsupported_version');
  assert.equal(parseAndValidateBackupManifestForRestore('{"__proto__":{},"version":1,"stores":{}}').reason, 'forbidden_key');
  assert.equal(parseAndValidateBackupManifestForRestore('x'.repeat(BACKUP_MANIFEST_MAX_BYTES + 1)).reason, 'manifest_too_large');

  const exported = sanitizeBackupManifestForExport({
    persona_phone_text_size: { choice: 'large', device_token: 'secret-1', sneaky: 'Bearer abcdefgh12345' },
    persona_health_kit_sync: { opt_in: true }
  }, 1_790_000_000_000, 100);
  assert.equal(exported.exportedStores, 1);
  assert.equal(exported.exportedKeys, 1);
  assert.equal(exported.skippedKeys, 3);
  assert.equal(exported.manifest.stores.persona_phone_text_size.choice, 'large');

  // End-to-end EntryBackupAbility backup + restore + release
  w76.prefStores.set('persona_phone_text_size', new Map([['choice', 'large'], ['auth_token', 'sk-secret']]));
  w76.prefStores.set('persona_health_kit_sync', new Map([['opt_in', true]]));
  const backupAbility = new EntryBackupAbility();
  backupAbility.context = { backupDir: '/sandbox/backup' };
  const bRes = JSON.parse(await backupAbility.onBackupEx(''));
  assert.equal(bRes[0].errorCode, '0');
  const manifestPath = `/sandbox/backup/${BACKUP_MANIFEST_FILENAME}`;
  assert.ok(w76.fsFiles.has(manifestPath));
  assert.doesNotMatch(w76.fsFiles.get(manifestPath), /sk-secret|auth_token|persona_health_kit_sync/);

  // Restore into fresh prefs
  w76.prefStores.clear();
  const rRes = JSON.parse(await backupAbility.onRestoreEx({ code: 100 }, ''));
  assert.equal(rRes[0].errorCode, '0');
  assert.equal(w76.prefStores.get('persona_phone_text_size')?.get('choice'), 'large');
  assert.equal(w76.prefStores.has('persona_health_kit_sync'), false);

  w76.fsFiles.set(`/sandbox/backup/${BACKUP_MANIFEST_TMP_FILENAME}`, 'stale');
  await backupAbility.onRelease(1);
  assert.equal(w76.fsFiles.has(`/sandbox/backup/${BACKUP_MANIFEST_TMP_FILENAME}`), false);
});

// ---------------------------------------------------------------------------
// 5. HealthKit Wearable Polish
// ---------------------------------------------------------------------------
test('HealthKitBridge & NativeHealthSync validate dates, clamp spikes, reject negatives, and isolate demo', async () => {
  resetW76();
  assert.equal(isValidHealthCalendarDate('2024-02-29'), true);
  assert.equal(isValidHealthCalendarDate('2026-02-29'), false);
  assert.equal(isValidHealthCalendarDate('2026-13-01'), false);
  assert.equal(isValidHealthCalendarDate('2026-06-15'), true);

  const clamped = buildHealthKitDailySummary({
    date: '2026-02-30',
    steps: 9_999_999,
    calories: 999_999,
    activeMinutes: 5_000,
    workoutCount: 200,
    waterMl: 50_000,
    proteinGrams: 5_000,
    updatedAt: Date.UTC(2026, 5, 10)
  });
  assert.equal(clamped.date, '2026-06-10');
  assert.equal(clamped.steps, MAX_DAILY_STEPS);
  assert.equal(clamped.calories, MAX_DAILY_CALORIES_KCAL);
  assert.equal(clamped.activeMinutes, MAX_DAILY_ACTIVE_MINUTES);
  assert.equal(clamped.workoutCount, MAX_DAILY_WORKOUT_COUNT);
  assert.equal(clamped.waterMl, MAX_DAILY_WATER_ML);
  assert.equal(clamped.proteinGrams, MAX_DAILY_PROTEIN_GRAMS);

  assert.equal(toHealthKitWorkoutPayload(1, 0, 100, 1_000, 1_000 + 25 * 3_600_000), undefined);
  assert.equal(toHealthKitWorkoutPayload(1, 100_000_000, 999_999, 1_000, 2_000)?.durationMin, MAX_DAILY_ACTIVE_MINUTES);

  assert.equal(isHealthSnapshotRefreshDue(10_000, 5_000, 60_000), true, 'backward clock skew triggers refresh');
  assert.equal(isHealthSnapshotRefreshDue(10_000, 20_000, 60_000), false);
  assert.equal(isDemoHealthScope('demo'), true);
  assert.equal(isDemoHealthScope('demo:hub1'), true);
  assert.equal(isDemoHealthScope('hub1'), false);
  assert.equal(sanitizeHealthScopeKey(' hub\u0000-1 '), 'hub-1');

  const neg = normalizeDailyActivitySample({ step: -50, distance: NaN, calorie: -100 });
  assert.equal(neg.hasValidMetric, false);
  const pos = normalizeDailyActivitySample({ step: 1200, distance: 800, calorie: 45_000 });
  assert.equal(pos.steps, 1200);
  assert.equal(pos.caloriesKcal, 45);

  const deduped = dedupeAndSortWatchedSamples([
    { id: 's1', endMs: 100, json: { v: 1 } },
    { id: 's1', endMs: 200, json: { v: 2 } },
    { id: 's2', endMs: 150, json: { v: 3 } }
  ]);
  assert.deepEqual(deduped.map((x) => [x.id, x.endMs]), [['s2', 150], ['s1', 200]]);

  // Demo isolation & negative sample filtering in NativeHealthSync
  const backingMap = new Map();
  const backing = {
    async get(k) { return backingMap.get(k) || ''; },
    async put(k, v) { backingMap.set(k, v); },
    async remove(k) { backingMap.delete(k); }
  };
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 2000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-01': { steps: 5000 } } }, 'demo');
  assert.equal(await nativeHealthSync.loadSummarySnapshot(backing, 'demo'), undefined);

  // Monotonic merge preserves newer asOfMs & day row
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 5000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-01': { steps: 8000 } } }, 'hub-a');
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 3000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-01': { steps: 100 }, '2026-05-31': { steps: 4000 } } }, 'hub-a');
  const merged = await nativeHealthSync.loadSummarySnapshot(backing, 'hub-a');
  assert.equal(merged.asOfMs, 5000);
  assert.equal(merged.rows['2026-06-01'].steps, 8000);
  assert.equal(merged.rows['2026-05-31'].steps, 4000);

  // Oversized single sample clears samples instead of dropping the update
  await nativeHealthSync.saveWatchedSampleSnapshot(backing, 'hr', {
    asOfMs: 6000,
    type: 'hr',
    samples: [{ id: 'big', endMs: 6000, json: { blob: 'x'.repeat(300 * 1024) } }]
  }, 'hub-a');
  assert.deepEqual((await nativeHealthSync.loadWatchedSampleSnapshot(backing, 'hr', 'hub-a')).samples, []);

  // syncDailySummary ignores negative wearable samples and respects isDemo
  w76.healthDailySamples = [
    { fields: { step: -500, calorie: -10_000 } },
    { fields: { step: 2500, calorie: 120_000 } }
  ];
  const demoRes = await nativeHealthSync.syncDailySummary({}, 0, 0, true);
  assert.equal(demoRes.state, 'unavailable');
  const realRes = await nativeHealthSync.syncDailySummary({}, 250, 20, false);
  assert.equal(realRes.state, 'ready');
  assert.equal(realRes.summary.steps, 2500);
  assert.equal(realRes.summary.calories, 120);

  // clearScopeData purges all scoped health keys
  await nativeHealthSync.saveWatchedTypes(backing, ['hr'], 'hub-a');
  await nativeHealthSync.clearScopeData(backing, 'hub-a');
  assert.equal(await nativeHealthSync.loadSummarySnapshot(backing, 'hub-a'), undefined);
  assert.deepEqual(await nativeHealthSync.loadWatchedTypes(backing, 'hub-a'), []);
  assert.equal(await nativeHealthSync.loadWatchedSampleSnapshot(backing, 'hr', 'hub-a'), undefined);
});
