import assert from 'node:assert/strict';
import test from 'node:test';
import { hostInbox, hostSessionSearch } from '../agent-view-core.mjs';
import { native, registerNativeCoreProjections, registry, resetNativeCoreProjections } from './native-core-loader.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';

const { bindSessionSearchCore, localAgentSearchMatches } = await import('../../entry/src/main/ets/core/AssistantSearch.ts');
const { bindInboxCore, coreInboxSections } = await import('../../entry/src/main/ets/core/InboxSectionProjection.ts');
const { BackgroundProjection } = await import('../../entry/src/main/ets/core/BackgroundProjection.ts');
await import('../support/client-model-host.mjs');
const { InboxWorkspace } = await import('../../entry/src/main/ets/models/InboxWorkspace.ets');
const { ResourceRow } = await import('../../entry/src/main/ets/models/Wire.ets');
const tiers = ['action', 'working', 'fyi', 'noise', 'done'];
const drain = () => new Promise(resolve => setImmediate(resolve));

function install(t) {
  const calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => {
    calls.push(task.args[0]);
    return execute(task);
  });
  native.coreProjectSessionSearch = hostSessionSearch;
  native.coreProjectInbox = hostInbox;
  registerNativeCoreProjections();
  t.after(() => {
    delete native.coreProjectSessionSearch;
    delete native.coreProjectInbox;
    resetNativeCoreProjections();
  });
  return calls;
}

function agent(id, timestamp, extra = {}) {
  return { id, machine_id: 'private-machine', session_id: id, title: 'private-title', updated_at: timestamp, ...extra };
}

// Count calls to the old sort, not just to the bridge. A rejected native result can produce identical rows.
function readSearch(rows, query = '', limit = 50) {
  const sort = Array.prototype.sort;
  let sorts = 0;
  Array.prototype.sort = function (...args) {
    if (this.length && rows.includes(this[0])) sorts++;
    return sort.apply(this, args);
  };
  try { return { rows: localAgentSearchMatches(rows, query, limit), sorts }; }
  finally { Array.prototype.sort = sort; }
}

test('real registered search ranks only literal local matches, preserving recency, ties, identity and limits', async t => {
  const first = agent('first', '2026-01-01T00:00:00.000000001Z', { state: 'offline' });
  const tie = agent('another', '2026-01-01T01:00:00.000999+01:00');
  const newest = agent('new', '2026-01-02T00:00:00Z', { title: 'Other', last_text: 'private-title' });
  const rows = [first, tie, newest, agent('missing', undefined), agent('bad', 'invalid'),
    agent('archive', '', { archived: true }), agent('child', '', { is_subagent: true }),
    agent('chat', '', { assistant: true }), agent('nonmatch', '', { title: 'Other' })];
  const expected = [newest, first, tie, rows[3], rows[4]];
  assert.deepEqual(readSearch(rows, 'PRIVATE-title'), { rows: expected, sorts: 1 });
  const calls = install(t);
  assert.deepEqual(readSearch(rows, 'PRIVATE-title'), { rows: expected, sorts: 1 });
  assert.equal(calls.length, 1);
  assert.ok(!calls[0].includes('private'));
  await drain();
  const hit = readSearch(rows, 'private-title', 3);
  assert.equal(hit.sorts, 0, 'the registered native permutation replaces TS sorting');
  hit.rows.forEach((row, i) => assert.equal(row, expected[i]));
  assert.equal(hit.rows.length, 3);
  // A different owner with identical time slots can reuse the permutation, never the old row objects.
  const changed = rows.map(r => ({ ...r, machine_id: 'another', title: 'is:pinned' }));
  changed[7].assistant = true;
  changed[8].title = 'Other';
  const again = readSearch(changed, 'is:pinned', 0);
  assert.equal(again.sorts, 0);
  assert.equal(again.rows[0], changed[2]);
  assert.equal(calls.length, 1);
  registry.clearNativeCoreCaches();
  assert.equal(readSearch(rows, 'private-title').sorts, 1);
  resetNativeCoreProjections();
  await drain();
  assert.equal(readSearch(rows, 'private-title').sorts, 1);
  assert.equal(calls.length, 2);
});

test('rejected, malformed, missing, foreign, incomplete and out-of-order native ranks all fall back', async t => {
  t.after(resetNativeCoreProjections);
  const rows = [agent('b', '2026-01-01T00:00:00Z'), agent('a', '2026-01-02T00:00:00Z')];
  const hit = index => ({ machine_id: 'local', session_id: index, score: 6 });
  const a = hit('000'), b = hit('001');
  for (const value of ['', 'bad', '{}', '[]', '[null, null]', ...[[b], [a, b], [a, a], [b, hit('002')],
    [{ ...b, score: 1 }, a], [{ ...b, machine_id: 'other' }, a]].map(v => JSON.stringify(v))]) {
    bindSessionSearchCore(async () => value);
    readSearch(rows);
    await drain();
    assert.deepEqual(readSearch(rows), { rows: [...rows].reverse(), sorts: 1 });
  }
  let calls = 0;
  bindSessionSearchCore(async () => { calls++; throw new Error('unavailable'); });
  assert.equal(readSearch([...Array(129)].map((_, i) => agent(String(i), ''))).rows.length, 50);
  assert.equal(readSearch([rows[0], agent('early', '1900-01-01T00:00:00Z')]).sorts, 1);
  assert.equal(readSearch([rows[0], agent('long', 'x'.repeat(1000))]).sorts, 1);
  assert.deepEqual(readSearch(rows, 'nothing').rows, []);
  assert.equal(calls, 0);
  readSearch(rows);
  await drain();
  assert.equal(calls, 1);
  assert.equal(readSearch(rows).sorts, 1);
});

test('the real Inbox workspace consumes the registered bar after filters, without serializing rows or changing groups', async t => {
  const workspace = new InboxWorkspace();
  t.after(() => workspace.close());
  const row = (id, extra) => ResourceRow.from({ id, title: 'private', source: 'mail', account: 'private-box', ...extra }, 'inbox');
  workspace.items = [row('private-a', { tier: 'action' }), row('private-b', { status: 'working' }),
    row('private-c', { tier: 'noise' }), row('private-d', { done_at: '2026-01-01T10:00:00Z' })];
  workspace.doneItems = [workspace.items[3]];
  workspace.waitingAgents = [ResourceRow.from({ id: 'private-agent', machine_id: 'private-machine' }, 'session')];
  workspace.statusFilter = 'all';
  const expected = workspace.listView();
  const calls = install(t);
  assert.deepEqual(workspace.listView(), expected);
  assert.equal(calls.length, 1);
  assert.ok(!calls[0].includes('private'));
  await drain();
  const plan = coreInboxSections(tiers, [2, 1, 0, 1, 1], 'all', false);
  assert.deepEqual(plan, { choices: ['action', 'working', 'noise', 'done', 'all'], shown: ['action', 'working', 'noise', 'done'] });
  const result = workspace.listView();
  assert.deepEqual(result, expected);
  assert.equal(result.sections[0].rows[0], workspace.waitingAgents[0]);
  assert.equal(result.choices.find(c => c.key === 'done').count, 1);
  assert.equal(calls.length, 1);
  workspace.statusFilter = 'open';
  assert.deepEqual(workspace.listView().sections.map(s => s.key), ['action', 'working', 'noise']);
  assert.equal(calls.length, 1);
  workspace.statusFilter = 'done';
  workspace.items = []; workspace.doneItems = []; workspace.waitingAgents = []; workspace.haveDoneDays = true;
  const days = workspace.listView();
  await drain();
  assert.deepEqual(workspace.listView(), days);
  assert.deepEqual(days.choices.map(c => c.key), ['action', 'done', 'all']);
  assert.equal(days.sections.length, 0);
  assert.deepEqual(coreInboxSections(tiers, [0, 0, 0, 0, 0], 'done', true)?.shown, ['done']);
  workspace.setSearch('  private  ');
  assert.deepEqual(workspace.listView().choices.map(c => c.key), ['action', 'all']);
  assert.equal(calls.length, 3);
  await drain();
});

test('incompatible Inbox results never hide rows, fabricate counts or truncate a large selection', async t => {
  t.after(resetNativeCoreProjections);
  const counts = [1, 0, 0, 0, 0];
  const get = () => coreInboxSections(tiers, counts, 'all', false);
  const valid = { bar: [{ id: 'action', count: 1 }, { id: 'all' }], shown_sections: ['action'] };
  for (const bad of ['', 123, 'bad', 'null', '{}', '[]', ...[{ ...valid, bar: [] }, { ...valid, shown_sections: [] },
    { ...valid, bar: [{ id: 'action', count: 2 }, { id: 'all' }] }, { ...valid, shown_sections: ['done'] },
    { ...valid, bar: [null, { id: 'all' }] }].map(v => JSON.stringify(v))]) {
    bindInboxCore(async () => bad);
    assert.equal(get(), undefined);
    await drain();
    assert.equal(get(), undefined);
  }
  let calls = 0;
  bindInboxCore(async () => { calls++; throw new Error('unavailable'); });
  for (const invalid of [[], [129, 0, 0, 0, 0], [-1, 2, 0, 0, 0], [NaN, 0, 0, 0, 0], [0.5, 0, 0, 0, 0]]) {
    assert.equal(coreInboxSections(tiers, invalid, 'all', false), undefined);
  }
  assert.equal(coreInboxSections(tiers, counts, 'open', false), undefined);
  assert.equal(calls, 0);
  get(); await drain();
  assert.equal(calls, 1);
  assert.equal(get(), undefined);
});

test('background projections coalesce outstanding reads, fence clears and never cache an oversize reply', async () => {
  const cache = new BackgroundProjection();
  const calls = [];
  const worker = input => new Promise(resolve => calls.push({ input, resolve }));
  cache.bind(worker);
  assert.equal(cache.read('a'), '');
  assert.equal(cache.read('b'), '');
  assert.equal(calls.length, 1);
  cache.clear();
  cache.read('b');
  calls[0].resolve('stale'); await drain();
  assert.equal(cache.read('a'), '');
  assert.equal(calls.length, 2);
  calls[1].resolve('current'); await drain();
  assert.equal(cache.read('b'), 'current');
  assert.equal(cache.read('x'.repeat(65537)), '');
  assert.equal(calls.length, 2);
  cache.read('c'); calls[2].resolve('x'.repeat(65537)); await drain();
  assert.equal(cache.read('c'), '');
  assert.equal(calls.length, 4);
  cache.bind(undefined);
  calls[3].resolve('late'); await drain();
  assert.equal(cache.read('c'), '');
});
