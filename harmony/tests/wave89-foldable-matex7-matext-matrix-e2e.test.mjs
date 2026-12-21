import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { mainConversationData } from '../entry/src/main/ets/core/DefaultConversation.ts';
import { parseAuthoritativeSwarmBoard, summarizeSwarmBoard, swarmBoardPath } from '../entry/src/main/ets/core/SwarmBoard.ts';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import * as fold from '../entry/src/main/ets/core/FoldPosture.ts';
import { isWideShell, shouldShowFoldInspector } from '../entry/src/main/ets/core/ShellRouteState.ts';
import {
  applyInspectorOpenForPosture, createDefaultWorkstationLayout, resolvePreferredInspectorWidth,
  resolvePreferredMasterWidth, solveThreePaneBudget
} from '../entry/src/main/ets/core/WorkstationLayout.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
// Keep the actual TestAbility, runner, harness and all four live suites. Stub only platform
// bindings and unrelated native tests; registering a suite must not launch an ability.
const liveSuites = ['PlanOwnerConfirmE2E', 'ChatQueueSteerE2E', 'ApprovalsDecisionsE2E', 'FoldableSwarmMatrixE2E'];
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@') || /\/(NativeContext|HubTransport)$/.test(specifier) ||
        (specifier.endsWith('.test') && !liveSuites.some(name => specifier.endsWith('/' + name + '.test')))) {
      return { url: 'wave89:platform', shortCircuit: true };
    }
    if (/\.e?ts$/.test(context.parentURL) && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave89:platform') return { format: 'module', shortCircuit: true, source: `
      export const args = {}, suites = [], cases = [], TEST_MODULE = 'entry_test';
      export const bindNativeTestContext = () => {}, fixtureArgument = key => args['-s ' + key] || '';
      export class UIAbility {}
      export class HttpFailure extends Error {}
      export const abilityDelegatorRegistry = {
        getArguments: () => ({ parameters: args }), getAbilityDelegator: () => ({})
      };
      export const Hypium = { hypiumTest: (delegator, options, register) => register() };
      export function describe(name, register) { suites.push(name); register(); }
      export function it(name, flags, run) { cases.push({ name, run }); }
      export const ConfigurationConstant = {}, TestRunner = {}, Driver = {}, Component = {}, MatchPattern = {};
      export const ON = {}, On = {}, expect = {}, http = {}, display = {}, nativeIPv6TransportTests = () => {};
      export const nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {}, wave79CoreTests = {}, wave79VisualTests = {};
      export default function unrelated() { suites.push('native'); }
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(read(url).replace(/@(ObservedV2|Trace)\s+/g, '')) };
    return next(url, context);
  }
});
const { args, suites, cases } = await import('wave89:platform');
const { default: TestAbility } = await import('../entry/src/ohosTest/ets/testability/TestAbility.ets');
const { assertRegions, visibleSlice, liveBoard } = await import('../entry/src/ohosTest/ets/test/FoldableSwarmMatrixE2E.test.ets');
const { SwarmBoardModel } = await import('../entry/src/main/ets/models/SwarmBoardModel.ets');
const inspector = await import('../entry/src/main/ets/core/SwarmFoldInspector.ts');
const { planPostureTransition } = await import('../entry/src/main/ets/core/TriFoldCockpit.ts');
const { resolveHoverFlexLayout, resolveHoverFlexContext } = await import('../entry/src/main/ets/core/HoverFlexContinuity.ts');
hooks.deregister();

test('TestAbility isolates each live suite by mockHubSuite, class and class#case', () => {
  function register(suite = '', classArg = '') {
    args['-s mockHubSuite'] = suite;
    args['-s class'] = classArg;
    suites.length = cases.length = 0;
    new TestAbility().onCreate();
    return suites;
  }
  for (const name of liveSuites) {
    const key = name[0].toLowerCase() + name.slice(1, -3);
    assert.deepEqual(register(key), [name]);
    assert.equal(cases.length, 1);
    const method = cases[0].name;
    assert.equal(typeof cases[0].run, 'function');
    assert.deepEqual(register('', name), [name]);
    assert.deepEqual(register('', `${name}#${method}`), [name]);
    assert.equal(cases[0].name, method);
  }
  assert.deepEqual(register('smoke', 'FoldableSwarmMatrixE2E'), ['MockHubHarnessSmoke']);
  assert.throws(() => register('typo', 'FoldableSwarmMatrixE2E'), /Unsupported mockHubSuite/);
  const defaults = [...register()];
  assert.ok(defaults.length > 0 && defaults.every(name => name === 'native'));
  assert.deepEqual(register('', 'FoldableSwarmMatrixE2EExtra'), defaults);
  assert.deepEqual(register('chatQueueSteer', 'FoldableSwarmMatrixE2E'), ['ChatQueueSteerE2E']);
  assert.doesNotMatch(read('../entry/src/ohosTest/ets/test/List.test.ets'), /mockHubSuite|[Ff]oldableSwarmMatrix/);
});

function region(name, left, right, bottom, top = 0) {
  return { name, bounds: { left, right, top, bottom } };
}

test('live geometry accepts touching edges but rejects one pixel of overlap, clipping or empty content', () => {
  const screen = region('display', 0, 707, 773).bounds;
  const chat = region('chat', 64, 439, 773);
  assertRegions(screen, [region('rail', 0, 64, 773), chat, region('inspector', 439, 707, 773)]);
  assert.throws(() => assertRegions(screen, [chat, region('inspector', 438, 707, 773)]), /Overlap/);
  assert.throws(() => assertRegions(chat.bounds, [region('card', 64, 439, 600), region('input', 64, 439, 773, 599)]), /Overlap/);
  for (const invalid of [region('card', 63, 439, 10), region('card', 64, 440, 10), region('card', 64, 439, 774),
    region('card', 64, 439, 10, -1), region('empty', 64, 64, 10), region('hidden', 64, 100, 0)]) {
    assert.throws(() => assertRegions(chat.bounds, [invalid]), /Out of bounds/);
  }
});

test('vertical scrolling keeps visible card edges without hiding sideways overflow or overlap', () => {
  const viewport = region('list', 64, 439, 500, 100).bounds;
  const slice = row => ({ ...row, bounds: visibleSlice(viewport, row.bounds) });
  const first = slice(region('first', 64, 439, 300, 80));
  const last = slice(region('last', 64, 439, 530, 300));
  assertRegions(viewport, [first, last]);
  assert.throws(() => assertRegions(viewport, [first, slice(region('last', 64, 439, 530, 299))]), /Overlap/);
  assert.throws(() => assertRegions(viewport, [slice(region('wide', 64, 440, 530))]), /Out of bounds/);
  assert.throws(() => assertRegions(viewport, [slice(region('hidden', 64, 439, 100))]), /Out of bounds/);
});

// Use the same posture preferences, shell gate and three-pane solver as Index.cockpitBudget.
function checkPanes(layout, width, height, wide, savedOpen, expected) {
  const screen = region('display', 0, width, height).bounds;
  const state = createDefaultWorkstationLayout();
  const workstation = savedOpen === undefined ? state : applyInspectorOpenForPosture(state, layout.posture, savedOpen);
  const plan = planPostureTransition({
    previousPosture: '', nextLayout: layout, workstation, oldWide: false, nextWide: wide,
    currentInspectorOpen: false, currentInspectorUserToggled: false, currentInspectorTab: 0,
    currentCollapsed: false, currentInspectorCollapsedRail: false, hasProfile: true, narrowFullscreen: false
  });
  const wantsInspector = shouldShowFoldInspector(wide, layout.supportsInspector, true,
    plan.inspectorUserToggled, plan.inspectorOpen, layout.autoShowInspector);
  assert.equal(wantsInspector, expected[2] > 0);
  if (!wide) {
    // Stack navigation shows conversation OR sheet, not side-by-side panes.
    assert.equal(layout.supportsInspector, false);
    assert.equal(plan.inspectorOpen, false);
    assert.equal(plan.collapsed, false);
    assert.deepEqual(expected, [0, width, 0]);
    assertRegions(screen, [region('chat', 0, width, height)]);
    return;
  }
  const panes = solveThreePaneBudget({
    windowWidthVp: width, railWidthVp: 64, masterMinVp: layout.masterMin, masterMaxVp: layout.masterMax,
    preferredMasterWidthVp: resolvePreferredMasterWidth(workstation, layout.posture, layout.masterWidth),
    preferredInspectorWidthVp: resolvePreferredInspectorWidth(workstation, layout.posture, layout.inspectorWidth),
    detailMinVp: layout.detailMin, wantsInspector, supportsInspector: layout.supportsInspector,
    userCollapsed: plan.collapsed && !plan.inspectorCollapsedRail
  });
  const { masterWidth, detailWidth, inspectorWidth } = panes;
  assert.deepEqual([masterWidth, detailWidth, inspectorWidth], expected);
  assert.equal(panes.showInspector, wantsInspector);
  assert.equal(panes.collapsedRail, plan.inspectorCollapsedRail);
  assert.ok(masterWidth > 0 && detailWidth >= layout.detailMin);
  // The inspector is anchored to the right edge, independent of the navigation split.
  const chatRight = masterWidth + detailWidth;
  const inspectorLeft = width - inspectorWidth;
  const regions = [region('master', 0, masterWidth, height), region('chat', masterWidth, chatRight, height)];
  if (panes.showInspector) regions.push(region('inspector', inspectorLeft, width, height));
  assertRegions(screen, regions);
  assert.equal(chatRight, inspectorLeft, 'no unused strip or overlap at the inspector seam');
}

// Widths are vp; each budget is [master or rail, conversation, inspector].
const postures = [
  ['Mate 90 Pro compact', 366, 809, 'sm', fold.FOLD_STATUS_UNKNOWN, fold.FOLD_DISPLAY_MODE_UNKNOWN,
    'straight', 'single', [0, 366, 0]],
  ['Mate X7 closed', 346, 782, 'sm', fold.FOLD_STATUS_FOLDED, fold.FOLD_DISPLAY_MODE_MAIN,
    'cover', 'single', [0, 346, 0]],
  ['Mate X7 open', 707, 773, 'md', fold.FOLD_STATUS_EXPANDED, fold.FOLD_DISPLAY_MODE_FULL,
    'dual_unfolded', 'dual', [276, 431, 0], [64, 375, 268]],
  ['Mate X7 hover-flex', 707, 773, 'md', fold.FOLD_STATUS_HALF_FOLDED, fold.FOLD_DISPLAY_MODE_FULL,
    'hover_tabletop', 'dual', [276, 431, 0], [64, 375, 268]],
  ['Mate XT single', 360, 744, 'sm', fold.FOLD_STATUS_FOLDED, fold.FOLD_DISPLAY_MODE_MAIN,
    'cover', 'single', [0, 360, 0]],
  ['Mate XT dual', 682, 744, 'md', fold.FOLD_STATUS_FOLDED_WITH_SECOND_EXPANDED, fold.FOLD_DISPLAY_MODE_COORDINATION,
    'dual_unfolded', 'dual', [266, 416, 0], [64, 350, 268]],
  ['Mate XT triple', 1061, 744, 'lg', fold.FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED, fold.FOLD_DISPLAY_MODE_GLOBAL_FULL,
    'trifold_unfolded', 'triple', [288, 457, 316], [288, 773, 0]]
];

for (const [device, width, height, widthClass, foldStatus, foldDisplayMode, posture, tier, initial, toggled] of postures) {
  test(`Wave 89: ${device} — ${tier} viewport and Swarm inspector budget`, () => {
    const input = {
      windowWidthVp: width, windowHeightVp: height, widthClass, foldStatus, foldDisplayMode,
      isFoldable: foldStatus !== fold.FOLD_STATUS_UNKNOWN, nativeHoverAvailable: foldStatus === fold.FOLD_STATUS_HALF_FOLDED
    };
    const layout = fold.resolveFoldLayout(input);
    const matrix = fold.resolveTriFoldMatrixEntry(input);
    assert.equal(layout.posture, posture);
    assert.equal(matrix.screenTier, tier);
    assert.equal(layout.navigationMode, tier === 'single' ? 'stack' : 'split');
    const wide = isWideShell(widthClass === 'lg', layout.navigationMode);
    assert.equal(wide, tier !== 'single');
    checkPanes(layout, width, height, wide, undefined, initial);
    checkPanes(layout, width, height, wide, !layout.autoShowInspector, toggled ?? initial);

    const tabletop = { hoverMode: layout.hoverMode, windowHeightVp: height, creaseTopVp: 377,
      creaseHeightVp: 18, keyboardHeightVp: 0, safeTopVp: 28, safeBottomVp: 0 };
    const split = resolveHoverFlexLayout(tabletop);
    assert.equal(split.active, posture === 'hover_tabletop');
    if (split.active) {
      const deckTop = height - split.bottomPaneHeightVp;
      assert.ok(split.topPaneHeightVp > tabletop.safeTopVp && split.topPaneHeightVp <= tabletop.creaseTopVp);
      assert.ok(deckTop >= tabletop.creaseTopVp + tabletop.creaseHeightVp && deckTop < height);
      assert.equal(split.topPaneHeightVp + split.creaseBandVp, deckTop);
      assertRegions(region('display', 0, width, height).bounds, [
        region('transcript', 0, width, split.topPaneHeightVp, tabletop.safeTopVp),
        region('crease', 0, width, tabletop.creaseTopVp + tabletop.creaseHeightVp, tabletop.creaseTopVp),
        region('controls', 0, width, height, deckTop)
      ]);
      const typing = resolveHoverFlexLayout({ ...tabletop, keyboardHeightVp: 284 });
      assert.equal(typing.suspendedForKeyboard, true);
      assert.equal(typing.active, false);
      assert.equal(resolveHoverFlexLayout({ ...tabletop, creaseHeightVp: 0 }).active, false);
    }
  });
}

async function startHub(t, enabled) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const child = spawn('python3', ['-IB', script], {
    env: { PATH: process.env.PATH, TZ: process.env.TZ, PORT: '0', MOCK_DEVICE_TOKEN: 'mock',
      MOCK_TASKS: '1', MOCK_TASKS_NO_ASKS: '1', ...(enabled ? { MOCK_SWARM: '1' } : {}) },
    stdio: ['ignore', 'pipe', 'inherit']
  });
  const lines = createInterface({ input: child.stdout });
  const closed = new Promise(resolve => child.once('close', resolve));
  let failure;
  child.on('error', error => { failure = error; lines.close(); });
  t.after(async () => {
    lines.close();
    if (child.pid && child.exitCode === null && child.signalCode === null) {
      child.kill('SIGTERM');
      const force = setTimeout(() => child.kill('SIGKILL'), 2000);
      try { await closed; } finally { clearTimeout(force); }
    }
    if (failure) throw failure;
  });
  const timeout = setTimeout(() => lines.close(), 20000);
  let base;
  try {
    for await (const line of lines) {
      const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
      if (match) { base = 'http://' + match[1]; break; }
    }
  } finally { clearTimeout(timeout); }
  if (failure) throw failure;
  assert.ok(base, 'mock Hub did not announce a loopback port');
  return async (path, method = 'GET', status = 200) => {
    const response = await fetch(base + path, {
      method, signal: AbortSignal.timeout(10000), headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json' },
      body: method === 'POST' ? '{}' : undefined
    });
    assert.equal(response.status, status, `${method} ${path}`);
    const body = await response.text();
    return response.ok ? JSON.parse(body) : undefined;
  };
}

function selection(kind, data) {
  return { kind, id: data.session_id, session: data.session_id, machine: data.machine_id, data };
}

async function targets(call) {
  const manager = (await call('/api/v1/managers')).default;
  const main = mainConversationData(await call('/api/v1/assistant?manager=' + encodeURIComponent(manager)));
  const target = inspector.resolveFoldSwarmTarget(selection('conversation', main));
  const task = (await call('/api/v1/todos')).todos.find(row => row.id === 'todo_task_widget');
  assert.equal(task.origin, target.sid);
  const worker = task.agents[0];
  const { sessions } = await call('/api/v1/sessions');
  const session = sessions.find(row => row.machine_id === worker.machine_id && row.session_id === worker.session_id);
  const fleet = inspector.collectAllFleetSwarmEntries(sessions.map(row => ({ ...selection('session', row),
    key: row.machine_id + '/' + row.session_id, title: row.title })));
  return { target, session, fleet };
}

test('live Assistant and worker boards share the inspector roster and advance the production poll cursor', async t => {
  const call = await startHub(t, true);
  await call('/mock/reset');
  const { target, session, fleet } = await targets(call);
  assert.deepEqual(inspector.summarizeActiveFleetSwarms(fleet), { activeCount: 1, workingCount: 1, workerCount: 2 });
  const worker = inspector.resolveFoldSwarmTarget(selection('session', session));
  assert.deepEqual(worker, { mid: session.machine_id, sid: session.session_id, assistant: false });
  const board = parseAuthoritativeSwarmBoard(await call(swarmBoardPath(worker, 0, 200)));
  assert.equal(board.swarmId, 'widget-review');
  assert.equal(board.title, 'Widget review');
  assert.equal(board.goalTitle, 'Check every screen');
  assert.equal(board.threads[0].title, 'Widget layout');
  assert.deepEqual(board.threads[0].workerNames, ['Layout', 'Checks']);
  const fixture = await liveBoard(call);
  assert.equal(fixture.board.swarmId, board.swarmId);
  assert.match(fixture.workerLabel, /Claude/);
  await assert.rejects(liveBoard(path => path === '/api/v1/sessions' ? Promise.resolve({ sessions: [] }) : call(path)),
    /Missing worker session/);
  const counts = summarizeSwarmBoard(board);
  assert.deepEqual(counts, { active: true, memberCount: 3, workerCount: 2,
    workingCount: 1, waitingCount: 1, stoppedCount: 0 });
  const hover = resolveHoverFlexContext({ callActive: false, callElapsedSeconds: 0, callTitle: '', recordingCount: 0,
    recordingTitle: '', needsYouCount: 0, pendingDecisionCount: 0, workingCount: 1, swarmCount: fleet.length,
    swarmWorkingCount: counts.workingCount, swarmWaitingCount: counts.waitingCount, swarmWorkerCount: counts.workerCount });
  assert.equal(hover.mode, 'swarm');
  assert.equal(hover.swarmActiveCount, 2);
  assert.ok(board.members.some(m => m.role === 'worker' && m.machineId === worker.mid && m.sessionId === worker.sid));
  const paths = [];
  const client = { connected: true, demo: false, scope: () => 'test', connectionGeneration: () => 1,
    owns: (gen, scope) => gen === 1 && scope === 'test',
    repo: () => ({ call: (path, method) => { paths.push(path); return call(path, method); } }) };
  const model = new SwarmBoardModel();
  const initial = await model.refreshBoard(client, target);
  assert.equal(model.hasVisibleBoard, true);
  assert.equal(initial.swarmId, board.swarmId);
  assert.deepEqual(initial.members, board.members);
  assert.deepEqual(initial.messages.map(m => m.seq), [1, 2]);
  assert.equal((await call('/mock/swarm/advance', 'POST')).latest_seq, 3);
  const update = await model.refreshBoard(client, target, true);
  assert.deepEqual(update.messages.map(m => m.seq), [1, 2, 3]);
  assert.equal(update.messages.at(-1).text, 'Checks complete');
  await model.refreshBoard(client, target, true);
  assert.deepEqual(paths, [0, 2, 3].map(seq => swarmBoardPath(target, seq, 200)));
  assert.equal(model.errorCode, '');
  assert.equal(model.hasPendingCatchup, false);
  assert.deepEqual(model.board.messages, update.messages);
  await call('/mock/reset');
  assert.deepEqual(parseAuthoritativeSwarmBoard(await call(paths[0])).messages, initial.messages);
});

test('without MOCK_SWARM neither board, worker summary nor fixture mutation is installed', async t => {
  const call = await startHub(t, false);
  const { target, session, fleet } = await targets(call);
  assert.equal(Object.hasOwn(session, 'swarm'), false);
  assert.deepEqual(fleet, []);
  assert.equal(inspector.resolveFoldSwarmTarget(selection('session', session)), null);
  await call(swarmBoardPath(target), 'GET', 404);
  await call(swarmBoardPath({ mid: session.machine_id, sid: session.session_id }), 'GET', 404);
  // Unregistered POSTs fall through to mock_hub.py's generic acknowledgement, not a Swarm cursor.
  assert.deepEqual(await call('/mock/swarm/advance', 'POST'), { ok: true });
  await call('/mock/reset');
  assert.deepEqual((await targets(call)).fleet, []);
});

test('Wave 89: keep acceptance code outside the ArkUI shells', () => {
  assert.ok(read('../entry/src/main/ets/pages/Index.ets').split('\n').length < 6800);
  assert.ok(read('../entry/src/main/ets/components/Conversation.ets').split('\n').length < 6500);
});
