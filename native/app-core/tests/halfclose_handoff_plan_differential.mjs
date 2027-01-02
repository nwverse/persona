// Local differential; all inputs are synthetic. Compare complete results, not just counts.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';
import { halfcloseCases, handoffCases, planCases, receiptCases, webHandoff } from './halfclose_handoff_plan_cases.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const eof = '{"t":"eof"}';
const padded = (frame, bytes) => frame.padEnd(frame.length + bytes - Buffer.byteLength(frame));
let seed = 53398;
function pick(values) {
  seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
  return values[Math.floor(seed / 2 ** 32 * values.length)];
}

function reference(dir, batch) {
  const overlay = join(dir, 'overlay.json');
  writeFileSync(join(dir, 'requests.json'), JSON.stringify(batch), { mode: 0o600 });
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/hub/native_halfclose_plan_test.go')]: join(root, 'native/app-core/tests/halfclose_plan_go_test.go'),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', `-overlay=${overlay}`, '-run', '^TestNativeHalfclosePlan$', './internal/hub'], {
    cwd: root, stdio: 'inherit', env: { ...process.env, PERSONA_REPLAY_DIR: dir },
  });
  return JSON.parse(readFileSync(join(dir, 'results.json'), 'utf8'));
}

const frames = operation => halfcloseCases.filter(c => c.input.operation === operation).map(c => c.input.input);
function* controls() {
  yield* frames('control');
  const space = ['', ' ', '\r', '\n', '\t', '\v', '\f', '\0', '\u00a0', '\ufeff', '\u2003', '\u2028'];
  for (const k of ['"t"', '"\\u0074"', '"T"', '"t "', '"💡"', 't', '"\\u+074"']) {
    for (const v of ['"eof"', '"\\u0065o\\u0066"', '"e\\u006Ff"', '"Eof"', '"e of"', '"\\ud800"', 'true', 'null', '0', '{}', '[]']) {
      for (const w of space) for (const extra of ['', ',', ',"t":"eof"', ',"\\u0074":"eof"', ',"other":1']) {
        const frame = `${w}{${w}${k}${w}:${w}${v}${extra}${w}}${w}`;
        yield frame;
        for (const bytes of [255, 256, 257]) yield padded(frame, bytes);
      }
    }
  }
  for (const raw of [eof, ' {"\\u0074" : "e\\u006ff"}\r\n', '["eof"]', '{"t":"bad","t":"eof"}']) {
    for (let i = 0; i <= raw.length; ++i) {
      yield raw.slice(0, i);
      for (const token of [...space, ...'{}:0123456789,[]"\\', 'null', 'true', '💡', 'é', '{}', '\\u0000']) {
        yield raw.slice(0, i) + token + raw.slice(i);
        yield raw.slice(0, i) + token + raw.slice(i + 1);
      }
    }
  }
  for (let i = 0; i < 12000; i++) {
    const parts = ['{', '"t"', ':', '"eof"', '}'];
    yield parts.map(p => pick(space.slice(0, 5)).repeat(pick([0, 2, 8, 63, 120, 245, 246])) + p).join('');
  }
  yield eof + ' '.repeat(128 * 1024);
}

function* sequences() {
  yield* frames('sequence');
  const text = payload => ({ kind: 'text', payload });
  const binary = payload => ({ kind: 'binary', payload });
  for (const n of [0, 1, 2, 3, 5, 13]) for (const chunk of ['', 'x', 'é', '\0💡', eof, 'y'.repeat(4097)]) {
    const prefix = Array.from({ length: n }, (_, i) => binary(chunk + i));
    for (const good of [eof, padded(eof, 256), '{"\\u0074":"\\u0065of"}']) {
      yield [...prefix, text(good)];
      for (const late of [text(good), text('invalid'), binary(''), binary('late')]) yield [...prefix, text(good), late];
    }
    for (const bad of ['not JSON', '{}', padded(eof, 257), '{"t":"eof","t":"eof"}']) yield [...prefix, text(bad)];
  }
}

function* evidence() {
  yield* handoffCases.map(c => c.input);
  const marks = [undefined, null, 0, 1, 2, 3, 10, 11, 2 ** 32, Number.MAX_SAFE_INTEGER];
  for (const entry_write_seq of marks) for (const synced_write_seq of marks) {
    for (const legacy_elapsed_ms of [-10, 0, 1999, 2000, 2001, 5000]) for (let bits = 0; bits < 8; ++bits) {
      for (const placement_wait of [undefined, '', ' \t\r\n', '\ufeff', '\u0085', ' waiting ']) {
        for (const todo_id of [undefined, '', 'row']) {
          yield { todo_id, entry_write_seq, synced_write_seq, placement_wait, legacy_elapsed_ms,
            loaded: !!(bits & 1), refresh_pending: !!(bits & 2), legacy_refetch_done: !!(bits & 4) };
        }
      }
    }
  }
}

const call = (tool, input, result, is_error = false) => ({ tool, input, result, is_error });
const numbered = calls => calls.map((row, i) => ({ tool_use_id: `use${i}`, ...row }));
const subject = () => pick(['read', ' check ', 'one\r\ntwo', '💡', 'é', '', '  ', true, 123, null, undefined]);
const status = () => pick(['pending', 'completed', 'in_progress', 'deleted', 'blocked', 'done', null, undefined]);
const timestamp = 'Created At: 2026-01-01T00:00:00Z\r\nCompleted At: 2026-01-01T00:01:00.50+00:00\r\nOutput:\r\n';
function taskCall() {
  const id = pick(['1', '2', '3', '4', 'x-y_Z', 1]);
  const args = { subject: subject(), activeForm: subject(), status: status() };
  const item = () => ({ id: pick([id, '1', '2']), subject: subject(), status: status() });
  const error = pick([false, false, false, false, true]);
  const failed = pick([null, '{"success":false}', '{"error":false}', '{"error":"failed"}', timestamp + '{"success":false}']);
  switch (pick(['create', 'update', 'update', 'list', 'todos', 'list', 'other'])) {
    case 'create': return call('TaskCreate', args, pick([`Task #${id} created successfully: test`,
      JSON.stringify({ task: item() }), JSON.stringify(item()), `prefix Task #${id} created successfully`, failed]), error);
    case 'update': return call('TaskUpdate', { taskId: id, ...args }, pick([`Updated task #${id} status`,
      `Task #${id} not found`, 'ok', JSON.stringify({ taskId: id, status: status() }),
      JSON.stringify({ task: item() }), '{"error":null}', failed]), error);
    case 'list': {
      const tasks = Array.from({ length: pick([0, 1, 3, 5]) }, item);
      return call('TaskList', {}, pick(['No tasks found', 'No tasks found.', '#1 [in_progress] Run (owner)\n#2 [completed] Done',
        JSON.stringify({ tasks }), JSON.stringify(tasks), timestamp + JSON.stringify(tasks),
        `#${id} [${status()}] text`, '#1 [pending] Keep\n#2 broken', failed]), error);
    }
    case 'todos': {
      const todos = Array.from({ length: pick([0, 1, 2, 4]) }, () => ({ content: subject(), activeForm: subject(), status: status() }));
      return call('TodoWrite', { todos }, pick(['ok', 'done', '{"todos":null}', '{"todos":[]}', JSON.stringify({ todos }), failed]), error);
    }
    default: return call('Read', args, 'ok');
  }
}

function* plans() {
  yield* planCases.map(c => c.input.calls);
  for (const n of [0, 1, 99, 100, 101, 170, 1000]) {
    const todos = Array.from({ length: n }, (_, i) => ({ content: `step ${i}`, status: i === n - 1 ? 'in_progress' : 'completed' }));
    yield numbered([call('TodoWrite', { todos }, 'ok')]);
    yield numbered([call('TaskList', {}, JSON.stringify(todos.map(({ content, status }, id) => ({ id, subject: content, status }))))]);
  }
  for (const size of [119, 120, 121, 399, 400, 401]) for (const unit of ['a', 'é', '💡', 'e\u0301']) {
    yield numbered([call('TaskCreate', { subject: unit.repeat(size), activeForm: unit.repeat(size) + '\nnext', status: 'in_progress' },
      'Task #step created successfully')]);
  }
  for (const raw of ['{"id":1.2300,"subject":9223372036854775807}', '{"id":true,"status":"completed","status":null}',
    '{"id":"id","subject":"\\ud800"}', '{"success":true,"success":false,"id":"7"}',
    '{"id":{"$serde_json::private::RawValue":"1"}}', '{"task":{"taskId":"1","subject":"a"}} trailing']) {
    yield numbered([call('TaskCreate', { subject: 'before' }, raw), call('TaskList', {}, '[]')]);
  }
  const create = call('TaskCreate', { subject: 'test' }, 'Task #a created successfully');
  const update = call('TaskUpdate', { taskId: 'a', status: 'completed' }, '{"success":false,"\\ud800":null}');
  yield numbered([create, update, call('TaskList', {}, '#a [pending] test')]);
  const rollout = call('update_plan', { plan: [{ step: 'first', status: 'pending' }], Plan: [{ status: 'completed' }] }, 'Plan updated');
  yield numbered([rollout, create]);
  yield numbered([create, rollout, update, call('TodoWrite', { todos: [] }, 'ok')]);
  yield numbered([call('update_plan', { plan: [{ step: 'bad', status: 'other' }], PLAN: [{ step: 'new', status: 'completed' }] }, 'Plan updated')]);
  for (const result of ['Plan updated', { content: 'Plan updated', success: true }]) {
    const initial = call('update_plan', { plan: [{ step: 'Keep', status: 'in_progress' }] }, 'Plan updated');
    // A paired failure overrides even an apparent success. Repeating the original revision
    // must still be a duplicate, and a later genuine clear must still be accepted.
    yield numbered([initial, call('functions.update_plan', { plan: [] }, result, true), initial,
      call('update_plan', { plan: [] }, 'Plan updated')]);
  }
  for (const list of ['[null]', '{"tasks":[{"id":1,"subject":"new"},null]}', '{"tasks":null}']) {
    yield numbered([create, call('TaskList', {}, list), call('TaskUpdate', { taskId: 'a', status: 'in_progress' }, 'ok')]);
  }
  for (let i = 0; i < 5000; ++i) {
    yield numbered([call('TaskCreate', { subject: 'first', activeForm: 'working' }, 'Task #1 created successfully'),
      ...Array.from({ length: 9 }, taskCall), call('TaskUpdate', { taskId: '1', status: 'in_progress' }, 'ok')]);
  }
  for (let i = 0; i < 3000; ++i) {
    const checklist = () => Array.from({ length: pick([0, 1, 2, 4]) }, () => ({
      step: pick(['Read', 'check\nagain', ' ', '💡', 'finish']), status: pick(['completed', 'pending', 'inProgress', 'in_progress', 'bad']),
    }));
    const plan = checklist();
    yield numbered(Array.from({ length: 8 }, () => call(pick(['functions.update_plan', 'update_plan']),
      { plan: pick([plan, plan, [], checklist(), null]) }, pick(['Plan updated', ' Plan updated\n', null, 'Invalid request',
        { success: false, content: 'Plan updated' }, { success: true, content: 'Plan updated' }, { Content: 'Plan updated' }]),
      pick([false, false, false, true]))));
  }
}

test('offline projections match Go WebSocket reads, transcript.ParseLine and Web missingTodoState', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'native-halfclose-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const batch = { Controls: [...controls()], Sequences: [...sequences()], Plans: [...plans()],
    RawPlans: receiptCases.map(c => c.raw) };
  const results = reference(dir, batch);
  const core = startCore();
  t.after(() => core.kill());
  for (const key of Object.keys(batch)) assert.equal(results[key].length, batch[key].length);
  for (const key of ['Controls', 'Sequences']) {
    const operation = key === 'Controls' ? 'control' : 'sequence';
    const official = halfcloseCases.filter(c => c.input.operation === operation);
    for (const [i, input] of batch[key].entries()) {
      const want = operation === 'control' ? { valid: results[key][i] } : results[key][i];
      if (i < official.length) assert.deepEqual(want, official[i].expected, official[i].name);
      assert.deepEqual(await core.projection('port_halfclose', { operation, input }), want, `${key} ${i}: ${JSON.stringify(input).slice(0, 500)}`);
    }
    console.log(`Go ${operation}: ${batch[key].length} matched`);
  }
  let callsChecked = 0;
  for (const [i, calls] of batch.Plans.entries()) {
    const want = { plan_snapshots: results.Plans[i] };
    assert.equal(want.plan_snapshots.length, calls.length);
    if (i < planCases.length) assert.deepEqual(want, planCases[i].expected, planCases[i].name);
    assert.deepEqual(await core.projection('plan_snapshot', { calls }), want, `plan ${i}: ${JSON.stringify(calls).slice(0, 2400)}`);
    callsChecked += calls.length;
  }
  for (const [i, { name, raw, expected }] of receiptCases.entries()) {
    // Never round-trip through JSON.parse: the order of duplicate fields is the input.
    const reference = { plan_snapshots: results.RawPlans[i] };
    assert.deepEqual(reference, expected, name);
    assert.deepEqual(await core.projectionJSON(`{"kind":"plan_snapshot","input":${raw}}`), reference, name);
    callsChecked += reference.plan_snapshots.length;
  }
  console.log(`Go ParseLine: ${batch.Plans.length + receiptCases.length} streams (${receiptCases.length} raw), ${callsChecked} calls matched`);
  let count = 0;
  for (const input of evidence()) {
    const want = webHandoff(input);
    if (count < handoffCases.length) assert.deepEqual(want, handoffCases[count].expected, handoffCases[count].name);
    assert.deepEqual(await core.projection('handoff_todo_sync', input), want, JSON.stringify(input));
    ++count;
  }
  console.log(`Web missingTodoState: ${count} matched`);
  await core.end();
});
