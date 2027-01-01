import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostAgentNames, hostNavigation, hostUsageWindows } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const hooks = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { arrangeSidebarCatalog, readSidebarPages, serializeSidebarPagesForWire, canonicalSidebarPageKey } =
  await import('../../entry/src/main/ets/core/SidebarNavigation.ts');
const { parseResourcesQuotaAccounts, selectTightestQuotaSummary } = await import('../../entry/src/main/ets/core/ResourcesCore.ts');
const { formatAgentDisplayName } = await import('../../entry/src/main/ets/core/TokenUsage.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/sidebar_usage_manifest.json');
const sidebar = read('spec/fixtures/navigation/sidebar-default-hidden.json');
const aliases = read('spec/fixtures/navigation/sidebar-page-aliases.json');
const usage = read('spec/fixtures/usage-windows/visibility.json');
const agents = read('spec/fixtures/agent-names/names.json');

async function replayNavigation(project) {
  assert.equal(sidebar.version, 1);
  assert.equal(sidebar.capability, 'navigation_sidebar_visibility_v2');
  assert.equal(sidebar.cases.length, 5);
  assert.equal(new Set(manifest.navigation).size, 5);
  assert.deepEqual(sidebar.cases.map(c => c.name), manifest.navigation);
  assert.equal(manifest.sections.length, 5);
  for (const [i, { name, input, expected }] of sidebar.cases.entries()) {
    const actual = await project(input);
    assert.deepEqual(actual, { ...expected, sections: manifest.sections[i] }, name);
    assert.deepEqual(arrangeSidebarCatalog(input.catalog, input.record),
      { shown: actual.shown, more: actual.more, visibleKeys: actual.visible_keys }, name);
  }
  assert.deepEqual(Object.keys(aliases), manifest.aliases);
  const web = aliases.web;
  const mixed = { ...web, order: [...web.order, 'knowledge', 'schedules'], assign: { ...web.assign, knowledge: '' } };
  for (const pages of [web, { ...web, ...aliases.harmonyAliases }, mixed]) {
    const actual = await project({ pages });
    assert.deepEqual(actual, web);
    assert.deepEqual(actual, serializeSidebarPagesForWire(readSidebarPages(pages)));
  }
  for (const pages of [
    { order: null, shown: null, hidden: null, assign: null, removed: null, groups: null },
    { groups: [{ id: 'notes', title: '', appearance: { accent: 'blue' } }], more: false }
  ]) {
    assert.deepEqual(await project({ pages }), serializeSidebarPagesForWire(readSidebarPages(pages)));
  }
  const order = ['schedules', 'knowledge', 'devices', 'resources', 'token_usage', 'todo', 'overview', 'review_center', 'future', 'p:Team/Board'];
  assert.deepEqual((await project({ pages: { order } })).order, [...new Set(order.map(canonicalSidebarPageKey))]);
}

async function replayUsage(project) {
  const { now, accounts, visible } = usage;
  assert.equal(accounts.length, 4);
  assert.deepEqual(manifest.usage_windows.map(row => row.id), accounts.map(a => a.id));
  const result = await project({ now, accounts });
  assert.deepEqual(result, { visible, rows: manifest.usage_windows });
  assert.deepEqual(result.rows.flatMap((row, i) => row.windows.map(j => accounts[i].windows[j].used_percent)), [100, 0]);
  for (const [i, account] of accounts.entries()) {
    assert.equal(await project({ now, account }), manifest.usage_windows[i].stale);
  }
  const parsed = parseResourcesQuotaAccounts(usage);
  for (const delta of [-1, 0, 29 * 60000, 86400000]) {
    const time = Date.parse(now) + delta;
    const live = await project({ now: new Date(time).toISOString(), accounts });
    assert.deepEqual(live.visible, parsed.filter(a => selectTightestQuotaSummary([a], time)).map(a => a.id));
  }
  const legacy = { ...accounts[1], hide_stale_windows: undefined };
  assert.deepEqual((await project({ now, accounts: [legacy] })).visible, [legacy.id]);
}

async function replayAgents(project) {
  assert.equal(agents.version, 1);
  const kinds = Object.keys(agents.names);
  assert.equal(kinds.length, 10);
  assert.deepEqual(kinds, manifest.agent_names);
  for (const reader of ['session', 'apple_usage', 'android_usage']) {
    assert.deepEqual(await project({ reader, kinds }), Object.values(agents.names));
    for (const kind of kinds) assert.equal(await project({ reader, kind }), agents.names[kind]);
  }
  assert.deepEqual(await project({ kinds: [' CodEX ', 'TRAE CLI', ' X ', 'X', '', 'PI'] }),
    ['Codex', 'TRAE CLI', 'X', 'X', 'Claude Code', 'pi']);
  assert.equal(await project({ kind: ' Unlisted ', label: ' Runtime ' }), 'Runtime');
  assert.equal(await project({ reader: 'apple_usage', kind: '' }), null);
  assert.deepEqual(await project({ kinds: [] }), []);
}

const readers = [
  { domain: 'navigation', key: 'coreProjectNavigation', binding: hostNavigation, replay: replayNavigation,
    project: hooks.projectNavigationOrFallback, probe: { pages: { order: ['knowledge'] } },
    pure: () => serializeSidebarPagesForWire(readSidebarPages({ order: ['knowledge'] })),
    bad: [{ pages: [] }, { catalog: [], record: {}, expected: {} }], duplicate: '{"pages":{},"pages":{}}' },
  { domain: 'usage_windows', key: 'coreProjectUsageWindows', binding: hostUsageWindows, replay: replayUsage,
    project: hooks.projectUsageWindowsOrFallback, probe: { now: usage.now, accounts: usage.accounts },
    pure: () => parseResourcesQuotaAccounts(usage).filter(a => selectTightestQuotaSummary([a], Date.parse(usage.now))).map(a => a.id),
    bad: [{ accounts: [] }, { now: 'invalid', account: {} }, usage], duplicate: `{"now":"${usage.now}","account":{},"account":{}}` },
  { domain: 'agent_names', key: 'coreProjectAgentNames', binding: hostAgentNames, replay: replayAgents,
    project: hooks.projectAgentNamesOrFallback, probe: { kind: ' Codex ' }, pure: () => formatAgentDisplayName(' Codex ', 'Unknown'),
    bad: [{ kinds: [false] }, { kind: 'x', kinds: [] }, { kind: 'x', reader: 'next' }], duplicate: '{"kind":"pi","kind":"codex"}' },
];

for (const { domain, key, binding, replay, project, probe, pure, bad, duplicate } of readers) {
  test(`ArkTS host and optional registered hook: ${domain}`, async t => {
    const host = startCore();
    t.after(() => { host.kill(); delete native[key]; resetNativeCoreProjections(); });
    await replay(input => host.projection(domain, input));
    const raw = JSON.stringify(probe);
    let fallbacks = 0;
    const fallback = () => { fallbacks++; return pure(); };
    const expectFallback = (decode = JSON.parse) => {
      const before = fallbacks;
      assert.deepEqual(project(raw, decode, fallback), pure());
      assert.equal(fallbacks, before + 1);
    };
    assert.ok(!registerNativeCoreProjections().includes(key));
    expectFallback();
    native[key] = binding;
    assert.ok(registerNativeCoreProjections().includes(key));
    registerCoreProjections({ coreProjectSort: () => '' });
    assert.equal(hasCoreProjection(key), true);
    await replay(input => project(JSON.stringify(input), JSON.parse, fallback));
    assert.equal(fallbacks, 1, 'valid false, null or empty results must not fall back');
    const hook = getCoreProjections()[key];
    for (const input of [null, [], {}, ...bad]) {
      await assert.rejects(host.projection(domain, input), new RegExp(`${domain}:`));
      assert.equal(hook(JSON.stringify(input)), '');
    }
    await assert.rejects(host.projectionJSON(`{"kind":"${domain}","input":${duplicate}}`), new RegExp(`${domain}:`));
    assert.equal(hook(duplicate), '');
    if (domain === 'navigation') {
      for (const raw of ['{"pages":{"assign":{"kb":"a","kb":"b"}}}', '{"pages":{"future":1,"future":2}}']) {
        assert.equal(hook(raw), '');
        await assert.rejects(host.projectionJSON(`{"kind":"navigation","input":${raw}}`), /navigation:/);
      }
    }
    assert.equal(hook('not JSON'), '');
    native[key] = () => { throw new Error('not available'); };
    expectFallback();
    native[key] = () => 'broken';
    expectFallback();
    native[key] = () => '{}';
    expectFallback(() => undefined);
    resetNativeCoreProjections();
    assert.equal(hasCoreProjection(key), false);
    expectFallback();
    await host.end();
  });
}

test('one unavailable native export does not suppress its siblings', t => {
  t.after(() => { for (const { key } of readers) delete native[key]; resetNativeCoreProjections(); });
  for (const { key, binding } of readers) native[key] = binding;
  Object.defineProperty(native, readers[0].key, { configurable: true, get() { throw new Error('older core'); } });
  const registered = registerNativeCoreProjections();
  assert.ok(!registered.includes(readers[0].key));
  for (const { key } of readers.slice(1)) assert.ok(registered.includes(key));
});
