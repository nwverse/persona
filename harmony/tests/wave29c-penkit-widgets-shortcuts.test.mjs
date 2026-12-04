import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

import {
  BARREL_DOUBLE_TAP_DEBOUNCE_MS,
  BarrelToolSwitchState,
  DEFAULT_SHAPE_HOLD_MS,
  PalmRejectionFilter,
  PenStrokeSession,
  classifyInputSource,
  computeWidthFactor,
  hitTestMarksForEraser,
  mapNativeShapeType,
  normalizePenPressure,
  predictNextPoint,
  recognizeInstantShape,
  shouldTriggerShapeHold,
  smoothStrokePoints
} from '../entry/src/main/ets/core/PenkitStroke.ts';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_RECONCILE_FLAG_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  applyOptimisticTodoToggle,
  buildWidgetCardsSnapshot,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  parseWidgetFormEvent,
  serializePendingTodoToggles,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject
} from '../entry/src/main/ets/core/WidgetCards.ts';
import {
  SHORTCUT_ACTION_NEEDS_YOU,
  SHORTCUT_ACTION_NEW_CHAT,
  SHORTCUT_ACTION_OPEN_CHAT,
  SHORTCUT_ACTION_OPEN_MACHINES,
  SHORTCUT_ACTION_OPEN_TODOS,
  SHORTCUT_ACTION_OPEN_USAGE,
  SHORTCUT_ACTION_QUICK_RECORD,
  computeShortcutVisibilityPlan,
  encodeHomeShortcutRoute,
  parseHomeLaunchWant,
  parseRecentChatShortcuts,
  projectRecentChatShortcuts,
  serializeRecentChatShortcuts
} from '../entry/src/main/ets/core/HomeShortcuts.ts';

const w29cState = {
  caps: new Set([
    'SystemCapability.Stylus.Handwrite',
    'SystemCapability.Stylus.StylusService',
    'SystemCapability.ResourceSchedule.WorkScheduler',
    'SystemCapability.BundleManager.BundleFramework.Launcher'
  ]),
  boostActions: [],
  boostThrow201: false,
  predictedPoint: { x: 142, y: 88 },
  shapeCallbacks: [],
  shapeProcessedCount: 0,
  shapeReleasedCount: 0,
  shapePauseMs: 0,
  shapeAreas: [],
  doubleTapListeners: new Set(),
  squeezeListeners: new Set(),
  sensorSupported: true,
  prefsStores: new Map(),
  formUpdates: [],
  failFormIds: new Set(),
  startedWorks: [],
  stoppedWorks: [],
  clearedWorks: 0,
  shortcutSupported: true,
  shortcutVisibilityCalls: [],
  declaredShortcuts: ['ask_persona', 'pending_approvals', 'new_chat', 'open_todos', 'recent_chat_1', 'recent_chat_2'],
  localUnknownMutationKeys: []
};
globalThis.__wave29c = w29cState;
globalThis.canIUse = (cap) => w29cState.caps.has(cap);
globalThis.TouchType = { Down: 0, Up: 1, Move: 2, Cancel: 3 };

function getMockStore(name) {
  let map = w29cState.prefsStores.get(name);
  if (!map) {
    map = new Map();
    w29cState.prefsStores.set(name, map);
  }
  return {
    getSync(key, def) { return map.has(key) ? map.get(key) : def; },
    putSync(key, val) { map.set(key, val); },
    async put(key, val) { map.set(key, val); },
    async flush() {}
  };
}
w29cState.getMockStore = getMockStore;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w29c-kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (specifier === '../platform/LocalStore') {
        return { url: 'w29c-stub:local-store', shortCircuit: true };
      }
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
    if (url === 'w29c-stub:local-store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__wave29c;
          export class LocalStore {
            async open() {}
            async keys(prefix, contains) {
              if (prefix === 'mutations:' && contains === '"state":"unknown"') {
                return s.localUnknownMutationKeys.slice();
              }
              return [];
            }
            async close() {}
          }
        `
      };
    }
    if (url.startsWith('w29c-kit:')) {
      const kit = url.slice('w29c-kit:'.length);
      const map = {
        '@kit.Penkit': `
          const s = globalThis.__wave29c;
          export class PointPredictor {
            getPredictionPoint() { return s.predictedPoint; }
          }
          export class StylusFrameBoost {
            forceRefreshOneFrame(action) {
              if (s.boostThrow201) { const err = new Error('Permission denied'); err.code = 201; throw err; }
              s.boostActions.push(action);
              return 0;
            }
          }
          export class InstantShapeGenerator {
            notifyAreaChange(w, h) { s.shapeAreas.push({ w, h }); }
            setPauseTime(ms) { s.shapePauseMs = ms; }
            onShapeRecognized(cb) { s.shapeCallbacks.push(cb); return this; }
            processTouchEvent() { s.shapeProcessedCount++; }
            release() { s.shapeReleasedCount++; }
          }
          export class HandwriteController {
            async save() {}
            load() {}
          }
          export const stylusInteraction = {
            isSensorSupported() { return s.sensorSupported; },
            on(type, cb) {
              if (type === 'doubleTap') s.doubleTapListeners.add(cb);
              if (type === 'squeeze') s.squeezeListeners.add(cb);
            },
            off(type, cb) {
              if (type === 'doubleTap') cb ? s.doubleTapListeners.delete(cb) : s.doubleTapListeners.clear();
              if (type === 'squeeze') cb ? s.squeezeListeners.delete(cb) : s.squeezeListeners.clear();
            }
          };
        `,
        '@kit.BackgroundTasksKit': `
          const s = globalThis.__wave29c;
          export const workScheduler = {
            NetworkType: { NETWORK_TYPE_ANY: 0, NETWORK_TYPE_WIFI: 2 },
            startWork(info) { s.startedWorks.push(info); },
            stopWork(info, cancel) { s.stoppedWorks.push({ info, cancel }); },
            stopAndClearWorks() { s.clearedWorks++; }
          };
          export class WorkSchedulerExtensionAbility {
            constructor() { this.context = { applicationInfo: { name: 'com.example.persona.harmony' } }; }
          }
        `,
        '@kit.FormKit': `
          const s = globalThis.__wave29c;
          export class FormExtensionAbility {
            constructor() { this.context = { applicationInfo: { name: 'com.example.persona.harmony' } }; }
          }
          export const formInfo = {
            FormDimension: { Dimension_2_2: 2, Dimension_2_4: 3, Dimension_4_4: 4 },
            FormParam: {
              IDENTITY_KEY: 'ohos.extra.param.key.form_identity',
              DIMENSION_KEY: 'ohos.extra.param.key.form_dimension',
              NAME_KEY: 'ohos.extra.param.key.form_name'
            }
          };
          export const formBindingData = { createFormBindingData(obj) { return { data: obj }; } };
          export const formProvider = {
            async updateForm(formId, binding) {
              if (s.failFormIds.has(formId)) throw new Error('form_not_found');
              s.formUpdates.push({ formId, data: binding.data });
            }
          };
        `,
        '@kit.ArkData': `
          const s = globalThis.__wave29c;
          export const preferences = {
            getPreferencesSync(_ctx, opts) { return s.getMockStore(opts.name); },
            async getPreferences(_ctx, name) { return s.getMockStore(typeof name === 'string' ? name : name.name); }
          };
        `,
        '@kit.AbilityKit': `
          const s = globalThis.__wave29c;
          export const common = {};
          export const Want = {};
          export const shortcutManager = {
            isShortcutSupported() { return s.shortcutSupported; },
            async getAllShortcutInfoForSelf() { return s.declaredShortcuts.map((id) => ({ id })); },
            async setShortcutVisibleForSelf(id, visible) { s.shortcutVisibilityCalls.push({ id, visible }); }
          };
        `
      };
      return { format: 'module', shortCircuit: true, source: map[kit] || 'export {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/^@ObservedV2\s*$/gm, '')
        .replace(/^(\s*)@Trace\s+/gm, '$1');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { NativePenkitSession, mapTouchTypeToFrameBoostAction, probePenkitCapabilities } =
  await import('../entry/src/main/ets/platform/NativePenkit.ets');
const { NativeWorkSchedulerController, WIDGET_REFRESH_WORK_ID, MIN_WORK_SCHEDULER_CYCLE_MS } =
  await import('../entry/src/main/ets/platform/NativeWorkScheduler.ets');
const { default: PersonaWorkSchedulerAbility } =
  await import('../entry/src/main/ets/workscheduler/PersonaWorkSchedulerAbility.ets');
const { default: PersonaFormAbility } =
  await import('../entry/src/main/ets/formability/PersonaFormAbility.ets');
const { drainPendingWidgetTodoToggles, buildWidgetCardsSnapshotFromModel } =
  await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const { NativeHomeShortcutsController } =
  await import('../entry/src/main/ets/platform/NativeHomeShortcuts.ets');

// ---------------------------------------------------------------------------
// 1. PenkitStroke pure-TS engine: smoothing, pressure, palm rejection, shapes, barrel toggle
// ---------------------------------------------------------------------------
test('PenkitStroke classifies input sources, modulates stylus pressure/velocity width, and rejects palms', () => {
  assert.equal(classifyInputSource(2), 'pen');
  assert.equal(classifyInputSource(1), 'finger');
  assert.equal(classifyInputSource(3), 'mouse');
  assert.equal(classifyInputSource(0), 'unknown');

  assert.equal(normalizePenPressure(32768, 'pen') > 0.49 && normalizePenPressure(32768, 'pen') < 0.51, true);
  assert.equal(normalizePenPressure(0.85, 'pen'), 0.85);

  const lightStroke = computeWidthFactor('pen', 0.15, 1.4, 0, 0, 1);
  const firmStroke = computeWidthFactor('pen', 0.95, 0.1, 45, 20, 1);
  assert.ok(firmStroke > lightStroke * 1.35, `expected firm stylus (${firmStroke}) > light (${lightStroke})`);

  const fingerFast = computeWidthFactor('finger', 0.9, 1.5, 0, 0, 1);
  const fingerSlow = computeWidthFactor('finger', 0.1, 0.1, 0, 0, 1);
  assert.ok(fingerSlow >= fingerFast && fingerFast >= 0.78 && fingerSlow <= 1.18);

  // Palm rejection filter: allows normal finger when no stylus active, rejects broad palm & stylus-lock touches
  const palmFilter = new PalmRejectionFilter(false, 24, 900);
  const fingerNormal = {
    x: 50, y: 60, timestampMs: 1000, pressure: 0.5, tiltX: 0, tiltY: 0,
    source: 'finger', contactArea: 12, touchId: 1
  };
  assert.deepEqual(palmFilter.evaluate(fingerNormal), { accept: true, reason: 'finger_allowed' });

  const broadPalm = { ...fingerNormal, timestampMs: 1100, contactArea: 34 };
  assert.deepEqual(palmFilter.evaluate(broadPalm), { accept: false, reason: 'palm_area' });

  const penDown = { ...fingerNormal, timestampMs: 2000, source: 'pen', contactArea: 2 };
  assert.deepEqual(palmFilter.evaluate(penDown), { accept: true, reason: 'stylus' });
  assert.equal(palmFilter.stylusDetected, true);

  // Incidental finger contact 300ms after pen is blocked by active stylus lock
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 2300 }), {
    accept: false,
    reason: 'active_stylus_lock'
  });
  // After lock expires, normal finger drawing resumes smoothly
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 3200 }), {
    accept: true,
    reason: 'finger_allowed'
  });
  // Stylus-only mode blocks all finger contacts
  palmFilter.stylusOnlyMode = true;
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 5000 }), {
    accept: false,
    reason: 'stylus_only_finger'
  });
});

test('PenkitStroke smooths strokes, predicts low-latency tail, recognizes shapes, handles barrel toggle & eraser hit-test', () => {
  const samples = [
    { x: 10, y: 10, timestampMs: 100, pressure: 0.5, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 },
    { x: 24, y: 12, timestampMs: 108, pressure: 0.6, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 },
    { x: 40, y: 15, timestampMs: 116, pressure: 0.7, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 },
    { x: 58, y: 18, timestampMs: 124, pressure: 0.75, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 }
  ];
  const smoothed = smoothStrokePoints(samples);
  assert.equal(smoothed.length, 4);
  assert.deepEqual({ x: smoothed[0].x, y: smoothed[0].y }, { x: 10, y: 10 });
  assert.deepEqual({ x: smoothed[3].x, y: smoothed[3].y }, { x: 58, y: 18 });

  const pred = predictNextPoint(samples, 12);
  assert.ok(pred, 'expected predicted tail point');
  assert.equal(pred.source, 'fallback');
  assert.ok(pred.x > 58 && pred.x <= 85, `predicted x should lead forward cleanly: ${pred.x}`);

  // Line recognition
  const linePts = Array.from({ length: 12 }, (_, i) => ({ x: 20 + i * 15, y: 40 + (i % 2 === 0 ? 1 : -1) }));
  assert.equal(shouldTriggerShapeHold(linePts, DEFAULT_SHAPE_HOLD_MS), true);
  assert.equal(shouldTriggerShapeHold(linePts, 100), false);
  const lineShape = recognizeInstantShape(linePts);
  assert.equal(lineShape?.kind, 'line');
  assert.equal(lineShape?.points.length, 2);

  // Circle/ellipse recognition
  const circlePts = Array.from({ length: 32 }, (_, i) => {
    const a = (Math.PI * 2 * i) / 31;
    return { x: 150 + 60 * Math.cos(a), y: 150 + 60 * Math.sin(a) };
  });
  const circleShape = recognizeInstantShape(circlePts);
  assert.equal(circleShape?.kind, 'ellipse');
  assert.ok(Math.abs(circleShape.bounds.width - circleShape.bounds.height) < 1e-6, 'near-circle snaps to crisp circle');

  // Rectangle recognition
  const rectPts = [];
  for (let i = 0; i <= 8; i++) rectPts.push({ x: 20 + i * 15, y: 20 });
  for (let i = 1; i <= 6; i++) rectPts.push({ x: 140, y: 20 + i * 15 });
  for (let i = 1; i <= 8; i++) rectPts.push({ x: 140 - i * 15, y: 110 });
  for (let i = 1; i <= 6; i++) rectPts.push({ x: 20, y: 110 - i * 15 });
  const rectShape = recognizeInstantShape(rectPts);
  assert.equal(rectShape?.kind, 'rectangle');

  // Arrow recognition (straight shaft + reversal barb)
  const arrowPts = [
    { x: 20, y: 100 }, { x: 50, y: 100 }, { x: 80, y: 100 }, { x: 110, y: 100 }, { x: 140, y: 100 },
    { x: 120, y: 84 }, { x: 108, y: 76 }
  ];
  const arrowShape = recognizeInstantShape(arrowPts);
  assert.equal(arrowShape?.kind, 'arrow');
  assert.deepEqual(arrowShape?.points[1], { x: 140, y: 100 });

  assert.equal(mapNativeShapeType(1), 'line');
  assert.equal(mapNativeShapeType(2), 'ellipse');
  assert.equal(mapNativeShapeType(6), 'rectangle');
  assert.equal(mapNativeShapeType(16), 'arrow');
  assert.equal(mapNativeShapeType(0), undefined);

  // Barrel double-tap Pen <-> Eraser state machine with debounce
  const barrel = new BarrelToolSwitchState('pen');
  const firstTap = barrel.handleDoubleTap(1000);
  assert.equal(firstTap.switched, true);
  assert.equal(firstTap.nextMode, 'eraser');
  assert.equal(firstTap.nextTool, 'eraser');
  // Duplicate within debounce window ignored
  const dupTap = barrel.handleDoubleTap(1000 + BARREL_DOUBLE_TAP_DEBOUNCE_MS - 40);
  assert.equal(dupTap.switched, false);
  // Second tap after debounce returns to pen
  const backTap = barrel.handleDoubleTap(1500);
  assert.equal(backTap.switched, true);
  assert.equal(backTap.nextMode, 'pen');
  assert.equal(backTap.nextTool, 'pen');

  // Stroke session hold tracking
  const session = new PenStrokeSession();
  session.begin(samples[0]);
  session.push(samples[3]);
  assert.ok(session.holdDurationMs(124 + 500) >= 500);
  session.reset();
  assert.equal(session.isActive, false);

  // Eraser hit-testing across mark kinds
  const marks = [
    { id: 'm-line', kind: 'line', width: 4, points: [{ x: 10, y: 10 }, { x: 100, y: 10 }] },
    { id: 'm-box', kind: 'box', width: 4, points: [{ x: 200, y: 200 }, { x: 260, y: 260 }] },
    { id: 'm-text', kind: 'text', width: 4, points: [{ x: 400, y: 400 }], text: 'Check', fontSize: 24 }
  ];
  assert.deepEqual(hitTestMarksForEraser(marks, { x: 55, y: 12 }, 12), ['m-line']);
  assert.deepEqual(hitTestMarksForEraser(marks, { x: 200, y: 230 }, 12), ['m-box']);
  assert.deepEqual(hitTestMarksForEraser(marks, { x: 400, y: 400 }, 12), ['m-text']);
  assert.deepEqual(hitTestMarksForEraser(marks, { x: 320, y: 320 }, 10), []);
});

// ---------------------------------------------------------------------------
// 2. NativePenkit guarded SDK bridge & fallback
// ---------------------------------------------------------------------------
test('NativePenkit wraps PointPredictor, StylusFrameBoost, InstantShapeGenerator, stylusInteraction & degrades cleanly', () => {
  w29cState.boostActions = [];
  w29cState.boostThrow201 = false;
  w29cState.shapeCallbacks = [];
  w29cState.shapeReleasedCount = 0;
  w29cState.doubleTapListeners.clear();
  w29cState.squeezeListeners.clear();

  assert.equal(mapTouchTypeToFrameBoostAction(TouchType.Down), 0);
  assert.equal(mapTouchTypeToFrameBoostAction(TouchType.Move), 2);
  assert.equal(mapTouchTypeToFrameBoostAction(TouchType.Up), 1);
  assert.equal(mapTouchTypeToFrameBoostAction(TouchType.Cancel), 3);

  const caps = probePenkitCapabilities();
  assert.equal(caps.handwrite, true);
  assert.equal(caps.stylusService, true);
  assert.equal(caps.stylusSensor, true);

  const penkit = new NativePenkitSession();
  assert.ok(penkit.ensureHandwriteController());
  const pred = penkit.predictPoint({ type: TouchType.Move }, []);
  assert.deepEqual(pred, { x: 142, y: 88, confidence: 0.95, source: 'native' });

  assert.equal(penkit.boostFrame(TouchType.Move), true);
  assert.deepEqual(w29cState.boostActions, [2]);

  // Permission denied (201) latches off frame boost cleanly without throwing
  w29cState.boostThrow201 = true;
  assert.equal(penkit.boostFrame(TouchType.Move), false);
  w29cState.boostThrow201 = false;
  assert.equal(penkit.boostFrame(TouchType.Move), false, 'latched off after 201 error');

  const recognized = [];
  assert.equal(penkit.configureInstantShape(400, 600, 420, (ev) => recognized.push(ev)), true);
  assert.equal(w29cState.shapeCallbacks.length, 1);
  w29cState.shapeCallbacks[0]({ shapeType: 2, shapeString: 'circle', shapePath: {} });
  assert.equal(recognized.length, 1);
  assert.equal(recognized[0].kind, 'ellipse');

  const taps = [];
  assert.equal(penkit.subscribeBarrelEvents((ts) => taps.push(ts)), true);
  assert.equal(w29cState.doubleTapListeners.size, 1);
  for (const cb of w29cState.doubleTapListeners) cb({ timestamp: 9876 });
  assert.deepEqual(taps, [9876]);

  penkit.release();
  assert.equal(w29cState.doubleTapListeners.size, 0);
  assert.equal(w29cState.shapeReleasedCount, 1);

  // Fallback on devices without Penkit capabilities
  w29cState.caps.delete('SystemCapability.Stylus.Handwrite');
  w29cState.caps.delete('SystemCapability.Stylus.StylusService');
  try {
    const fallbackPenkit = new NativePenkitSession();
    assert.equal(fallbackPenkit.capabilities.handwrite, false);
    assert.equal(fallbackPenkit.boostFrame(TouchType.Move), false);
    assert.equal(fallbackPenkit.subscribeBarrelEvents(() => {}), false);
    const fbSamples = [
      { x: 0, y: 0, timestampMs: 10, pressure: 0.5, tiltX: 0, tiltY: 0, source: 'finger', contactArea: 10, touchId: 1 },
      { x: 12, y: 0, timestampMs: 20, pressure: 0.5, tiltX: 0, tiltY: 0, source: 'finger', contactArea: 10, touchId: 1 }
    ];
    const fbPred = fallbackPenkit.predictPoint({ type: TouchType.Move }, fbSamples);
    assert.equal(fbPred?.source, 'fallback');
    assert.ok(fbPred.x > 12);
    fallbackPenkit.release();
  } finally {
    w29cState.caps.add('SystemCapability.Stylus.Handwrite');
    w29cState.caps.add('SystemCapability.Stylus.StylusService');
  }
});

// ---------------------------------------------------------------------------
// 3. Multi-Card WidgetCards projection + interactive FormEvent toggle + queue drain
// ---------------------------------------------------------------------------
test('WidgetCards projects multi-card snapshots, strips secrets, handles interactive todo toggles, and drains queue', async () => {
  w29cState.prefsStores.clear();
  w29cState.formUpdates = [];
  w29cState.failFormIds.clear();

  const fixedNow = Date.parse('2026-12-04T10:00:00Z');
  const snapshot = buildWidgetCardsSnapshot({
    nowMs: fixedNow,
    todos: [
      { id: 't-normal', title: 'Organize notes', done: false, urgent: false, dueDate: '2026-12-09', dueAt: '', stage: 'todo', state: 'todo' },
      { id: 't-urgent', title: 'Approve prod deploy', done: false, urgent: true, dueDate: '2026-12-04', dueAt: '', stage: 'review', state: 'needs_you' },
      { id: 't-secret', title: 'Rotate Bearer supersecret_1234567890', done: false, urgent: true, dueDate: '', dueAt: '', stage: 'todo', state: 'todo' }
    ],
    agents: [
      { machine: 'm1', session: 's-needs', title: 'Release Guard', state: 'needs_you', needsYou: true, working: false, unread: false, archived: false, assistant: false },
      { machine: 'm1', session: 's-work', title: 'Build Runner', state: 'working', needsYou: false, working: true, unread: false, archived: false, assistant: false },
      { machine: 'm2', session: 's-idle', title: 'Docs Bot', state: 'idle', needsYou: false, working: false, unread: false, archived: false, assistant: false }
    ],
    computers: [
      { id: 'm1', name: 'Studio M4', online: true },
      { id: 'm2', name: 'Linux Build', online: false }
    ],
    todayTokens: 154300,
    demoMode: false
  });

  assert.equal(snapshot.todos.length, 2, 'sensitive secret todo title must be excluded');
  assert.equal(snapshot.todos[0].id, 't-urgent', 'urgent todo sorts first');
  assert.equal(snapshot.openTodos, 2);
  assert.equal(snapshot.needsYouCount, 1);
  assert.equal(snapshot.workingCount, 1);
  assert.equal(snapshot.idleCount, 1);
  assert.equal(snapshot.topAgentTitle, 'Release Guard');
  assert.equal(snapshot.topAgentMachine, 'm1');
  assert.equal(snapshot.topAgentSession, 's-needs');
  assert.equal(snapshot.todayTokensRaw, 154300);
  assert.notEqual(snapshot.todayTokens, '0');
  assert.equal(snapshot.onlineComputers, 1);
  assert.equal(snapshot.totalComputers, 2);
  assert.equal(snapshot.topComputerName, 'Studio M4');

  // Card binding payloads per widget type
  const todosBinding = toCardFormBindingObject('TodosInteractiveWidget', snapshot, '4*4');
  assert.equal(todosBinding.dimension, '4*4');
  assert.equal(todosBinding.openTodos, 2);
  assert.equal(JSON.parse(todosBinding.todosJson).length, 2);

  const agentsBinding = toCardFormBindingObject('AgentsPulseWidget', snapshot, '2*4');
  assert.equal(agentsBinding.needsYouCount, 1);
  assert.equal(agentsBinding.idleCount, 1);
  assert.equal(agentsBinding.topAgentSession, 's-needs');

  const usageBinding = toCardFormBindingObject('UsageComputersWidget', snapshot, '2*4');
  assert.equal(usageBinding.onlineComputers, 1);
  assert.equal(usageBinding.totalComputers, 2);

  // Interactive FormEvent toggle in PersonaFormAbility
  assert.deepEqual(parseWidgetFormEvent(JSON.stringify({ op: 'toggle_todo', todoId: 't-urgent' })), {
    op: 'toggle_todo',
    todoId: 't-urgent'
  });
  assert.deepEqual(parseWidgetFormEvent('bad-json'), { op: 'unknown', todoId: '' });

  const toggled = applyOptimisticTodoToggle(snapshot, [], 't-urgent', fixedNow + 5000);
  assert.equal(toggled.changed, true);
  assert.equal(toggled.nextDone, true);
  assert.equal(toggled.snapshot.openTodos, 1);
  assert.equal(toggled.pendingToggles.length, 1);

  const formAbility = new PersonaFormAbility();
  const store = getMockStore('persona_widget_store');
  store.putSync(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(snapshot));
  formAbility.onAddForm({
    parameters: {
      'ohos.extra.param.key.form_identity': 'form-todos-1',
      'ohos.extra.param.key.form_dimension': 3,
      'ohos.extra.param.key.form_name': 'TodosInteractiveWidget'
    }
  });
  formAbility.onAddForm({
    parameters: {
      'ohos.extra.param.key.form_identity': 'form-main-1',
      'ohos.extra.param.key.form_dimension': 3,
      'ohos.extra.param.key.form_name': 'PersonaWidgetCard'
    }
  });

  formAbility.onFormEvent('form-todos-1', JSON.stringify({ op: 'toggle_todo', todoId: 't-urgent' }));
  await new Promise((r) => setTimeout(r, 0));

  assert.equal(w29cState.formUpdates.length, 2, 'both TodosInteractiveWidget and PersonaWidgetCard update immediately');
  const updatedTodosCard = w29cState.formUpdates.find((u) => u.formId === 'form-todos-1');
  assert.equal(updatedTodosCard.data.openTodos, 1);
  assert.equal(updatedTodosCard.data.pendingToggleCount, 1);
  const queued = parsePendingTodoToggles(store.getSync(WIDGET_STORE_PENDING_TOGGLES_KEY, ''));
  assert.equal(queued.length, 1);
  assert.equal(queued[0].todoId, 't-urgent');
  assert.equal(queued[0].done, true);

  // Drain pending widget todo toggles when ClientModel connects
  const toggledOnHub = [];
  const fakeModel = {
    ready: true,
    connected: true,
    demo: false,
    todos: [],
    sessions: [],
    machines: [],
    pendingDecisions: [],
    unresolvedWrites: [],
    messages: [],
    todayTokens: 0,
    selected: { title: '' },
    async applyWidgetTodoToggle(id, done) {
      toggledOnHub.push({ id, done });
      return true;
    }
  };
  const drained = await drainPendingWidgetTodoToggles(formAbility.context, fakeModel);
  assert.equal(drained, 1);
  assert.deepEqual(toggledOnHub, [{ id: 't-urgent', done: true }]);
  assert.deepEqual(parsePendingTodoToggles(store.getSync(WIDGET_STORE_PENDING_TOGGLES_KEY, '')), []);

  // Verify buildWidgetCardsSnapshotFromModel produces zero fabricated tokens when todayTokens is 0
  const zeroModelSnap = buildWidgetCardsSnapshotFromModel(fakeModel);
  assert.equal(zeroModelSnap.todayTokens, '0');
  assert.equal(zeroModelSnap.todayTokensRaw, 0);
});

// ---------------------------------------------------------------------------
// 4. NativeWorkScheduler guards & PersonaWorkSchedulerAbility background refresh
// ---------------------------------------------------------------------------
test('NativeWorkScheduler enforces 20m minimum cycle, cancels on forget, and PersonaWorkSchedulerAbility refreshes forms + flags unknown writes', async () => {
  w29cState.prefsStores.clear();
  w29cState.startedWorks = [];
  w29cState.stoppedWorks = [];
  w29cState.formUpdates = [];
  w29cState.failFormIds.clear();
  w29cState.localUnknownMutationKeys = ['mutations:hub1:personal:op-stale-1'];

  const ctx = { applicationInfo: { name: 'com.example.persona.harmony' } };
  const scheduler = new NativeWorkSchedulerController();

  // Short cycle gets clamped to HarmonyOS minimum (20 min)
  assert.equal(scheduler.schedulePeriodicRefresh(ctx, 60_000), true);
  assert.equal(w29cState.startedWorks.length, 1);
  assert.equal(w29cState.startedWorks[0].workId, WIDGET_REFRESH_WORK_ID);
  assert.equal(w29cState.startedWorks[0].repeatCycleTime, MIN_WORK_SCHEDULER_CYCLE_MS);
  assert.equal(w29cState.startedWorks[0].abilityName, 'PersonaWorkSchedulerAbility');

  // Seed persisted widgets including one stale form ID
  const store = getMockStore('persona_widget_store');
  const cards = buildWidgetCardsSnapshot({
    todos: [{ id: 't1', title: 'Check CI', done: false, urgent: false, dueDate: '', dueAt: '', stage: 'todo', state: 'todo' }],
    computers: [{ id: 'm1', name: 'Studio', online: true }],
    todayTokens: 4200
  });
  store.putSync(WIDGET_STORE_CARDS_KEY, serializeWidgetCardsSnapshot(cards));
  store.putSync(WIDGET_STORE_SNAPSHOT_KEY, JSON.stringify({ openTodos: 1, todayTokens: '4.2K' }));
  store.putSync(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(['form-agents-1', 'form-stale-9']));
  store.putSync(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify({ 'form-agents-1': '2*4', 'form-stale-9': '2*4' }));
  store.putSync(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ 'form-agents-1': 'AgentsPulseWidget', 'form-stale-9': 'UsageComputersWidget' }));
  w29cState.failFormIds.add('form-stale-9');

  const workAbility = new PersonaWorkSchedulerAbility();
  const refreshedCount = await workAbility.runBackgroundMaintenance();
  assert.equal(refreshedCount, 1);
  assert.equal(w29cState.formUpdates.length, 1);
  assert.equal(w29cState.formUpdates[0].formId, 'form-agents-1');
  assert.equal(w29cState.formUpdates[0].data.reconcilePendingCount, 1);
  // Stale form pruned cleanly
  assert.deepEqual(JSON.parse(store.getSync(WIDGET_STORE_FORM_IDS_KEY, '[]')), ['form-agents-1']);

  // Resume reconcile flag was persisted and consumes once
  const flag = await scheduler.consumeReconcileNeededOnResume(ctx);
  assert.ok(flag);
  assert.equal(flag.pendingCount, 1);
  assert.equal(flag.reason, 'unknown_mutations');
  assert.equal(await scheduler.consumeReconcileNeededOnResume(ctx), undefined);

  // Forget cancels work cleanly
  await scheduler.clearOnForget('hub1', ctx);
  assert.equal(w29cState.stoppedWorks.length, 1);
  assert.equal(w29cState.stoppedWorks[0].cancel, true);

  // Unsupported device capability degrades quietly
  w29cState.caps.delete('SystemCapability.ResourceSchedule.WorkScheduler');
  try {
    assert.equal(scheduler.schedulePeriodicRefresh(ctx), false);
    assert.equal(scheduler.cancelPeriodicRefresh(ctx), false);
  } finally {
    w29cState.caps.add('SystemCapability.ResourceSchedule.WorkScheduler');
  }
});

// ---------------------------------------------------------------------------
// 5. HomeShortcuts projection, visibility plan, NativeHomeShortcuts & Want routing
// ---------------------------------------------------------------------------
test('HomeShortcuts projects recent chats safely, plans public shortcutManager visibility, and routes all Wants', async () => {
  w29cState.prefsStores.clear();
  w29cState.shortcutVisibilityCalls = [];
  w29cState.shortcutSupported = true;

  const candidates = [
    { profile: 'hub1', manager: 'personal', machine: 'm1', session: 'c-old', title: 'Older chat', kind: 'conversation', updatedAtMs: 1000 },
    { profile: 'hub1', manager: 'personal', machine: 'm1', session: 'c-newest', title: 'Deploy review', kind: 'conversation', updatedAtMs: 5000 },
    { profile: 'hub1', manager: 'personal', machine: 'm2', session: 's-mid', title: 'Fix tests', kind: 'session', updatedAtMs: 3000 },
    { profile: 'hub1', manager: 'personal', machine: 'm1', session: 'c-arch', title: 'Archived', kind: 'conversation', updatedAtMs: 9000, archived: true },
    { profile: 'hub1', manager: 'personal', machine: 'm1', session: 'c-secret', title: 'sk-1234567890secret', kind: 'conversation', updatedAtMs: 4000 }
  ];

  // Demo mode and offline never leak recent chats
  assert.deepEqual(projectRecentChatShortcuts(candidates, true, true), []);
  assert.deepEqual(projectRecentChatShortcuts(candidates, false, false), []);

  const recents = projectRecentChatShortcuts(candidates, true, false);
  assert.equal(recents.length, 2);
  assert.equal(recents[0].session, 'c-newest');
  assert.equal(recents[0].shortcutId, 'recent_chat_1');
  assert.equal(recents[1].session, 'c-secret');
  assert.equal(recents[1].title, '', 'sensitive secret title must be stripped');

  // Round-trip serialization
  assert.deepEqual(parseRecentChatShortcuts(serializeRecentChatShortcuts(recents)), recents);

  // Visibility plan respects launcher limits
  assert.deepEqual(computeShortcutVisibilityPlan(2, 2, true, false), [
    { shortcutId: 'pending_approvals', visible: true },
    { shortcutId: 'recent_chat_1', visible: true },
    { shortcutId: 'recent_chat_2', visible: false }
  ]);
  assert.deepEqual(computeShortcutVisibilityPlan(0, 2, true, false), [
    { shortcutId: 'pending_approvals', visible: false },
    { shortcutId: 'recent_chat_1', visible: true },
    { shortcutId: 'recent_chat_2', visible: true }
  ]);

  // NativeHomeShortcuts persists recents, updates visibility via public API, and clears on forget
  const ctx = {};
  const shortcutsCtrl = new NativeHomeShortcutsController();
  await shortcutsCtrl.syncFromCandidates(ctx, candidates, 0, true, false);
  assert.equal(shortcutsCtrl.readCachedRecentChatsSync(ctx).length, 2);
  assert.ok(w29cState.shortcutVisibilityCalls.some((c) => c.id === 'recent_chat_1' && c.visible === true));
  assert.ok(w29cState.shortcutVisibilityCalls.some((c) => c.id === 'recent_chat_2' && c.visible === true));

  await shortcutsCtrl.clearOnForget('hub1', ctx);
  assert.deepEqual(shortcutsCtrl.readCachedRecentChatsSync(ctx), []);
  assert.ok(w29cState.shortcutVisibilityCalls.some((c) => c.id === 'recent_chat_1' && c.visible === false));

  // Want routing across ALL shortcut actions & multi-card widget router destinations
  const openSlot0 = parseHomeLaunchWant(undefined, { personaShortcutAction: SHORTCUT_ACTION_OPEN_CHAT, personaRecentSlot: '0' }, recents);
  assert.equal(openSlot0?.dest, 'session');
  assert.equal(openSlot0?.session, 'c-newest');
  assert.equal(JSON.parse(encodeHomeShortcutRoute(openSlot0)).machine, 'm1');

  const openChatFallback = parseHomeLaunchWant(SHORTCUT_ACTION_OPEN_CHAT, {}, []);
  assert.equal(openChatFallback?.dest, 'assistant');

  const newChat = parseHomeLaunchWant(undefined, { personaShortcutAction: SHORTCUT_ACTION_NEW_CHAT });
  assert.equal(newChat?.dest, 'new_chat');

  const quickRec = parseHomeLaunchWant(SHORTCUT_ACTION_QUICK_RECORD, {});
  assert.equal(quickRec?.dest, 'recording');
  assert.equal(quickRec?.autoStart, true);

  const openTodo = parseHomeLaunchWant(SHORTCUT_ACTION_OPEN_TODOS, { personaTodoId: 'todo-42' });
  assert.equal(openTodo?.dest, 'todos');
  assert.equal(openTodo?.todoId, 'todo-42');

  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_NEEDS_YOU, {})?.dest, 'agents');
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_OPEN_MACHINES, {})?.dest, 'machines');
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_OPEN_USAGE, {})?.dest, 'usage');

  // Widget router Wants
  const widgetTodo = parseHomeLaunchWant(undefined, { personaWidgetDest: 'todos', personaTodoId: 't-urgent' });
  assert.equal(widgetTodo?.dest, 'todos');
  assert.equal(widgetTodo?.todoId, 't-urgent');

  const widgetAgent = parseHomeLaunchWant(undefined, { personaWidgetDest: 'session', machine: 'm1', session: 's-needs' });
  assert.equal(widgetAgent?.dest, 'session');
  assert.equal(widgetAgent?.session, 's-needs');

  assert.equal(parseHomeLaunchWant(undefined, { personaWidgetDest: 'machines' })?.dest, 'machines');
  assert.equal(parseHomeLaunchWant(undefined, { personaWidgetDest: 'usage' })?.dest, 'usage');
  assert.equal(parseHomeLaunchWant(undefined, { personaWidgetDest: 'dictate' })?.dest, 'dictate');
  const widgetRec = parseHomeLaunchWant(undefined, { personaWidgetDest: 'recording', autoStart: '1' });
  assert.equal(widgetRec?.dest, 'recording');
  assert.equal(widgetRec?.autoStart, true);
});

// ---------------------------------------------------------------------------
// 6. 4-locale parity, schema packing check, and ArkTS static guardrails
// ---------------------------------------------------------------------------
test('penkit_widgets_shortcuts.json has 4-locale parity, matching placeholders, zero collisions, and all referenced resources exist', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  const placeholderSets = new Map();
  const allByLocale = new Map();

  for (const loc of locales) {
    const dirUrl = new URL(`../entry/src/main/resources/${loc}/element/`, import.meta.url);
    const parsed = JSON.parse(readFileSync(new URL('penkit_widgets_shortcuts.json', dirUrl), 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length >= 35, `${loc} missing entries`);

    const keys = new Set();
    const ph = new Map();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${loc}:${entry.name} empty`);
      assert.equal(keys.has(entry.name), false, `${loc} duplicate ${entry.name}`);
      keys.add(entry.name);
      ph.set(entry.name, [...entry.value.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort());
    }
    keySets.set(loc, keys);
    placeholderSets.set(loc, ph);

    const allKeys = new Set(keys);
    for (const file of readdirSync(dirUrl)) {
      if (!file.endsWith('.json') || file === 'penkit_widgets_shortcuts.json') continue;
      const other = JSON.parse(readFileSync(new URL(file, dirUrl), 'utf8'));
      if (!Array.isArray(other.string)) continue;
      for (const entry of other.string) {
        assert.equal(keys.has(entry.name), false, `${loc}: ${entry.name} collides with ${file}`);
        allKeys.add(entry.name);
      }
    }
    allByLocale.set(loc, allKeys);
  }

  const baseKeys = keySets.get('base');
  const basePh = placeholderSets.get('base');
  for (const loc of ['en_US', 'zh_CN', 'ja_JP']) {
    assert.deepEqual([...baseKeys].filter((k) => !keySets.get(loc).has(k)), [], `${loc} missing keys`);
    assert.deepEqual([...keySets.get(loc)].filter((k) => !baseKeys.has(k)), [], `${loc} extra keys`);
    for (const key of baseKeys) {
      assert.deepEqual(placeholderSets.get(loc).get(key), basePh.get(key), `${loc}:${key} placeholder mismatch`);
    }
  }

  // Validate form_config.json against SDK forms.json constraints & file existence
  const formCfg = JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/base/profile/form_config.json', import.meta.url),
    'utf8'
  ));
  assert.equal(formCfg.forms.length, 5);
  assert.equal(formCfg.forms.filter((f) => f.isDefault === true).length, 1, 'exactly one default form required by PackingCheck');
  for (const form of formCfg.forms) {
    const srcUrl = new URL('../entry/src/main/' + form.src.replace(/^\.\//, ''), import.meta.url);
    assert.equal(existsSync(srcUrl), true, `missing widget src ${form.src}`);
    for (const field of ['displayName', 'description']) {
      if (typeof form[field] === 'string' && form[field].startsWith('$string:')) {
        const key = form[field].slice('$string:'.length);
        for (const loc of locales) {
          assert.equal(allByLocale.get(loc).has(key), true, `${loc} missing form_config string ${key}`);
        }
      }
    }
  }

  // Validate shortcuts_config.json & module.json5 workScheduler + STYLUS_FRAME_BOOST
  const shortcutCfg = JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/base/profile/shortcuts_config.json', import.meta.url),
    'utf8'
  ));
  assert.ok(shortcutCfg.shortcuts.length >= 8);
  for (const sc of shortcutCfg.shortcuts) {
    const key = sc.label.replace('$string:', '');
    for (const loc of locales) {
      assert.equal(allByLocale.get(loc).has(key), true, `${loc} missing shortcut label ${key}`);
    }
  }

  const moduleJson = JSON.parse(readFileSync(new URL('../entry/src/main/module.json5', import.meta.url), 'utf8'));
  const workExt = moduleJson.module.extensionAbilities.find((e) => e.name === 'PersonaWorkSchedulerAbility');
  assert.ok(workExt, 'PersonaWorkSchedulerAbility registered in module.json5');
  assert.equal(workExt.type, 'workScheduler');
  assert.equal(workExt.srcEntry, './ets/workscheduler/PersonaWorkSchedulerAbility.ets');
  assert.equal(
    moduleJson.module.requestPermissions.some((p) => p.name === 'ohos.permission.STYLUS_FRAME_BOOST'),
    true
  );

  // Verify zero hardcoded hex colors & zero any/unknown across all new Wave 29C files
  const waveFiles = [
    'core/PenkitStroke.ts',
    'core/WidgetCards.ts',
    'core/HomeShortcuts.ts',
    'platform/NativePenkit.ets',
    'platform/NativeWorkScheduler.ets',
    'platform/NativeHomeShortcuts.ets',
    'workscheduler/PersonaWorkSchedulerAbility.ets',
    'widget/pages/TodosInteractiveWidget.ets',
    'widget/pages/AgentsPulseWidget.ets',
    'widget/pages/UsageComputersWidget.ets',
    'widget/pages/QuickRecordWidget.ets',
    'components/ImageAnnotationEditor.ets'
  ];
  for (const rel of waveFiles) {
    const src = readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
    assert.doesNotMatch(src, /:\s*(?:any|unknown)\b|\bas\s+(?:any|unknown)\b|<any>|<unknown>/, `${rel} uses any/unknown`);
    if (rel.endsWith('.ets')) {
      assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${rel} has hardcoded hex color`);
    }
    // Verify every tr('...') key exists in all 4 locales
    for (const m of src.matchAll(/\btr\(\s*'([a-z0-9_]+)'\s*\)/g)) {
      for (const loc of locales) {
        assert.equal(allByLocale.get(loc).has(m[1]), true, `${rel}: ${loc} missing tr('${m[1]}')`);
      }
    }
  }
});
