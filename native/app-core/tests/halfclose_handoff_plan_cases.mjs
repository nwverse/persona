// Host adapter only. The native readers receive inputs, never descriptions, manifests or answers.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';

const read = path => JSON.parse(readFileSync(new URL(path, import.meta.url), 'utf8'));
const manifest = read('./halfclose_handoff_plan_manifest.json');
const port = read('../../../spec/fixtures/port-halfclose/control_frames.json');
const handoff = read('../../../spec/fixtures/handoff-todo-sync/cases.json');
const plans = read('../../../spec/fixtures/plan-snapshot/cases.json');
assert.deepEqual(Object.keys(manifest).sort(), ['handoff_todo_sync', 'plan_snapshot', 'port_halfclose']);
assert.deepEqual(Object.keys(manifest.port_halfclose).sort(), ['control', 'sequence']);
assert.equal(port.version, 1);
assert.equal(port.subprotocol, 'persona-port-halfclose.1');
assert.equal(port.max_bytes, 256);
assert.equal(plans.version, 1);

function checked(rows, names, count) {
  assert.equal(rows.length, count);
  assert.equal(new Set(names).size, count);
  assert.deepEqual(rows.map(row => row.name), names);
  return rows;
}

export const halfcloseCases = [
  ...checked(port.control_cases, manifest.port_halfclose.control, 20)
    .map(({ name, input, expected }) => ({ name, input: { operation: 'control', input }, expected })),
  ...checked(port.sequence_cases, manifest.port_halfclose.sequence, 5)
    .map(({ name, frames, expected }) => ({ name, input: { operation: 'sequence', input: frames }, expected })),
];
export const handoffCases = checked(handoff.cases, manifest.handoff_todo_sync, 11);
export const planCases = checked(plans.cases, manifest.plan_snapshot, 7);

// Supplemental cases, separate from the published 43. Keep raw requests as strings until
// each actual reader sees them: object round trips would collapse repeated plan keys.
export const receiptCases = read('./plan_receipts_manifest.json').cases;
assert.equal(receiptCases.length, 9);
assert.equal(new Set(receiptCases.map(row => row.name)).size, 9);

// Resolve just the extensionless import in the real Web reader, without bringing a Web
// toolchain or any application code into the HarmonyOS package.
const source = new URL('../../../web/src/lib/handoff-todo-missing.ts', import.meta.url);
const sync = new URL('handoff-todo-sync.ts', source);
const resolver = registerHooks({
  resolve(spec, context, next) {
    return next(context.parentURL === source.href && spec === './handoff-todo-sync' ? sync.href : spec, context);
  },
});
let missingTodoState;
try {
  ({ missingTodoState } = await import(source));
  assert.equal((await import(sync)).HANDOFF_TODO_LEGACY_GRACE_MS, handoff.grace_ms);
} finally {
  resolver.deregister();
}

export function webHandoff(input) {
  const state = missingTodoState({
    todoId: input.todo_id, placementWait: input.placement_wait, entryWriteSeq: input.entry_write_seq,
    sync: { loaded: input.loaded, syncedWriteSeq: input.synced_write_seq, refreshPending: input.refresh_pending,
      legacyRefetchDone: input.legacy_refetch_done, legacyElapsedMs: input.legacy_elapsed_ms },
  });
  return { state: state === 'placementWait' ? 'placement_wait' : state, gone: state === 'gone' };
}
