import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostApprovalPolicy, hostScreenLink, hostScreenVideo } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const { projectApprovalPolicyOrFallback, projectScreenLinkOrFallback, projectScreenVideoOrFallback } =
  await import('../../entry/src/main/ets/core/CoreProjections.ts');
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/approval_screen_manifest.json');

function cases(suite, count) {
  const policy = suite === 'ios_current' || suite === 'unified';
  const file = policy ? `approval/${suite}` : `${suite.replace('_', '-')}/messages`;
  const doc = read(`spec/fixtures/${file}.json`);
  assert.equal(policy ? doc.schema_version : doc.version, 1);
  const names = doc.cases.map(c => c.name);
  assert.equal(new Set(names).size, count);
  assert.equal(names.length, count);
  assert.deepEqual(names, manifest[suite]);
  return doc.cases;
}

const readers = {
  approval_policy: { symbol: 'coreProjectApprovalPolicy', host: hostApprovalPolicy, invoke: projectApprovalPolicyOrFallback,
    rows: [...cases('ios_current', 40), ...cases('unified', 40)] },
  screen_link: { symbol: 'coreProjectScreenLink', host: hostScreenLink, invoke: projectScreenLinkOrFallback,
    rows: cases('screen_link', 17), exactCount: 14 },
  screen_video: { symbol: 'coreProjectScreenVideo', host: hostScreenVideo, invoke: projectScreenVideoOrFallback,
    rows: cases('screen_video', 20), exactCount: 8 },
};

async function replay(kind, project) {
  const { rows, exactCount } = readers[kind];
  if (exactCount) assert.equal(rows.filter(c => c.exact === true).length, exactCount);
  for (const { name, input, expected, exact } of rows) {
    assert.deepEqual(await project(input), expected, name);
    if (!exactCount) continue;
    assert.equal(typeof exact, 'boolean');
    const message = kind === 'screen_link' && expected.type === 'unknown'
      ? { ...expected, body_hex: input.frame_hex.slice(10) } : expected;
    const encoded = await project({ encode: message });
    if (exact) assert.deepEqual(encoded, input, name);
    assert.deepEqual(await project(encoded), expected, name);
  }
}

test('117 independent host requests, including separate encode and decode calls for each frame', async t => {
  const core = startCore();
  t.after(() => core.kill());
  assert.deepEqual(Object.keys(manifest).sort(), ['ios_current', 'screen_link', 'screen_video', 'unified']);
  for (const [kind, { rows }] of Object.entries(readers)) {
    await replay(kind, input => core.projection(kind, input));
    for (const bad of [null, [], {}, rows[0], { ...rows[0].input, expected: {} }, { frame_hex: '00000001' }]) {
      await assert.rejects(core.projection(kind, bad), new RegExp(`${kind}:`));
    }
  }
  await core.end();
});

for (const [kind, { symbol, host, invoke, rows }] of Object.entries(readers)) {
  test(`${kind}: ${rows.length} registered replays, with an explicit single fallback on failure`, async t => {
    function reset() {
      delete native[symbol];
      delete native.coreProjectSort;
      resetNativeCoreProjections();
    }
    t.after(reset);
    const decode = raw => {
      const value = JSON.parse(raw);
      if (kind === 'approval_policy') return Array.isArray(value?.actions) ? value : undefined;
      return typeof value?.type === 'string' || typeof value?.frame_hex === 'string' ? value : undefined;
    };
    const raw = JSON.stringify(rows[0].input);
    function checkFallback() {
      let calls = 0;
      const fromTS = { source: 'pureTS' };
      assert.equal(invoke(raw, decode, () => { calls++; return fromTS; }), fromTS);
      assert.equal(calls, 1);
    }
    checkFallback();
    Object.defineProperty(native, symbol, { configurable: true, get() { throw new Error('not exported'); } });
    native.coreProjectSort = () => '[]';
    assert.deepEqual(registerNativeCoreProjections(), ['coreProjectSort']);
    checkFallback();
    reset();
    native[symbol] = host;
    assert.deepEqual(registerNativeCoreProjections(), [symbol]);
    registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hasCoreProjection(symbol), true);
    await replay(kind, input => invoke(JSON.stringify(input), decode, () => assert.fail('unexpected fallback')));
    for (const bad of ['{', 'null', '[]', '{}']) assert.equal(getCoreProjections()[symbol](bad), '');
    if (kind === 'screen_video') {
      assert.equal(getCoreProjections()[symbol]('{"encode":{"type":"update","pause":true}}'), '');
    } else if (kind === 'screen_link') {
      assert.equal(getCoreProjections()[symbol]('{"encode":{"type":"attach","token":"t","extra":1}}'), '');
    }
    for (const failure of [() => { throw new Error('native'); }, () => '', () => '{', () => '{}', () => 'null']) {
      native[symbol] = failure;
      checkFallback();
    }
    let calls = 0;
    assert.throws(() => invoke(raw, decode, () => { calls++; throw new Error('pureTS'); }), /pureTS/);
    assert.equal(calls, 1);
    reset();
    assert.equal(hasCoreProjection(symbol), false);
    checkFallback();
  });
}

test('a raw host request preserves the full unsigned offset without a Number conversion', () => {
  const input = '{"frame_hex":"0000000906ffffffffffffffff"}';
  const ping = hostScreenLink(input);
  assert.match(ping, /"value":18446744073709551615\b/);
  assert.equal(hostScreenLink(`{"encode":${ping}}`), input);
  assert.throws(() => hostScreenLink('{"encode":{"type":"ping","value":18446744073709551616}}'));
});
