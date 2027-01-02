import assert from 'node:assert/strict';
import { test } from 'node:test';
import { hostBackgroundFold, hostCardActions, hostTriage } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { native, registerCoreProjections, registerNativeCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';

const core = '../../entry/src/main/ets/core/';
const { clearCoreProjectionCaches } = await import(core + 'CoreProjections.ts');
const { projectedTodoKeys, bindTriageCore } = await import(core + 'TriageProjection.ts');
const { todoWorkIdentityKeys, todoRelatedKeys, findSupersededFailedStartTargets } = await import(core + 'AssistantCardText.ts');
const { projectedDecisionActions, projectedReplyDraftActions, bindCardActionsCore } = await import(core + 'CardActionsProjection.ts');
const { resolveReplyDraftCardActions, resolveDecisionCardActions, resolveBlockedDecisionRound, blockedDecisionChoice } =
  await import(core + 'CardActions.ts');
const { projectedBackgroundCategory, bindBackgroundFoldCore } = await import(core + 'BackgroundFoldProjection.ts');
const { projectUnifiedBackgroundGroups, summarizeUnifiedBackground, selectStandaloneServerFolds, backgroundFoldRangeQuery,
  reduceBackgroundFoldPage } = await import(core + 'UnifiedBackgroundFold.ts');

const hooks = { coreProjectTriage: hostTriage, coreProjectCardActions: hostCardActions, coreProjectBackgroundFold: hostBackgroundFold };
const at = '2026-12-10T14:22:23.987654321Z';
const todo = { id: 'a', title: 'Fix widgets #42', created_at: at, updated_at: at, pr_url: 'https://example.com/p/2/?q=1',
  plan_id: 'p', notes: 'private-notes', ask: { chosen: 'private-answer' } };
const card = { card_class: 'answer', actions: [{ key: 'later' }, { key: 'dismiss' }] };
const decision = { inTray: true, card, hasOptions: true, delivery: 'blocked', chosen: 'private-answer', blockerChoice: '' };
const first = { id: 'one', seq: 1, ts: at, role: 'user', kind: 'text', source: { kind: 'supervision' }, extra: 'private-field' };
const call = { id: 'two', seq: 2, role: 'assistant', kind: 'tool_use', tool_name: 'supervision_finish',
  tool_use_id: 't', tool_input: { visibility: 'silent' } };
const receipt = { id: 'three', seq: 3, role: 'user', kind: 'tool_result', tool_use_id: 't', text: '{"visibility":"silent"}' };
const round = [first, call, receipt];
const fold = { id: 'fold', seq: 4, kind: 'fold', fold: { scope: 'background', through_seq: 10, through_id: 'end',
  categories: [{ kind: 'patrol', count: 3 }] } };
const drain = () => new Promise(resolve => setImmediate(resolve));
const fail = () => assert.fail('unexpected local read');
const reads = () => [todoRelatedKeys(todo), resolveDecisionCardActions(decision), projectUnifiedBackgroundGroups([...round, fold])];
const probes = [() => projectedTodoKeys(todo, true, fail), () => projectedDecisionActions(decision, true, fail),
  () => projectedBackgroundCategory(round, undefined, 'supervision', fail)];
function reset() {
  for (const name of Object.keys(hooks)) delete native[name];
  resetNativeCoreProjections();
}
function bind(run) {
  bindTriageCore(raw => run(hostTriage, raw));
  bindCardActionsCore(raw => run(hostCardActions, raw));
  bindBackgroundFoldCore(raw => run(hostBackgroundFold, raw));
}

test('real taskpool entries warm all three readers; totals and expansion use the current server fold', async t => {
  reset(); t.after(reset);
  const expected = reads(), tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', task => { tasks.push(task); return execute(task); });
  for (const [name, fn] of Object.entries(hooks)) native[name] = raw => { calls.push(name); return fn(raw); };
  assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(hooks).sort());
  for (let i = 0; i < 6; i++) assert.deepEqual(reads(), expected);
  assert.equal(calls.length, 0);
  assert.deepEqual(tasks.map(x => x.fn.name), ['projectTriage', 'projectCardActions', 'projectBackgroundFold']);
  for (const task of tasks) {
    assert.equal(task.args.length, 1);
    assert.ok(typeof task.args[0] === 'string' && !task.args[0].includes('private-'));
  }
  assert.equal(JSON.parse(tasks[0].args[0]).operation, 'related');
  assert.equal(JSON.parse(tasks[1].args[0]).facts.ask.delivery, 'blocked');
  assert.equal(JSON.parse(tasks[2].args[0]).items.length, 3);
  await drain();
  assert.deepEqual(probes.map(f => f()), [expected[0], expected[1], 'supervision']);
  const hot = reads();
  assert.deepEqual(hot, expected);
  hot[0].pop(); hot[1].dismiss.disabled = true; hot[2][0].categories.length = 0;
  assert.deepEqual(reads(), expected);
  const current = { ...fold, fold: { ...fold.fold, categories: [{ kind: 'scheduled_task', count: 7 }], through_seq: 13 } };
  const groups = projectUnifiedBackgroundGroups([...round, current]);
  const summary = summarizeUnifiedBackground(groups);
  assert.equal(summary.total, 8);
  assert.deepEqual(summary.categories.map(c => [c.kind, c.count]), [['supervision', 1], ['scheduled_task', 7]]);
  assert.equal(selectStandaloneServerFolds([current], groups, new Set())[0], current);
  assert.equal(backgroundFoldRangeQuery(current), 'from_seq=4&through_seq=13&fold_work=1&lazy_images=1');
  const page = reduceBackgroundFoldPage(current, [{ ...first, seq: 6 }], true);
  assert.equal(page.nextFrom, 7);
  assert.equal(tasks.length, 3);
  assert.equal(calls.length, 3);
  for (const clear of [clearCoreProjectionCaches, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const before = tasks.length;
    clear(); assert.deepEqual(reads(), expected);
    assert.equal(tasks.length, before + 3);
    await drain();
    probes.forEach(probe => probe());
  }
});

test('a blocked round and a pending ask without review cannot share a Dismiss flag', async t => {
  reset(); t.after(reset);
  const pending = { inTray: true, hasOptions: false, hasDecisionReview: false,
    card: { card_class: 'answer', actions: [{ key: 'later' }, { key: 'dismiss', disabled: true }] } };
  const local = resolveDecisionCardActions(pending);
  let calls = 0;
  bindCardActionsCore(async raw => { calls++; return hostCardActions(raw); });
  assert.deepEqual(resolveDecisionCardActions(pending), local); await drain();
  assert.deepEqual(projectedDecisionActions(pending, false, fail), local);
  assert.equal(resolveDecisionCardActions(decision).dismiss.disabled, false); await drain();
  assert.equal(projectedDecisionActions(decision, true, fail).dismiss.disabled, false);
  assert.equal(projectedDecisionActions(pending, false, fail).dismiss.disabled, true);
  assert.equal(calls, 2);
});

test('only a persisted blocked round can reuse its pair; local choices, overrides and direction targets stay local', async t => {
  reset(); t.after(reset);
  const draft = { card: { ...card, card_class: 'confirm_send' } };
  const expected = resolveReplyDraftCardActions(draft);
  const local = resolveDecisionCardActions(decision);
  let calls = 0;
  bindCardActionsCore(async raw => { calls++; return hostCardActions(raw); });
  assert.deepEqual(resolveReplyDraftCardActions(draft), expected);
  await drain();
  assert.deepEqual(projectedReplyDraftActions(draft.card, fail), expected);
  assert.deepEqual(resolveDecisionCardActions(decision), local);
  await drain();
  assert.deepEqual(projectedDecisionActions({ ...decision, chosen: 'other' }, true, fail), local);
  assert.deepEqual(resolveBlockedDecisionRound('blocked', ' other '), { blocked: true, chosen: 'other' });
  assert.equal(blockedDecisionChoice({ delivery: '', asked_at: 'new' }, { recorded: true, choice: 'old', round: 'past' }), '');
  const custom = { card_class: 'answer', actions: [{ key: 'dismiss', disabled: true }, { key: 'ask_in_direction', target: 'other' }] };
  for (const patch of [{ delivery: '' }, { chosen: '  ' }, { chosen: '\ud800' }, { delivery: ' blocked ' }, { inTray: false },
    { isVerification: true }, { done: true }, { expired: true }, { blockerRecorded: true, blockerChoice: 'local' },
    { isWithoutAsk: true }, { card: null }, { card: custom }, { card: { ...card, card_class: 'future' } },
    { card: { ...card, actions: [...card.actions, { key: 'future' }] } }]) {
    let count = 0;
    const input = { ...decision, ...patch };
    projectedDecisionActions(input, true, () => { count++; return local; });
    assert.equal(count, 1);
  }
  const current = resolveDecisionCardActions({ ...decision, card: custom, delivery: '', chosen: '' });
  assert.equal(current.askInDirectionTarget, 'other');
  assert.equal(current.dismiss.disabled, true);
  assert.equal(current.isBlockedRound, false);
  assert.equal(resolveDecisionCardActions({ ...decision, delivery: '', blockerRecorded: true, blockerChoice: 'local' }).isBlockedRound, true);
  assert.equal(resolveReplyDraftCardActions({ card: custom }).dismiss.disabled, true);
  assert.equal(calls, 2);
});

test('unsupported input, live tools and fail-visible evidence never hit or seed a background round', async t => {
  reset(); t.after(reset);
  let calls = 0;
  bindBackgroundFoldCore(async raw => { calls++; return hostBackgroundFold(raw); });
  const group = rows => projectUnifiedBackgroundGroups(rows)[0];
  assert.equal(group(round).collapsed, true);
  await drain(); probes[2]();
  const ask = { ...call, tool_name: 'ask_user', tool_input: {} };
  assert.equal(projectUnifiedBackgroundGroups(round, { running: true })[0].reason, 'live');
  assert.equal(projectUnifiedBackgroundGroups([first, ask, receipt], { active: { activeToolUseIds: new Set(['t']) } })[0].reason, 'owner');
  assert.equal(group([first, ask]).reason, 'owner');
  assert.equal(group([first, { ...receipt, model_refusal: {} }]).reason, 'owner');
  assert.equal(group([first, { ...receipt, supervision_user: true }]).reason, 'owner');
  for (const rows of [[fold], [first, call], [{ ...first, ts: undefined }], [{ ...first, ts: '2026-02-30T00:00:00Z' }],
    [{ ...first, id: '' }], [{ ...first, seq: NaN }], [{ ...first, text: '\ud800' }], [{ ...first, text: 'x'.repeat(25000) }],
    [first, { ...call, toolUseId: 'local' }, receipt], [first, { ...call, stored: { complete: false } }, receipt],
    [first, { ...call, tool_input: { nested: {} } }, receipt], [first, call, { ...receipt, seq: 1 }],
    [first, call, { ...receipt, id: call.id }]]) {
    assert.equal(projectedBackgroundCategory(rows, undefined, 'supervision', () => 'notice'), 'notice');
  }
  await drain(); assert.equal(calls, 1);
  // A formal reply is fail-visible in the native reader but counted by this TS summary. Do not cache it.
  const disputed = [first, { id: 'answer', seq: 2, role: 'assistant', kind: 'text', text: 'Reply' }];
  for (let i = 0; i < 2; i++) { assert.equal(group(disputed).count, 1); await drain(); }
  assert.equal(calls, 3);
});

test('the actual failed-start joins keep work identity and closed-group plan identity distinct', async t => {
  reset(); t.after(reset);
  const open = { ...todo, id: 'b', title: 'Independent item', pr_url: '', updated_at: at };
  const failed = { ...todo, start_error: 'failed', done_at: at };
  const closed = { ...open, done_at: at };
  const local = [todoWorkIdentityKeys(todo), todoRelatedKeys(todo)];
  let calls = 0;
  bindTriageCore(async raw => { calls++; return hostTriage(raw); });
  assert.deepEqual(todoWorkIdentityKeys(todo), local[0]); await drain();
  assert.deepEqual(projectedTodoKeys(todo, false, fail), ['pr:https://example.com/p/2', 'issue:42', 'title:fixwidgets42']);
  assert.deepEqual(todoRelatedKeys(todo), local[1]); await drain();
  assert.deepEqual(probes[0](), [...local[0], 'plan:p']);
  for (const patch of [{ id: '' }, { created_at: null }, { title: '\ud800' }, { updated_at: 'not-a-time' }, { plan_id: ' p ' },
    { pr_url: [] }, { title: 'x'.repeat(2049) }]) {
    assert.deepEqual(projectedTodoKeys({ ...todo, ...patch }, true, () => ['local']), ['local']);
  }
  assert.equal(calls, 2);
  const disputed = { ...todo, title: 'source#42' };
  for (let i = 0; i < 2; i++) { assert.ok(!todoRelatedKeys(disputed).includes('issue:42')); await drain(); }
  assert.equal(calls, 4);
  for (let i = 0; i < 3; i++) {
    assert.equal(findSupersededFailedStartTargets([failed, open]).size, 0);
    assert.equal(findSupersededFailedStartTargets([failed, closed]).get('a')?.id, 'b');
    await drain();
  }
  assert.deepEqual(projectedTodoKeys(closed, true, fail), ['title:independentitem', 'plan:p']);
});

test('long inventories keep a fixed snapshot budget without dropping later items', async t => {
  reset(); t.after(reset);
  let dates = 0, clocks = 0;
  const list = Array.from({ length: 96 }, (_, i) => ({ id: String(i), title: 'entry ' + i,
    get created_at() { dates++; return at; }, updated_at: at, done_at: at }));
  const rows = list.flatMap((_, i) => [{ ...first, id: 'u' + i, seq: i * 2 + 1, client_msg_id: 'owner' },
    { ...first, id: 's' + i, seq: i * 2 + 2, get ts() { clocks++; return at; } }]);
  const expected = projectUnifiedBackgroundGroups(rows);
  bind(async (fn, input) => fn(input));
  assert.deepEqual(projectUnifiedBackgroundGroups(rows), expected);
  assert.equal(expected.length, list.length);
  findSupersededFailedStartTargets(list);
  assert.ok(dates > 0 && dates <= 32);
  assert.equal(clocks, 4);
  await drain();
});

test('malformed, refused or plausible but different replies fall back once, even after reset or rebind', async t => {
  reset(); t.after(reset);
  const local = reads();
  registerNativeCoreProjections();
  for (const bad of ['', 'null', '[]', '{}', '{', 0, 'x'.repeat(65537), 'throw', 'changed']) {
    let calls = 0;
    bind(async (run, raw) => {
      calls++;
      if (bad === 'throw') throw Error('unavailable');
      if (bad !== 'changed') return bad;
      const next = JSON.parse(run(raw));
      if (next.actions) next.actions[1].disabled = true;
      else if (next.keys) next.keys.reverse();
      else next.marked = 'reply';
      return JSON.stringify(next);
    });
    for (let i = 0; i < 2; i++) { assert.deepEqual(reads(), local); await drain(); }
    assert.equal(calls, 6);
  }
  for (const clear of [clearCoreProjectionCaches, resetNativeCoreProjections, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const pending = [];
    const attach = () => bind((run, raw) => new Promise(resolve => pending.push(() => resolve(run(raw)))));
    attach(); reads();
    const old = pending.splice(0);
    assert.equal(old.length, 3);
    clear();
    if (clear !== clearCoreProjectionCaches) attach();
    reads(); old.forEach(release => release()); await drain();
    for (const probe of probes) assert.throws(probe, /unexpected local read/);
    assert.equal(pending.length, 3);
    pending.forEach(release => release()); await drain();
    probes.forEach(probe => probe());
  }
  for (const name of Object.keys(hooks)) {
    reset(); Object.assign(native, hooks);
    Object.defineProperty(native, name, { configurable: true, get() { throw Error('old library'); } });
    assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(hooks).filter(x => x !== name).sort());
    assert.deepEqual(reads(), local); await drain();
  }
  reset(); Object.assign(native, hooks); registerNativeCoreProjections();
  t.mock.method(taskpool, 'execute', () => { throw Error('refused'); });
  assert.deepEqual(reads(), local); await drain();
  assert.deepEqual(reads(), local);
});
