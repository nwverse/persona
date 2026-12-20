import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const w76 = {
  // Bundle metadata mock
  bundleVersionCode: 100,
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
  walGetHook: null,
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
    const s = globalThis.__w76;
    export const bundleManager = {
      BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
      getBundleInfoForSelfSync() { return { name: 'com.example.persona.harmony', versionCode: s.bundleVersionCode }; }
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
        if (s.fsWriteLimit === 0) return 0;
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
            if (s.walGetHook && args && args.length === 1) await s.walGetHook(args[0]);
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
  WIDGET_STORE_RECONCILE_FLAG_KEY,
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
  PushInvalidationCoordinator,
  classifyPushIntent,
  containsSensitivePushSecret,
  normalizePushBadgeNumber,
  sanitizePushDisplayText,
  sanitizePushLink,
  sanitizePushRouteField,
  utf8ByteLength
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
  w76.bundleVersionCode = 100;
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
  w76.walGetHook = null;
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
  for (let i = 0; i < 18; i++) {
    entries.push({
      id: `m-old-active-${i}`, title: `Old Active ${i}`, provider: 'Feishu',
      startMs: base - 3_600_000 + i * 1000, endMs: base + 3_600_000,
      allDay: false, autoJoinEnabled: false, isPrivate: false
    });
  }
  entries.push({ id: 'm-winner', title: 'Current Winner', provider: 'Zoom', startMs: base - 10_000, endMs: base + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false });
  const normalized = normalizeMeetingRolloverSchedule(entries, base);
  assert.equal(normalized.length, MAX_MEETING_ROLLOVER_ENTRIES);
  assert.ok(normalized.some((e) => e.id === 'm-winner'), 'current winner must survive 16-entry cap');
  assert.ok(!normalized.some((e) => e.id === 'm-ended' || e.id === 'm-allday' || e.id === 'm-far'));
  assert.equal(normalized.find((e) => e.id === 'm-dup')?.isPrivate, true);
  assert.equal(sameMeetingOccurrence({ meetingId: 'x', startsAtMs: 10 }, { meetingId: 'x', startsAtMs: 20 }), false);
  assert.equal(nextMeetingScheduleTransitionDelayMs(emptyMeetingLiveState(false), [], base), -1);
});

test('NativeLiveView rollover: back-to-back, private overlap, same-ID overlap, backoff exhaustion & dismissal', async () => {
  const base = 1_790_000_000_000;

  // Back-to-back + private overlapping redaction
  await withFakeTimers(base, async ({ advanceBy }) => {
    resetW76();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    await lv.syncMeetingsFromSchedule([
      { id: 'm-a', title: 'Standup A', provider: 'Zoom', startMs: base - 60_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'm-b', title: 'Private Overlap B', provider: 'Teams', startMs: base + 15 * 60_000, endMs: base + 45 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
    ], base, 'hub-a', 'mgr-a');
    await advanceBy(15 * 60_000);
    assert.equal(lv.meetingState.meetingId, 'm-b');
    assert.equal(lv.meetingState.lockDetails, false, 'private rollover meeting must be redacted');
    assert.doesNotMatch(JSON.stringify(w76.liveViews.get(MEETING_LIVE_VIEW_ID)), /Private Overlap B|Teams/);
  });

  // Same-ID overlapping occurrence preemption
  await withFakeTimers(base, async ({ advanceBy }) => {
    resetW76();
    const lvSame = new NativeLiveView();
    lvSame.enabled = true;
    lvSame.lockDetails = true;
    await lvSame.syncMeetingsFromSchedule([
      { id: 'shared-id', title: 'Occurrence 1', provider: 'Zoom', startMs: base - 10_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'shared-id', title: 'Occurrence 2', provider: 'Feishu', startMs: base + 15 * 60_000, endMs: base + 45 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    await advanceBy(15 * 60_000);
    assert.equal(lvSame.meetingState.startsAtMs, base + 15 * 60_000);
  });

  // Initial publish failure still arms retry (Astra P1-R2-02B)
  await withFakeTimers(base, async ({ getNow, advanceBy, timers }) => {
    resetW76();
    const lvInit = new NativeLiveView();
    lvInit.enabled = true;
    lvInit.lockDetails = true;
    w76.liveStartErr = Object.assign(new Error('init_fail'), { code: 1003500099 });
    const ok = await lvInit.syncMeetingsFromSchedule([
      { id: 'init-a', title: 'Init A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    assert.equal(ok, false);
    assert.equal(timers.size, 1);
    assert.equal([...timers.values()][0].at - getNow(), 5_000);
    w76.liveStartErr = null;
    await advanceBy(5_000);
    assert.equal(lvInit.meetingActive, true);
    assert.equal(lvInit.meetingState.meetingId, 'init-a');
  });

  // Failed rollover backoff (exact delay from getNow()) + exhaustion terminal wake for meeting C (Astra P1-R2-02A)
  await withFakeTimers(base, async ({ getNow, advanceBy, timers }) => {
    resetW76();
    const lvExh = new NativeLiveView();
    lvExh.enabled = true;
    lvExh.lockDetails = true;
    await lvExh.syncMeetingsFromSchedule([
      { id: 'e-a', title: 'A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 10 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'e-b', title: 'B', provider: 'Feishu', startMs: base + 10 * 60_000, endMs: base + 20 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'e-c', title: 'C', provider: 'Zoom', startMs: base + 120 * 60_000, endMs: base + 150 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    w76.liveUpdateErr = Object.assign(new Error('transient'), { code: 1003500099 });
    await advanceBy(10 * 60_000);
    assert.equal([...timers.values()][0].at - getNow(), 5_000);
    // Exhaust all 4 retry attempts (5s, 15s, 60s, 300s)
    await advanceBy(5_000);
    assert.equal([...timers.values()][0].at - getNow(), 15_000);
    await advanceBy(15_000);
    assert.equal([...timers.values()][0].at - getNow(), 60_000);
    await advanceBy(60_000);
    assert.equal([...timers.values()][0].at - getNow(), 300_000);
    await advanceBy(300_000);
    // Terminal recovery MUST have armed future wake for meeting C (not stranded!)
    assert.equal(timers.size, 1, 'terminal recovery must arm wake for future meeting C');
    w76.liveUpdateErr = null;
    w76.liveStartErr = null;
    const waitToC = [...timers.values()][0].at - getNow();
    await advanceBy(waitToC);
    assert.equal(lvExh.meetingActive, true);
    assert.equal(lvExh.meetingState.meetingId, 'e-c');
  });

  // OS dismissal (1003500009) removes dismissed A while still publishing distinct already-due B (Astra P1-R2-02C)
  await withFakeTimers(base, async ({ advanceBy, timers }) => {
    resetW76();
    const lvDis = new NativeLiveView();
    lvDis.enabled = true;
    lvDis.lockDetails = true;
    await lvDis.syncMeetingsFromSchedule([
      { id: 'd-a', title: 'Dismiss A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 10 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'd-b', title: 'Due Successor B', provider: 'Feishu', startMs: base + 10 * 60_000, endMs: base + 40 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    w76.liveUpdateErr = Object.assign(new Error('dismissed'), { code: 1003500009 });
    await advanceBy(10 * 60_000);
    assert.equal(lvDis.meetingActive, false);
    assert.equal(timers.size, 1, 'distinct already-due successor B must be scheduled');
    w76.liveUpdateErr = null;
    await advanceBy(5_000);
    assert.equal(lvDis.meetingActive, true);
    assert.equal(lvDis.meetingState.meetingId, 'd-b');
  });

  // Delayed cleanup recovery + armed wake cancellation
  await withFakeTimers(base, async ({ advanceBy, timers }) => {
    resetW76();
    const lvStop = new NativeLiveView();
    lvStop.enabled = true;
    lvStop.lockDetails = true;
    await lvStop.syncMeetingsFromSchedule([
      { id: 's-a', title: 'Short A', provider: 'Zoom', startMs: base - 10_000, endMs: base + 10 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 's-b', title: 'Future B', provider: 'Feishu', startMs: base + 90 * 60_000, endMs: base + 120 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], base, 'hub-a', 'mgr-a');
    w76.liveStopErr = Object.assign(new Error('stop_fail'), { code: 1003500099 });
    await advanceBy(10 * 60_000);
    assert.equal(lvStop.meetingActive, true);
    w76.liveStopErr = null;
    await advanceBy(5_000);
    assert.equal(lvStop.meetingActive, false);
    assert.equal(timers.size, 1, 'gap wake armed after delayed cleanup succeeds');
    await lvStop.stopMeeting('hub-a');
    assert.equal(timers.size, 0, 'armed wake cancelled immediately on stop');
    await advanceBy(80 * 60_000);
    assert.equal(lvStop.meetingActive, false);
  });
});

test('WidgetCards suppresses secrets, reserves nearest future meeting, and rolls over with backward compat', () => {
  const base = 1_790_000_000_000;
  const snap = buildWidgetCardsSnapshot({
    profileId: 'h1',
    managerId: 'm1',
    nowMs: base,
    meetings: [
      { id: 'ov-1', title: 'Old 1', provider: 'Zoom', startMs: base - 60_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'ov-2', title: 'token=sk-secretvalue123456', provider: 'Zoom', startMs: base - 50_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'ov-win', title: 'Current Winner', provider: 'Zoom', startMs: base - 10_000, endMs: base + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'w-b', title: 'Confidential 1:1', provider: 'Teams', startMs: base + 30 * 60_000, endMs: base + 60 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
    ]
  });
  assert.equal(snap.upcomingMeetings.length, WIDGET_MAX_UPCOMING_MEETINGS);
  assert.ok(snap.upcomingMeetings.some((m) => m.id === 'w-b'));
  const rawJson = serializeWidgetCardsSnapshot(snap);
  assert.doesNotMatch(rawJson, /Confidential 1:1|sk-secretvalue123456/);
  const afterA = reconcileWidgetMeetingAtTime(parseWidgetCardsSnapshot(rawJson), base + 31 * 60_000);
  assert.equal(afterA.nextMeetingId, 'w-b');
  assert.equal(afterA.nextMeetingRedacted, true);

  const legacyObj = JSON.parse(rawJson);
  delete legacyObj.upcomingMeetings;
  assert.deepEqual(parseWidgetCardsSnapshot(JSON.stringify(legacyObj)).upcomingMeetings, []);
});

// ---------------------------------------------------------------------------
// 2. WorkScheduler 2.0
// ---------------------------------------------------------------------------
test('WorkScheduler 2.0 enforces truncated scan safety, occurrence rollover, cancel-safe adaptive scheduling & real stop/restart race', async () => {
  resetW76();
  const ctx = { applicationInfo: { name: 'com.example.persona.harmony' } };
  assert.equal(buildWidgetRefreshWorkInfo(ctx, 99 * 3_600_000).repeatCycleTime, WORK_SCHEDULER_MAX_CYCLE_MS);
  assert.equal(computeAdaptiveWorkCycleMs({ baseCycleMs: 30 * 60_000, hasPendingWork: true }), WORK_SCHEDULER_MIN_CYCLE_MS);
  assert.equal(shouldSkipBackgroundRefresh({ lastSuccessAt: 1000, nowMs: 500 }), false);

  // Truncated mutation scan (256 confirmed + 1 crashed pending at #257) conservatively flags reconcile (Astra P1-R2-03)
  for (let i = 0; i < WORK_SCHEDULER_MAX_MUTATION_SCAN; i++) {
    w76.localMutationRows.set(`mutations:h1:p:ok-${String(i).padStart(3, '0')}`, '{"state":"pending","confirmedPending":true}');
  }
  w76.localMutationRows.set('mutations:h1:p:zzz-crash', '{"state":"pending","confirmedPending":false}');
  const now = Date.now();
  const recentHealth = recordWorkSchedulerOutcome(parseWorkSchedulerHealth(''), { nowMs: now - 10_000, ok: true, refreshedForms: 1 });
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
    [WIDGET_STORE_FORM_NAMES_KEY]: JSON.stringify({ 'f-ok': 'TodosInteractiveWidget' }),
    [WIDGET_STORE_BG_HEALTH_KEY]: serializeWorkSchedulerHealth(recentHealth)
  });
  const ability = new PersonaWorkSchedulerAbility();
  ability.context = ctx;
  assert.equal(await ability.runBackgroundMaintenance(), 1, 'truncated scan bypasses cooldown');
  assert.equal(w76.formUpdates[0].data.nextMeetingTitle, 'Rolled Meeting B');
  const flagRaw = w76.walTables.get(WIDGET_SHARED_DB_NAME).get(WIDGET_STORE_RECONCILE_FLAG_KEY);
  assert.match(flagRaw, /scan_truncated/);

  // Same-ID, same-phase, different-start widget rollover within cooldown (Astra P2-R2-04)
  w76.localMutationRows.clear();
  w76.formUpdates = [];
  const sameIdSnap = buildWidgetCardsSnapshot({
    profileId: 'h1',
    managerId: 'p',
    nowMs: now - 20_000,
    meetings: [
      { id: 'same-m', title: 'Occ 1', provider: 'Zoom', startMs: now - 60_000, endMs: now + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'same-m', title: 'Occ 2', provider: 'Feishu', startMs: now - 5_000, endMs: now + 30 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ]
  });
  const forcedOcc1 = { ...sameIdSnap, nextMeetingStartsAtMs: now - 60_000, nextMeetingTitle: 'Occ 1' };
  await widgetSharedStore.putMany(ctx, {
    [WIDGET_STORE_CARDS_KEY]: serializeWidgetCardsSnapshot(forcedOcc1),
    [WIDGET_STORE_BG_HEALTH_KEY]: serializeWorkSchedulerHealth(recordWorkSchedulerOutcome(parseWorkSchedulerHealth(''), { nowMs: now - 5_000, ok: true, refreshedForms: 1, pendingDelivery: false }))
  });
  assert.equal(await ability.runBackgroundMaintenance(), 1, 'same-ID different-start rollover must bypass cooldown');

  // Genuine stop/restart race with explicit barrier & real replacement worker (Astra P2-R2-07)
  const raceAbility = new PersonaWorkSchedulerAbility();
  raceAbility.context = ctx;
  w76.formUpdates = [];
  w76.localMutationRows.set('mutations:h1:p:slow', '{"state":"pending","confirmedPending":false}');
  let enteredBarrier;
  const enteredP = new Promise((r) => { enteredBarrier = r; });
  let releaseOld;
  const releaseP = new Promise((r) => { releaseOld = r; });
  w76.localGetHook = async () => {
    w76.localGetHook = null;
    enteredBarrier();
    await releaseP;
  };
  raceAbility.runGeneration = 1;
  const oldRun = raceAbility.runBackgroundMaintenance(1);
  await enteredP;
  raceAbility.onWorkStop({});
  const replGen = ++raceAbility.runGeneration;
  const replRun = raceAbility.runBackgroundMaintenance(replGen);
  assert.equal(await replRun, 1, 'replacement worker must succeed');
  releaseOld();
  assert.equal(await oldRun, 0, 'stale worker must abort without overwriting replacement');
  assert.equal(w76.formUpdates.length, 1);

  // Cancellation-safe scheduleAdaptiveRefresh does not startWork after cancelPeriodicRefresh (Astra P2-R2-02)
  const scheduler = new NativeWorkSchedulerController();
  w76.workStarted = [];
  let healthEntered;
  const healthEnteredP = new Promise((r) => { healthEntered = r; });
  let releaseHealthRead;
  const releaseHealthP = new Promise((r) => { releaseHealthRead = r; });
  w76.walGetHook = async () => {
    w76.walGetHook = null;
    healthEntered();
    await releaseHealthP;
  };
  const adaptP = scheduler.scheduleAdaptiveRefresh(ctx);
  await healthEnteredP;
  scheduler.cancelPeriodicRefresh(ctx);
  releaseHealthRead();
  assert.equal(await adaptP, false);
  assert.equal(w76.workStarted.length, 0);
});

// ---------------------------------------------------------------------------
// 3. PushKit 2.0
// ---------------------------------------------------------------------------
test('PushKit 2.0 enforces shared query/fragment rules, oversized drop, owner-scoped invalidation & UTF-8 parity', async () => {
  // UTF-8 byte-length parity including valid surrogate pairs & unpaired high surrogates (Astra P3-R2-02)
  const enc = new TextEncoder();
  for (const sample of ['abc', '中文测试', '😀🎉', 'a\ud800b', '\ud83d', '\ud83d\ude00\ud800']) {
    assert.equal(utf8ByteLength(sample), enc.encode(sample).byteLength, `Push UTF-8 mismatch for ${JSON.stringify(sample)}`);
    assert.equal(utf8HealthByteLength(sample), enc.encode(sample).byteLength, `Health UTF-8 mismatch for ${JSON.stringify(sample)}`);
  }

  assert.equal(containsSensitivePushSecret('-----BEGIN PRIVATE KEY-----'), true);
  assert.equal(sanitizePushDisplayText('B\u200be\u200bar\u200ber secret_token_12345', 'Safe Title', 120), 'Safe Title');
  // Strict shared path + query + fragment rules (Reviewer B P2 / Astra P2-R2-03)
  assert.equal(sanitizePushLink('/admin'), '');
  assert.equal(sanitizePushLink('/inbox?tab=admin'), '');
  assert.equal(sanitizePushLink('/meetings?foo=bar'), '');
  assert.equal(sanitizePushLink('/sessions?id=a/b'), '');
  assert.equal(sanitizePushLink('/inbox#arbitrary'), '');
  assert.equal(sanitizePushLink('/inbox?id=1'), '/inbox?id=1');
  assert.equal(sanitizePushLink('persona://open?tab=inbox'), 'persona://open?tab=inbox');
  assert.equal(sanitizePushLink('persona://open?tab=inbox&tab=todos'), '');
  assert.equal(sanitizePushLink('javascript:alert(1)'), '');
  assert.equal(sanitizePushRouteField('hub-1_a:b.c', 64), 'hub-1_a:b.c');
  assert.equal(sanitizePushRouteField('a/b', 64), '');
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
  // Positive badge + fallback redaction restored
  const posContent = await ext.onReceiveMessage({
    type: 'DEFAULT',
    data: JSON.stringify({ title: 'sk-secretvalue1234567890', body: 'password=hunter2', badge: 5 })
  });
  assert.equal(posContent.title, 'Persona Safe');
  assert.equal(posContent.text, 'Open Persona for details');
  assert.equal(posContent.badgeNumber, 5);

  // Silent invalidation & oversized payload BOTH return {} (Reviewer B P1)
  assert.deepEqual(await ext.onReceiveMessage({ type: 'DEFAULT', data: JSON.stringify({ type: 'meetings_updated', profile: 'hub-1' }) }), {});
  const bigMultibyte = JSON.stringify({ title: '中'.repeat(25_000) });
  assert.deepEqual(await ext.onReceiveMessage({ type: 'DEFAULT', data: bigMultibyte }), {});
  assert.equal(parsePushPayload('DEFAULT', { data: bigMultibyte }).oversized, true);

  // NativePushKit drops oversized payloads without incrementing messageCount or calling onMessage
  const push = new NativePushKit();
  const seen = [];
  await push.initialize({}, { onMessage: (m) => seen.push(m) });
  push.handleIncoming('DEFAULT', { data: bigMultibyte }, 1000);
  assert.equal(seen.length, 0);
  assert.equal(push.messageCount, 0);
  push.handleIncoming('DEFAULT', { data: JSON.stringify({ message_id: 'dup-1', title: 'Hi' }) }, 1000);
  push.handleIncoming('DEFAULT', { data: JSON.stringify({ message_id: 'dup-1', title: 'Hi' }) }, 2000);
  assert.equal(seen.length, 1);
  push.shutdown();

  // Owner-scoped PushInvalidationCoordinator across Hub A -> Hub B switch + auto-retry (Astra P1-R2-01, Reviewer B P2)
  await withFakeTimers(10_000, async ({ getNow, advanceBy, timers }) => {
    let curOwner = { profile: 'hub-a', manager: 'mgr-a' };
    let ready = false;
    const calls = [];
    let failCount = 0;
    const coord = new PushInvalidationCoordinator(3_000);
    const host = {
      isActive: () => true,
      isReady: () => ready,
      currentOwner: () => curOwner,
      nowMs: () => getNow(),
      scheduleTimer: (cb, d) => globalThis.setTimeout(cb, d),
      cancelTimer: (h) => globalThis.clearTimeout(h),
      runRefresh: async (scope, owner) => {
        calls.push({ scope, owner });
        if (failCount > 0) {
          failCount--;
          throw new Error('transient_refresh');
        }
        return true;
      }
    };
    coord.enqueue('meetings', host, { profile: 'hub-a', manager: 'mgr-a' });
    assert.equal(coord.hasPendingFor({ profile: 'hub-a', manager: 'mgr-a' }), true);
    // Switch to Hub B and reconnect -> MUST NOT consume Hub A's invalidation!
    curOwner = { profile: 'hub-b', manager: 'mgr-b' };
    ready = true;
    coord.flush(host);
    await advanceBy(0);
    assert.equal(calls.length, 0, 'Hub B must never consume Hub A invalidation');
    assert.equal(coord.hasPendingFor({ profile: 'hub-a', manager: 'mgr-a' }), true);

    // Switch back to Hub A -> rejection auto-retries with bounded 3s backoff
    curOwner = { profile: 'hub-a', manager: 'mgr-a' };
    failCount = 1;
    coord.flush(host);
    await advanceBy(0);
    assert.equal(calls.length, 1);
    assert.equal(timers.size, 1, 'rejection must schedule bounded retry');
    await advanceBy(3_000);
    assert.equal(calls.length, 2);
    assert.equal(coord.hasPendingFor({ profile: 'hub-a', manager: 'mgr-a' }), false);

    // clearOwner removes pending entry on forget
    coord.enqueue('inbox', host, { profile: 'hub-a', manager: 'mgr-a' });
    coord.clearOwner('hub-a');
    assert.equal(coord.hasPendingFor({ profile: 'hub-a', manager: 'mgr-a' }), false);

    // Hub A in-flight -> switch to Hub B (pending) -> Hub A rejection preserves Hub A and drains Hub B
    await advanceBy(3_000);
    calls.length = 0;
    let rejectInFlight;
    const origRun = host.runRefresh;
    host.runRefresh = async (scope, owner) => {
      calls.push({ scope, owner });
      if (owner.profile === 'hub-a') {
        await new Promise((_res, rej) => { rejectInFlight = rej; });
      }
      return true;
    };
    curOwner = { profile: 'hub-a', manager: 'mgr-a' };
    coord.enqueue('meetings', host, curOwner);
    await advanceBy(0);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].owner.profile, 'hub-a');
    // Enqueue Hub B while Hub A is still in-flight, then switch current owner to Hub B
    const hubB = { profile: 'hub-b', manager: 'mgr-b' };
    curOwner = hubB;
    coord.enqueue('todos', host, hubB);
    assert.equal(coord.hasPendingFor(hubB), true);
    rejectInFlight(new Error('aborted_after_switch'));
    await advanceBy(3_000);
    assert.equal(coord.hasPendingFor({ profile: 'hub-a', manager: 'mgr-a' }), true, 'Hub A pending entry must remain preserved');
    assert.equal(coord.hasPendingFor(hubB), false, 'Hub B must drain after Hub A finishes');
    assert.equal(calls.filter((c) => c.owner.profile === 'hub-b').length, 1);
    host.runRefresh = origRun;
  });
});

// ---------------------------------------------------------------------------
// 4. Privacy-Safe Backup & Restore Migration
// ---------------------------------------------------------------------------
test('BackupMigrationPolicy & EntryBackupAbility verify config, real versionCode, short/zero writes & restore round trip', async () => {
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

  assert.equal(resolveSafeBackupFilePath('/data/backup/../../outside', BACKUP_MANIFEST_FILENAME), '');
  assert.equal(resolveSafeBackupFilePath('/data/%2e%2e/outside', BACKUP_MANIFEST_FILENAME), '');
  assert.equal(isAllowlistedBackupKey('persona_phone_text_size', 'choice'), true);
  assert.equal(isAllowlistedBackupKey('persona_phone_text_size', 'sneaky'), false);
  assert.equal(isAllowlistedBackupStore('persona_health_kit_sync'), false);
  assert.equal(isSafeBackupRelativePath('../escape.json'), false);
  assert.equal(isSensitiveBackupKey('__proto__'), true);

  // Required manifest metadata (Reviewer B P2 / Astra P2-R2-05)
  assert.equal(parseAndValidateBackupManifestForRestore('{"version":1,"appVersionCode":1,"stores":{}}').reason, 'missing_created_at');
  assert.equal(parseAndValidateBackupManifestForRestore('{"version":1,"createdAtMs":100,"stores":{}}').reason, 'missing_app_version');
  assert.equal(parseAndValidateBackupManifestForRestore('{"version":1,"createdAtMs":100,"appVersionCode":200,"stores":{}}', 100).reason, 'newer_app_version');

  const backupAbility = new EntryBackupAbility();
  backupAbility.context = { backupDir: '/sandbox/backup' };
  const manifestPath = `/sandbox/backup/${BACKUP_MANIFEST_FILENAME}`;

  // Finite short write (16 bytes/call) reconstructs multibyte manifest accurately (Astra P3-R2-03)
  w76.bundleVersionCode = 150;
  w76.prefStores.set('persona_dictation', new Map([['choice', 'auto'], ['lastLocale', '中文-简体']]));
  w76.prefStores.set('persona_health_kit_sync', new Map([['opt_in', true]]));
  w76.fsWriteLimit = 16;
  assert.equal(JSON.parse(await backupAbility.onBackupEx(''))[0].errorCode, '0');
  w76.fsWriteLimit = Infinity;
  const savedManifest = JSON.parse(w76.fsFiles.get(manifestPath));
  assert.equal(savedManifest.appVersionCode, 150, 'export must record real bundle versionCode');
  assert.equal(savedManifest.stores.persona_dictation.lastLocale, '中文-简体');
  assert.equal(savedManifest.stores.persona_health_kit_sync, undefined);
  assert.equal(w76.fsFiles.has(`/sandbox/backup/${BACKUP_MANIFEST_TMP_FILENAME}`), false);

  // Zero-progress write fails cleanly and preserves previous manifest
  w76.fsWriteLimit = 0;
  assert.equal(JSON.parse(await backupAbility.onBackupEx(''))[0].errorCode, '-1');
  assert.equal(JSON.parse(w76.fsFiles.get(manifestPath)).appVersionCode, 150);
  w76.fsWriteLimit = Infinity;

  // Downgrade guard rejects restore when installed version (100) < manifest version (150)
  w76.bundleVersionCode = 100;
  assert.equal(JSON.parse(await backupAbility.onRestoreEx({ code: 100 }, ''))[0].errorInfo, 'newer_app_version');

  // Successful restore round trip into fresh preferences
  w76.bundleVersionCode = 150;
  w76.prefStores.clear();
  assert.equal(JSON.parse(await backupAbility.onRestoreEx({ code: 150 }, ''))[0].errorCode, '0');
  assert.equal(w76.prefStores.get('persona_dictation')?.get('lastLocale'), '中文-简体');
  assert.equal(w76.prefStores.has('persona_health_kit_sync'), false);

  // Oversized manifest reports manifest_too_large; partial flush reports partial_restore
  w76.fsFiles.set(manifestPath, 'x'.repeat(BACKUP_MANIFEST_MAX_BYTES + 10));
  assert.equal(JSON.parse(await backupAbility.onRestoreEx({ code: 150 }, ''))[0].errorInfo, 'manifest_too_large');
  w76.fsFiles.set(manifestPath, JSON.stringify({
    version: 1, createdAtMs: Date.now(), appVersionCode: 100,
    stores: { persona_phone_text_size: { choice: 'large' }, persona_inbox: { grouping: 'time' } }
  }));
  w76.prefFlushErrStores.add('persona_inbox');
  assert.equal(JSON.parse(await backupAbility.onRestoreEx({ code: 150 }, ''))[0].errorInfo, 'partial_restore');
  await backupAbility.onRelease(1);
});

// ---------------------------------------------------------------------------
// 5. HealthKit Wearable Polish
// ---------------------------------------------------------------------------
test('HealthKitBridge & NativeHealthSync enforce deletion fence, cold-restart skew repair & all R1 invariants', async () => {
  resetW76();
  assert.equal(isValidHealthCalendarDate('2024-02-29'), true);
  assert.equal(isValidHealthCalendarDate('2026-02-29'), false);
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

  const backingMap = new Map();
  let blockGet = null;
  let blockRelease = null;
  let enteredGet = null;
  const backing = {
    async get(k) {
      if (blockGet && k.includes('hub-del')) {
        blockGet = false;
        enteredGet();
        await blockRelease;
      }
      return backingMap.get(k) || '';
    },
    async put(k, v) { backingMap.set(k, v); },
    async remove(k) { backingMap.delete(k); }
  };

  // Demo isolation restored
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 2000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-01': { steps: 5000 } } }, 'demo');
  assert.equal(await nativeHealthSync.loadSummarySnapshot(backing, 'demo'), undefined);

  // Older-summary monotonic merge restored
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 5000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-01': { steps: 8000 } } }, 'hub-mono');
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 3000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-01': { steps: 100 }, '2026-05-31': { steps: 4000 } } }, 'hub-mono');
  const mono = await nativeHealthSync.loadSummarySnapshot(backing, 'hub-mono');
  assert.equal(mono.asOfMs, 5000);
  assert.equal(mono.rows['2026-06-01'].steps, 8000);
  assert.equal(mono.rows['2026-05-31'].steps, 4000);

  // Deletion fence: blocked saveSummarySnapshot + clearScopeData CANNOT recreate deleted data (Astra P1-R2-04)
  let releaseFn;
  const enteredP = new Promise((r) => { enteredGet = r; });
  blockRelease = new Promise((r) => { releaseFn = r; });
  blockGet = true;
  const staleSaveP = nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 9000, windowDays: 7, metrics: ['steps'], rows: { '2026-06-02': { steps: 7777 } } }, 'hub-del');
  await enteredP;
  const clearP = nativeHealthSync.clearScopeData(backing, 'hub-del');
  releaseFn();
  await Promise.all([staleSaveP, clearP]);
  assert.equal(await nativeHealthSync.loadSummarySnapshot(backing, 'hub-del'), undefined, 'deleted health scope must stay deleted');

  // Cold-restart clock-skew repair (resetMemoryCache keeping backing store) (Astra P2-R2-06)
  w76.healthDailySamples = [{ startTime: 1_790_000_000_000, fields: { step: 2500, calorie: 120_000 } }];
  await nativeHealthSync.saveSummarySnapshot(backing, { asOfMs: 2_000_000_000_000, windowDays: 90, metrics: ['steps'], rows: {} }, 'hub-cold-skew');
  nativeHealthSync.resetMemoryCache();
  assert.equal(await nativeHealthSync.refreshLockedSnapshotIfStale({}, backing, 1_790_000_000_000, 'hub-cold-skew'), true);
  assert.equal((await nativeHealthSync.loadSummarySnapshot(backing, 'hub-cold-skew')).asOfMs, 1_790_000_000_000);
  assert.equal(await nativeHealthSync.refreshLockedSnapshotIfStale({}, backing, 1_790_000_001_000, 'hub-cold-skew'), false);

  // Negative wearable sample filtering in syncDailySummary restored
  w76.healthDailySamples = [
    { fields: { step: -500, calorie: -10_000 } },
    { fields: { step: 2500, calorie: 120_000 } }
  ];
  const realRes = await nativeHealthSync.syncDailySummary({}, 250, 20, false);
  assert.equal(realRes.state, 'ready');
  assert.equal(realRes.summary.steps, 2500);
  assert.equal(realRes.summary.calories, 120);

  // Watched sample multibyte pruning & clearScopeData cleanup restored
  await nativeHealthSync.saveWatchedTypes(backing, ['hr'], 'hub-w');
  await nativeHealthSync.saveWatchedSampleSnapshot(backing, 'hr', {
    asOfMs: 6000,
    type: 'hr',
    samples: [
      { id: 'ok-1', endMs: 5000, json: { bpm: 72 } },
      { id: 'big-mb', endMs: 6000, json: { blob: '中'.repeat(100 * 1024) } }
    ]
  }, 'hub-w');
  assert.deepEqual((await nativeHealthSync.loadWatchedSampleSnapshot(backing, 'hr', 'hub-w')).samples.map((s) => s.id), ['ok-1']);
  await nativeHealthSync.clearScopeData(backing, 'hub-w');
  assert.deepEqual(await nativeHealthSync.loadWatchedTypes(backing, 'hub-w'), []);
  assert.equal(await nativeHealthSync.loadWatchedSampleSnapshot(backing, 'hr', 'hub-w'), undefined);
});
