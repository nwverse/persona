import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { hostMeetingEcho, hostMeetingTranscriptionProblems, hostCapabilityMatrix } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import * as hooks from '../../entry/src/main/ets/core/CoreProjections.ts';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/meeting_capabilities_manifest.json');
const suites = [
  { kind: 'meeting_echo', count: 25, symbol: 'coreProjectMeetingEcho', host: hostMeetingEcho,
    project: hooks.projectMeetingEchoOrFallback },
  { kind: 'meeting_transcription_problems', count: 9, symbol: 'coreProjectMeetingTranscriptionProblems',
    host: hostMeetingTranscriptionProblems, project: hooks.projectMeetingTranscriptionProblemsOrFallback },
  { kind: 'capability_matrix', count: 6, symbol: 'coreProjectCapabilityMatrix', host: hostCapabilityMatrix,
    project: hooks.projectCapabilityMatrixOrFallback },
];
assert.deepEqual(Object.keys(manifest).sort(), suites.map(s => s.kind).sort());

function request(kind, row) {
  if (kind !== 'meeting_transcription_problems') return row;
  const { name, extension_code, problem, kind: display } = row;
  const input = Object.hasOwn(row, 'extension_code') ? { extension_code } : { problem };
  return { name, input, expected: { problem, kind: display } };
}

for (const { kind, count, symbol, host, project } of suites) {
  const doc = read(`spec/fixtures/${kind.replaceAll('_', '-')}/cases.json`);
  const rows = doc.cases.map(row => request(kind, row));
  const names = rows.map(row => row.name);
  assert.equal(doc.version, 1);
  assert.equal(rows.length, count);
  assert.equal(new Set(names).size, count);
  assert.deepEqual(names, manifest[kind]);

  test(`${kind}: ${count} complete host results and optional ArkTS hooks`, async t => {
    const core = startCore();
    t.after(() => core.kill());
    t.after(hooks.resetCoreProjections);
    hooks.registerCoreProjections({ [symbol]: host });
    hooks.registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hooks.hasCoreProjection(symbol), true);
    for (const { name, input, expected } of rows) {
      assert.deepEqual(await core.projection(kind, input), expected, name);
      assert.deepEqual(project(JSON.stringify(input), JSON.parse, () => assert.fail(name)), expected, name);
    }
    const raw = JSON.stringify(rows[0].input);
    for (const bad of [null, [], {}, doc.cases[0], { ...rows[0].input, expected: {} }]) {
      await assert.rejects(core.projection(kind, bad), new RegExp(`${kind}:`));
    }
    for (const bad of ['{', raw + '{}', raw.replace('{', '{' + ' '.repeat(512 * 1024))]) {
      assert.equal(project(bad, JSON.parse, () => 'local'), 'local');
    }
    await core.end();
  });

  test(`${kind}: isolate failures, keep siblings and reset to pure TS`, t => {
    t.after(hooks.resetCoreProjections);
    const raw = JSON.stringify(rows[0].input);
    function fallback() {
      let calls = 0;
      const out = project(raw, text => {
        const decoded = JSON.parse(text);
        return decoded?.supported ? decoded : undefined;
      }, () => { calls++; return JSON.parse(raw); });
      assert.deepEqual(out, rows[0].input);
      assert.equal(calls, 1);
    }
    fallback();
    const sibling = suites.find(s => s.kind !== kind);
    const partial = { [sibling.symbol]: () => 'false' };
    Object.defineProperty(partial, symbol, { get() { throw new Error('missing export'); } });
    hooks.registerCoreProjections(partial);
    assert.equal(hooks.hasCoreProjection(symbol), false);
    assert.equal(hooks.hasCoreProjection(sibling.symbol), true);
    fallback();
    for (const failed of [() => { throw new Error('unavailable'); }, () => '', () => '{', () => '{}']) {
      hooks.registerCoreProjections({ [symbol]: failed });
      fallback();
      assert.equal(sibling.project('{}', JSON.parse, () => assert.fail('lost sibling')), false);
    }
    let calls = 0;
    assert.throws(() => project(raw, () => undefined, () => { calls++; throw new Error('local error'); }), /local error/);
    assert.equal(calls, 1);
    hooks.registerCoreProjections({ [symbol]: () => 'null' });
    assert.equal(project(raw, JSON.parse, () => assert.fail('null is valid')), null);
    hooks.resetCoreProjections();
    assert.equal(hooks.hasCoreProjection(symbol), false);
    assert.equal(hooks.hasCoreProjection(sibling.symbol), false);
    fallback();
  });
}
