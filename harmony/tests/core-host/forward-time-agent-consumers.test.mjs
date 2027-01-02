import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { hostForward, hostTimeRule, hostAgentNames } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections } from './native-core-loader.mjs';

const { clearCoreProjectionCaches } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { forwardPrefix, wireForwardBlock, forwardGroups } = await import('../../entry/src/main/ets/core/ChatForwardWire.ts');
const { withSourceContext } = await import('../../entry/src/main/ets/models/Compatibility.ets');
const { whenForm, formatWhen } = await import('../../entry/src/main/ets/core/TimeRule.ts');
const { knownEngineOrEmpty, normalizeAgentID, isOtherEngine } = await import('../../entry/src/main/ets/core/AssistantModelSwitchLogic.ts');
const { builtinDriverDescriptor } = await import('../../entry/src/main/ets/core/DriverDescriptor.ts');
const { bindForwardCore } = await import('../../entry/src/main/ets/core/ForwardProjection.ts');
const { bindTimeRuleCore } = await import('../../entry/src/main/ets/core/TimeRuleProjection.ts');
const { bindAgentNamesCore } = await import('../../entry/src/main/ets/core/AgentNamesProjection.ts');
const binders = [bindForwardCore, bindTimeRuleCore, bindAgentNamesCore];
const functions = { coreProjectForward: hostForward, coreProjectTimeRule: hostTimeRule, coreProjectAgentNames: hostAgentNames };
const fixture = path => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${path}.json`, import.meta.url)));
const forwards = fixture('forward/cases').cases;
const several = fixture('forward/several');
const times = fixture('time-rule/cases').cases;
const engines = fixture('agent-names/names').names;
const source = b => ({ kind: 'forward', title: b.title, url: b.url, msg: b.msg, ...b.attributes, text: b.text });
const draft = { ...source(forwards[1].block), local_transfer: 'private', local_images: ['private'] };
const message = forwards[2].message;
const now = Date.parse('2026-12-05T12:00:00Z');
const readAll = () => [forwardPrefix(message), withSourceContext('note', JSON.stringify(draft)),
  whenForm(now - 60_000, now, 'UTC'), knownEngineOrEmpty(' Pi_web ')];
const drain = () => new Promise(resolve => setImmediate(resolve));

function reset() {
  for (const name of Object.keys(functions)) delete native[name];
  resetNativeCoreProjections();
}

// Count the actual local XML attribute scan, attribute escaping, elapsed-time rounding and ID folding.
// A worker that only compares, or a hot read that silently falls back, cannot pass these checks.
function measure(read) {
  const match = String.prototype.matchAll, replace = String.prototype.replace, round = Math.round;
  const work = [0, 0, 0, 0];
  String.prototype.matchAll = function (pattern) {
    if (pattern.source === /([\w-]+)="([^"]*)"/g.source) work[0]++;
    return match.call(this, pattern);
  };
  String.prototype.replace = function (pattern, result) {
    if (result === '&amp;') work[1]++;
    if (pattern.source === /[\s._-]+/g.source) work[3]++;
    return replace.call(this, pattern, result);
  };
  Math.round = n => { work[2]++; return round(n); };
  try { return { value: read(), work }; }
  finally { String.prototype.matchAll = match; String.prototype.replace = replace; Math.round = round; }
}

function install(t) {
  reset();
  t.after(reset);
  const tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => { tasks.push(task); return execute(task); });
  for (const [name, project] of Object.entries(functions)) native[name] = raw => { calls.push(name); return project(raw); };
  const bound = registerNativeCoreProjections();
  for (const name of Object.keys(functions)) assert.ok(bound.includes(name));
  return { tasks, calls };
}

test('real readers transfer only strings, use the cold result immediately and skip local work on exact repeats', async t => {
  reset();
  const before = measure(readAll);
  assert.ok(before.work.every(n => n > 0));
  assert.equal(before.value[1], forwards[1].xml + '\n\nnote');
  const { tasks, calls } = install(t);
  assert.deepEqual(measure(readAll), before);
  assert.deepEqual(readAll(), before.value);
  assert.deepEqual(calls, []);
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectForward', 'projectForward', 'projectTimeRule', 'projectAgentNames']);
  for (const task of tasks) {
    assert.equal(task.args.length, 1);
    assert.equal(typeof task.args[0], 'string');
    assert.doesNotMatch(task.args[0], /private|local_images|local_transfer|expected/);
  }
  const [read, write, time, engine] = tasks.map(task => JSON.parse(task.args[0]));
  assert.deepEqual(read, { operation: 'read', message });
  assert.deepEqual(write, { operation: 'write', blocks: [forwards[1].block] });
  assert.deepEqual(time, { at: new Date(now - 60_000).toISOString(), now: new Date(now).toISOString(),
    calendar: { source: 'local', at: [2026, 12, 5], now: [2026, 12, 5] } });
  assert.deepEqual(engine, { kind: ' Pi_web ' });
  await drain();
  assert.equal(calls.length, 4);
  const warm = { value: before.value, work: [0, 0, 0, 0] };
  assert.deepEqual(measure(readAll), warm);
  const [parsed, , form] = readAll();
  parsed.entries[0].custom = 'edited';
  parsed.entries.pop();
  form.count = 99;
  assert.deepEqual(measure(readAll), warm);
  assert.equal(tasks.length, 4);
  clearCoreProjectionCaches();
  assert.deepEqual(measure(readAll), before);
  await drain();
  assert.deepEqual(measure(readAll), warm);
  registerCoreProjections({ coreProjectSort: () => '' });
  assert.deepEqual(measure(readAll), before);
  await drain();
  assert.deepEqual(measure(readAll), warm);
  resetNativeCoreProjections();
  assert.deepEqual(measure(readAll), before);
  assert.equal(tasks.length, 12);
});

test('keys use the exact wire fields, millisecond instants, both resolved days and the original alias', async t => {
  const { tasks } = install(t);
  const [parsed, encoded] = readAll();
  await drain();
  assert.equal(wireForwardBlock({ ...draft, local_images: [] }, 'persona-context') + '\n\nnote', encoded);
  assert.equal(normalizeAgentID(' Pi_web '), 'pi');
  assert.equal(tasks.length, 4);
  const note = forwardPrefix(message + '!');
  assert.equal(note.rest, parsed.rest + '!');
  assert.equal(knownEngineOrEmpty('pi_web'), 'pi');
  assert.equal(whenForm(now - 60_001, now, 'UTC').count, 1);
  assert.equal(tasks.length, 7);
  await drain();
  for (const name of ['title', 'url', 'msg', 'role', 'author', 'chat', 'project', 'machine', 'time', 'text']) {
    const changed = { ...draft, [name]: (draft[name] ?? '') + '!' };
    const encode = () => wireForwardBlock(changed, 'persona-context');
    const cold = measure(encode);
    assert.ok(cold.work[1] > 0);
    assert.notEqual(cold.value, forwards[1].xml);
    await drain();
    assert.deepEqual(measure(encode), { value: cold.value, work: [0, 0, 0, 0] });
  }
  const at = Date.parse('2026-12-31T23:59:59Z'), later = at + 1000;
  for (const [zone, expected] of [['UTC', { form: 'date', date: '2026-12-31', showsYear: true }],
    ['Asia/Tokyo', { form: 'just_now' }], ['America/New_York', { form: 'just_now' }]]) {
    const len = tasks.length;
    assert.deepEqual(whenForm(at, later, zone), expected);
    assert.equal(tasks.length, len + 1);
    await drain();
    assert.deepEqual(whenForm(at, later, zone), expected);
    assert.equal(tasks.length, len + 1);
  }
  const count = tasks.length;
  whenForm(now - 60_000, now + 1, 'UTC');
  assert.equal(tasks.length, count + 1);
  await drain();
});

test('descriptors, unknowns, incompatible prefixes, local-only tags and oversized or fractional inputs stay local', async t => {
  const descriptor = builtinDriverDescriptor('traex');
  const outside = () => [knownEngineOrEmpty('', true), knownEngineOrEmpty(''), knownEngineOrEmpty('codex', false, descriptor),
    normalizeAgentID('codex', descriptor), knownEngineOrEmpty('unlisted'), normalizeAgentID(' Unlisted '),
    knownEngineOrEmpty('x'.repeat(513)), knownEngineOrEmpty('\ud800'), knownEngineOrEmpty('agy'),
    whenForm(0, now), whenForm(now + 0.25, now), whenForm('invalid', now), whenForm(now, 8.64e15),
    forwardPrefix('plain'), forwardPrefix(message + '\ud800'), forwardPrefix(message + 'x'.repeat(32768)),
    forwardPrefix('<persona-context kind="forward">body</persona-context>'),
    forwardPrefix(message.replace('custom=', 'constructor=')), forwardPrefix(forwards[0].xml.repeat(31)),
    wireForwardBlock(draft, 'custom'), wireForwardBlock({ ...draft, msg: '' }, 'persona-context'),
    wireForwardBlock({ ...draft, text: 'x'.repeat(20_001) }, 'persona-context'),
    wireForwardBlock({ ...draft, title: '\ud800' }, 'persona-context')];
  reset();
  const before = outside();
  assert.deepEqual(before.slice(0, 6), ['claude', '', 'traex', 'traex', '', 'unlisted']);
  const { tasks } = install(t);
  assert.deepEqual(outside(), before);
  assert.equal(tasks.length, 0);
  assert.equal(isOtherEngine('codex', 'trae-cli', descriptor, descriptor), false);
  assert.equal(tasks.length, 0);
});

test('an absent, inaccessible, throwing or rejected native export never disables the other readers', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  for (const [index, name] of Object.keys(functions).entries()) for (const mode of ['absent', 'lookup', 'call']) {
    reset();
    Object.assign(native, functions);
    if (mode === 'absent') delete native[name];
    if (mode === 'lookup') Object.defineProperty(native, name, { configurable: true, get() { throw Error('absent'); } });
    if (mode === 'call') native[name] = () => { throw Error('native failure'); };
    registerNativeCoreProjections();
    assert.deepEqual(measure(readAll), before);
    await drain();
    assert.deepEqual(measure(readAll), { value: before.value, work: before.work.map((n, i) => [0, 0, 1, 2][i] === index ? n : 0) });
    await drain();
  }
  reset();
  Object.assign(native, functions);
  registerNativeCoreProjections();
  t.mock.method(taskpool, 'execute', () => { throw Error('refused'); });
  assert.deepEqual(measure(readAll), before);
  await drain();
  assert.deepEqual(measure(readAll), before);
  await drain();
});

test('bad structure, duplicate fields and well-formed disagreements never replace the cold answer', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  const read = JSON.parse(hostForward(JSON.stringify({ operation: 'read', message })));
  const block = read.blocks[0];
  for (const bad of [null, 1, [], '', 'null', '{', '[]', '{}', 'false', ' '.repeat(65537), Error('thrown'), 'reject',
    '"Codex"', '"pi "', '""', '{"form":"minutes","count":2}', '{"form":"minutes","count":"1"}',
    '{"form":"minutes","count":2,"count":1}', '{"form":"minutes","count":1,"extra":false}',
    JSON.stringify({ ...read, rest: '' }), JSON.stringify({ ...read, groups: [[1]] }),
    JSON.stringify({ ...read, blocks: [{ ...block, origin: { ...block.origin, item: 'changed' } }] }),
    JSON.stringify({ ...read, blocks: [{ ...block, attributes: { role: 1 } }] }), JSON.stringify(forwards[0].xml)]) {
    let calls = 0;
    for (const bind of binders) bind(() => {
      calls++;
      if (bad instanceof Error) throw bad;
      return bad === 'reject' ? Promise.reject(Error('rejected')) : Promise.resolve(bad);
    });
    assert.deepEqual(measure(readAll), before);
    await drain();
    assert.deepEqual(measure(readAll), before);
    assert.equal(calls, 8);
    await drain();
  }
});

test('clear, reset and binding replacement fence late completions without releasing a newer job', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  for (const action of ['clear', 'reset', 'rebind']) {
    const pending = [];
    const bind = () => binders.forEach((attach, i) => attach(raw => new Promise(resolve => {
      pending.push(() => resolve(Object.values(functions)[i](raw)));
    })));
    bind();
    for (let i = 0; i < 40; i++) assert.deepEqual(readAll(), before.value);
    assert.equal(pending.length, 4);
    const old = pending.splice(0);
    if (action === 'clear') clearCoreProjectionCaches();
    if (action === 'reset') {
      resetNativeCoreProjections();
      assert.deepEqual(measure(readAll), before);
      assert.equal(pending.length, 0);
    }
    if (action !== 'clear') bind();
    assert.deepEqual(measure(readAll), before);
    for (const finish of old) finish();
    await drain();
    assert.deepEqual(measure(readAll), before);
    assert.equal(pending.length, 4);
    for (const finish of pending.splice(0)) finish();
    await drain();
    assert.deepEqual(measure(readAll), { value: before.value, work: [0, 0, 0, 0] });
    assert.equal(pending.length, 0);
  }
});

test('one job per operation and bounded eviction for labels and forms', async t => {
  const { tasks } = install(t);
  const pair = i => [knownEngineOrEmpty(' '.repeat(i) + 'pi'), whenForm(now - 1000 * i, now, 'UTC')];
  for (let i = 0; i < 60; i++) pair(i);
  assert.equal(tasks.length, 2);
  await drain();
  for (let i = 1; i <= 16; i++) { pair(i); await drain(); }
  assert.deepEqual(measure(() => pair(1)).work, [0, 0, 0, 0]);
  pair(0);
  assert.equal(tasks.length, 36);
  await drain();
});

test('real Rust against unbound readers: fixtures, forwarding groups, DST, rounding and engine aliases', async t => {
  reset();
  t.after(reset);
  const cases = [];
  for (const row of forwards) {
    if (row.block) cases.push(['forward', () => wireForwardBlock(source(row.block), 'persona-context')]);
    cases.push(['forward', () => forwardPrefix(row.xml ?? row.message)]);
  }
  for (const row of several.read) cases.push(['forward', () => {
    const parsed = forwardPrefix(row.message);
    const groups = forwardGroups(parsed.entries).map(group => group.map(ref => parsed.entries.indexOf(ref)));
    assert.deepEqual(groups, row.groups);
    return parsed;
  }]);
  for (const text of ['extra space ', '\nleading', '🦀', 'a\nb', 'a <persona-context> b', '"<&>']) {
    const data = { ...draft, text };
    const xml = wireForwardBlock(data, 'persona-context');
    cases.push(['forward', () => wireForwardBlock(data, 'persona-context')]);
    cases.push(['forward', () => forwardPrefix(xml), text.trim() !== text ? 'different' : 'hit']);
  }
  for (const { input } of times) cases.push(['time_rule', () => whenForm(input.at, input.now, input.time_zone)]);
  for (const elapsed of [0, 1, 44_499, 44_500, 44_999, 45_000, 89_499, 89_500, 90_000, 3_569_999, 3_570_000, 5_399_999]) {
    cases.push(['time_rule', () => whenForm(now - elapsed, now, 'UTC'),
      [44_500, 44_999, 89_500, 3_569_999, 5_399_999].includes(elapsed) ? 'different' : 'hit']);
  }
  cases.push(['time_rule', () => whenForm('2026-12-06T00:00:00Z', now, 'UTC'), 'different']);
  for (const locale of ['en', 'zh-Hans', 'ja']) {
    cases.push(['time_rule', () => formatWhen('2026-11-01T00:10:00-04:00', '2026-11-01T23:55:00-05:00', locale, 'America/New_York')]);
  }
  for (const id of [...Object.keys(engines), '  Pi-Web', 'Trae CLI', 'Codex.CLI', 'Gemini_CLI', 'cursor agent', 'CLAUDE CODE']) {
    cases.push(['agent_names', () => knownEngineOrEmpty(id)]);
    cases.push(['agent_names', () => normalizeAgentID(id)]);
  }
  for (const id of ['codex-app', 'Open.Code', 'trae-agent']) cases.push(['agent_names', () => knownEngineOrEmpty(id), 'different']);
  for (const id of ['agy', 'unknown', '', 'future', 'deepseek']) cases.push(['agent_names', () => knownEngineOrEmpty(id), 'bypass']);
  const original = cases.map(([, read]) => read());
  const host = startCore();
  t.after(() => host.kill());
  const stats = { hit: 0, bypass: 0, different: 0 };
  let pending, calls;
  for (const [i, bind] of binders.entries()) bind(raw => {
    calls++;
    pending = host.projection(['forward', 'time_rule', 'agent_names'][i], JSON.parse(raw)).then(JSON.stringify);
    return pending;
  });
  for (const [index, [kind, read, expected = 'hit']] of cases.entries()) {
    clearCoreProjectionCaches();
    calls = 0;
    const cold = read();
    assert.deepEqual(cold, original[index]);
    assert.equal(calls, expected === 'bypass' ? 0 : 1, `${kind} cold ${index}`);
    await pending;
    const warm = read();
    assert.deepEqual(warm, original[index]);
    assert.equal(JSON.stringify(warm), JSON.stringify(cold));
    assert.equal(calls, expected === 'bypass' ? 0 : expected === 'hit' ? 1 : 2, `${kind} warm ${index}`);
    await pending;
    stats[expected]++;
  }
  await host.end();
  assert.deepEqual(stats, { hit: 17 + 22 + 32, bypass: 5, different: 11 });
});
