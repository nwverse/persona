// Test-only adapter for the original, one-file-per-scenario contract. Never pass answers to a reader.
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';

const read = url => JSON.parse(readFileSync(url, 'utf8'));
const manifest = read(new URL('./screen_tiers_manifest.json', import.meta.url));
assert.deepEqual(Object.keys(manifest).sort(), ['ladder', 'policy', 'signals']);

export function tierCases(kind, count) {
  const root = new URL(`../../../spec/fixtures/screen-tiers/${kind}/`, import.meta.url);
  const names = readdirSync(root).filter(x => x.endsWith('.json')).sort().map(x => x.slice(0, -5));
  assert.equal(names.length, count);
  assert.deepEqual(names, manifest[kind]);
  return names.map(name => {
    const row = read(new URL(`${name}.json`, root));
    assert.equal(row.name, name);
    if (kind === 'ladder') return { name, input: row.input, expected: row.expected };
    const answers = [];
    const steps = row.steps.map(({ expected, ...step }) => {
      assert.equal(Object.keys(step).length, 1, name);
      const responds = kind === 'policy' ? !('helper' in step) : 'take' in step;
      assert.equal(expected !== undefined, responds, name);
      if (responds) answers.push(expected);
      return step;
    });
    if (kind === 'policy') return { name, input: { init: row.init, steps }, expected: { start: row.start, changes: answers } };
    assert.ok(answers.length, name);
    return { name, input: { steps }, expected: answers };
  });
}

export function assertTierResult(got, want, path) {
  if (typeof want === 'number') {
    assert.equal(typeof got, 'number', path);
    assert.ok(Math.abs(got - want) <= 1e-6, `${path}: ${got} vs ${want}`);
  } else if (Array.isArray(want)) {
    assert.ok(Array.isArray(got), path);
    assert.equal(got.length, want.length, path);
    want.forEach((item, i) => assertTierResult(got[i], item, `${path}[${i}]`));
  } else if (want !== null && typeof want === 'object') {
    assert.ok(got !== null && typeof got === 'object' && !Array.isArray(got), path);
    assert.deepEqual(Object.keys(got).sort(), Object.keys(want).sort(), path);
    for (const key of Object.keys(want)) assertTierResult(got[key], want[key], `${path}.${key}`);
  } else {
    assert.equal(got, want, path);
  }
}
