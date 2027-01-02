import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { test } from 'node:test';
import { hostTaskRepositories, hostQuestionReview, hostRuntimePolicyRotation } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import * as hooks from '../../entry/src/main/ets/core/CoreProjections.ts';

const addon = process.env.PERSONA_SNAPSHOT_NAPI ? createRequire(import.meta.url)(process.env.PERSONA_SNAPSHOT_NAPI) : null;
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/task_review_manifest.json');
const links = read('spec/fixtures/task-repositories/link-validation.json');
const contract = read('spec/fixtures/task-repositories/contract.json');
const questions = read('spec/fixtures/question-review/review.json');
const policies = read('spec/fixtures/runtime-policy-rotation/cases.json');

function repositoryCases() {
  const cases = [];
  for (const { provider, repository_url, links: edits, valid, expected, error } of links) {
    for (const operation of ['links', 'draft']) {
      cases.push([{ operation, input: { provider, repository_url, links: edits } }, valid ? { valid, links: expected } : { valid, error }]);
    }
  }
  const { aliases, refs, catalog, input, selected, snapshot_revision, snapshot_digest, canonical_snapshot_payload } = contract;
  assert.equal(contract.schema_version, 1);
  assert.deepEqual([aliases.valid.length, aliases.invalid.length, refs.length], [4, 9, 5]);
  for (const group of ['valid', 'invalid']) {
    for (const alias of aliases[group]) cases.push([{ operation: 'alias', input: { alias } }, group === 'valid']);
  }
  for (const ref of refs) cases.push([{ operation: 'ref', input: ref }, ref]);
  for (const [layout, alias, count, path] of [['root', '', 1, '.'], ['root', '', 2, null], ['container', 'web', 1, 'web'], ['container', '', 1, null]]) {
    cases.push([{ operation: 'layout', input: { layout, alias, count } }, path]);
  }
  assert.equal(catalog.repositories.length, 2);
  for (const { provider, instance_url, path, canonical_url } of catalog.repositories) {
    for (const operation of ['identity', 'draft_identity']) {
      cases.push([{ operation, input: { provider, repository_url: canonical_url } }, { provider, instance_url, path, canonical_url }]);
    }
  }
  for (const operation of ['layout', 'draft_layout']) {
    cases.push([{ operation, input: { layout: 'container', alias: 'web', count: 0 } }, operation === 'layout' ? null : 'web']);
  }
  cases.push([{ operation: 'snapshot', input: { manager: 'assistant', todo_id: 'todo_example', catalog, input, selected, snapshot_revision } },
    { snapshot_revision, canonical_snapshot_payload, snapshot_digest }]);
  return cases;
}

const suites = [
  { kind: 'task_repositories', rows: links, count: 15, symbol: 'coreProjectTaskRepositories', host: hostTaskRepositories,
    project: hooks.projectTaskRepositoriesOrFallback, cases: repositoryCases() },
  { kind: 'question_review', rows: questions.cases, count: 8, symbol: 'coreProjectQuestionReview', host: hostQuestionReview,
    project: hooks.projectQuestionReviewOrFallback, cases: questions.cases.map(row => [row.input, row.expected]) },
  { kind: 'runtime_policy_rotation', rows: policies.cases, count: 9, symbol: 'coreProjectRuntimePolicyRotation', host: hostRuntimePolicyRotation,
    project: hooks.projectRuntimePolicyRotationOrFallback, cases: policies.cases.map(({ running, sending, running_text, sending_text, rotates }) => [
      { running, sending, caps: { supervision_policy_rotates: true }, assistant: true, carries_policy: true },
      { running_text, sending_text, rotates },
    ]) },
];
assert.deepEqual(Object.keys(manifest).sort(), suites.map(s => s.kind).sort());
assert.equal(questions.schema_version, 1);

for (const { kind, count, rows, symbol, host, project, cases } of suites) {
  const raw = JSON.stringify(cases[0][0]);
  test(`${kind}: ${count} fixtures through the host and ${addon ? 'Node-API' : 'helper'} hook`, async t => {
    const names = rows.map(r => r.name);
    assert.equal(names.length, count);
    assert.equal(new Set(names).size, count);
    assert.deepEqual(names, manifest[kind]);
    const core = startCore();
    t.after(() => core.kill());
    t.after(hooks.resetCoreProjections);
    const call = addon ? addon[symbol] : host;
    assert.equal(typeof call, 'function');
    hooks.registerCoreProjections({ [symbol]: call });
    hooks.registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hooks.getCoreProjections()[symbol], call);
    for (const [input, expected] of cases) {
      assert.deepEqual(await core.projection(kind, input), expected);
      assert.deepEqual(project(JSON.stringify(input), JSON.parse, () => assert.fail('unexpected fallback')), expected);
    }
    for (const bad of [null, [], {}, rows[0], { ...cases[0][0], expected: true }]) {
      await assert.rejects(core.projection(kind, bad), new RegExp(`${kind}:`));
    }
    const padded = raw.replace('{', '{' + ' '.repeat(512 * 1024 - Buffer.byteLength(raw)));
    for (const bad of ['{', '[]', '{}', 'null', raw + '{}', padded.replace('{', '{ ')]) {
      assert.throws(() => call(bad));
      assert.equal(project(bad, JSON.parse, () => 'local'), 'local');
    }
    assert.deepEqual(JSON.parse(call(padded)), cases[0][1]);
    await core.end();
  });

  test(`${kind}: isolate getter, callback and decoder failures; clear optional hooks`, t => {
    t.after(hooks.resetCoreProjections);
    function fallback() {
      let calls = 0;
      assert.equal(project(raw, text => JSON.parse(text)?.decision, () => { ++calls; return 'local'; }), 'local');
      assert.equal(calls, 1);
    }
    fallback();
    const sibling = suites.find(s => s.kind !== kind);
    const partial = { [sibling.symbol]: () => 'false' };
    Object.defineProperty(partial, symbol, { get() { throw new Error('unavailable'); } });
    hooks.registerCoreProjections(partial);
    assert.equal(hooks.hasCoreProjection(symbol), false);
    fallback();
    for (const failure of [() => { throw new Error('refused'); }, () => '', () => '{', () => '{}']) {
      hooks.registerCoreProjections({ [symbol]: failure });
      fallback();
      assert.equal(sibling.project('{}', JSON.parse, () => assert.fail('lost sibling')), false);
    }
    hooks.resetCoreProjections();
    assert.equal(hooks.hasCoreProjection(symbol), false);
    assert.equal(hooks.hasCoreProjection(sibling.symbol), false);
    fallback();
  });
}
