import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Run the production extension classes. Only the system services and storage boundaries are fakes.
const sdk = globalThis.wave107 = {
  files: new Map(), prefs: new Map(), version: 20, writes: 0, failFlush: false,
  push: { receiveMessage() {}, on(_, __, listener) { this.rotate = listener; }, off() {} },
  work: {
    NetworkType: { NETWORK_TYPE_ANY: 1, NETWORK_TYPE_WIFI: 2 }, ChargingType: { CHARGING_PLUGGED_ANY: 0 },
    BatteryStatus: { BATTERY_STATUS_OKAY: 1 }, StorageRequest: { STORAGE_LEVEL_OKAY: 1 },
    async obtainAllWorks() { return this.jobs; },
    startWork(job) { this.starts++; this.jobs.push(job); },
    stopWork(job) { this.stops++; this.jobs = this.jobs.filter(j => j.workId !== job.workId); }
  },
  widgets: { async get() { return ''; } },
  health: {
    samplePointHelper: { dailyActivities: { DATA_TYPE: { id: 1 } } }, exerciseSequenceHelper: { DATA_TYPE: { id: 2 } },
    async init() {}, async getAuthorizations() { this.checks++; return { readDataTypes: this.granted }; },
    async requestAuthorizations() { this.prompts++; return {}; },
    async readData(req) { this.reads++; return this.read(req); }
  }
};
globalThis.canIUse = () => true;
const mocks = new Map([
  ['@kit.PushKit', 'export const pushService = s.push; export class RemoteNotificationExtensionAbility {}'],
  ['@kit.AbilityKit', `export const common = {}, bundleManager = {
    BundleFlag: {}, getBundleInfoForSelfSync: () => ({versionCode: s.version})
  };`],
  ['@kit.BackgroundTasksKit', 'export const workScheduler = s.work; export class WorkSchedulerExtensionAbility {}'],
  ['@kit.FormKit', 'export const formBindingData = {}, formProvider = {};'],
  ['@kit.HealthServiceKit', 'export const healthStore = s.health;'],
  ['@kit.PerformanceAnalysisKit', 'export const hilog = { info() {} };'],
  ['@kit.ArkTS', 'export const util = { TextEncoder: class { encodeInto(text) { return Buffer.from(text); } } };'],
  ['@kit.CoreFileKit', `export class BackupExtensionAbility {}
    export const fileIo = {
      OpenMode: {}, accessSync: path => s.files.has(path), unlinkSync: path => s.files.delete(path),
      openSync(path) { s.files.set(path, ''); return {fd:path}; },
      writeSync(path, data) { s.files.set(path, Buffer.from(data).toString()); return data.byteLength; },
      fsyncSync() {}, closeSync() {}, renameSync(src, dst) { s.files.set(dst, s.files.get(src)); s.files.delete(src); },
      statSync: path => ({size: Buffer.byteLength(s.files.get(path)) + (s.shortRead ? 1 : 0)}),
      readTextSync: path => s.files.get(path)
    };`],
  ['@kit.ArkData', `export const preferences = { async getPreferences(_, name) {
    if (!s.prefs.has(name)) s.prefs.set(name, new Map());
    const values = s.prefs.get(name);
    return {
      async getAll() { return Object.fromEntries(values); }, async get(key, fallback) { return values.get(key) ?? fallback; },
      async put(key, value) { s.writes++; values.set(key, value); }, async delete(key) { values.delete(key); },
      async flush() { if (s.failFlush) throw Error('storage unavailable'); }
    };
  }};`],
  ['WidgetSharedStore', 'export const widgetSharedStore = s.widgets;'],
  ['LocalStore', 'export class LocalStore { async open() { s.opens++; } async keys() { return []; } async close() {} }']
]);
registerHooks({
  resolve(specifier, ctx, next) {
    const key = specifier.split('/').at(-1);
    if (mocks.has(key)) return { url: 'w107:' + key, shortCircuit: true };
    if (specifier.startsWith('.')) return resolveArkTSImport(specifier, ctx.parentURL);
    return next(specifier, ctx);
  },
  load(url, ctx, next) {
    if (url.startsWith('w107:')) return { format: 'module', shortCircuit: true,
      source: 'const s = globalThis.wave107;\n' + mocks.get(url.slice(5)) };
    if (url.endsWith('.ets')) {
      const raw = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, ctx);
  }
});
const backup = await import('../entry/src/main/ets/core/BackupMigrationPolicy.ts');
const { default: Backup } = await import('../entry/src/main/ets/entrybackupability/EntryBackupAbility.ets');
const push = await import('../entry/src/main/ets/core/PushNotificationPolicy.ts');
const { buildPushKitDiagnosticsSnapshot } = await import('../entry/src/main/ets/core/PushKitDiagnostics.ts');
const { NativePushKit } = await import('../entry/src/main/ets/platform/NativePushKit.ets');
const { default: Remote } = await import('../entry/src/main/ets/push/PersonaRemoteNotificationAbility.ets');
const work = await import('../entry/src/main/ets/core/WorkSchedulerPolicy.ts');
const { NativeWorkSchedulerController } = await import('../entry/src/main/ets/platform/NativeWorkScheduler.ets');
const { default: Scheduler } = await import('../entry/src/main/ets/workscheduler/PersonaWorkSchedulerAbility.ets');
const health = await import('../entry/src/main/ets/core/HealthKitBridge.ts');
const { nativeHealthSync: sync } = await import('../entry/src/main/ets/platform/NativeHealthSync.ets');
const turn = () => new Promise(resolve => setImmediate(resolve));

const filesDir = '/data/storage/el2/base/files';
const manifest = filesDir + '/' + backup.BACKUP_MANIFEST_FILENAME;
const staging = '/sandbox/staging/restore' + manifest;
function backupFixture() {
  sdk.files.clear(); sdk.prefs.clear(); sdk.writes = 0; sdk.version = 20;
  const ability = new Backup();
  ability.context = { backupDir: '/sandbox/staging/', getApplicationContext: () => ({ filesDir }) };
  return ability;
}
const encoded = stores => JSON.stringify({ version: 1, createdAtMs: 100, appVersionCode: 10, stores });

test('OS backup selects only the sanitized manifest; both callbacks round-trip settings once across an upgrade', async () => {
  const profile = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/profile/backup_config.json', import.meta.url)));
  assert.deepEqual(profile.includes, [manifest]);
  assert.equal(profile.fullBackupOnly, true);
  const ability = backupFixture();
  const safe = {
    persona_phone_text_size: { choice: 'small' }, persona_inbox: { grouping: 'time' },
    persona_live_screen: { 'screen.scroll.speed': 'faster' }, persona_hand_preference: { hand_mode: 'left' },
    persona_dictation: { choice: 'auto', lastLocale: 'ja-JP' }, persona_meeting_audio: { echo_with_speaker: false },
    persona_phone_alarms: { asked: true }, persona_orchestration_notice: { 'model_led_retired.seen': true }
  };
  for (const [key, values] of Object.entries(safe)) sdk.prefs.set(key, new Map(Object.entries(values)));
  sdk.prefs.set('hub_credentials', new Map([['auth', 'opaque-value']]));
  sdk.prefs.get('persona_dictation').set('transcript', 'private text');
  await ability.onBackup();
  const text = sdk.files.get(manifest);
  assert.deepEqual(JSON.parse(text).stores, safe);
  assert.equal(sdk.files.size, 1);
  sdk.files.set(staging, text); sdk.prefs.clear(); sdk.version++;
  sdk.prefs.set('persona_dictation', new Map([['local_only', true]]));
  await Promise.all([ability.onRestore({ code: 20 }), ability.onRestoreEx({ code: 20 }, '')]);
  assert.equal(sdk.writes, 9);
  assert.equal(JSON.parse(await ability.onRestoreEx({ code: 20 }, ''))[0].errorCode, '0');
  assert.equal(sdk.writes, 9);
  assert.equal(sdk.prefs.get('persona_dictation').get('local_only'), true);
  for (const [store, values] of Object.entries(safe)) {
    for (const [key, value] of Object.entries(values)) assert.equal(sdk.prefs.get(store).get(key), value);
  }
});

test('export and legacy restore accept finite setting domains, not opaque credentials or media in safe keys', () => {
  const input = {
    persona_dictation: { choice: 'opaquevalue', lastLocale: 'private text', audioCache: 'audio', sshKey: 'private' },
    persona_inbox: { grouping: 'source', authToken: 'private', transcript: 'private' },
    persona_meeting_audio: { echo_with_speaker: 'false' }, persona_live_screen: { 'screen.scroll.speed': 8 },
    persona_hand_preference: { hand_mode: '-----BEGIN OPENSSH PRIVATE KEY-----' },
    persona_phone_text_size: { choice: 'Bearer example-not-a-credential' },
    persona_health_kit_sync: { choice: 'large' }, credentials: { password: 'private' }
  };
  const expected = { persona_inbox: { grouping: 'source' } };
  const result = backup.sanitizeBackupManifestForExport(input, 100, 10);
  assert.deepEqual(JSON.parse(result.json).stores, expected);
  assert.deepEqual(backup.parseAndValidateBackupManifestForRestore(encoded(input), 20).entries, expected);
});

test('bad metadata, short reads and downgrades never touch live preferences; a failed flush can be retried', async () => {
  const ability = backupFixture();
  const existing = new Map([['choice', 'keyboard']]);
  sdk.prefs.set('persona_dictation', existing);
  const good = encoded({ persona_dictation: { choice: 'auto', lastLocale: 'en-US' } });
  const restore = async (raw, code = 10) => {
    sdk.files.set(staging, raw);
    return JSON.parse(await ability.onRestoreEx({ code }, ''))[0].errorCode;
  };
  for (const raw of ['', 'null', good.slice(0, -1), 'x'.repeat(65537), ...[
    { version: 2 }, { version: 0 }, { appVersionCode: 0 }, { appVersionCode: 21 }, { createdAtMs: -1 },
    { createdAtMs: Date.now() + 10 * 86400000 }, { stores: [] }
  ].map(fields => JSON.stringify({ ...JSON.parse(good), ...fields }))]) assert.equal(await restore(raw), '-1');
  for (const code of [0, 9, 21, NaN, '10']) assert.equal(await restore(good, code), '-1');
  sdk.shortRead = true;
  assert.equal(await restore(good), '-1');
  sdk.shortRead = false;
  assert.equal(sdk.writes, 0);
  sdk.failFlush = true;
  assert.equal(await restore(good), '-1');
  assert.deepEqual(Object.fromEntries(existing), { choice: 'keyboard' });
  sdk.failFlush = false;
  assert.equal(await restore(good), '0');
  assert.deepEqual(Object.fromEntries(existing), { choice: 'auto', lastLocale: 'en-US' });
});

test('PushKit shares refresh storms and bounds exponential retries even across repeated refreshes', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const pk = new NativePushKit();
  t.after(() => pk.shutdown());
  let reads = 0, attempts = 0;
  sdk.push.getToken = async () => { reads++; return 'device-1'; };
  const register = async () => { if (++attempts % 2) throw Error('offline'); return false; };
  await Promise.all([pk.initialize({}, { registerToken: register }), ...Array.from({ length: 50 }, () => pk.refreshToken())]);
  assert.equal(reads, 1);
  assert.equal(attempts, 1);
  for (let i = 0; i < push.PUSH_TOKEN_MAX_RETRIES; i++) {
    const min = 500 * 2 ** i;
    assert.equal(push.pushTokenRetryDelayMs(i, 0), min);
    assert.equal(push.pushTokenRetryDelayMs(i, 1), min * 2);
    t.mock.timers.tick(min - 1); await turn();
    await pk.refreshToken();
    assert.equal(attempts, i + 1);
    t.mock.timers.tick(min + 1); await turn();
    assert.equal(attempts, i + 2);
  }
  assert.equal(push.pushTokenRetryDelayMs(push.PUSH_TOKEN_MAX_RETRIES), 0);
  const getToken = sdk.push.getToken;
  sdk.push.getToken = async () => { throw Object.assign(Error('offline'), { code: 1000900011 }); };
  assert.equal(await pk.refreshToken(), false);
  sdk.push.getToken = getToken;
  await pk.refreshToken(); t.mock.timers.tick(60000); await turn();
  assert.equal(attempts, push.PUSH_TOKEN_MAX_RETRIES + 1);
});

test('token rotation rebinds each Hub once and forget fences late acknowledgements and retries', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const pk = new NativePushKit();
  t.after(() => pk.shutdown());
  sdk.push.getToken = async () => 'old';
  await pk.initialize({});
  const a = [], b = [], gate = Promise.withResolvers();
  const first = pk.registerWithHub(async token => { a.push(token); return token === 'old' ? gate.promise : true; }, 'one');
  await pk.registerWithHub(async token => { b.push(token); return false; }, 'two');
  sdk.push.rotate('new'); sdk.push.rotate('new'); await turn();
  pk.forgetHub('two'); gate.resolve(false); await first;
  t.mock.timers.tick(60000); await turn();
  assert.equal(pk.isRegisteredForHub('one'), true);
  assert.equal(pk.isRegisteredForHub('two'), false);
  assert.deepEqual(a, ['old', 'new']); assert.deepEqual(b, ['old', 'new']);
});

test('diagnostics do not echo tokens, contact details, status text or unexpected properties; remote replay is silent', async () => {
  for (const token of ['A1B2C3MNO9W9X0', 'me@example.com', '+15550100123', '1234567890', 'Ada Example', 'ab...34']) {
    const snap = buildPushKitDiagnosticsSnapshot({ token, registered: false, status: 'me@example.com', extra: token });
    assert.ok(!JSON.stringify(snap).includes(token));
    assert.ok(!JSON.stringify(snap).includes('me@example.com'));
    if (token !== 'A1B2C3MNO9W9X0') assert.equal(snap.maskedToken, '');
  }
  const remote = new Remote();
  const msg = { data: JSON.stringify({ message_id: 'notice-1', title: 'Update', body: 'Done' }) };
  assert.ok((await remote.onReceiveMessage(msg)).title);
  assert.deepEqual(await remote.onReceiveMessage(msg), {});
});

const job = { workId: work.WIDGET_REFRESH_WORK_ID, abilityName: work.WORK_SCHEDULER_ABILITY_NAME, bundleName: 'example.app' };
test('scheduler refuses foreign persisted IDs, coalesces duplicate jobs and applies native constraints', async () => {
  const controller = new NativeWorkSchedulerController();
  const ctx = { applicationInfo: { name: job.bundleName } };
  Object.assign(sdk.work, { starts: 0, stops: 0, jobs: [{ ...job, abilityName: 'Other' }] });
  assert.equal(await controller.scheduleAdaptiveRefresh(ctx), false);
  assert.equal(await controller.schedulePeriodicRefresh(ctx), false);
  assert.equal(await controller.cancelPeriodicRefresh(ctx), false);
  assert.equal(sdk.work.stops + sdk.work.starts, 0);
  sdk.work.jobs = [];
  const schedule = () => controller.scheduleAdaptiveRefresh(ctx);
  await Promise.all([schedule(), schedule()]);
  assert.equal(await schedule(), true);
  assert.equal(sdk.work.starts, 1); assert.equal(sdk.work.stops, 0);
  const [info] = sdk.work.jobs;
  assert.equal(info.networkType, sdk.work.NetworkType.NETWORK_TYPE_WIFI);
  assert.equal(info.isCharging, true); assert.equal(info.chargerType, 0);
  assert.equal(info.isDeepIdle, true); assert.equal(info.batteryStatus, 1);
  assert.equal(await controller.scheduleAdaptiveRefresh(ctx, { hasPendingWork: true }), true);
  assert.notEqual(sdk.work.jobs[0].isDeepIdle, true);
  assert.equal(sdk.work.jobs.length, 1);
});

test('forget cannot clear a later Hub generation while waiting for ownership or the storage queue', async t => {
  const controller = new NativeWorkSchedulerController();
  const ctx = { applicationInfo: { name: job.bundleName } };
  const old = sdk.work.obtainAllWorks;
  const ownership = Promise.withResolvers();
  let writes = [];
  const storageGate = Promise.withResolvers(), entered = Promise.withResolvers();
  sdk.widgets.update = async (_, keys, mutate) => {
    entered.resolve();
    await storageGate.promise;
    writes.push(...Object.keys(mutate({}).writes));
  };
  t.after(() => { sdk.work.obtainAllWorks = old; sdk.widgets.update = undefined; });
  sdk.work.obtainAllWorks = () => ownership.promise;
  const first = controller.clearOnForget('one', ctx);
  sdk.work.obtainAllWorks = old;
  await controller.scheduleAdaptiveRefresh(ctx);
  ownership.resolve([]); await first;
  const next = controller.clearOnForget('two', ctx);
  await entered.promise;
  await controller.scheduleAdaptiveRefresh(ctx);
  storageGate.resolve(); await next;
  assert.deepEqual(writes, []);
});

test('stop and deadline release a stalled execution and fence its late continuation', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const ability = new Scheduler();
  sdk.opens = 0;
  let reads = 0;
  for (const stop of [true, false]) {
    const gate = Promise.withResolvers();
    sdk.widgets.get = () => { reads++; return gate.promise; };
    ability.onWorkStart({ ...job, workId: job.workId + 1 });
    const run = ability.runBackgroundMaintenance();
    ability.onWorkStart(job);
    ability.onWorkStop({ ...job, abilityName: 'Other' });
    if (stop) ability.onWorkStop(job);
    else t.mock.timers.tick(work.WORK_SCHEDULER_DEADLINE_MS);
    assert.equal(await run, 0);
    gate.resolve(''); await turn();
    assert.equal(sdk.opens, 0);
  }
  assert.equal(reads, 2);
});

test('transient failure delays scheduler dispatch; a success resets the delay', async () => {
  const now = Date.now();
  const failure = work.recordWorkSchedulerOutcome(work.defaultWorkSchedulerHealth(), { nowMs: now, ok: false });
  const delay = work.computeAdaptiveWorkCycleMs({ consecutiveFailures: 1 });
  assert.ok(delay > work.WORK_SCHEDULER_DEFAULT_CYCLE_MS);
  assert.ok(work.shouldBackOffWork(failure, now + delay - 1));
  assert.ok(!work.shouldBackOffWork(failure, now + delay));
  assert.ok(!work.shouldBackOffWork(work.recordWorkSchedulerOutcome(failure, { nowMs: now, ok: true }), now));
  sdk.opens = 0; sdk.widgets.get = async () => JSON.stringify(failure);
  assert.equal(await new Scheduler().runBackgroundMaintenance(), 0);
  assert.equal(sdk.opens, 0);
});

function storage() {
  const data = new Map();
  return { data, async get(key) { return data.get(key) || ''; }, async remove(key) { data.delete(key); },
    async put(key, value) { if (this.fail) throw Error('disk full'); data.set(key, value); } };
}
const sample = (id, endMs) => ({ id, endMs, json: { value: 1 } });
test('incremental pages use a stable timestamp tie-break, discard duplicates and cap the oldest unseen batch', () => {
  const rows = [sample('z', 10), sample('a', 9), sample('b', 10), sample('z', 10), sample('x', 11), sample('a', NaN)];
  assert.deepEqual(health.nextHealthSyncBatch(rows, { id: 'b', endMs: 10 }, 10), [sample('z', 10)]);
  const many = Array.from({ length: 700 }, (_, i) => sample(String(i), i + 1)).reverse();
  const batch = health.nextHealthSyncBatch(many, { id: '', endMs: 0 }, 700, 5000);
  assert.equal(batch.length, health.MAX_WATCHED_SAMPLES_PER_TYPE);
  assert.equal(batch[0].endMs, 1);
  assert.equal(health.nextHealthSyncBatch(many, batch.at(-1), 700)[0].endMs, batch.length + 1);
});

test('watched sample cursor and rows commit together, including retry after a rejected delivery', async () => {
  const backing = storage();
  const save = (...samples) => sync.saveWatchedSampleSnapshot(backing, 'hr', { type: 'hr', asOfMs: 100, samples }, 'watch');
  const load = () => sync.loadWatchedSampleSnapshot(backing, 'hr', 'watch');
  assert.equal(await save(sample('a', 10)), true);
  backing.fail = true;
  assert.equal(await save(sample('b', 20)), false);
  assert.deepEqual((await load()).cursor, { id: 'a', endMs: 10 });
  backing.fail = false;
  assert.equal(await save(sample('b', 20), sample('b', 20), sample('old', 8)), true);
  assert.equal(await save(sample('b', 20)), false);
  const snapshot = await load();
  assert.deepEqual(snapshot.cursor, { id: 'b', endMs: 20 });
  assert.deepEqual(snapshot.samples.map(s => s.id).sort(), ['a', 'b']);
});

test('denied and revoked health reads do not prompt, spin, or advance the durable watermark', async () => {
  const backing = storage(), now = Date.now(), context = {};
  const refresh = scope => sync.refreshLockedSnapshotIfStale(context, backing, now, scope);
  const kit = sdk.health;
  Object.assign(kit, { granted: [], checks: 0, prompts: 0, reads: 0 });
  assert.equal(await refresh('denied'), false);
  assert.equal(await refresh('denied'), false);
  assert.equal(kit.checks, 1); assert.equal(kit.reads, 0);
  assert.equal((await sync.syncDailySummary(context)).state, 'unauthorized');
  assert.equal(kit.prompts, 0);
  const point = { startTime: now - 1000, endTime: now, fields: { step: 5 } };
  const rows = [point, point];
  kit.granted = [{ id: 1 }]; kit.read = () => { kit.granted = []; return rows; };
  assert.equal(await refresh('revoked'), false);
  assert.equal(backing.data.size, 0);
  kit.granted = [{ id: 1 }]; kit.read = () => rows;
  backing.fail = true;
  assert.equal(await refresh('retry'), false);
  assert.equal(backing.data.size, 0);
  backing.fail = false;
  assert.equal(await refresh('retry'), true);
  const summary = await sync.loadSummarySnapshot(backing, 'retry');
  assert.equal(summary.dailyThroughMs, now);
  assert.equal(Object.values(summary.rows)[0].steps, 5);
  assert.equal(await refresh('retry'), false);
});


test('an empty watched refresh prunes expired samples without acknowledging newer input', async () => {
  const backing = storage();
  const save = (asOfMs, samples) => sync.saveWatchedSampleSnapshot(backing, 'hr', { type: 'hr', asOfMs, samples }, 'aged');
  assert.equal(await save(20, [sample('old', 10)]), true);
  await save(8 * 86400000, []);
  const snapshot = await sync.loadWatchedSampleSnapshot(backing, 'hr', 'aged');
  assert.deepEqual(snapshot.samples, []);
  assert.deepEqual(snapshot.cursor, { id: 'old', endMs: 10 });
});

test('a revocation while the daily put is awaiting storage rolls back the durable row', async () => {
  const backing = storage(), context = {}, now = Date.now();
  const kit = sdk.health;
  kit.granted = [{ id: 1 }];
  kit.read = () => [{ startTime: now, endTime: now, fields: { step: 10 } }];
  const prior = { asOfMs: now - 86400000, metrics: ['steps'], rows: {}, windowDays: 1 };
  assert.equal(await sync.saveSummarySnapshot(backing, prior, 'pending'), true);
  const before = [...backing.data.entries()];
  const started = Promise.withResolvers(), gate = Promise.withResolvers();
  backing.put = async (key, value) => { started.resolve(); await gate.promise; backing.data.set(key, value); };
  const pending = sync.refreshLockedSnapshotIfStale(context, backing, now, 'pending');
  await started.promise;
  assert.equal(await sync.setOptIn(context, 'pending', false), true);
  gate.resolve();
  assert.equal(await pending, false);
  assert.deepEqual([...backing.data.entries()], before);
});

test('daily pagination probes exact EOF and resumes dense histories at a local day boundary', async () => {
  const sdkHealth = sdk.health;
  const now = new Date(2026, 10, 2, 12).getTime();
  const firstDay = new Date(2026, 9, 31, 12).getTime();
  const boundary = new Date(2026, 10, 2).getTime();
  const rows = Array.from({ length: 4096 }, (_, i) => ({ startTime: firstDay + i, fields: { step: 1 } }));
  const requests = [];
  sdkHealth.granted = [{ id: 1 }];
  sdkHealth.read = req => {
    requests.push(req);
    return rows.filter(r => r.startTime >= req.startTime).slice(req.offset, req.offset + req.count);
  };
  const backing = storage();
  const refresh = scope => sync.refreshLockedSnapshotIfStale({}, backing, now, scope);
  assert.equal(await refresh('exact'), true);
  assert.equal(requests.at(-1).offset, 4096);
  assert.equal((await sync.loadSummarySnapshot(backing, 'exact')).dailyThroughMs, now);
  rows.push({ startTime: now, fields: { step: 3 } });
  assert.equal(await refresh('dense'), true);
  assert.equal((await sync.loadSummarySnapshot(backing, 'dense')).dailyThroughMs, boundary);
  assert.equal(await refresh('dense'), true);
  assert.equal(requests.at(-1).startTime, boundary);
  assert.ok(requests.every(req => req.count <= 512));
  const saved = await sync.loadSummarySnapshot(backing, 'dense');
  assert.equal(saved.dailyThroughMs, now);
  assert.deepEqual(Object.values(saved.rows).map(row => row.steps), [4096, 3]);
});
