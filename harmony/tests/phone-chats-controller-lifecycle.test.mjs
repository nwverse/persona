import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if ((url.endsWith('.ts') || url.endsWith('.ets')) && url.includes('/entry/src/main/ets/')) {
      let src = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) {
        src = src.replace(/@ObservedV2\b|@Trace\b|@Computed\b/g, '');
      }
      return {
        format: 'module',
        source: stripTypeScriptTypes(src, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const { PhoneChatsController } = await import('../entry/src/main/ets/models/PhoneChatsController.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { encodePhoneChatSessionKey, phoneChatBarKey, phoneChatChoiceKey } = await import('../entry/src/main/ets/core/PhoneChats.ts');
const { isHubPageHidden, parseHiddenHubPages } = await import('../entry/src/main/ets/core/HubModules.ts');
const {
  arrangeHarmonyNavigationPages,
  readSidebarEnabled,
  readSidebarOmitted,
  readSidebarPages
} = await import('../entry/src/main/ets/core/SidebarNavigation.ts');

function makeLook(initialEnabled = false) {
  const prefs = new Map();
  const gates = new Map();
  return {
    phoneChatsEnabled: initialEnabled,
    prefs,
    gates,
    async readDevicePreference(key) {
      if (gates.has(key)) await gates.get(key).promise;
      return prefs.get(key) || '';
    },
    async writeDevicePreference(key, value) {
      if (value) prefs.set(key, value);
      else prefs.delete(key);
      return true;
    }
  };
}

function makeConversation(session, overrides = {}) {
  const row = new ResourceRow(session, overrides.title || session, 'conversation');
  row.session = session;
  row.machine = overrides.machine || 'box';
  row.group = overrides.group || 'hub-1';
  row.manager = overrides.manager || 'assistant';
  row.raw = JSON.stringify({
    assistant: true,
    archived: overrides.archived === true,
    deleted: overrides.deleted === true,
    unlisted: overrides.unlisted === true,
    origin: overrides.origin || '',
    space: overrides.space || ''
  });
  return row;
}

function makeModel(overrides = {}) {
  const pairingRev = overrides.pairingRev ?? 1;
  return {
    profile: {
      id: overrides.group ?? 'hub-1',
      hubId: overrides.hubId ?? 'h-uuid-1',
      baseUrl: 'https://example.com',
      manager: overrides.manager ?? 'assistant'
    },
    rosterDefaultId: 'assistant',
    demo: overrides.demo === true,
    mainId: overrides.mainId ?? 'main',
    mainMachineId: overrides.mainMachineId ?? 'box',
    conversations: overrides.conversations ?? [makeConversation('main'), makeConversation('conv-a')],
    pairingRevision() { return pairingRev; }
  };
}

test('PhoneChatsController hydrates scoped choice and bar, resumes conversation, and leaves trial restoring prior section', async () => {
  const look = makeLook(false);
  const ctrl = new PhoneChatsController(look);
  const model = makeModel();
  const scope = ctrl.scopeFor(model);
  assert.ok(scope);

  const convKey = { group: 'hub-1', machine: 'box', session: 'conv-a' };
  look.prefs.set(phoneChatChoiceKey(scope), encodePhoneChatSessionKey(convKey));
  look.prefs.set(phoneChatBarKey(scope), JSON.stringify(['agents', 'inbox']));

  // Enter trial from Agents section (section 1)
  ctrl.noteEnteringTrial(1, makeConversation('main'));
  look.phoneChatsEnabled = true;

  const target = await ctrl.syncScope(model, false);
  assert.equal(target?.kind, 'conversation');
  assert.equal(target?.key?.session, 'conv-a');
  assert.deepEqual(ctrl.barOrder, ['agents', 'inbox']);

  // Wide mode stays inactive and returns null
  assert.equal(await ctrl.syncScope(model, true), null);

  // Reading position & draft round-trip under active scope
  const convRow = model.conversations[1];
  ctrl.recordReadingPosition(model, convRow, { id: 'line-9', offset: -40, atEnd: false, clearFloorSeq: 2 });
  assert.deepEqual(ctrl.savedReadingPosition(model, convRow), { id: 'line-9', offset: -40, atEnd: false, clearFloorSeq: 2 });

  // Optimistic unpin tracking
  ctrl.markOptimisticUnpin('conv-a', true);
  assert.equal(ctrl.isOptimisticUnpinActive('conv-a'), true);
  ctrl.markOptimisticUnpin('conv-a', false);
  assert.equal(ctrl.isOptimisticUnpinActive('conv-a'), false);

  // Leaving trial restores previous section & conversation choice
  const left = ctrl.leaveTrial(model);
  look.phoneChatsEnabled = false;
  assert.equal(left.section, 1);
  assert.equal(left.choice.kind, 'conversation');
  assert.equal(left.choice.key.session, 'main');
  assert.equal(ctrl.editingBar, false);
  assert.equal(ctrl.activeMoreShown, false);
});

test('PhoneChatsController fences stale async scope hydration when pairing or assistant switches mid-read', async () => {
  const look = makeLook(true);
  const ctrl = new PhoneChatsController(look);
  const model1 = makeModel({ manager: 'assistant', pairingRev: 1 });
  const model2 = makeModel({ manager: 'second', pairingRev: 1 });
  const scope1 = ctrl.scopeFor(model1);
  const scope2 = ctrl.scopeFor(model2);

  const gate = deferred();
  look.gates.set(phoneChatChoiceKey(scope1), gate);
  look.prefs.set(phoneChatChoiceKey(scope1), encodePhoneChatSessionKey({ group: 'hub-1', machine: 'box', session: 'conv-a' }));

  const firstRead = ctrl.syncScope(model1, false);
  // Switch to second assistant before first read settles
  const secondTarget = await ctrl.syncScope(model2, false);
  assert.equal(secondTarget?.kind, 'main');
  assert.equal(ctrl.currentScope?.assistant, 'second');

  gate.resolve();
  const staleResult = await firstRead;
  assert.equal(staleResult, null, 'stale hydration must be discarded');
  assert.equal(ctrl.currentScope?.assistant, 'second');
});

test('PhoneChatsController bar edits commit only on confirmBarEdit and isolate fallback on archived conversation', async () => {
  const look = makeLook(true);
  const ctrl = new PhoneChatsController(look);
  const model = makeModel();
  await ctrl.syncScope(model, false);

  ctrl.updateBarCatalog({
    scope: ctrl.scopeFor(model),
    main: [
      { id: 'agents', spaceKind: 'agents', title: 'Agents', count: 1, needs: true, movable: true },
      { id: 'inbox', spaceKind: 'inbox', title: 'Inbox', count: 2, needs: true, movable: true }
    ],
    away: [],
    savedOrder: [],
    messages: false,
    assistantCard: { id: 'assistant', spaceKind: 'persona', title: 'Chats', count: 0, needs: true, movable: false },
    moreCard: { id: 'more', spaceKind: 'more', title: 'More', count: 0, needs: false, movable: false }
  });

  ctrl.beginBarEdit();
  assert.equal(ctrl.editingBar, true);
  assert.equal(ctrl.chooseBarCard('agents'), 'added');
  ctrl.cancelBarEdit();
  assert.equal(ctrl.editingBar, false);
  assert.equal(ctrl.barOrder, null);

  ctrl.beginBarEdit();
  ctrl.chooseBarCard('agents');
  assert.equal(ctrl.confirmBarEdit(model, []), true);
  assert.deepEqual(ctrl.barOrder, ['agents']);
  assert.equal(ctrl.displayHasAgents, true);

  // Select conv-a, then mark it archived and reconcile -> fallback_main
  ctrl.noteConversationSelected(model, model.conversations[1]);
  const modelReloaded = makeModel({ conversations: [makeConversation('main'), makeConversation('conv-a', { archived: true })] });
  const freshCtrl = new PhoneChatsController(look);
  await freshCtrl.syncScope(makeModel({ conversations: [makeConversation('main')] }), false);
  assert.equal(freshCtrl.reconcileAfterDirectoryUpdate(modelReloaded), 'fallback_main');
});

test('PhoneChatsController.refreshBarCatalog ignores sidebar_enabled while honoring sidebar_omitted, Put Away, real route gates, pins, and sidebar v2 defaults', async () => {
  // Mirrors ClientModel.inboxPageVisible / todosPageVisible / knowledgePageVisible against real sidebarConfig.
  const makeNavModel = (navRecord, opts = {}) => {
    const sidebarConfig = JSON.stringify(navRecord);
    const supportsV2 = opts.supportsV2 ?? true;
    const base = makeModel(opts);
    return {
      ...base,
      sidebarConfig,
      inboxPageVisible: () => base.demo || !parseHiddenHubPages(sidebarConfig).has('inbox'),
      todosPageVisible: () => {
        const hidden = parseHiddenHubPages(sidebarConfig);
        return base.demo || (!hidden.has('todos') && !hidden.has('todo'));
      },
      knowledgePageVisible: () => !isHubPageHidden('knowledge', sidebarConfig, base.demo),
      arrangedSidebarSpaces(available) {
        const cfg = Wire.parse(sidebarConfig);
        return arrangeHarmonyNavigationPages(
          available, readSidebarPages(cfg.pages), parseHiddenHubPages(sidebarConfig),
          readSidebarOmitted(cfg.sidebar_omitted), readSidebarEnabled(cfg.sidebar_enabled), supportsV2
        ).shownSpaces;
      }
    };
  };

  const titles = (k) => `title:${k}`;
  const counts = (k) => (k === 'agents' ? 1 : k === 'inbox' ? 3 : 0);

  // 1. Fresh v2 account with empty sidebar_enabled: sidebar stays empty (default-hidden), while phone More shows all available pages.
  const look = makeLook(true);
  const ctrl = new PhoneChatsController(look);
  const emptyEnabledModel = makeNavModel({ sidebar_enabled: [], sidebar_omitted: [] });
  await ctrl.syncScope(emptyEnabledModel, false);
  assert.deepEqual(emptyEnabledModel.arrangedSidebarSpaces(['overview', 'inbox', 'todo', 'health', 'resources']), []);

  ctrl.refreshBarCatalog(emptyEnabledModel, true, titles, counts, 'Chats', 'More', 2);
  assert.deepEqual(
    ctrl.displayMain.map((c) => c.id),
    ['agents', 'home', 'recordings', 'inbox', 'todos', 'routines', 'kb', 'health', 'machines', 'applications']
  );
  assert.deepEqual(ctrl.displayAway, []);
  assert.deepEqual(ctrl.displayTabs.map((c) => c.id), ['assistant', 'more']);

  // 2. Partial sidebar_enabled does not hide unselected pages from More, while preserving saved pages.order and Put Away (pages.hidden).
  //    Using real route gates: pages.hidden on inbox/todos/kb restricts access on Harmony, whereas routines/health move to Put Away.
  const partialModel = makeNavModel({
    pages: { order: ['kb', 'inbox', 'home'], shown: ['inbox'], hidden: ['routines', 'health'] },
    sidebar_enabled: ['inbox'],
    sidebar_omitted: []
  });
  assert.deepEqual(partialModel.arrangedSidebarSpaces(['overview', 'inbox', 'knowledge', 'schedules', 'health']), ['inbox']);
  ctrl.refreshBarCatalog(partialModel, false, titles, counts, 'Chats', 'More', 0);
  // applicationsVisible = false excludes applications; Put Away cards move to displayAway instead of vanishing.
  // orderNavigationKeys keeps ['kb', 'inbox', 'home'] in user order and inserts undiscovered defaults immediately before their default successor.
  assert.deepEqual(
    ctrl.displayMain.map((c) => c.id),
    ['agents', 'todos', 'kb', 'recordings', 'inbox', 'home', 'machines']
  );
  assert.deepEqual(ctrl.displayAway.map((c) => c.id), ['routines', 'health']);

  // 3. Real route gate: pages.hidden on inbox/todos/kb marks them inaccessible, so More must not pretend they are reachable.
  const hiddenAccessModel = makeNavModel({
    pages: { order: ['home', 'inbox', 'todos', 'kb'], shown: [], hidden: ['inbox', 'todos', 'kb', 'routines'] },
    sidebar_enabled: [],
    sidebar_omitted: []
  });
  assert.equal(hiddenAccessModel.inboxPageVisible(), false);
  assert.equal(hiddenAccessModel.todosPageVisible(), false);
  assert.equal(hiddenAccessModel.knowledgePageVisible(), false);
  ctrl.refreshBarCatalog(hiddenAccessModel, false, titles, counts, 'Chats', 'More', 0);
  for (const blocked of ['inbox', 'todos', 'kb']) {
    assert.equal(ctrl.displayMain.some((c) => c.id === blocked), false, `${blocked} must stay excluded when inaccessible`);
    assert.equal(ctrl.displayAway.some((c) => c.id === blocked), false, `${blocked} must not leak into Put Away when inaccessible`);
  }
  assert.deepEqual(ctrl.displayAway.map((c) => c.id), ['routines']);

  // 4. Pinning shortcuts moves them onto the bar without duplicating them in More, and unpinning restores them to More.
  ctrl.refreshBarCatalog(partialModel, false, titles, counts, 'Chats', 'More', 0);
  ctrl.beginBarEdit();
  assert.equal(ctrl.chooseBarCard('agents'), 'added');
  assert.equal(ctrl.chooseBarCard('inbox'), 'added');
  assert.equal(ctrl.chooseBarCard('health'), 'added');
  assert.equal(ctrl.confirmBarEdit(partialModel, []), true);
  assert.deepEqual(ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'inbox', 'health', 'more']);
  assert.equal(ctrl.displayMain.some((c) => c.id === 'agents' || c.id === 'inbox'), false);
  assert.equal(ctrl.displayAway.some((c) => c.id === 'health'), false);
  assert.deepEqual(ctrl.displayAway.map((c) => c.id), ['routines']);

  assert.equal(ctrl.unpinOutsideEdit('health', partialModel, []), true);
  assert.deepEqual(ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'inbox', 'more']);
  assert.deepEqual(ctrl.displayAway.map((c) => c.id), ['routines', 'health']);

  // 5. Explicit sidebar_omitted (including agents, aliases knowledge->kb / schedules->routines, and p:health/home)
  //    excludes entries from both More and the bar even when sidebar_enabled lists them.
  const omittedModel = makeNavModel({
    pages: { order: ['kb', 'inbox', 'home'], shown: [], hidden: ['inbox', 'todos', 'routines'] },
    sidebar_enabled: ['home', 'inbox', 'kb', 'p:health/home'],
    sidebar_omitted: ['agents', 'knowledge', 'schedules', 'p:health/home']
  });
  ctrl.refreshBarCatalog(omittedModel, false, titles, counts, 'Chats', 'More', 0);
  // recordings is inserted before kb in orderNavigationKeys (kb is omitted afterwards), leaving ['recordings', 'home', 'machines'].
  assert.deepEqual(ctrl.displayMain.map((c) => c.id), ['recordings', 'home', 'machines']);
  assert.deepEqual(ctrl.displayAway, []);
  assert.deepEqual(ctrl.displayTabs.map((c) => c.id), ['assistant', 'more']);
  assert.equal(ctrl.displayHasAgents, false);

  // 6. Explicitly omitted native health stays omitted even when pages.shown mentions p:health/home; sidebar and More agree.
  const explicitlyOmittedHealth = makeNavModel({
    pages: { order: [], shown: ['p:health/home'], hidden: [] },
    sidebar_enabled: ['p:health/home'],
    sidebar_omitted: ['health']
  });
  assert.deepEqual(explicitlyOmittedHealth.arrangedSidebarSpaces(['health']), []);
  ctrl.refreshBarCatalog(explicitlyOmittedHealth, false, titles, counts, 'Chats', 'More', 0);
  assert.equal(ctrl.displayMain.some((c) => c.id === 'health'), false);
  assert.equal(ctrl.displayAway.some((c) => c.id === 'health'), false);

  // 7. Saved Health pin under legacy extension alias `p:health/home` supports full edit/confirm, quick unpin,
  //    persistence, reload, unavailable-slot preservation, and stale-scope rejection.
  const healthPinLook = makeLook(true);
  let barWrites = 0;
  const origWrite = healthPinLook.writeDevicePreference.bind(healthPinLook);
  healthPinLook.writeDevicePreference = async (k, v) => {
    if (k.startsWith('phoneChats.bar.')) barWrites++;
    return origWrite(k, v);
  };
  const healthPinCtrl = new PhoneChatsController(healthPinLook);
  const healthScope = healthPinCtrl.scopeFor(emptyEnabledModel);
  const barKey = phoneChatBarKey(healthScope);
  healthPinLook.prefs.set(barKey, JSON.stringify(['p:health/home', 'future-unavailable']));
  await healthPinCtrl.syncScope(emptyEnabledModel, false);
  healthPinCtrl.refreshBarCatalog(emptyEnabledModel, false, titles, counts, 'Chats', 'More', 0);
  assert.deepEqual(healthPinCtrl.displayTabs.map((c) => c.id), ['assistant', 'health', 'more']);
  assert.equal(healthPinCtrl.displayMain.some((c) => c.id === 'health'), false);

  // Add inbox and confirm -> must succeed, write once, and keep the unavailable entry in place.
  healthPinCtrl.beginBarEdit();
  assert.equal(healthPinCtrl.chooseBarCard('inbox'), 'added');
  assert.deepEqual(healthPinCtrl.displayTabs.map((c) => c.id), ['assistant', 'health', 'inbox', 'more']);
  assert.equal(healthPinCtrl.confirmBarEdit(emptyEnabledModel, []), true);
  assert.equal(barWrites, 1);
  assert.deepEqual(healthPinCtrl.displayTabs.map((c) => c.id), ['assistant', 'health', 'inbox', 'more']);
  assert.deepEqual(healthPinCtrl.barOrder, ['health', 'future-unavailable', 'inbox']);
  assert.deepEqual(JSON.parse(healthPinLook.prefs.get(barKey)), ['health', 'future-unavailable', 'inbox']);

  // Reload into a fresh controller from persisted storage -> restores the committed order.
  const reloadedCtrl = new PhoneChatsController(healthPinLook);
  await reloadedCtrl.syncScope(emptyEnabledModel, false);
  reloadedCtrl.refreshBarCatalog(emptyEnabledModel, false, titles, counts, 'Chats', 'More', 0);
  assert.deepEqual(reloadedCtrl.displayTabs.map((c) => c.id), ['assistant', 'health', 'inbox', 'more']);

  // Quick unpin directly from a fresh controller holding raw `['p:health/home', 'future-unavailable']` must also succeed.
  const quickUnpinLook = makeLook(true);
  let quickWrites = 0;
  const origQuickWrite = quickUnpinLook.writeDevicePreference.bind(quickUnpinLook);
  quickUnpinLook.writeDevicePreference = async (k, v) => {
    if (k.startsWith('phoneChats.bar.')) quickWrites++;
    return origQuickWrite(k, v);
  };
  const quickCtrl = new PhoneChatsController(quickUnpinLook);
  quickUnpinLook.prefs.set(barKey, JSON.stringify(['p:health/home', 'future-unavailable']));
  await quickCtrl.syncScope(emptyEnabledModel, false);
  quickCtrl.refreshBarCatalog(emptyEnabledModel, false, titles, counts, 'Chats', 'More', 0);
  // Stale assistant scope must still be rejected.
  const otherAssistantModel = makeNavModel({ sidebar_enabled: [], sidebar_omitted: [] }, { manager: 'second' });
  assert.equal(quickCtrl.unpinOutsideEdit('health', otherAssistantModel, []), false);
  assert.equal(quickWrites, 0);
  // Real owner scope succeeds, preserves unavailable slot, and restores health to More.
  assert.equal(quickCtrl.unpinOutsideEdit('health', emptyEnabledModel, []), true);
  assert.equal(quickWrites, 1);
  assert.deepEqual(quickCtrl.displayTabs.map((c) => c.id), ['assistant', 'more']);
  assert.equal(quickCtrl.displayMain.some((c) => c.id === 'health'), true);
  assert.deepEqual(quickCtrl.barOrder, ['future-unavailable']);
  assert.deepEqual(JSON.parse(quickUnpinLook.prefs.get(barKey)), ['future-unavailable']);
});

test('PhoneChatsController live catalog refresh during More edit keeps availability, full state, drag/tap, confirm, and cancel consistent', async () => {
  const titles = (kind) => kind;

  async function mountEditing({ savedBar, sidebarConfig, appsVisible = false, counts = {} }) {
    const look = makeLook(true);
    let barWrites = 0;
    const origWrite = look.writeDevicePreference.bind(look);
    look.writeDevicePreference = async (k, v) => {
      if (k.startsWith('phoneChats.bar.')) barWrites++;
      return origWrite(k, v);
    };
    const ctrl = new PhoneChatsController(look);
    const state = { appsVisible, counts: { agents: 0, inbox: 0, todo: 0, persona: 0, ...counts } };
    const model = makeModel();
    model.sidebarConfig = JSON.stringify(sidebarConfig);
    model.inboxPageVisible = () => !parseHiddenHubPages(model.sidebarConfig).has('inbox');
    model.todosPageVisible = () => {
      const h = parseHiddenHubPages(model.sidebarConfig);
      return !h.has('todos') && !h.has('todo');
    };
    model.knowledgePageVisible = () => !isHubPageHidden('knowledge', model.sidebarConfig, false);
    const scope = ctrl.scopeFor(model);
    const barKey = phoneChatBarKey(scope);
    if (savedBar !== null) {
      look.prefs.set(barKey, JSON.stringify(savedBar));
    }
    const refresh = () => ctrl.refreshBarCatalog(
      model,
      state.appsVisible,
      titles,
      (k) => (k === 'agents' ? state.counts.agents : (k === 'inbox' || k === 'todo' ? state.counts[k] : 0)),
      'Chats',
      'More',
      state.counts.persona
    );
    // Exact Index.ets:579 onPhoneChatsContextChanged() order: refresh -> reconcile -> syncScope.
    const fireMonitor = async () => {
      refresh();
      ctrl.reconcileAfterDirectoryUpdate(model);
      await ctrl.syncScope(model, false);
    };
    await ctrl.syncScope(model, false);
    ctrl.activeMoreShown = true;
    refresh();
    ctrl.beginBarEdit();
    return { look, ctrl, model, state, scope, barKey, refresh, fireMonitor, getWrites: () => barWrites };
  }

  // Case 1A: applications.visible false -> true while editing empty bar: tap, drag, untouched confirm + re-enter, cancel.
  {
    const h = await mountEditing({
      savedBar: [],
      sidebarConfig: { sidebar_enabled: [], sidebar_omitted: [], pages: { order: [], hidden: [] } },
      appsVisible: false
    });
    assert.equal(h.ctrl.canMoveCard('applications'), false);
    h.state.appsVisible = true;
    await h.fireMonitor();
    assert.equal(h.ctrl.editingBar, true);
    assert.equal(h.ctrl.displayFull, false);
    assert.equal(h.ctrl.displayMain.some((c) => c.id === 'applications'), true);
    assert.equal(h.ctrl.canMoveCard('applications'), true);
    // Untouched confirm must NOT revert `applications` back to unmovable on re-enter.
    assert.equal(h.ctrl.confirmBarEdit(h.model, []), true);
    assert.equal(h.getWrites(), 0);
    h.ctrl.beginBarEdit();
    assert.equal(h.ctrl.canMoveCard('applications'), true);
    assert.equal(h.ctrl.chooseBarCard('applications'), 'added');
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'applications', 'more']);
    assert.equal(h.ctrl.displayMain.some((c) => c.id === 'applications'), false);
    assert.equal(h.ctrl.confirmBarEdit(h.model, []), true);
    assert.equal(h.getWrites(), 1);
    assert.deepEqual(JSON.parse(h.look.prefs.get(h.barKey)), ['applications']);

    // Drag-from-More path on empty bar right after arrival.
    const hd = await mountEditing({
      savedBar: [],
      sidebarConfig: { sidebar_enabled: [], sidebar_omitted: [], pages: { order: [], hidden: [] } },
      appsVisible: false
    });
    hd.state.appsVisible = true;
    await hd.fireMonitor();
    assert.equal(hd.ctrl.beginCardDrag('applications', false), true);
    hd.ctrl.updateCardDragSlot(0);
    assert.equal(hd.ctrl.endCardDrag(false, false), true);
    assert.deepEqual(hd.ctrl.displayTabs.map((c) => c.id), ['assistant', 'applications', 'more']);
    assert.equal(hd.ctrl.confirmBarEdit(hd.model, []), true);
    assert.deepEqual(JSON.parse(hd.look.prefs.get(hd.barKey)), ['applications']);
  }

  // Case 1B: applications.visible false -> true while editing open-slot bar with existing valid draft (keeps draft & allows adding apps; cancel discards draft).
  {
    const h = await mountEditing({
      savedBar: ['agents', 'todos'],
      sidebarConfig: { sidebar_enabled: [], sidebar_omitted: [], pages: { order: [], hidden: [] } },
      appsVisible: false
    });
    assert.equal(h.ctrl.chooseBarCard('inbox'), 'added');
    h.state.appsVisible = true;
    await h.fireMonitor();
    assert.equal(h.ctrl.editingBar, true);
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'todos', 'inbox', 'more']);
    assert.equal(h.ctrl.displayFull, false);
    assert.equal(h.ctrl.canMoveCard('applications'), true);
    assert.equal(h.ctrl.chooseBarCard('applications'), 'added');
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'todos', 'inbox', 'applications', 'more']);
    assert.equal(h.ctrl.displayFull, true);
    assert.equal(h.ctrl.confirmBarEdit(h.model, []), true);
    assert.equal(h.getWrites(), 1);
    assert.deepEqual(JSON.parse(h.look.prefs.get(h.barKey)), ['agents', 'todos', 'inbox', 'applications']);

    // Cancel path preserves live `applications` availability and discards unsaved `inbox`.
    const hc = await mountEditing({
      savedBar: ['agents', 'todos'],
      sidebarConfig: { sidebar_enabled: [], sidebar_omitted: [], pages: { order: [], hidden: [] } },
      appsVisible: false
    });
    assert.equal(hc.ctrl.chooseBarCard('inbox'), 'added');
    hc.state.appsVisible = true;
    await hc.fireMonitor();
    hc.ctrl.cancelBarEdit();
    assert.equal(hc.ctrl.editingBar, false);
    assert.equal(hc.getWrites(), 0);
    assert.deepEqual(hc.ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'todos', 'more']);
    assert.equal(hc.ctrl.canMoveCard('applications'), true);
    assert.deepEqual(JSON.parse(hc.look.prefs.get(hc.barKey)), ['agents', 'todos']);
  }

  // Case 2A & 2B: full 4-item bar when `inbox` is omitted (`sidebar_omitted`) or route-blocked (`hidden_pages`).
  for (const nextConfig of [
    { sidebar_enabled: [], sidebar_omitted: ['inbox'], pages: { order: [], hidden: [] } },
    { sidebar_enabled: [], sidebar_omitted: [], hidden_pages: ['inbox'], pages: { order: [], hidden: [] } }
  ]) {
    // Untouched edit updates live: 3 visible tabs, displayFull=false, `health` tappable & draggable, unavailable `inbox` slot preserved on confirm & restored when inbox returns.
    const h = await mountEditing({
      savedBar: ['agents', 'inbox', 'todos', 'kb'],
      sidebarConfig: { sidebar_enabled: [], sidebar_omitted: [], hidden_pages: [], pages: { order: [], hidden: [] } }
    });
    assert.equal(h.ctrl.displayFull, true);
    h.model.sidebarConfig = JSON.stringify(nextConfig);
    await h.fireMonitor();
    assert.equal(h.ctrl.editingBar, true);
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'todos', 'kb', 'more']);
    assert.equal(h.ctrl.displayFull, false);
    assert.equal(h.ctrl.canMoveCard('health'), true);
    // Untouched confirm must NOT resurrect false displayFull=true on re-enter.
    assert.equal(h.ctrl.confirmBarEdit(h.model, []), true);
    assert.equal(h.getWrites(), 0);
    assert.equal(h.ctrl.displayFull, false);
    h.ctrl.beginBarEdit();
    assert.equal(h.ctrl.displayFull, false);
    assert.equal(h.ctrl.chooseBarCard('health'), 'added');
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'todos', 'kb', 'health', 'more']);
    assert.equal(h.ctrl.displayMain.some((c) => c.id === 'health'), false);
    assert.equal(h.ctrl.confirmBarEdit(h.model, []), true);
    assert.equal(h.getWrites(), 1);
    assert.deepEqual(JSON.parse(h.look.prefs.get(h.barKey)), ['agents', 'inbox', 'todos', 'kb', 'health']);

    // Restoring `inbox` puts it back in slot 1 and demotes tail `health` back to More without duplicating either.
    h.model.sidebarConfig = JSON.stringify({ sidebar_enabled: [], sidebar_omitted: [], hidden_pages: [], pages: { order: [], hidden: [] } });
    await h.fireMonitor();
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'inbox', 'todos', 'kb', 'more']);
    assert.equal(h.ctrl.displayFull, true);
    assert.equal(h.ctrl.displayMain.some((c) => c.id === 'health'), true);
    assert.equal(h.ctrl.displayMain.some((c) => c.id === 'inbox'), false);

    // Modified draft on full bar (user unpinned `kb`) when `inbox` disappears -> safely cancels with 0 writes and never corrupts unavailable `inbox` slot.
    const hm = await mountEditing({
      savedBar: ['agents', 'inbox', 'todos', 'kb'],
      sidebarConfig: { sidebar_enabled: [], sidebar_omitted: [], hidden_pages: [], pages: { order: [], hidden: [] } }
    });
    assert.equal(hm.ctrl.placeCard('kb', null), true);
    hm.model.sidebarConfig = JSON.stringify(nextConfig);
    await hm.fireMonitor();
    assert.equal(hm.ctrl.editingBar, false);
    assert.equal(hm.ctrl.displayFull, false);
    assert.deepEqual(hm.ctrl.displayTabs.map((c) => c.id), ['assistant', 'agents', 'todos', 'kb', 'more']);
    assert.equal(hm.ctrl.confirmBarEdit(hm.model, []), false);
    assert.equal(hm.getWrites(), 0);
    assert.deepEqual(JSON.parse(hm.look.prefs.get(hm.barKey)), ['agents', 'inbox', 'todos', 'kb']);

    // Active drag while `inbox` disappears -> cancels drag/edit safely and refuses stale endCardDrag.
    const hd = await mountEditing({
      savedBar: ['agents', 'inbox', 'todos', 'kb'],
      sidebarConfig: { sidebar_enabled: [], sidebar_omitted: [], hidden_pages: [], pages: { order: [], hidden: [] } }
    });
    assert.equal(hd.ctrl.beginCardDrag('kb', true), true);
    hd.ctrl.updateCardDragSlot(0);
    hd.model.sidebarConfig = JSON.stringify(nextConfig);
    await hd.fireMonitor();
    assert.equal(hd.ctrl.editingBar, false);
    assert.equal(hd.ctrl.liftCardId, '');
    assert.equal(hd.ctrl.endCardDrag(false, false), false);
    assert.equal(hd.getWrites(), 0);
    assert.deepEqual(JSON.parse(hd.look.prefs.get(hd.barKey)), ['agents', 'inbox', 'todos', 'kb']);
  }

  // Case 3: Controls — counts-only, sidebar_enabled-only, and pages.order-only (same set) preserve draft; Health alias + invisible slot still commit cleanly.
  {
    const h = await mountEditing({
      savedBar: ['p:health/home', 'future-unavailable'],
      sidebarConfig: { sidebar_enabled: ['inbox'], sidebar_omitted: [], pages: { order: ['inbox', 'todos', 'kb', 'health'], hidden: [] } },
      counts: { agents: 1, inbox: 0, todo: 2, persona: 0 }
    });
    assert.equal(h.ctrl.chooseBarCard('inbox'), 'added');
    // Counts-only refresh
    h.state.counts = { agents: 4, inbox: 3, todo: 5, persona: 1 };
    h.refresh();
    assert.equal(h.ctrl.editingBar, true);
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'health', 'inbox', 'more']);
    // sidebar_enabled-only + pages.order-only (same available set) via monitor
    h.model.sidebarConfig = JSON.stringify({
      sidebar_enabled: [],
      sidebar_omitted: [],
      pages: { order: ['health', 'kb', 'todos', 'inbox'], hidden: [] }
    });
    await h.fireMonitor();
    assert.equal(h.ctrl.editingBar, true);
    assert.deepEqual(h.ctrl.displayTabs.map((c) => c.id), ['assistant', 'health', 'inbox', 'more']);
    assert.equal(h.ctrl.confirmBarEdit(h.model, []), true);
    assert.equal(h.getWrites(), 1);
    assert.deepEqual(JSON.parse(h.look.prefs.get(h.barKey)), ['health', 'future-unavailable', 'inbox']);
  }
});
