// Host-only adapters. Keep compact repeat counts, case labels and expected results outside the core.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const read = file => JSON.parse(readFileSync(new URL(file, import.meta.url), 'utf8'));
const manifest = read('./lookup_background_presets_manifest.json');
const lookup = read('../../../spec/fixtures/people-lookup-bounds/cases.json');
const background = read('../../../spec/fixtures/main-chat-background/cases.json');
const presets = read('../../../spec/fixtures/onboard-presets/cases.json');
assert.deepEqual(Object.keys(manifest).sort(), ['main_chat_background', 'onboard_presets', 'people_lookup_bounds']);
assert.deepEqual(Object.keys(manifest.people_lookup_bounds).sort(), ['client_wire', 'parse_href', 'provider_wire']);
assert.equal(lookup.version, 1);
assert.equal(presets.version, 1);

function checked(rows, names, count) {
  assert.equal(rows.length, count);
  assert.deepEqual(rows.map(row => row.name), names);
  assert.equal(new Set(names).size, count);
  return rows;
}

function expand(value) {
  if (Array.isArray(value)) return value.map(expand);
  if (value === null || typeof value !== 'object') return value;
  if ('repeat' in value) return value.prefix + value.repeat.repeat(value.count);
  return Object.fromEntries(Object.entries(value).map(([key, v]) => [key, expand(v)]));
}

function queries(operation, count) {
  return checked(lookup[`${operation}_cases`], manifest.people_lookup_bounds[operation], count)
    .map(({ name, input, expected }) => ({ name, input: { operation, input: expand(input) }, expected: expand(expected) }));
}

export const lookupCases = [...queries('parse_href', 17), ...queries('client_wire', 6), ...queries('provider_wire', 7)];
export const backgroundCases = checked(background.cases, manifest.main_chat_background, 46)
  .map(({ name, evidence, expect }) => ({ name, input: evidence, expected: expect }));
export const presetCases = checked(presets.cases, manifest.onboard_presets, 7)
  .map(({ name, preset, enabled, before, request_changes, expected, expected_error }) => ({
    name, input: { preset, enabled, before, request_changes },
    expected: expected_error ? { error: expected_error } : { changes: expected },
  }));
