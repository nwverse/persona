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
  liveUpdateErr: null,
  liveStartErr: null,
  liveStopErr: null,
  // WorkScheduler mock
  workStarted: [],
  workStopped: [],
  walTables: new Map(),
  localMutationRows: new Map(),
  localGetCalls: 0,
  localGetHook: null,
  formUpdates: [],
  formErrorsById: new Map(),
  // PushKit mock
  pushToken: 'w76-push-tok-123456',
  // Backup mock
  prefStores: new Map(),
  prefGetAllErrStores: new Set(),
  prefFlushErrStores: new Set(),
  fsFiles: new Map(),
  fsOpenSeq: 1,
  fsOpenMap: new Map(),
  fsWriteLimit: Infinity,
  fsFsyncErr: false,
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
        if (s.liveStartErr) throw s.liveStartErr;
        s.liveStarted.push(structuredClone(view));
        s.liveViews.set(view.id, structuredClone(view));
      },
      async updateLiveView(view) {
        if (s.liveUpdateErr) throw s.liveUpdateErr;
        s.liveUpdated.push(structuredClone(view));
        s.liveViews.set(view.id, structuredClone(view));
      },
      async stopLiveView(view) {
        if (s.liveStopErr) throw s.liveStopErr;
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
  ['@kit.ArkTS', `
    export const util = {
      TextEncoder: class {
        encodeInto(str) { return new TextEncoder().encode(str); }
      }
    };
  `],
  ['@kit.CoreFileKit', `
    const s = globalThis.__w76;
    export class BackupExtensionAbility {}
    export class BundleVersion {}
    export const fileIo = {
      OpenMode: { CREATE: 1, READ_WRITE: 2, TRUNC: 4 },
      openSync(path, _mode) {
        const fd = s.fsOpenSeq++;
        s.fsOpenMap.set(fd, { path, chunks: [] });
        return { fd };
      },
      writeSync(fd, content) {
        const h = s.fsOpenMap.get(fd);
        if (!h) throw new Error('bad_fd');
        const bytes = content instanceof ArrayBuffer
          ? new Uint8Array(content)
          : content instanceof Uint8Array
            ? content
            : new TextEncoder().encode(String(content));
        const take = Math.min(bytes.byteLength, s.fsWriteLimit);
        h.chunks.push(bytes.slice(0, take));
        return take;
      },
      fsyncSync(_fd) {
        if (s.fsFsyncErr) throw new Error('fsync_failed');
      },
      closeSync(file) {
        const h = s.fsOpenMap.get(file.fd);
        if (h) {
          const total = h.chunks.reduce((acc, c) => acc + c.byteLength, 0);
          const merged = new Uint8Array(total);
          let off = 0;
          for (const c of h.chunks) { merged.set(c, off); off += c.byteLength; }
          s.fsFiles.set(h.path, new TextDecoder().decode(merged));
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
          async getAll() {
            if (s.prefGetAllErrStores.has(name)) throw new Error('pref_read_err');
            return Object.fromEntries(m.entries());
          },
          async flush() {
            if (s.prefFlushErrStores.has(name)) throw new Error('pref_flush_err');
          }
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
      async get(key) {
        s.localGetCalls++;
        if (s.localGetHook) await s.localGetHook(key);
        return s.localMutationRows.get(key) || '';
      }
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
  normalizeMeetingRolloverSchedule,
  sameMeetingOccurrence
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
const { widgetSharedStore } =
  await import('../entry/src/main/ets/platform/WidgetSharedStore.ets');
const {
  PushDedupeCache,
  PushInvalidationCoordinator,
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
  isAllowlistedBackupKey,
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
  toHealthKitWorkoutPayload,
  utf8HealthByteLength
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
    for (let i = 0; i < 24; i++) await Promise.resolve();
  };
  const advanceBy = async (deltaMs) => {
    const target = fakeNow + deltaMs;
    let safety = 0;
    while (true) {
      let dueId = null;
      let dueAt = Infinity;
      for (const [id, entry] of timers.entries()) {
        if (entry.at <= target && entry.at < dueAt) {
          dueAt = entry.at;
          dueId = id;
        }
      }
      if (dueId === null) break;
      if (++safety > 50) {
        throw new Error(`fake_timer_loop_exceeded_50 at=${dueAt} target=${target}`);
      }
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
  w76.liveUpdateErr = null;
  w76.liveStartErr = null;
  w76.liveStopErr = null;
  w76.workStarted = [];
  w76.workStopped = [];
  w76.walTables.clear();
  w76.localMutationRows.clear();
  w76.localGetCalls = 0;
  w76.localGetHook = null;
  w76.formUpdates = [];
  w76.formErrorsById.clear();
  w76.prefStores.clear();
  w76.prefGetAllErrStores.clear();
  w76.prefFlushErrStores.clear();
  w76.fsFiles.clear();
  w76.fsOpenMap.clear();
  w76.fsWriteLimit = Infinity;
  w76.fsFsyncErr = false;
  w76.healthAuthorized = true;
  w76.healthDailySamples = [];
  w76.healthWorkouts = [];
  widgetSharedStore.resetForTests();
  nativeHealthSync.resetMemoryCache();
}

// ---------------------------------------------------------------------------
// 1. Multi-Meeting Rollover (Wave 72 P2-R20-01)
// ---------------------------------------------------------------------------
test('Multi-meeting rollover preserves current winner + future entries and fails closed on conflicts', () => {
  const base = 1_790_000_000_000;
  const entries = [
    { id: 'm-ended', title: 'Old', provider: 'Zoom', startMs: base - 7_200_000, endMs: base - 1000, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-allday', title: 'Holiday', provider: '', startMs: base, endMs: base + 86_400_000, allDay: true, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-far', title: 'Tomorrow', provider: 'Zoom', startMs: base + MEETING_ROLLOVER_HORIZON_MS + 60_000, endMs: base + MEETING_ROLLOVER_HORIZON_MS + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-dup', title: 'DupSecret', provider: 'Zoom', startMs: base + 1000, endMs: base + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-dup', title: 'DupSecret', provider: 'Zoom', startMs: base + 5_000, endMs: base + 4_000_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
  ];
  // 18 older simultaneous active meetings + 1 latest-starting winner + 1 near-future meeting
  for (let i = 0; i < 18; i++) {
    entries.push({
      id: `m-old-active-${i}`,
      title: `Old Active ${i}`,
      provider: 'Feishu',
      startMs: base - 3_600_000 + i * 1000,
      endMs: base + 3_600_000,
      allDay: false,
      autoJoinEnabled: false,
      isPrivate: false
    });
  }
  entries.push({
    id: 'm-winner',
    title: 'Current Winner',
    provider: 'Zoom',
    startMs: base - 10_000,
    endMs: base + 1_800_000,
    allDay: false,
    autoJoinEnabled: false,
    isPrivate: false
  });
  const normalized = normalizeMeetingRolloverSchedule(entries, base);
  assert.equal(normalized.length, MAX_MEETING_ROLLOVER_ENTRIES);
  assert.ok(normalized.some((e) => e.id === 'm-winner'), 'current winner must survive 16-entry cap');
  assert.ok(!normalized.some((e) => e.id === 'm-ended' || e.id === 'm-allday' || e.id === 'm-far'));
  assert.equal(normalized.find((e) => e.id === 'm-dup')?.isPrivate, true, 'duplicate-ID privacy conflict must fail closed');
  assert.equal(sameMeetingOccurrence({ meetingId: 'x', startsAtMs: 10 }, { meetingId: 'x', startsAtMs: 20 }), false);
  assert.equal(nextMeetingScheduleTransitionDelayMs(emptyMeetingLiveState(false), [], base), -1);
});

test('NativeLiveView handles back-to-back, same-ID overlap, failure backoff, gap wake recovery & armed stop', async () => {
  const base = 1_790_000_000_000;
  await withFakeTimers(base, async ({ advanceBy, timers }) => {
    // 1a. Back-to-back rollover A -> B
    resetW76();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    await lv.syncMeetingsFromSchedule([
      { id: 'm-a', title: 'Standup A', provider: 'Zoom', startMs: base - 60_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'm-b', title: 'Design B', provider: 'Feishu', startMs: base + 30 * 60_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    await advanceBy(30 * 60_000);
    assert.equal(lv.meetingState.meetingId, 'm-b');
    assert.equal(lv.meetingState.phase, 'live');
    assert.match(JSON.stringify(w76.liveViews.get(MEETING_LIVE_VIEW_ID)), /Design B/);

    // 1b. Same-ID overlapping occurrence preemption (Astra P1-02)
    resetW76();
    timers.clear();
    const lvSame = new NativeLiveView();
    lvSame.enabled = true;
    lvSame.lockDetails = true;
    await lvSame.syncMeetingsFromSchedule([
      { id: 'shared-id', title: 'Occurrence 1', provider: 'Zoom', startMs: base - 10_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'shared-id', title: 'Occurrence 2', provider: 'Feishu', startMs: base + 15 * 60_000, endMs: base + 45 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    assert.equal(lvSame.meetingState.startsAtMs, base - 10_000);
    await advanceBy(15 * 60_000);
    assert.equal(lvSame.meetingState.startsAtMs, base + 15 * 60_000, 'later occurrence with same ID must preempt');

    // 1c. Failed rollover uses bounded backoff (NO zero-delay loop) & recovers (Astra P1-01)
    resetW76();
    timers.clear();
    const lvFail = new NativeLiveView();
    lvFail.enabled = true;
    lvFail.lockDetails = true;
    await lvFail.syncMeetingsFromSchedule([
      { id: 'f-a', title: 'A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 10 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'f-b', title: 'B', provider: 'Feishu', startMs: base + 10 * 60_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    w76.liveUpdateErr = Object.assign(new Error('transient'), { code: 1003500099 });
    await advanceBy(10 * 60_000);
    assert.equal(lvFail.meetingState.meetingId, 'f-a');
    assert.equal(timers.size, 1);
    const retryDelay = [...timers.values()][0].at - (base + 10 * 60_000);
    assert.ok(retryDelay >= 5_000, `retry must back off >=5s, got ${retryDelay}ms`);
    w76.liveUpdateErr = null;
    await advanceBy(5_000);
    assert.equal(lvFail.meetingState.meetingId, 'f-b', 'retry must complete rollover to B');

    // 1d. Delayed cleanup recovery arms gap wake and publishes B (Astra P2-03)
    resetW76();
    timers.clear();
    const lvClean = new NativeLiveView();
    lvClean.enabled = true;
    lvClean.lockDetails = true;
    await lvClean.syncMeetingsFromSchedule([
      { id: 'c-a', title: 'Quick A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 10 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'c-b', title: 'Later B', provider: 'Feishu', startMs: base + 90 * 60_000, endMs: base + 120 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    w76.liveStopErr = Object.assign(new Error('stop_fail'), { code: 1003500099 });
    await advanceBy(10 * 60_000);
    assert.equal(lvClean.meetingActive, true, 'failed stop keeps cleanup pending');
    w76.liveStopErr = null;
    await advanceBy(5_000);
    assert.equal(lvClean.meetingActive, false, 'cleanup retry stops A');
    assert.equal(timers.size, 1, 'gap wake must arm after cleanup retry succeeds');
    // Failed first gap wake schedules 5s retry instead of stranding schedule (Astra P1-03)
    w76.liveStartErr = Object.assign(new Error('start_fail'), { code: 1003500099 });
    await advanceBy(19 * 60_000 + 55_000);
    assert.equal(lvClean.meetingActive, false);
    assert.equal(timers.size, 1, 'failed gap wake must arm retry timer');
    w76.liveStartErr = null;
    await advanceBy(5_000);
    assert.equal(lvClean.meetingActive, true);
    assert.equal(lvClean.meetingState.meetingId, 'c-b');

    // 1e. Stop while gap wake IS ARMED cancels wake timer (zero resurrection)
    resetW76();
    timers.clear();
    const lvStop = new NativeLiveView();
    lvStop.enabled = true;
    lvStop.lockDetails = true;
    await lvStop.syncMeetingsFromSchedule([
      { id: 's-a', title: 'Short A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 10 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 's-b', title: 'Future B', provider: 'Feishu', startMs: base + 90 * 60_000, endMs: base + 120 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    await advanceBy(10 * 60_000);
    assert.equal(lvStop.meetingActive, false);
    assert.equal(timers.size, 1, 'wake timer armed before stop');
    await lvStop.stopMeeting('hub-a');
    assert.equal(timers.size, 0, 'armed wake timer must be cancelled immediately');
    await advanceBy(80 * 60_000);
    assert.equal(lvStop.meetingActive, false, 'stopped hub must never resurrect via armed wake');
  });
});

test('WidgetCards reserves nearest future meeting and rolls over cleanly with backward compat', () => {
  const base = 1_790_000_000_000;
  const snap = buildWidgetCardsSnapshot({
    profileId: 'h1',
    managerId: 'm1',
    nowMs: base,
    meetings: [
      { id: 'ov-1', title: 'Old 1', provider: 'Zoom', startMs: base - 60_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'ov-2', title: 'Old 2', provider: 'Zoom', startMs: base - 50_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'ov-3', title: 'Old 3', provider: 'Zoom', startMs: base - 40_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'ov-win', title: 'Current Winner', provider: 'Zoom', startMs: base - 10_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'w-b', title: 'Confidential 1:1', provider: 'Teams', startMs: base + 30 * 60_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
    ]
  });
  assert.equal(snap.upcomingMeetings.length, WIDGET_MAX_UPCOMING_MEETINGS);
  assert.ok(snap.upcomingMeetings.some((m) => m.id === 'w-b'), 'nearest future meeting must be reserved');
  const rawJson = serializeWidgetCardsSnapshot(snap);
  assert.doesNotMatch(rawJson, /Confidential 1:1/);
  const parsed = parseWidgetCardsSnapshot(rawJson);
  const afterA = reconcileWidgetMeetingAtTime(parsed, base + 31 * 60_000);
  assert.equal(afterA.nextMeetingId, 'w-b');
  assert.equal(afterA.nextMeetingPhase, 'live');
  assert.equal(afterA.nextMeetingRedacted, true);

  const legacyObj = JSON.parse(rawJson);
  delete legacyObj.upcomingMeetings;
  const legacyParsed = parseWidgetCardsSnapshot(JSON.stringify(legacyObj));
  assert.deepEqual(legacyParsed.upcomingMeetings, []);
});

// ---------------------------------------------------------------------------
// 2. WorkScheduler 2.0
// ---------------------------------------------------------------------------
test('WorkScheduler 2.0 enforces adaptive scheduling, generation fencing, shared 256 cap & widget rollover', async () => {
  resetW76();
  const ctx = { applicationInfo: { name: 'com.example.persona.harmony' } };
  // No-options buildWidgetRefreshWorkInfo enforces max cycle too (Astra P3-01)
  assert.equal(buildWidgetRefreshWorkInfo(ctx, 99 * 3_600_000).repeatCycleTime, WORK_SCHEDULER_MAX_CYCLE_MS);
  assert.equal(computeAdaptiveWorkCycleMs({ baseCycleMs: 30 * 60_000, hasPendingWork: true }), WORK_SCHEDULER_MIN_CYCLE_MS);
  assert.equal(shouldSkipBackgroundRefresh({ lastSuccessAt: 1000, nowMs: 500 }), false);

  // Shared 256 budget across BOTH unknown (150) + pending (150) (Reviewer B P1 / Astra P2-05)
  for (let i = 0; i < 150; i++) {
    w76.localMutationRows.set(`mutations:h1:p:u-${i}`, '{"state":"unknown"}');
    w76.localMutationRows.set(`mutations:h1:p:p-${i}`, '{"state":"pending","confirmedPending":false}');
  }
  const now = Date.now();
  const snapWithMeeting = buildWidgetCardsSnapshot({
    profileId: 'h1',
    managerId: 'p',
    nowMs: now - 31 * 60_000,
    meetings: [
      { id: 'wm-a', title: 'Old Meeting', provider: 'Zoom', startMs: now - 40 * 60_000, endMs: now - 5 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'wm-b', title: 'Rolled Meeting B', provider: 'Feishu', startMs: now - 5 * 60_000, endMs: now + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ]
  });
  await widgetSharedStore.putMany(ctx, {
    [WIDGET_STORE_CARDS_KEY]: serializeWidgetCardsSnapshot(snapWithMeeting),
    [WIDGET_STORE_SNAPSHOT_KEY]: JSON.stringify({ openTodos: 0 }),
    [WIDGET_STORE_FORM_IDS_KEY]: JSON.stringify(['f-ok']),
    [WIDGET_STORE_FORM_DIMS_KEY]: JSON.stringify({ 'f-ok': '2*4' }),
    [WIDGET_STORE_FORM_NAMES_KEY]: JSON.stringify({ 'f-ok': 'TodosInteractiveWidget' })
  });
  const ability = new PersonaWorkSchedulerAbility();
  ability.context = ctx;
  assert.equal(await ability.runBackgroundMaintenance(), 1);
  assert.equal(w76.formUpdates[0].data.reconcilePendingCount, WORK_SCHEDULER_MAX_MUTATION_SCAN);
  assert.equal(w76.formUpdates[0].data.nextMeetingTitle, 'Rolled Meeting B', 'worker must deliver rolled meeting to FormKit');
  assert.equal(w76.localGetCalls, 106, 'shared budget: 150 unknown leaves exactly 106 pending reads');

  // Mixed failure: 1 permanent stale + 1 transient failure + 0 successes => consecutiveFailures increments (Astra P2-06)
  w76.localMutationRows.clear();
  w76.formUpdates = [];
  w76.formErrorsById.set('f-stale', Object.assign(new Error('not_exist'), { code: 16501001 }));
  w76.formErrorsById.set('f-tmp', Object.assign(new Error('ipc'), { code: 16500060 }));
  await widgetSharedStore.putMany(ctx, {
    [WIDGET_STORE_FORM_IDS_KEY]: JSON.stringify(['f-stale', 'f-tmp']),
    [WIDGET_STORE_FORM_DIMS_KEY]: JSON.stringify({ 'f-stale': '2*4', 'f-tmp': '2*4' }),
    [WIDGET_STORE_FORM_NAMES_KEY]: JSON.stringify({ 'f-stale': 'AgentsPulseWidget', 'f-tmp': 'AgentsPulseWidget' }),
    [WIDGET_STORE_BG_HEALTH_KEY]: serializeWorkSchedulerHealth(recordWorkSchedulerOutcome(parseWorkSchedulerHealth(''), { nowMs: 0, ok: true }))
  });
  assert.equal(await ability.runBackgroundMaintenance(), 0);
  const scheduler = new NativeWorkSchedulerController();
  const hFail = await scheduler.readBackgroundHealth(ctx);
  assert.equal(hFail.consecutiveFailures, 1);
  assert.equal(hFail.pendingDelivery, true, 'failed delivery stays pending to bypass cooldown');

  // Production scheduleAdaptiveRefresh consumes persisted failure streak (Astra P1-04)
  w76.workStarted = [];
  assert.equal(await scheduler.scheduleAdaptiveRefresh(ctx), true);
  assert.equal(w76.workStarted[0].repeatCycleTime, 60 * 60_000, 'failure streak=1 backs off 30m -> 60m');

  // Generation fencing: stop + restart cancels older pending run (Astra P1-05)
  let releaseOldScan;
  w76.localMutationRows.set('mutations:h1:p:slow', '{"state":"pending","confirmedPending":false}');
  w76.localGetHook = async () => {
    w76.localGetHook = null;
    await new Promise((r) => { releaseOldScan = r; });
  };
  w76.formUpdates = [];
  const oldRun = ability.runBackgroundMaintenance(1);
  ability.runGeneration = 1;
  await Promise.resolve();
  ability.onWorkStop({});
  const newRunGen = ++ability.runGeneration;
  assert.ok(newRunGen > 1);
  if (releaseOldScan) releaseOldScan();
  assert.equal(await oldRun, 0, 'cancelled run must abort after generation advances');
  assert.equal(w76.formUpdates.length, 0);

  await scheduler.clearOnForget('h1', ctx, true);
  assert.equal((await scheduler.readBackgroundHealth(ctx)).consecutiveFailures, 0);
});

// ---------------------------------------------------------------------------
// 3. PushKit 2.0
// ---------------------------------------------------------------------------
test('PushKit 2.0 enforces deep-link allowlist, ID grammar, silent suppression, badge 0 & invalidation coalescing', async () => {
  assert.equal(containsSensitivePushSecret('-----BEGIN PRIVATE KEY-----'), true);
  assert.equal(containsSensitivePushSecret('token%3Dsk-1234567890abcdef'), true);
  assert.equal(sanitizePushDisplayText('B\u200be\u200bar\u200ber secret_token_12345', 'Safe Title', 120), 'Safe Title');
  // Strict path allowlist (Reviewer B P1)
  assert.equal(sanitizePushLink('/admin'), '');
  assert.equal(sanitizePushLink('/settings/debug'), '');
  assert.equal(sanitizePushLink('/meetings'), '/meetings');
  assert.equal(sanitizePushLink('/inbox?id=1'), '/inbox?id=1');
  assert.equal(sanitizePushLink('persona://open?tab=inbox'), 'persona://open?tab=inbox');
  assert.equal(sanitizePushLink('persona://open?tab=admin'), '');
  assert.equal(sanitizePushLink('javascript:alert(1)'), '');
  // Strict identifier grammar (Reviewer B P2)
  assert.equal(sanitizePushRouteField('hub-1_a:b.c', 64), 'hub-1_a:b.c');
  assert.equal(sanitizePushRouteField('a/b', 64), '');
  assert.equal(sanitizePushRouteField('a?b=1', 64), '');
  assert.equal(sanitizePushRouteField('a b', 64), '');
  assert.equal(normalizePushBadgeNumber(0), 0);
  assert.equal(normalizePushBadgeNumber(1000), undefined);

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
  // Silent invalidation returns empty object (no visible notification!) (Reviewer B P1)
  const silentRes = await ext.onReceiveMessage({
    type: 'DEFAULT',
    data: JSON.stringify({ type: 'meetings_updated', profile: 'hub-1', title: 'Should Hide' })
  });
  assert.deepEqual(silentRes, {});

  // Badge 0 forwards setBadgeNumber=0 (Astra P2-10)
  const zeroBadgeRes = await ext.onReceiveMessage({
    type: 'DEFAULT',
    data: JSON.stringify({ title: 'Hello', body: 'World', badge: 0, link: '/admin' })
  });
  assert.equal(zeroBadgeRes.setBadgeNumber, 0);
  assert.equal(zeroBadgeRes.wantAgent.parameters.link, undefined);

  // Oversized UTF-8 payload fails closed instead of truncating JSON (Astra P3-02)
  const bigMultibyte = JSON.stringify({ title: '中'.repeat(25_000) });
  const bigParsed = parsePushPayload('DEFAULT', { data: bigMultibyte });
  assert.equal(bigParsed.rawData, '');
  assert.equal(bigParsed.title, '');

  // Behavioral PushInvalidationCoordinator test (Astra P1-06)
  await withFakeTimers(10_000, async ({ getNow, advanceBy, timers }) => {
    let active = true;
    let ready = false;
    let runs = 0;
    let shouldFail = false;
    const coord = new PushInvalidationCoordinator(3_000);
    const host = {
      isActive: () => active,
      isReady: () => ready,
      nowMs: () => getNow(),
      scheduleTimer: (cb, d) => globalThis.setTimeout(cb, d),
      cancelTimer: (h) => globalThis.clearTimeout(h),
      runRefresh: async () => {
        runs++;
        if (shouldFail) return false;
        return true;
      }
    };
    // Disconnected push retains pending
    coord.enqueue('meetings', host);
    assert.equal(coord.hasPending, true);
    assert.equal(runs, 0);
    // Reconnect flushes
    ready = true;
    coord.flush(host);
    await advanceBy(0);
    assert.equal(runs, 1);
    assert.equal(coord.hasPending, false);
    // Throttled push schedules trailing timer
    coord.enqueue('inbox', host);
    assert.equal(runs, 1);
    assert.equal(timers.size, 1);
    shouldFail = true;
    await advanceBy(3_000);
    assert.equal(runs, 2);
    assert.equal(coord.hasPending, true, 'failed refresh retains pending');
    // Retry on resume succeeds and clears pending
    shouldFail = false;
    await advanceBy(3_000);
    coord.flush(host);
    await advanceBy(0);
    assert.equal(runs, 3);
    assert.equal(coord.hasPending, false);
  });

  // Dedupe cache
  const cache = new PushDedupeCache(8);
  assert.equal(cache.isDuplicateAndRecord('k1', 10_000, 5_000), false);
  assert.equal(cache.isDuplicateAndRecord('k1', 12_000, 5_000), true);
  assert.equal(cache.isDuplicateAndRecord('k1', 5_000, 5_000), false);
  const push = new NativePushKit();
  const seen = [];
  await push.initialize({}, { onMessage: (m) => seen.push(m) });
  push.handleIncoming('DEFAULT', { data: JSON.stringify({ message_id: 'dup-1', title: 'Hi' }) }, 1000);
  push.handleIncoming('DEFAULT', { data: JSON.stringify({ message_id: 'dup-1', title: 'Hi' }) }, 2000);
  assert.equal(seen.length, 1);
  push.shutdown();
});

// ---------------------------------------------------------------------------
// 4. Privacy-Safe Backup & Restore Migration
// ---------------------------------------------------------------------------
test('BackupMigrationPolicy & EntryBackupAbility enforce positive keys, baseDir safety & failure reporting', async () => {
  resetW76();
  const backupCfg = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/profile/backup_config.json', import.meta.url), 'utf8'));
  assert.equal(backupCfg.allowToBackupRestore, true);
  assert.ok(backupCfg.excludes.some((p) => p.includes('/database/')));

  // baseDir traversal rejected (Reviewer B P2)
  assert.equal(resolveSafeBackupFilePath('/data/backup/../../outside', BACKUP_MANIFEST_FILENAME), '');
  assert.equal(resolveSafeBackupFilePath('/data/%2e%2e/outside', BACKUP_MANIFEST_FILENAME), '');
  assert.equal(resolveSafeBackupFilePath('/sandbox/backup', BACKUP_MANIFEST_FILENAME), `/sandbox/backup/${BACKUP_MANIFEST_FILENAME}`);

  // Positive key allowlist (Reviewer B P2)
  assert.equal(isAllowlistedBackupKey('persona_phone_text_size', 'choice'), true);
  assert.equal(isAllowlistedBackupKey('persona_phone_text_size', 'sneaky'), false);
  assert.equal(isAllowlistedBackupStore('persona_health_kit_sync'), false);
  assert.equal(isSafeBackupRelativePath('../escape.json'), false);
  assert.equal(isSensitiveBackupKey('__proto__'), true);

  // Manifest metadata validation (Reviewer B P2)
  assert.equal(parseAndValidateBackupManifestForRestore('{"version":2,"stores":{}}').reason, 'unsupported_version');
  assert.equal(parseAndValidateBackupManifestForRestore('{"version":1,"createdAtMs":-5,"stores":{}}').reason, 'invalid_created_at');
  assert.equal(parseAndValidateBackupManifestForRestore('{"version":1,"appVersionCode":200,"stores":{}}', 100).reason, 'newer_app_version');
  assert.equal(parseAndValidateBackupManifestForRestore('x'.repeat(BACKUP_MANIFEST_MAX_BYTES + 1)).reason, 'manifest_too_large');

  const exported = sanitizeBackupManifestForExport({
    persona_phone_text_size: { choice: 'large', sneaky: 'opaque-secret' },
    persona_health_kit_sync: { opt_in: true }
  }, 1_790_000_000_000, 100);
  assert.equal(exported.exportedKeys, 1);
  assert.equal(exported.skippedKeys, 2);

  // Backup read error does NOT overwrite previous manifest (Astra P1-07)
  const backupAbility = new EntryBackupAbility();
  backupAbility.context = { backupDir: '/sandbox/backup' };
  const manifestPath = `/sandbox/backup/${BACKUP_MANIFEST_FILENAME}`;
  w76.fsFiles.set(manifestPath, '{"version":1,"stores":{}}');
  w76.prefGetAllErrStores.add('persona_phone_text_size');
  assert.equal(JSON.parse(await backupAbility.onBackupEx(''))[0].errorCode, '-1');
  assert.equal(w76.fsFiles.get(manifestPath), '{"version":1,"stores":{}}');
  w76.prefGetAllErrStores.clear();

  // Short write / fsync failure fails cleanly and removes temp file (Astra P2-12)
  w76.prefStores.set('persona_phone_text_size', new Map([['choice', 'large']]));
  w76.fsFsyncErr = true;
  assert.equal(JSON.parse(await backupAbility.onBackupEx(''))[0].errorCode, '-1');
  assert.equal(w76.fsFiles.has(`/sandbox/backup/${BACKUP_MANIFEST_TMP_FILENAME}`), false);
  w76.fsFsyncErr = false;

  // Normal backup succeeds & cleans temp
  assert.equal(JSON.parse(await backupAbility.onBackupEx(''))[0].errorCode, '0');
  assert.equal(w76.fsFiles.has(`/sandbox/backup/${BACKUP_MANIFEST_TMP_FILENAME}`), false);

  // Oversized manifest reports manifest_too_large (NOT no_manifest!) (Astra P2-13)
  w76.fsFiles.set('/sandbox/backup/persona_backup_manifest.json', 'x'.repeat(BACKUP_MANIFEST_MAX_BYTES + 10));
  const bigRes = JSON.parse(await backupAbility.onRestoreEx({ code: 100 }, ''));
  assert.equal(bigRes[0].errorCode, '-1');
  assert.equal(bigRes[0].errorInfo, 'manifest_too_large');

  // Partial restore flush failure reports error (Astra P1-07 / Reviewer B P2)
  w76.fsFiles.set(manifestPath, JSON.stringify({
    version: 1,
    createdAtMs: Date.now(),
    appVersionCode: 10,
    stores: {
      persona_phone_text_size: { choice: 'large' },
      persona_inbox: { grouping: 'time' }
    }
  }));
  w76.prefFlushErrStores.add('persona_inbox');
  const partRes = JSON.parse(await backupAbility.onRestoreEx({ code: 100 }, ''));
  assert.equal(partRes[0].errorCode, '-1');
  assert.equal(partRes[0].errorInfo, 'partial_restore');
  w76.prefFlushErrStores.clear();

  await backupAbility.onRelease(1);
});

// ---------------------------------------------------------------------------
// 5. HealthKit Wearable Polish
// ---------------------------------------------------------------------------
test('HealthKitBridge & NativeHealthSync serialize concurrent saves, recover clock skew & measure UTF-8 bytes', async () => {
  resetW76();
  assert.equal(isValidHealthCalendarDate('2024-02-29'), true);
  assert.equal(isValidHealthCalendarDate('2026-02-29'), false);
  assert.ok(utf8HealthByteLength('中') === 3);

  const clamped = buildHealthKitDailySummary({
    date: '2026-02-30', steps: 9_999_999, calories: 999_999, activeMinutes: 5_000,
    workoutCount: 200, waterMl: 50_000, proteinGrams: 5_000, updatedAt: Date.UTC(2026, 5, 10)
  });
  assert.equal(clamped.date, '2026-06-10');
  assert.equal(clamped.steps, MAX_DAILY_STEPS);
  assert.equal(clamped.calories, MAX_DAILY_CALORIES_KCAL);
  assert.equal(clamped.activeMinutes, MAX_DAILY_ACTIVE_MINUTES);
  assert.equal(clamped.workoutCount, MAX_DAILY_WORKOUT_COUNT);
  assert.equal(clamped.waterMl, MAX_DAILY_WATER_ML);
  assert.equal(clamped.proteinGrams, MAX_DAILY_PROTEIN_GRAMS);

  assert.equal(toHealthKitWorkoutPayload(1, 0, 100, 1_000, 1_000 + 25 * 3_600_000), undefined);
  assert.equal(isHealthSnapshotRefreshDue(10_000, 5_000, 60_000), true);
  assert.equal(isDemoHealthScope('demo:hub1'), true);
  assert.equal(sanitizeHealthScopeKey(' hub\u0000-1 '), 'hub-1');
  assert.equal(normalizeDailyActivitySample({ step: -50, calorie: -100 }).hasValidMetric, false);
  assert.deepEqual(dedupeAndSortWatchedSamples([
    { id: 's1', endMs: 100, json: { v: 1 } },
    { id: 's1', endMs: 200, json: { v: 2 } }
  ]).map((x) => x.endMs), [200]);

  // Concurrent saveSummarySnapshot serializes per scope with zero lost day rows (Astra P1-08)
  const backingMap = new Map();
  let getDelayToggle = true;
  const backing = {
    async get(k) {
      if (getDelayToggle) {
        getDelayToggle = false;
        await new Promise((r) => setTimeout(r, 10));
      }
      return backingMap.get(k) || '';
    },
    async put(k, v) { backingMap.set(k, v); },
    async remove(k) { backingMap.delete(k); }
  };
  await Promise.all([
    nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 5000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-01': { steps: 8000 } } }, 'hub-c'),
    nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 6000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-02': { steps: 9000 } } }, 'hub-c')
  ]);
  const concMerged = await nativeHealthSync.loadSummarySnapshot(backing, 'hub-c');
  assert.equal(concMerged.rows['2026-06-01'].steps, 8000);
  assert.equal(concMerged.rows['2026-06-02'].steps, 9000);
  assert.equal(concMerged.asOfMs, 6000);

  // Clock-skew rollback triggers refresh #1, repairs timestamp, and throttles refresh #2 (Astra P2-14)
  w76.healthDailySamples = [{ startTime: 1_790_000_000_000, fields: { step: 2500, calorie: 120_000 } }];
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 2_000_000_000_000, windowDays: 90, metrics: ['steps'], rows: {} }, 'hub-skew');
  assert.equal(await nativeHealthSync.refreshLockedSnapshotIfStale({}, backing, 1_790_000_000_000, 'hub-skew'), true);
  assert.equal((await nativeHealthSync.loadSummarySnapshot(backing, 'hub-skew')).asOfMs, 1_790_000_000_000);
  assert.equal(await nativeHealthSync.refreshLockedSnapshotIfStale({}, backing, 1_790_000_001_000, 'hub-skew'), false, 'immediate call after skew repair must throttle');

  // Mixed watched snapshot discards oversized newest multibyte record while keeping valid older record (Astra P3-04/P3-05)
  await nativeHealthSync.saveWatchedSampleSnapshot(backing, 'hr', {
    asOfMs: 6000,
    type: 'hr',
    samples: [
      { id: 'ok-1', endMs: 5000, json: { bpm: 72 } },
      { id: 'big-mb', endMs: 6000, json: { blob: '中'.repeat(100 * 1024) } }
    ]
  }, 'hub-c');
  const kept = await nativeHealthSync.loadWatchedSampleSnapshot(backing, 'hr', 'hub-c');
  assert.deepEqual(kept.samples.map((s) => s.id), ['ok-1']);

  await nativeHealthSync.clearScopeData(backing, 'hub-c');
  assert.equal(await nativeHealthSync.loadSummarySnapshot(backing, 'hub-c'), undefined);
});
