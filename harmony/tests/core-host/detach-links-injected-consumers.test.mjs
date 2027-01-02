import assert from 'node:assert/strict';
import { test } from 'node:test';
import { hostMainChatBackground, hostDeepLinks, hostInjected } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { native, registerCoreProjections, registerNativeCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';

const core = '../../entry/src/main/ets/core/';
const { clearCoreProjectionCaches } = await import(core + 'CoreProjections.ts');
const { classifyMainChatDetachEvidence: classify, classifyTranscriptRoundForDetach: round } = await import(core + 'MainChatBackgroundDetach.ts');
const { parseExtensionOpenTarget: target, parseExtensionComposeLink } = await import(core + 'ExtensionLinks.ts');
const { buildCardUri, parseCardUri } = await import(core + 'CardRoutes.ts');
const { isAgentInput } = await import(core + 'AgentEvents.ts');
const { isNewestWithdrawnMessage } = await import(core + 'WithdrawnMessages.ts');
const { bindMainChatBackgroundCore, projectedDetachCategory } = await import(core + 'MainChatBackgroundProjection.ts');
const { bindDeepLinksCore, projectedExtensionTarget } = await import(core + 'DeepLinksProjection.ts');
const { bindInjectedCore, projectedLegacyInput } = await import(core + 'InjectedProjection.ts');
const hooks = { coreProjectMainChatBackground: hostMainChatBackground, coreProjectDeepLinks: hostDeepLinks,
  coreProjectInjected: hostInjected };
const drain = () => new Promise(resolve => setImmediate(resolve));
const fail = () => assert.fail('unexpected local read');
const ev = { has_items: true, source_kind: 'patrol', source_push: 'asked' };
const url = 'persona://session/device/a%20b';
const user = { id: 'u', seq: 1, kind: 'text', role: 'user' };
const source = kind => `<persona-context kind="message-source" title="">\n{"kind":"${kind}","title":"demo"}\n</persona-context>\n`;
// i18n-ignore: legacy transcript grammar
const task = '🔔 任务「demo」做完了（box）\n（这是 Persona 的任务通知）';
const message = { ...user, text: source('notice') + task };
const local = () => [classify(ev), target(url), isAgentInput(message)];
const probes = fallback => [projectedDetachCategory(ev, fallback), projectedExtensionTarget(url, fallback),
  projectedLegacyInput(message, fallback)];
function reset() {
  for (const name of Object.keys(hooks)) delete native[name];
  resetNativeCoreProjections();
}
function bind(run) {
  bindMainChatBackgroundCore(raw => run(hostMainChatBackground, raw));
  bindDeepLinksCore(raw => run(hostDeepLinks, raw));
  bindInjectedCore(raw => run(hostInjected, raw));
}

test('concurrent readers: one task per snapshot, hot results after full agreement, no shared mutable page', async t => {
  reset(); t.after(reset);
  const expected = local(), tasks = [], calls = [];
  assert.deepEqual(expected, ['patrol', { kind: 'session', machine: 'device', session: 'a b' }, true]);
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', task => { tasks.push(task); return execute(task); });
  for (const [name, fn] of Object.entries(hooks)) native[name] = raw => { calls.push(name); return fn(raw); };
  assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(hooks).sort());
  for (let i = 0; i < 10; i++) assert.deepEqual(local(), expected);
  assert.deepEqual(calls, []);
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectMainChatBackground', 'projectDeepLinks', 'projectInjected']);
  assert.deepEqual(tasks.map(task => JSON.parse(task.args[0])), [ev, { operation: 'parse', url, hubs: [] }, { text: message.text }]);
  await drain();
  assert.deepEqual(probes(fail), expected);
  target(url).session = 'changed';
  assert.deepEqual(local(), expected);
  assert.equal(calls.length, 3);
  for (const clear of [clearCoreProjectionCaches, () => registerCoreProjections({ coreProjectSort: () => '' })]) {
    const before = tasks.length;
    clear(); assert.deepEqual(local(), expected); await drain();
    assert.equal(tasks.length, before + 3);
    assert.deepEqual(probes(fail), expected);
  }
});

test('detach evidence never bypasses live or owner vetoes and a JSON empty category is a hit', async t => {
  reset(); t.after(reset);
  let calls = 0;
  bindMainChatBackgroundCore(async raw => { calls++; return hostMainChatBackground(raw); });
  const items = [{ ...user, text: 'check', source: { kind: 'patrol', push: 'asked', title: 'demo' } },
    { id: 'r', seq: 2, role: 'assistant', kind: 'text', text: 'ok' }];
  assert.equal(round(items, false, false), 'patrol'); await drain();
  assert.equal(round(items, false, false), 'patrol');
  assert.equal(round(items, true, true), '');
  assert.equal(calls, 1);
  const interrupted = [...items, { ...user, id: 'late', seq: 3, text: 'question' }];
  assert.equal(round(interrupted, false, false), ''); await drain();
  assert.equal(round(interrupted, false, false), '');
  assert.equal(calls, 2); // The second opening has its own inline decision.
  for (const input of [ev, { ...ev, wake: true }, { ...ev, owner_quoted: true }, { ...ev, owner_request_context: true },
    { ...ev, has_urgent_call: true }, { ...ev, waiting_on_owner: true }, { ...ev, has_terminal_error_or_refusal: true },
    { has_items: true, source_kind: 'followup', source_push: 'asked', source_title: 'ok' },
    { has_items: true, injected_kind: 'task_notice', injected_state: 'done' }]) {
    const cold = classify(input); await drain();
    assert.equal(projectedDetachCategory(input, fail), cold);
  }
  const before = calls;
  const hidden = Object.defineProperty({ ...ev }, 'wake', { value: true });
  assert.equal(classify(hidden), '');
  let getters = 0;
  assert.equal(classify({ ...ev, get owner_quoted() { getters++; return true; } }), '');
  assert.equal(getters, 1);
  for (const input of [null, {}, { ...ev, future: true }, { ...ev, needs_attention: true }, { ...ev, source_kind: 'future' },
    { ...ev, toJSON: () => ev }, { ...ev, source_title: '\u0085' }, { ...ev, source_title: '\uD800' }, { ...ev, wake: 1 },
    { ...ev, reply_text: 'reply' }, { ...ev, legacy_fold_tool_names: ['notify_user'] }, { ...ev, ask_escalate_receipt: '' },
    { has_items: true, supervision_level: 'triage' }, { has_items: true, injected_kind: 'followup', quiet_scheduled_run: true }]) {
    assert.equal(projectedDetachCategory(input, () => 'local'), 'local'); await drain();
  }
  assert.equal(calls, before);
});

test('only extension session and task pages, never a card, a private action, a query or a nested escape', async t => {
  reset(); t.after(reset);
  let calls = 0;
  bindDeepLinksCore(async raw => { calls++; return hostDeepLinks(raw); });
  for (const value of [url, 'persona://task/a+b', 'persona://task/%E2%84%AA', 'persona://session/a/%F0%9F%92%A1']) {
    const cold = target(value); await drain();
    assert.deepEqual(projectedExtensionTarget(value, fail), cold);
  }
  const widget = buildCardUri('AgentsPulseWidget', { dest: 'agents' });
  assert.equal(parseCardUri(widget, 'widget').dest, 'agents');
  assert.ok(parseExtensionComposeLink('persona://compose?prompt=p&text=example'));
  for (const value of [widget, 'persona://open/liveview?dest=agents', 'persona://open/xiaoyi', 'persona://settings/connectors/phone',
    'persona://open/s/a/b', 'persona://session/a/%2f', 'persona://session/a/%2e%2e', 'persona://task/%', 'persona://task/a?hub=h',
    'persona://task/a#frag', 'persona://session/a/\uDFFF', 'persona://task/' + 'a'.repeat(4096)]) {
    assert.equal(target(value), undefined); await drain();
  }
  for (const id of ['%252e%252e', '%20', 'a b', '%C2%85']) {
    assert.equal(target('persona://task/' + id).id, decodeURIComponent(id)); await drain();
  }
  assert.equal(calls, 4);
});

test('legacy input membership: a header alone cannot create a source, restore a draft or infer a task', async t => {
  reset(); t.after(reset);
  const bare = { ...user, text: task };
  const withdrawn = { ...user, id: 'old', client_msg_id: 'old', withdrawn: true };
  const newest = row => isNewestWithdrawnMessage([withdrawn, row], 'old', [], 0, isAgentInput);
  const samples = [message, { ...user, text: source('followup') + '⏰ demo（你之前安排的跟进）\n\nnotes' },
    { ...user, text: source('patrol') + '⏰ demo（定时任务，每 5 分钟）\n\nnotes\n\n（知识库）' },
    { ...user, text: '🔔 任务「demo」做完了\nother' }, { ...user, text: '⏰ ordinary' }];
  let calls = 0;
  bindInjectedCore(async raw => { calls++; return hostInjected(raw); });
  for (const [i, row] of samples.entries()) {
    assert.equal(isAgentInput(row), i < 3); await drain();
    assert.equal(projectedLegacyInput(row, fail), i < 3);
  }
  assert.equal(newest(message), true);
  assert.equal(newest(bare), false);
  const sentinel = '<persona-context kind="message-source">{"author":"user"}</persona-context>';
  assert.equal(isAgentInput({ ...user, text: sentinel + message.text }), false);
  assert.equal(isAgentInput({ ...user, text: '<persona-context kind="message-source">{</persona-context>' + task }), false);
  assert.equal(isAgentInput({ ...message, client_msg_id: 'app' }), false);
  assert.equal(isAgentInput({ ...message, source: { kind: 'user' } }), false);
  for (const extra of [{ app_msg_id: 'app' }, { client_msg_id: 'c' }, { from: 'peer' }, { sender: 'remote' }, { wake: true },
    { source: { kind: 'conversation' } }, { injected: { kind: 'task_notice', todo_id: 't' } }, { injected_kind: 'system' },
    { task_id: 'id' }, { role: 'assistant' }, { kind: 'image' }, { full_size: 4096 }, { text: task + 'x'.repeat(8200) },
    { text: source('notice') + task + '\uD800' }, { text: bare.text }, { text: source('conversation') + task }]) {
    assert.equal(projectedLegacyInput({ ...message, ...extra }, () => 'local'), 'local'); await drain();
  }
  assert.equal(calls, samples.length);
});

test('wrong fields, duplicate keys, malformed replies and failures do not seed any reader or repeat a fallback', async t => {
  reset(); t.after(reset);
  const expected = local();
  for (const corrupt of [() => '', () => '{', () => { throw Error('offline'); }, raw => raw + ' ',
    raw => raw.replace('patrol', 'conversation').replace('a b', 'b').replace('box', 'other'),
    raw => raw.replace('patrol', '').replace('{', '{"task_id":"foreign",'),
    raw => raw.replace('patrol', 'notice').replace('{', '{"page":null,').replace('done', 'failed')]) {
    let n = 0;
    bind(async (host, raw) => corrupt(host(raw)));
    assert.deepEqual(local(), expected); await drain();
    assert.deepEqual(probes(() => expected[n++]), expected); await drain();
    assert.equal(n, 3);
    for (const read of [fn => projectedDetachCategory(ev, fn), fn => projectedExtensionTarget(url, fn), fn => projectedLegacyInput(message, fn)]) {
      assert.throws(() => read(() => { n++; throw Error('local'); }), /local/);
    }
    assert.equal(n, 6);
  }
});

test('stale completion after cache clear or rebind cannot replace results or release a newer in-flight slot', async t => {
  reset(); t.after(reset);
  const expected = local();
  for (const resetWorker of [false, true]) {
    const pending = [];
    const queue = (host, raw) => new Promise(resolve => pending.push(() => resolve(host(raw))));
    bind(queue); local();
    if (resetWorker) bind(queue); else clearCoreProjectionCaches();
    local(); assert.equal(pending.length, 6);
    pending.splice(0, 3).forEach(finish => finish()); await drain();
    let n = 0; assert.deepEqual(probes(() => ++n), [1, 2, 3]);
    assert.equal(pending.length, 3);
    pending.forEach(finish => finish()); await drain();
    assert.deepEqual(probes(fail), expected);
  }
});

test('optional native lookups are isolated and a reset unbinds all three workers', async t => {
  reset(); t.after(reset);
  for (const name of Object.keys(hooks)) {
    reset(); Object.assign(native, hooks);
    Object.defineProperty(native, name, { configurable: true, get() { throw Error('missing'); } });
    assert.deepEqual(registerNativeCoreProjections().sort(), Object.keys(hooks).filter(n => n !== name).sort());
    local(); reset(); await drain();
    let n = 0; assert.deepEqual(probes(() => ++n), [1, 2, 3]);
  }
});
