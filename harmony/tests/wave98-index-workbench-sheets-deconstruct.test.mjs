import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveInChatScreenMode } from '../entry/src/main/ets/core/SupervisionFleet.ts';
import { isInspectorMaximizedForPosture } from '../entry/src/main/ets/core/WorkstationLayout.ts';

const read = name => readFileSync(new URL(`../entry/src/main/ets/${name}.ets`, import.meta.url), 'utf8');
const index = read('pages/Index');
const fold = read('components/ShellFoldWorkbenchHost');
const modals = read('components/ShellModalSheetsHost');
const routes = read('models/ShellRoutes');
const launch = read('models/ShellAgentLaunch');

function component(source, name) {
  const match = source.match(new RegExp(`@ComponentV2\\s+export struct ${name} \\{[^]*?^}`, 'm'));
  assert.ok(match, name);
  return match[0];
}

function method(source, name) {
  const match = source.match(new RegExp(`^  (?:private )?${name}\\([^]*?^  }`, 'm'));
  assert.ok(match, name);
  return match[0];
}

// Execute the real builders with only native containers and their modifiers stubbed.
function instance(body, scope) {
  const code = stripTypeScriptTypes(`class Host { ${body} }`);
  const Host = new Function(...Object.keys(scope), `return ${code}`)(...Object.values(scope));
  return new Host();
}

test('Index is below 4,000 lines and delegates each V2 surface once with a single container root', () => {
  assert.ok(index.trimEnd().split('\n').length < 4000);
  for (const [file, name, root] of [
    [fold, 'ShellFoldWorkbenchHost', 'Row'], [fold, 'ShellFoldTopPane', 'Column'],
    [fold, 'ShellFoldScreenPane', 'Row'], [modals, 'ShellModalSheetsHost', 'Stack']
  ]) {
    const body = method(component(file, name), 'build');
    assert.equal(index.split(`${name}({`).length - 1, 1, name);
    assert.match(body, new RegExp(`^  build\\(\\) \\{\\n    ${root}\\(\\) \\{`));
    assert.deepEqual(body.split('\n').filter(line => /^    [^ .}]/.test(line)), [`    ${root}() {`]);
    assert.equal(body.split('\n').filter(line => /^    }/.test(line)).length, 1);
  }
  assert.match(index, /if \(this\.routes\.showInChatSplitScreen\(\)\) \{\s+ShellFoldScreenPane\(\{ screen: \(\): void => this\.inChatScreenPanelContent\(false\)/);
  assert.match(index, /if \(this\.workstation\.showDetachedCodePane\(\) && !this\.hoverSplit\.active\)/);
  assert.match(index, /if \(this\.hoverSplit\.active\) \{[^]*?ShellHoverDeck\(\{[^]*?deckHeightVp: this\.hoverSplit\.bottomPaneHeightVp/);
  for (const [, paths] of index.matchAll(/@Monitor\(([^)]+)\)/g)) {
    for (const [, root] of paths.matchAll(/'(\w+)/g)) {
      assert.match(index, new RegExp(`@(?:Local (?:private )?|Computed get )${root}\\b`), root);
    }
  }
  for (const [owner, source] of [['routes', routes], ['launch', launch]]) {
    assert.match(source, /@ObservedV2\s+export class Shell/);
    for (const [, paths] of index.matchAll(/@Monitor\(([^)]+)\)/g)) {
      for (const [, name] of paths.matchAll(new RegExp(`'${owner}\\.(\\w+)`, 'g'))) {
        assert.match(source, new RegExp(`@Trace ${name}:`), `${owner}.${name}`);
      }
    }
  }
  for (const source of [routes, launch, fold, modals]) {
    assert.doesNotMatch(source, /\b(?:Button|MenuItem|Menu)\(|\.onClick\(|\.id\(|\b(?:any|unknown)\b/);
  }
});

test('Wave 97 action bindings, placement sources and all 121 hook expressions retain their owners', () => {
  // Sorted multisets from 368eeae24f, not just counts. No history required in a shallow checkout.
  const snapshot = JSON.parse(execFileSync('python3', ['-IB', '-c', `
import hashlib, json, sys
sys.path.insert(0, '.')
from shell_boundaries import CATALOG, ROOT, ETS, native
p = native.INDEX
text = (ROOT / p).read_text()
actions = native.snapshot({p: text}, CATALOG, native.Source, {p})
placements = native.projections(p, native.Source(text, 'ets'))
hooks = []
for path in ['pages/Index', 'components/ShellNavigationHost', 'components/ShellBannerOverlayHost', 'components/ShellTransientSheets']:
    src = native.Source((ROOT / ETS / (path + '.ets')).read_text(), 'ets')
    w = src.words
    hooks.extend((path, ''.join(w[i+2:src.ends[i+1]])) for i, t in enumerate(w)
                 if t == 'id' and w[i-1] == '.' and w[i+1] == '(')
def stamp(entries):
    rows = sorted(entries)
    return len(rows), hashlib.sha256(json.dumps(rows).encode()).hexdigest()
print(json.dumps([stamp(actions.elements()), stamp(placements), stamp(hooks)]))
`], { cwd: new URL('../scripts/', import.meta.url), encoding: 'utf8' }));
  assert.deepEqual(snapshot, [
    [155, '009e2abb1734ae137e4177f72cd51df81b0567841d2f5d013f70249b12d6c76c'],
    [40, '24244f86bd65b760138b714c97d750d52ec47f04e53ffe13dcaefd04f48ed977'],
    [121, '3800bd96fa19aaa2f982c3771b024ac9fe8f1eb7d065d13ec8670c0fa73d15bf']
  ]);
});

test('retained workbench follows posture, focus, window, tab and detail-owner updates', () => {
  let panel;
  const events = [];
  const body = method(component(fold, 'ShellFoldWorkbenchHost'), 'build')
    .replace('Row() {', '{').replace("}.width('100%').height('100%')", '}');
  const host = instance(body, { FoldInspectorPanel: props => { panel = props; }, isInspectorMaximizedForPosture });
  const workstation = {
    showFoldInspector: () => workstation.open, activeFoldLayout: { posture: 'wide', detailMin: 420 },
    workstationLayout: { maximizedByPosture: { tri: true }, codeDetached: false },
    effectiveInspectorWidth: () => 320, effectiveMasterWidthVp: () => 260, effectiveWindowWidthVp: () => 1400,
    foldPostureLabel: () => 'wide', isTriFoldPosture: () => workstation.activeFoldLayout.posture === 'tri',
    canDetachCodeNow: () => true, canPopOutWindowNow: () => true, canFloatPulseNow: () => false, wide: () => true,
    foldWorkbenchTab: 1, foldWorkbenchTabSignal: 0, paneFocusRingVisible: true, focusedPane: 'master',
    persistFoldWorkbenchTab: tab => events.push(tab), togglePopOutWindow: (...args) => events.push(args),
    setFoldInspectorOpen: open => { workstation.open = open; }
  };
  Object.assign(host, { workstation, floatWindow: {}, panes: () => events.push('panes'), onOpenTools: tab => events.push(tab) });
  host.build();
  assert.equal(panel, undefined);
  workstation.open = true;
  host.build();
  assert.equal(panel.paneFocused, false);
  assert.equal(panel.isMaximized, false);
  panel.onFocusPane();
  panel.onTabChanged(1);
  panel.onTabChanged(2);
  panel.onOpenToolsTab(3);
  Object.assign(workstation, { activeFoldLayout: { posture: 'tri', detailMin: 510 }, foldWorkbenchTab: 2, foldWorkbenchTabSignal: 1 });
  host.floatWindow.screenSubWindowMachineId = 'machine';
  host.shownName = 'tools';
  host.detailModel = { selectWorkspaceTab: tab => events.push(['detail', tab]) };
  host.build();
  assert.deepEqual([panel.isTriFold, panel.isMaximized, panel.paneFocused, panel.detailMinVp, panel.initialTab,
    panel.tabSignal, panel.screenWindowMachineId], [true, true, true, 510, 2, 1, 'machine']);
  panel.onOpenToolsTab(4);
  panel.onPopOutScreenWindow('target');
  panel.onClose();
  assert.equal(workstation.open, false);
  assert.deepEqual(events, ['panes', 'panes', 2, 3, 'panes', ['detail', 4], ['screen', 'target']]);
});

test('the same top pane switches between weighted navigation and measured tabletop height', () => {
  const changes = [];
  const chain = { width: () => chain, height: h => { changes.push(h); return chain; }, layoutWeight: w => changes.push(w) };
  const body = method(component(fold, 'ShellFoldTopPane'), 'build').replace('Column() {', '{').replace('}\n    .width', '}; chain.width');
  const host = instance(body, { chain });
  host.navigation = () => changes.push('navigation');
  host.workstation = { hoverSplit: { active: false } };
  host.build();
  host.workstation.hoverSplit = { active: true, topPaneHeightVp: 430 };
  host.build();
  assert.deepEqual(changes, ['navigation', 'auto', 1, 'navigation', 430, 0]);
});

test('modal back, picker detents and late phone screen dismissals use the current window and generation', () => {
  const state = instance(['openInChatScreen', 'closeInChatScreen', 'releaseInChatScreen', 'screenDisappeared', 'showInChatSplitScreen']
    .map(name => method(routes, name)).join('\n'), { resolveInChatScreenMode });
  const anchors = new Map();
  const chain = { width: () => chain, height: () => chain, bindSheet: (visible, name, options) => anchors.set(name, { visible, options }) };
  const builder = method(modals, 'build').replaceAll('$$this.', 'this.').replace('Stack() {', '{').replace('}.width(0).height(0)', '}');
  const host = instance(builder, { Column: () => chain, ForEach: (values, render) => values.forEach(render),
    SheetType: {}, SheetSize: { LARGE: 'large' }, Colors: {}, DismissReason: { PRESS_BACK: 'back' }, tr: key => key,
    forwardRestingDetent: modals.match(/const forwardRestingDetent = '([^']+)'/)[1] });
  for (const [, name] of modals.matchAll(/@Builder (\w+)\(/g)) host[name] = () => name;
  Object.assign(host, { routes: state, unpaired: true, wide: false, chatForward: { expanded: false }, conversationGroupActions: {} });
  Object.assign(state, { wide: () => host.wide, shownName: 'session', detailModel: { connected: true }, screenGeneration: 0,
    phoneSettingsShown: true, phoneSettingsPage: 'machines', backPhoneSetting: () => { state.phoneSettingsPage = ''; } });
  const row = id => ({ id, kind: 'machine', key: () => id });
  state.openInChatScreen(row('first'), { id: 'chat' });
  host.build();
  const first = anchors.get('inChatScreenSheetSystem');
  assert.ok(first.visible);
  assert.equal(anchors.get('forwardPickerContent').options.detentSelection, '56.875%');
  const dismiss = { reason: 'back', count: 0, dismiss() { this.count++; } };
  const settings = anchors.get('phoneSettings').options;
  settings.onWillDismiss(dismiss);
  assert.equal(state.phoneSettingsPage, '');
  assert.equal(dismiss.count, 0);
  settings.onWillDismiss(dismiss);
  assert.equal(dismiss.count, 1);
  assert.equal(state.phoneSettingsShown, false);
  first.options.onWillDismiss(dismiss);
  assert.equal(state.inChatScreenOpen, false);
  assert.equal(state.inChatScreenRow.id, 'first');
  state.openInChatScreen(row('second'), { id: 'other' });
  host.chatForward.expanded = true;
  host.build();
  assert.equal(anchors.get('forwardPickerContent').options.detentSelection, 'large');
  first.options.onWillDismiss(dismiss);
  first.options.onDisappear();
  assert.equal(state.inChatScreenRow.id, 'second');
  assert.equal(state.inChatScreenOpen, true);
  const second = anchors.get('inChatScreenSheetSystem');
  host.wide = true;
  host.build();
  second.options.onDisappear();
  assert.equal(anchors.get('inChatScreenSheetSystem').visible, false);
  assert.equal(state.showInChatSplitScreen(), true);
  state.closeInChatScreen();
  assert.equal(state.inChatScreenRow, undefined);
  host.wide = false;
  state.openInChatScreen(row('third'), { id: 'third' });
  host.build();
  const third = anchors.get('inChatScreenSheetSystem');
  third.options.onWillDismiss(dismiss);
  host.wide = true;
  third.options.onDisappear();
  assert.equal(state.inChatScreenRow, undefined, 'unfold during dismissal releases the closed screen');
  assert.equal(state.inChatScreenSession, undefined);
});


test('sheet cleanup cannot cancel a replacement launch or dismiss a busy form', () => {
  const events = [];
  const controller = instance(method(launch, 'formDisappeared'), {});
  Object.assign(controller, { sheetKind: 'newagent', agentFormRevision: 1, agentWaitingForReconnect: true,
    newAgentAttachments: { cancelUploads: () => events.push('cancel'), reset: () => events.push('reset') },
    agentReconnectRetry: { disarm: () => events.push('disarm') }, closeAgentPanel: () => events.push('panel') });
  const page = instance(method(index, 'formSheetOptions'), { SheetKeyboardAvoidMode: { RESIZE_ONLY: 'resize' } });
  Object.assign(page, { sheetKind: 'newagent', launch: controller, usesCustomSheetHeader: () => true,
    phone: { compactFormHeight: () => 500 }, creatingAgent: true });
  Object.defineProperty(page, 'agentFormRevision', { get: () => controller.agentFormRevision });
  const old = page.formSheetOptions(true);
  const dismiss = { dismiss: () => events.push('dismiss') };
  old.onWillDismiss(dismiss);
  assert.deepEqual(events, []);
  page.creatingAgent = false;
  page.agentPanel = 'folder';
  old.onWillDismiss(dismiss);
  controller.agentFormRevision++;
  old.onWillDismiss(dismiss);
  old.onDisappear();
  assert.deepEqual(events, ['panel']);
  assert.equal(controller.agentWaitingForReconnect, true);
  page.agentPanel = '';
  const current = page.formSheetOptions(true);
  current.onWillDismiss(dismiss);
  current.onDisappear();
  assert.deepEqual(events, ['panel', 'dismiss', 'cancel', 'reset', 'disarm']);
  assert.equal(controller.agentWaitingForReconnect, false);
});
