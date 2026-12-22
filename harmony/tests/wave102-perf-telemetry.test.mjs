import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  StartupTtiTracker, FrameJankTracker, MemoryWatermarkTracker
} from '../entry/src/main/ets/core/PerfTelemetry.ts';

function near(actual, expected) {
  assert.ok(Math.abs(actual - expected) < 1e-7, `${actual} != ${expected}`);
}

function sample(atMs, used) {
  return { atMs, vmHeapUsedKb: used, vmHeapTotalKb: used * 2, rssKb: used * 4,
    pssKb: used * 3, nativeHeapKb: used / 2 };
}

test('cold TTI is single-fire, additive and inclusive at budget; skew cannot move a milestone backwards', () => {
  const tracker = new StartupTtiTracker();
  tracker.markInteractive(10000);
  tracker.markAbilityCreate(0);
  tracker.markAbilityCreate(4000);
  tracker.markWindowStageCreate(100);
  tracker.markWindowStageCreate(3000);
  tracker.markFirstPaint(90);
  tracker.markFirstPaint(2000);
  assert.equal(tracker.snapshot().cold, undefined);
  tracker.markInteractive(1500);
  tracker.markInteractive(1550);
  const snapshot = tracker.snapshot();
  assert.equal(snapshot.cold_budget_ms, 1500);
  assert.deepEqual(snapshot.cold, { kind: 'cold', ttiMs: 1500, withinBudget: true,
    create_to_window_ms: 100, window_to_paint_ms: 0, paint_to_interactive_ms: 1400 });
  snapshot.cold.ttiMs = -1;
  assert.equal(tracker.snapshot().cold.ttiMs, 1500);
  const late = new StartupTtiTracker();
  late.markAbilityCreate(100);
  late.markWindowStageCreate(120);
  late.markFirstPaint(150);
  late.markInteractive(1601);
  assert.deepEqual(late.snapshot().cold, { kind: 'cold', ttiMs: 1501, withinBudget: false,
    create_to_window_ms: 20, window_to_paint_ms: 30, paint_to_interactive_ms: 1451 });
});

test('warm resumes ignore duplicate marks and abandon interrupted epochs', () => {
  const tracker = new StartupTtiTracker();
  tracker.markWarmInteractive(10);
  tracker.markForeground(500);
  tracker.markForeground(800);
  tracker.markWarmInteractive(900);
  tracker.markWarmInteractive(1100);
  assert.equal(tracker.snapshot().warm_budget_ms, 400);
  assert.deepEqual(tracker.snapshot().warm, { kind: 'warm', ttiMs: 400, withinBudget: true });
  tracker.markForeground(1000);
  tracker.markBackground();
  tracker.markWarmInteractive(5000);
  assert.equal(tracker.snapshot().warmCount, 1);
  tracker.markForeground(2000);
  tracker.markWarmInteractive(1900);
  assert.equal(tracker.snapshot().warm.ttiMs, 0);
  tracker.markForeground(3000);
  tracker.markWarmInteractive(3401);
  assert.equal(tracker.snapshot().warmCount, 3);
  assert.deepEqual(tracker.snapshot().warm, { kind: 'warm', ttiMs: 401, withinBudget: false });
});

for (const hz of [60, 90, 120]) {
  test(`${hz} Hz strict slow/jank boundaries and inclusive freeze boundary`, () => {
    const tracker = new FrameJankTracker(hz);
    const budget = 1000 / hz;
    assert.equal(tracker.snapshot().fps, 0);
    for (const ms of [0, -1, NaN, Infinity, budget, 1.5 * budget, 1.5 * budget + 0.01,
      2 * budget, 2 * budget + 0.01, 699.99, 700]) tracker.recordFrameDurationMs(ms);
    const metrics = tracker.snapshot();
    near(metrics.budgetMs, budget);
    assert.equal(metrics.sampleCount, 7);
    assert.equal(metrics.nominalFrames, 2);
    assert.equal(metrics.slowFrames, 5);
    assert.equal(metrics.jankFrames, 3);
    assert.equal(metrics.frozenFrames, 1);
  });
}

test('nanosecond targets govern the following interval, not the previous one or a pause', () => {
  const frames = new FrameJankTracker();
  frames.onFrame(0, 8333333);
  frames.onFrame(14000000, 30666667); // 14 ms is slow at 120 Hz
  frames.onFrame(28000000, 39111111); // 14 ms is nominal at 60 Hz
  frames.onFrame(28000000);
  frames.onFrame(1000);
  frames.onFrame(NaN);
  frames.onFrame(51000000); // 23 ms is jank at 90 Hz
  assert.equal(frames.snapshot().refreshHz, 90);
  assert.equal(frames.snapshot().slowFrames, 2);
  assert.equal(frames.snapshot().jankFrames, 1);
  frames.onBackground();
  frames.onFrame(8e9, 8e9 + 16666667);
  frames.onFrame(8e9 + 16000000);
  assert.equal(frames.snapshot().sampleCount, 4);
  assert.equal(frames.snapshot().frozenFrames, 0);
  assert.equal(frames.snapshot().totalWindowMs, 67);
});

test('nearest-rank percentiles, FPS and hitch ratio use the full rolling window, not the 50-event history', () => {
  const frames = new FrameJankTracker();
  for (let ms = 1; ms <= 100; ms++) frames.recordFrameDurationMs(ms, ms * 100);
  const first = frames.snapshot();
  near(first.meanMs, 50.5);
  near(first.fps, 1000 / 50.5);
  assert.equal(first.p95Ms, 95);
  assert.equal(first.p99Ms, 99);
  near(first.hitchMs, 5050 - 325 - 75 * (1000 / 60));
  near(first.hitchTimeRatio, first.hitchMs / 5050);
  assert.equal(first.recentHitchesMs.length, 50);
  near(first.recentHitchesMs[0], 51 - 1000 / 60);
  first.recentHitchesMs.length = 0;
  frames.recordFrameDurationMs(730);
  for (let i = 0; i < 300; i++) frames.recordFrameDurationMs(10);
  const rolling = frames.snapshot();
  assert.equal(rolling.sampleCount, 300);
  assert.equal(rolling.p99Ms, 10);
  assert.equal(rolling.fps, 100);
  assert.equal(rolling.hitchTimeRatio, 0);
  assert.equal(rolling.frozenFrames, 0);
  assert.equal(rolling.recentHitchesMs.length, 50);
  near(rolling.recentHitchesMs.at(-1), 730 - 1000 / 60);
});

test('memory peaks survive ring wrap and invalid readings; trim drops reset only sustained growth', () => {
  const memory = new MemoryWatermarkTracker(3, 100);
  const high = sample(0, 1000);
  memory.recordSample(high);
  high.rssKb = 1;
  for (let i = 1; i <= 150; i++) memory.recordSample(sample(i * 100, 10));
  memory.recordSample(sample(15001, NaN));
  memory.recordSample(sample(15002, 40));
  memory.recordSample(sample(15100, 20));
  memory.recordSample(sample(15200, 30));
  assert.equal(memory.snapshot().slopeWarning, false);
  memory.recordSample(sample(15300, 40));
  memory.recordTrim('low', 2, 0, 40, 44);
  assert.equal(memory.snapshot().slopeWarning, true);
  assert.equal(memory.snapshot().lastTrim.reclaimedVmKb, 0);
  memory.recordTrim('critical', 3, 1, 44, 0);
  assert.equal(memory.snapshot().slopeWarning, true);
  memory.recordTrim('critical', 3, 1, 44, 20);
  const result = memory.snapshot();
  assert.equal(result.slopeWarning, false);
  assert.equal(result.trimCount, 3);
  assert.deepEqual(result.lastTrim, { level: 'critical', evictedFilesCount: 3,
    evictedModulesCount: 1, reclaimedVmKb: 24 });
  assert.equal(result.sampleCount, 120);
  assert.equal(result.peakRssKb, 4000);
  assert.equal(result.peakPssKb, 3000);
  assert.equal(result.peakVmHeapUsedKb, 1000);
  assert.equal(result.peakNativeHeapKb, 500);
  result.lastTrim.level = 'untrusted';
  assert.equal(memory.snapshot().lastTrim.level, 'critical');
});

// Exercise the real .ets lifecycle and API wrapper. Only the platform modules
// are replaced; keep the injected optimizer and telemetry implementation intact.
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.')) return { url: 'perf-test:' + specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/HarmonyPerfMonitor.ets')) {
      const ext = specifier.startsWith('../core/') ? '.ts' : '.ets';
      return { url: new URL(specifier + ext, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('perf-test:')) return { format: 'module', shortCircuit: true, source: `
      export const AbilityConstant = {}, appMemoryOptimizer = {}, systemDateTime = {};
      export class FrameCallback {}
      export const UIContext = {}, window = {};
      export const taskpool = {Task: class {constructor(fn) { this.fn = fn; }}, execute: task => task.fn()};
      export const hidebug = {}, hiAppEvent = {}, displaySync = {};
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace('@Concurrent', '')) };
    return next(url, context);
  }
});
const { HarmonyPerfMonitor } = await import('../entry/src/main/ets/platform/HarmonyPerfMonitor.ets');
const { NativeMemoryOptimizer } = await import('../entry/src/main/ets/platform/NativeMemoryOptimizer.ets');
const { hidebug, hiAppEvent } = await import('@kit.PerformanceAnalysisKit');
const { displaySync } = await import('@kit.ArkGraphics2D');
hooks.deregister();

test('foreground ownership fences queued callbacks, interrupted resumes and disposed epochs', async t => {
  let now = 100, used = 400, stops = 0, unwatch = 0, resolvePss;
  const callbacks = [];
  const optimizer = new NativeMemoryOptimizer({ canUseCapability: () => false });
  const monitor = new HarmonyPerfMonitor({
    nowMs: () => now,
    readMemory: at => sample(at, used),
    readPssKb: () => new Promise(resolve => { resolvePss = resolve; }),
    startFrames: callback => { callbacks.push(callback); return () => { stops++; }; },
    watchEvents: () => () => { unwatch++; }
  }, optimizer);
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  assert.equal(callbacks.length, 0);
  monitor.onForeground();
  monitor.onForeground();
  monitor.markInteractive();
  assert.equal(monitor.snapshot().startup.cold, undefined);
  now = 125;
  monitor.onContentLoaded({ postFrameCallback: frame => frame.onIdle(1) }, true);
  assert.equal(monitor.snapshot().startup.cold.ttiMs, 25);
  callbacks[0](0);
  callbacks[0](10000000);
  assert.equal(monitor.snapshot().startup.warmCount, 0);
  monitor.onBackground();
  monitor.onBackground();
  monitor.onForeground();
  monitor.onBackground();
  now = 8000;
  monitor.onForeground();
  callbacks[0](5000000000);
  callbacks[1](6000000000);
  now = 8200;
  callbacks[2](8000000000);
  callbacks[2](8010000000);
  const state = monitor.snapshot();
  assert.equal(state.startup.warm.ttiMs, 200);
  assert.equal(state.startup.warmCount, 1);
  assert.equal(state.frames.frozenFrames, 0);
  assert.equal(state.frames.sampleCount, 2);
  optimizer.addTrimListener(() => { used = 300; });
  const unsubscribe = optimizer.subscribeReport(() => { throw Error('observer failure'); });
  assert.equal(optimizer.handleMemoryLevel(0).trimListenersInvoked, 1);
  unsubscribe();
  unsubscribe();
  assert.equal(monitor.snapshot().memory.lastTrim.reclaimedVmKb, 100);
  const pending = monitor.sampleMemoryNow();
  monitor.dispose();
  monitor.dispose();
  assert.equal(stops, 3);
  assert.equal(unwatch, 1);
  assert.equal(optimizer.reportListenerCount, 0);
  assert.equal(monitor.activeHandleCount, 0);
  monitor.markAbilityCreate();
  resolvePss(99999);
  assert.equal(await pending, undefined);
  callbacks[2](10000000000);
  assert.equal(monitor.snapshot().memory.sampleCount, 0);
  assert.equal(monitor.snapshot().startup.cold, undefined);
});

test('adaptive display downshift does not manufacture slow frames', () => {
  const frames = new FrameJankTracker(120);
  frames.onFrame(0, 33333333);
  frames.onFrame(33333333, 66666666);
  assert.equal(frames.snapshot().refreshHz, 30);
  assert.equal(frames.snapshot().nominalFrames, 1);
});

test('an unavailable VM counter cannot hide sustained process growth', () => {
  const tracker = new MemoryWatermarkTracker(2, 10);
  tracker.recordSample(sample(0, 10));
  tracker.recordSample(sample(10, 12));
  tracker.recordSample({ ...sample(20, 14), vmHeapUsedKb: 0 });
  assert.equal(tracker.snapshot().slopeWarning, true);
  assert.equal(tracker.snapshot().rssKb, 56);
  tracker.recordSample(sample(30, 10));
  assert.equal(tracker.snapshot().slopeWarning, false);
});

test('cold and warm interactivity require a rendered ready frame in the current epoch', async t => {
  let now = 0, tick;
  const queue = [];
  const context = { postFrameCallback: callback => queue.push(callback) };
  const stage = { getMainWindowSync: () => ({ getUIContext: () => context }) };
  const monitor = new HarmonyPerfMonitor({
    nowMs: () => now, readMemory: at => sample(at, 100),
    startFrames: callback => { tick = callback; return () => {}; }
  });
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onContentLoaded(context, false);
  monitor.onForeground(stage);
  await Promise.resolve();
  assert.equal(monitor.snapshot().memory.peakVmHeapUsedKb, 100);
  now = 50;
  queue.shift().onIdle(1);
  now = 150;
  monitor.onModelReady(stage);
  tick(1e9);
  assert.equal(monitor.snapshot().startup.cold, undefined);
  now = 160;
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.cold.paint_to_interactive_ms, 110);
  monitor.onBackground();
  monitor.onForeground(stage);
  monitor.onBackground();
  now = 5000;
  monitor.onForeground(stage);
  tick(5e9);
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.warmCount, 0);
  now = 5420;
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.warm.ttiMs, 420);
  assert.equal(monitor.snapshot().status, 'degraded');
  monitor.dispose();
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onForeground(stage);
  monitor.onContentLoaded(context, true);
  monitor.onBackground();
  now = 9000;
  monitor.onForeground(stage);
  queue.shift().onIdle(1);
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.cold, undefined);
  assert.equal(monitor.snapshot().startup.warmCount, 1);
});

function checkSafe(value) {
  if (typeof value === 'object' && value !== null) {
    for (const child of Object.values(value)) checkSafe(child);
  } else if (typeof value === 'string') {
    assert.ok(['cold', 'warm', 'ok', 'degraded', 'normal', 'moderate', 'low', 'critical'].includes(value));
  } else assert.ok(Number.isFinite(value) || typeof value === 'boolean');
}

test('SDK guards, partial readings, cleanup on failed start and allowlisted diagnostics only', async t => {
  const previous = globalThis.canIUse;
  globalThis.canIUse = () => true;
  t.after(() => { globalThis.canIUse = previous; });
  let watcher, removed, frame, off, stopped = 0;
  const unsupported = () => { throw Error('unavailable'); };
  Object.assign(hidebug, {
    getAppVMMemoryInfo: () => ({ heapUsed: 1024n, totalHeap: 2048n }),
    getRssInfo: unsupported, getPss: () => 3000n, getNativeHeapAllocatedSize: () => 4096n
  });
  Object.assign(hiAppEvent, {
    domain: { OS: 'OS' }, event: { APP_FREEZE: 'a', MAIN_THREAD_JANK: 'b', RESOURCE_OVERLIMIT: 'c' },
    addWatcher: obj => { watcher = obj; }, removeWatcher: obj => { removed = obj; }
  });
  displaySync.create = () => ({ on: (_, fn) => { frame = fn; }, start: unsupported,
    off: (_, fn) => { off = fn; }, stop: () => { stopped++; } });
  const optimizer = new NativeMemoryOptimizer({ canUseCapability: () => true,
    evictFilePages: async () => {}, evictModuleFilePages: async () => {} }, ['private.so'], ['privateModule']);
  const monitor = new HarmonyPerfMonitor(undefined, optimizer);
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.markFirstPaint();
  monitor.markInteractive();
  monitor.onForeground();
  assert.equal(stopped, 1);
  assert.ok(frame && off === frame);
  const reading = await monitor.sampleMemoryNow();
  assert.equal(reading.pssKb, 3000);
  assert.equal(reading.rssKb, 0);
  assert.equal(reading.vmHeapTotalKb, 2048);
  assert.equal(reading.nativeHeapKb, 4);
  hidebug.getAppVMMemoryInfo = unsupported;
  hidebug.getPss = unsupported;
  assert.equal((await monitor.sampleMemoryNow()).nativeHeapKb, 4);
  assert.equal(monitor.snapshot().status, 'ok');
  optimizer.handleMemoryLevel(2);
  const payload = { params: { session: '/private/example', timezone: 'UTC', locale: 'en-US', user: 'private' } };
  watcher.onReceive('OS', ['a', 'b', 'b', 'c', 'private'].map(name => ({ name, appEventInfos: [payload] })));
  const json = monitor.exportDiagnosticsJson();
  const result = JSON.parse(json);
  assert.equal(result.mainThreadJanks, 2);
  assert.equal(result.appFreezes, 1);
  assert.equal(result.resourceOverlimits, 1);
  assert.equal(result.status, 'degraded');
  assert.equal(result.memory.lastTrim.evictedFilesCount, 1);
  assert.equal(result.memory.lastTrim.evictedModulesCount, 1);
  assert.doesNotMatch(json, /private|session|user|locale|timezone|culture|path|fileName|atMs|timestamp|UTC|en-US/i);
  checkSafe(result);
  monitor.dispose();
  assert.equal(removed, watcher);
  assert.equal(monitor.activeHandleCount, 0);
});
