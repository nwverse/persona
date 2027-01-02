import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { hostNavigation, hostUsageWindows, hostFileKinds } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';

const { clearCoreProjectionCaches } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { arrangeHarmonyNavigationPages, readSidebarPages } = await import('../../entry/src/main/ets/core/SidebarNavigation.ts');
const { parseResourcesQuotaAccounts, selectTightestQuotaSummary } = await import('../../entry/src/main/ets/core/ResourcesCore.ts');
const { parseMachineFilePreviewResponse, checkFileEditEligibility } = await import('../../entry/src/main/ets/core/RemoteFileEdit.ts');
const { detectRichFileKind } = await import('../../entry/src/main/ets/core/RichFileTypes.ts');
const { bindNavigationCore } = await import('../../entry/src/main/ets/core/NavigationProjection.ts');
const { bindUsageWindowsCore } = await import('../../entry/src/main/ets/core/UsageWindowsProjection.ts');
const { bindFileKindsCore } = await import('../../entry/src/main/ets/core/FileKindsProjection.ts');
const drain = () => new Promise(resolve => setImmediate(resolve));
const fixture = path => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${path}.json`, import.meta.url)));
const quotas = fixture('usage-windows/visibility');
const now = Date.parse(quotas.now);
const usage = parseResourcesQuotaAccounts(quotas);
const sidebar = fixture('navigation/sidebar-default-hidden').cases;
const files = fixture('file-kinds/kinds');
const functions = { coreProjectNavigation: hostNavigation, coreProjectUsageWindows: hostUsageWindows, coreProjectFileKinds: hostFileKinds };
const binders = [bindNavigationCore, bindUsageWindowsCore, bindFileKindsCore];
const spaces = ['overview', 'settings', 'knowledge', 'schedules', 'resources'];
const pages = { order: ['schedules', 'overview'], shown: [], hidden: ['settings'], groups: [{ id: 'u:g', title: 'private-title' }] };
const navigation = () => arrangeHarmonyNavigationPages(spaces, pages, new Set(), [], ['home', 'settings', 'knowledge', 'routines']);
const quota = () => selectTightestQuotaSummary(usage, now);
const file = () => detectRichFileKind('report.csv', 'text/csv', true);
const readAll = () => [navigation(), quota(), file()];

function reset() {
  for (const key of Object.keys(functions)) delete native[key];
  resetNativeCoreProjections();
}

// Count ordering, local window selection and extension reads, not just calls to the binding. Restore all
// instrumentation synchronously. A cache that always falls back must fail the warm-read assertions.
function measure(read) {
  const splice = Array.prototype.splice, push = Array.prototype.push, last = String.prototype.lastIndexOf;
  const work = [0, 0, 0];
  Array.prototype.splice = function (...args) { work[0]++; return splice.apply(this, args); };
  Array.prototype.push = function (...items) {
    const row = items[0];
    if (row && Array.isArray(row.windows) && typeof row.stale === 'boolean' && !('hide_stale_windows' in row)) work[1]++;
    return push.apply(this, items);
  };
  String.prototype.lastIndexOf = function (key, ...args) { if (key === '.') work[2]++; return last.call(this, key, ...args); };
  try { return { value: read(), work }; }
  finally { Array.prototype.splice = splice; Array.prototype.push = push; String.prototype.lastIndexOf = last; }
}

function install(t) {
  reset();
  t.after(reset);
  const tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => { tasks.push(task); return execute(task); });
  for (const [key, replay] of Object.entries(functions)) native[key] = input => { calls.push(key); return replay(input); };
  const hooks = registerNativeCoreProjections();
  for (const key of Object.keys(functions)) assert.ok(hooks.includes(key));
  return { tasks, calls };
}

test('production registration transfers strings to separate tasks and consumes validated answers only on repeat reads', async t => {
  reset();
  const before = measure(readAll);
  assert.ok(before.work.every(n => n > 0));
  const { tasks, calls } = install(t);
  assert.deepEqual(measure(readAll), before);
  assert.deepEqual(readAll(), before.value);
  assert.equal(calls.length, 0);
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectNavigation', 'projectUsageWindows', 'projectFileKinds']);
  for (const task of tasks) {
    assert.equal(task.args.length, 1);
    assert.equal(typeof task.args[0], 'string');
    assert.doesNotMatch(task.args[0], /private-title|provider|account_label|used_percent|expected|text\/csv/);
  }
  assert.deepEqual(JSON.parse(tasks[1].args[0]).accounts.map(a => a.id), ['0', '1', '2', '3']);
  assert.deepEqual(JSON.parse(tasks[2].args[0]), { name: 'report.csv' });
  await drain();
  assert.equal(calls.length, 3);
  const warm = { value: before.value, work: [0, 0, 0] };
  assert.deepEqual(measure(readAll), warm);
  const [nav, best] = readAll();
  nav.orderedCanonicalKeys.pop();
  nav.shownSpaces.length = 0;
  best.windowLabel = 'changed';
  assert.deepEqual(measure(readAll), warm);
  assert.equal(tasks.length, 3);
  clearCoreProjectionCaches();
  assert.deepEqual(measure(readAll), before);
  await drain();
  assert.deepEqual(measure(readAll), warm);
  resetNativeCoreProjections();
  assert.deepEqual(measure(readAll), before);
  assert.equal(tasks.length, 6);
});

test('cache keys distinguish all projected arguments; local placement, row identity and labels stay current', async t => {
  const { tasks } = install(t);
  const [initial] = readAll();
  await drain();
  const hidden = arrangeHarmonyNavigationPages(spaces, { ...pages, hidden: ['kb'] }, new Set(['routines']), [],
    ['home', 'settings', 'knowledge', 'routines']);
  assert.deepEqual(hidden.orderedCanonicalKeys, initial.orderedCanonicalKeys);
  assert.deepEqual(new Set(hidden.hiddenSpaces), new Set(['knowledge', 'schedules']));
  const current = usage.map(a => ({ ...a, id: 'different', name: 'new account',
    windows: a.windows.map(w => ({ ...w, label: 'new label', usedPercent: 63 })) }));
  const replacement = measure(() => selectTightestQuotaSummary(current, now));
  assert.equal(replacement.value.windowLabel, 'new label');
  assert.equal(replacement.value.usedPercent, 63);
  assert.equal(replacement.value.accountId, 'different');
  assert.equal(replacement.work[1], 0);
  assert.equal(tasks.length, 3);
  const changes = [
    () => arrangeHarmonyNavigationPages(spaces, pages, new Set(), ['home'], ['home', 'settings', 'knowledge', 'routines']),
    () => arrangeHarmonyNavigationPages(spaces, { ...pages, order: ['overview'] }, new Set(), [], ['home', 'settings', 'knowledge', 'routines']),
    () => arrangeHarmonyNavigationPages(spaces, pages, new Set(), [], ['kb']),
    () => arrangeHarmonyNavigationPages(spaces.slice().reverse(), pages, new Set(), [], ['kb']),
    () => selectTightestQuotaSummary(usage, now - 1),
    () => selectTightestQuotaSummary(usage.map(a => ({ ...a, hideStaleWindows: false })), now - 1),
    () => selectTightestQuotaSummary(usage.map(a => ({ ...a, staleAtMs: now - 1 })), now),
    () => selectTightestQuotaSummary(usage.map(a => ({ ...a, windows: a.windows.map(w => ({ ...w, resetsAtMs: now })) })), now),
    () => detectRichFileKind('report.csv', 'text/csv', false),
    () => detectRichFileKind('report.csv', 'application/x-ipynb+json', true),
    () => detectRichFileKind('other.csv', 'text/csv', true),
  ];
  for (const read of changes) {
    const count = tasks.length;
    const cold = measure(read);
    assert.ok(cold.work.some(n => n > 0));
    assert.equal(tasks.length, count + 1);
    await drain();
    assert.deepEqual(read(), cold.value);
    await drain();
  }
  assert.equal(detectRichFileKind('report.csv', 'application/x-ipynb+json', true), 'notebook');
  await drain();
  assert.equal(measure(file).work[2], 0);
});

test('remote preview warms only bounded non-sensitive metadata and never grants editing', async t => {
  reset();
  const raw = { name: 'track.m4a', mime: 'audio/mp4', text: 'private-body', path: '/private/track.m4a', binary: true, editable: false };
  const expected = parseMachineFilePreviewResponse(raw);
  const { tasks } = install(t);
  for (const patch of [{ sensitive: true }, { truncated: true }, { name: 'x'.repeat(513) }, { mime: 'x'.repeat(257) }]) {
    parseMachineFilePreviewResponse({ ...raw, ...patch });
  }
  assert.equal(tasks.length, 0);
  assert.deepEqual(parseMachineFilePreviewResponse(raw), expected);
  assert.deepEqual(tasks.map(task => JSON.parse(task.args[0])), [{ name: raw.name }]);
  await drain();
  assert.deepEqual(measure(() => detectRichFileKind(raw.name, raw.mime, !raw.binary)), { value: 'audio', work: [0, 0, 0] });
  assert.deepEqual(parseMachineFilePreviewResponse(raw), expected);
  assert.equal(checkFileEditEligibility(null, 5, false, 0).editable, false);
  assert.equal(tasks.length, 1);
});

test('file working set is bounded, one outstanding request, and ambiguous icon families stay local', async t => {
  const { tasks } = install(t);
  const read = i => detectRichFileKind(`a${i}.ipynb`);
  for (let i = 0; i < 64; i++) read(i);
  assert.equal(tasks.length, 1);
  await drain();
  for (let i = 1; i <= 8; i++) { read(i); await drain(); }
  assert.equal(measure(() => read(1)).work[2], 0);
  assert.ok(measure(() => read(0)).work[2] > 0);
  await drain();
  for (const name of ['book.xlsx', 'file.svg', 'voice.amr', 'track.rs', 'image.avif']) {
    assert.equal(detectRichFileKind(name), 'binary');
    assert.equal(detectRichFileKind(name, undefined, true), 'text');
  }
  assert.equal(tasks.length, 10);
});

test('older native modules, failed lookups, calls and task submissions keep the three readers independent', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  for (const [index, key] of Object.keys(functions).entries()) for (const mode of ['absent', 'lookup', 'throw']) {
    reset();
    Object.assign(native, functions);
    delete native[key];
    if (mode === 'lookup') Object.defineProperty(native, key, { configurable: true, get() { throw Error('older module'); } });
    if (mode === 'throw') native[key] = () => { throw Error('unavailable'); };
    assert.equal(registerNativeCoreProjections().includes(key), mode === 'throw');
    assert.deepEqual(measure(readAll), before);
    await drain();
    assert.deepEqual(measure(readAll), { value: before.value, work: before.work.map((n, i) => i === index ? n : 0) });
    await drain();
  }
  reset();
  Object.assign(native, functions);
  t.mock.method(taskpool, 'execute', () => { throw Error('refused'); });
  registerNativeCoreProjections();
  assert.deepEqual(measure(readAll), before);
  await drain();
  assert.deepEqual(measure(readAll), before);
  await drain();
});

test('malformed, duplicate, oversized and well-formed but wrong results never become hits', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  for (const bad of [null, 1, [], '', 'null', '{', '[]', '{}', 'false', ' '.repeat(65537),
    '{"kind":"sheet","color":null}', '{"kind":"sheet","color":"green","extra":false}',
    '{"kind":"audio","kind":"sheet","color":"green"}', '{"kind":"audio","color":"pink"}',
    '{"shown":[],"more":["home"],"visible_keys":["home"],"sections":[{"id":"","pages":[]}]}',
    '{"shown":[],"more":[],"visible_keys":[],"sections":[]}', '{"visible":[],"rows":[]}',
    '{"visible":["0"],"rows":[{"id":"0","stale":false,"windows":[1,1]}]}', Error('failed'), 'reject']) {
    let calls = 0;
    for (const bind of binders) bind(() => {
      calls++;
      if (bad instanceof Error) throw bad;
      return bad === 'reject' ? Promise.reject(Error('rejected')) : Promise.resolve(bad);
    });
    assert.deepEqual(measure(readAll), before);
    await drain();
    assert.deepEqual(measure(readAll), before);
    assert.equal(calls, 6);
    await drain();
  }
});

test('late answers cannot repopulate cleared slots or release a newer flight', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  for (const invalidate of ['clear', 'reset', 'rebind']) {
    const pending = [];
    const bind = () => binders.forEach((attach, i) => attach(raw => new Promise(resolve => {
      pending.push(() => resolve(Object.values(functions)[i](raw)));
    })));
    bind();
    for (let i = 0; i < 40; i++) assert.deepEqual(readAll(), before.value);
    assert.equal(pending.length, 3);
    const old = pending.splice(0);
    if (invalidate === 'clear') clearCoreProjectionCaches();
    if (invalidate === 'reset') {
      resetNativeCoreProjections();
      assert.deepEqual(measure(readAll), before);
      assert.equal(pending.length, 0);
    }
    if (invalidate !== 'clear') bind();
    assert.deepEqual(measure(readAll), before);
    for (const finish of old) finish();
    await drain();
    assert.deepEqual(measure(readAll), before);
    assert.equal(pending.length, 3);
    for (const finish of pending.splice(0)) finish();
    await drain();
    assert.deepEqual(measure(readAll), { value: before.value, work: [0, 0, 0] });
    assert.equal(pending.length, 0);
  }
});

test('over-budget and unrepresentable snapshots stay entirely local', async t => {
  reset();
  t.after(reset);
  const big = Array.from({ length: 129 }, (_, i) => 'page' + i);
  const outside = () => [arrangeHarmonyNavigationPages(big, undefined, new Set(), [], big),
    arrangeHarmonyNavigationPages(spaces, { ...pages, order: big }, new Set(), [], ['home']),
    arrangeHarmonyNavigationPages(['a'.repeat(513)], undefined, new Set(), [], [], false),
    selectTightestQuotaSummary(big.map(() => usage[0]), now),
    selectTightestQuotaSummary([{ ...usage[0], windows: big.map(() => usage[0].windows[0]) }], now),
    selectTightestQuotaSummary([{ ...usage[0], sampledAtMs: NaN }], now),
    selectTightestQuotaSummary(usage, now + 0.5), selectTightestQuotaSummary(usage, Infinity),
    arrangeHarmonyNavigationPages(['\ud800'], undefined, new Set(), [], [], false),
    detectRichFileKind('\ud800.csv'), detectRichFileKind('a'.repeat(513) + '.csv'), detectRichFileKind('a.csv', 'x'.repeat(257))];
  const before = outside();
  let calls = 0;
  for (const bind of binders) bind(async () => { calls++; return ''; });
  assert.deepEqual(outside(), before);
  assert.equal(calls, 0);
});

function scenarios() {
  const cases = [];
  assert.equal(sidebar.length, 5);
  for (const { input } of sidebar) {
    const { catalog, record } = input;
    cases.push(['navigation', () => arrangeHarmonyNavigationPages(catalog.map(row => row.k), readSidebarPages(record.pages),
      new Set(), record.sidebar_omitted, record.sidebar_enabled)]);
  }
  for (const v2 of [true, false]) for (let mask = 0; mask < 64; mask++) {
    const keys = ['overview', 'settings', 'knowledge', 'schedules', 'token_usage', 'p:health/home'];
    const enabled = keys.filter((_, i) => mask & (1 << i));
    for (const health of [['health'], ['p:health/home'], ['health', 'p:health/home']]) {
      const available = [...spaces, ...health, 'kb', 'devices'];
      cases.push(['navigation', () => arrangeHarmonyNavigationPages(available, pages, new Set(['resources']),
        enabled.slice(0, 1), enabled, v2)]);
    }
  }
  for (const delta of [-1, 0, 1, 29 * 60000, 86400000]) {
    cases.push(['usage_windows', () => selectTightestQuotaSummary(usage, now + delta)]);
  }
  for (const age of [0, 259200000 - 1, 259200000, 259200001]) for (const stale of [true, false]) {
    for (const hideStaleWindows of [true, false]) for (const d of [-1, 0, 1]) for (const reset of [null, now - 1, now, now + 1]) {
      const accounts = [{ ...usage[1], sampledAtMs: now - age, stale, hideStaleWindows, staleAtMs: now + d,
        windows: [{ ...usage[1].windows[0], resetsAtMs: reset }, { ...usage[0].windows[0], usedPercent: 17 }] }, usage[2]];
      cases.push(['usage_windows', () => selectTightestQuotaSummary(accounts, now)]);
    }
  }
  // This sentinel is not an old sample in the original reader, although it is a valid Rust timestamp.
  cases.push(['usage_windows', () => selectTightestQuotaSummary([{ ...usage[0], sampledAtMs: 946684800000 }], now), 'different']);
  cases.push(['navigation', () => arrangeHarmonyNavigationPages(['extension:a/b'], undefined, new Set(), [], [], false), 'different']);
  const names = files.kinds.flatMap(k => k.extensions.flatMap(ext => [`item.${ext}`, `/folder/a.${ext.toUpperCase()}`])).concat(files.other);
  assert.equal(names.length, 426);
  const previewable = new Set(['table', 'notebook', 'audio', 'image', 'html']);
  for (const name of names) for (const isText of [true, false]) {
    const read = () => detectRichFileKind(name, undefined, isText);
    cases.push(['file_kinds', read, previewable.has(read()) ? 'hit' : 'bypass']);
  }
  for (const [name, mime] of [['.png', ''], ['a.png ', ''], ['a.txt', 'text/csv'], ['a.csv', 'application/x-ipynb+json'],
    ['x.rs', 'image/jpeg'], ['a.wav', 'text/html'], ['a.html', 'text/tab-separated-values']]) {
    cases.push(['file_kinds', () => detectRichFileKind(name, mime), 'different']);
  }
  return cases;
}

test('real Rust replay vs unbound readers: catalogs, mask products, deadlines, file fixtures and MIME precedence', async t => {
  reset();
  t.after(reset);
  const cases = scenarios();
  const before = cases.map(([, read]) => read());
  const host = startCore();
  t.after(() => host.kill());
  const stats = { hit: 0, bypass: 0, different: 0 };
  let pending, calls = 0;
  const kinds = ['navigation', 'usage_windows', 'file_kinds'];
  binders.forEach((bind, index) => bind(raw => {
    calls++;
    pending = host.projection(kinds[index], JSON.parse(raw)).then(JSON.stringify);
    return pending;
  }));
  for (const [index, [kind, read, expected = 'hit']] of cases.entries()) {
    clearCoreProjectionCaches();
    calls = 0;
    const cold = measure(read);
    assert.deepEqual(cold.value, before[index]);
    assert.equal(calls, expected === 'bypass' ? 0 : 1);
    await pending;
    const warm = measure(read);
    assert.deepEqual(warm.value, before[index]);
    if (expected === 'hit') {
      assert.equal(calls, 1, `${kind} ${index}`);
      assert.deepEqual(warm.work, [0, 0, 0]);
    } else {
      assert.equal(calls, expected === 'bypass' ? 0 : 2);
      assert.deepEqual(warm.work, cold.work);
      await pending;
    }
    stats[expected]++;
  }
  await host.end();
  assert.deepEqual(stats, { hit: 389 + 197 + 100, bypass: 752, different: 9 });
});
