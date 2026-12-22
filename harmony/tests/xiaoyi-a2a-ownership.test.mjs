import test from 'node:test';
import assert from 'node:assert/strict';
import {
  fixture, ark, sink, request, a2a, XiaoYiA2AEngine, State, runtime, profile
} from './xiaoyi-runtime-fixture.mjs';

const adapter = 'xiaoyi/agent/PersonaAgentExtensionAbility';
const sdk = { ...runtime, ...a2a, AgentExtensionAbility: class {} };
const { HeadlessA2ABridge } = ark(adapter, 'HeadlessA2ABridge', sdk);
const engineFor = f => new XiaoYiA2AEngine(new HeadlessA2ABridge(f.hub));
const turn = (task, text, message = task, context = 'ctx') => ({ ...request(task, text, context), messageId: message });
async function run(engine, req, method = 'Execute') {
  const out = sink();
  await engine.handleMethod(method, req, out);
  return { ...out, state: out.states.at(-1)?.[1] };
}
function select(f, changes) {
  const next = { ...profile, ...changes };
  f.store.set('profiles', JSON.stringify({ active: next.id, profiles: [next] }));
}

test('distinct upcoming times still require a choice; a stale scope cannot fetch meetings', async () => {
  const f = fixture();
  f.rows.events.push({ ...f.rows.events[0], event_id: 'later', start: new Date(Date.now() + 900000).toISOString() });
  const engine = engineFor(f);
  const out = await run(engine, turn('meeting', 'Join next meeting'));
  assert.equal(out.state, State.INPUT_REQUIRED);
  assert.deepEqual(out.parts[0].artifact.metadata.choices, ['e1', 'later']);
  assert.deepEqual(f.writes(), []);
  f.calls.length = 0;
  await assert.rejects(f.hub.manageMeetingJoin('join', { meetingId: 'later' }, false, '', undefined, undefined, 'other'), /needs_screen/);
  assert.deepEqual(f.calls, []);
  assert.equal((await run(engine, turn('meeting', 'later', 'answer'))).state, State.COMPLETED);
  assert.equal(JSON.parse(f.writes()[0].body).event_id, 'later');
});

test('restarted extensions reject either replay identity and expire reservations after 24 hours', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 10000 });
  const f = fixture();
  const req = turn('original-task', 'Add todo: private note', 'original-message');
  assert.equal((await run(engineFor(f), req)).state, State.COMPLETED);
  const ledger = await f.hub.readReplay();
  assert.doesNotMatch(ledger, /original-task|original-message|private note/);
  await f.hub.close();
  const restarted = fixture();
  for (const [key, value] of f.store) restarted.store.set(key, value);
  t.mock.timers.tick(86400000 - 1);
  for (const resend of [req, { ...req, taskId: 'different' }, { ...req, messageId: 'different' }]) {
    assert.equal((await run(engineFor(restarted), resend)).state, State.REJECTED);
  }
  assert.deepEqual(restarted.writes(), []);
  t.mock.timers.tick(1);
  assert.equal((await run(engineFor(restarted), req)).state, State.COMPLETED);
  assert.equal(restarted.writes()[0].opId, f.writes()[0].opId);
});

test('replay claims are atomic across engines and fail closed on store failure', async () => {
  const f = fixture();
  const results = await Promise.all(['a', 'b', 'c'].map(task => run(engineFor(f), turn(task, 'Log water 250', 'same-message'))));
  assert.deepEqual(results.map(r => r.state).sort(), [State.COMPLETED, State.REJECTED, State.REJECTED]);
  assert.equal(f.writes().length, 1);
  f.hub.local.updateRecords = async () => { throw new Error('unavailable'); };
  assert.notEqual((await run(engineFor(f), turn('new', 'Log water 200'))).state, State.COMPLETED);
  assert.equal(f.writes().length, 1);
});

test('every mutation reuses a transport-safe Hub key for the same message, even under a new task ID', async () => {
  const keys = new Set();
  for (const text of ['Hello', 'Send to agent: Review', 'Join meeting', 'Add todo: walk', 'Log water 200', 'Voice note: walk']) {
    const message = `msg-${keys.size}`;
    const send = async task => {
      const f = fixture();
      const out = await run(engineFor(f), turn(task, text, message));
      assert.equal(out.state, State.COMPLETED, text);
      assert.equal(f.writes().length, 1);
      const { path, body, opId } = f.writes()[0];
      assert.match(opId, /^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$/);
      if (path.endsWith('/messages')) assert.equal(JSON.parse(body).client_msg_id, opId);
      if (path.includes('/intake')) assert.equal(JSON.parse(body).id, opId);
      return opId;
    };
    const key = await send('first');
    assert.equal(await send('retry'), key);
    assert.ok(!keys.has(key));
    keys.add(key);
  }
});

test('live and persisted dialogue owners fence all fresh commands, including read-only commands', async () => {
  const f = fixture();
  const engine = engineFor(f);
  assert.equal((await run(engine, turn('bind', 'Hello'))).state, State.COMPLETED);
  select(f, { id: 'office' });
  f.calls.length = 0;
  for (const text of ['Send to agent: review', 'Add todo: walk', 'Log water', 'Join meeting', 'Check status', 'Search knowledge: note']) {
    const id = `fresh-${text.length}-${text.charAt(0)}`;
    assert.equal((await run(engine, turn(id, text))).state, State.REJECTED, text);
  }
  assert.deepEqual(f.calls, []);
  const restarted = fixture();
  for (const [key, value] of f.store) restarted.store.set(key, value);
  assert.equal((await run(engineFor(restarted), turn('after-restart', 'Add todo: walk'))).state, State.REJECTED);
  assert.deepEqual(restarted.calls, []);
});

test('a switch between context validation and opening the connection cannot redirect reads or writes', async () => {
  const f = fixture();
  const bridge = new HeadlessA2ABridge(f.hub);
  const validate = bridge.commandSelection.bind(bridge);
  bridge.commandSelection = async ctx => {
    const selected = await validate(ctx);
    select(f, { id: 'office' });
    return selected;
  };
  for (const text of ['Add todo: walk', 'Search knowledge: notes', 'Check status', 'Next meeting', 'Swarm status', 'Start recording']) {
    select(f, profile);
    const out = await run(new XiaoYiA2AEngine(bridge), turn('t', text));
    assert.equal(out.state, State.REJECTED, text);
    assert.deepEqual(out.parts, []);
  }
  assert.deepEqual(f.calls, []);
});

test('clearing manager during selection stops both scoped and root writes', async () => {
  for (const action of [hub => hub.sendAgentTask('test'), hub => hub.logWater(200)]) {
    const f = fixture();
    f.respond = () => { select(f, { manager: '' }); };
    await assert.rejects(action(f.hub), /needs_screen/);
    assert.deepEqual(f.writes(), []);
  }
});

test('pending main questions exclude other contexts and direct session sends until reply, cancel or expiry', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 1000 });
  for (const mode of ['reply', 'cancel', 'expire']) {
    const f = fixture();
    f.rows.interactions = [{ ...f.rows.interactions[0], kind: 'question', session_id: 'main' }];
    f.rows.sessions[0].id = 'main';
    f.rows.sessions[0].state = 'idle';
    const engine = engineFor(f);
    const initial = turn('question', 'Hello');
    assert.equal((await run(engine, initial)).state, State.INPUT_REQUIRED);
    assert.equal((await run(engine, turn('other', 'Hello', 'second', 'unbound'))).state, State.REJECTED);
    assert.equal((await run(engine, turn('direct', 'Send to agent: Hello', 'third', 'unbound'))).state, State.REJECTED);
    assert.equal(f.writes().length, 1);
    f.rows.interactions = [];
    if (mode === 'reply') {
      assert.equal((await run(engine, turn('question', 'log water', 'reply'))).state, State.COMPLETED);
      assert.equal(JSON.parse(f.writes()[1].body).text, 'log water');
    } else {
      if (mode === 'expire') t.mock.timers.tick(600000);
      const cancel = await run(engine, initial, 'Cancel');
      assert.equal(cancel.state, mode === 'expire' ? State.REJECTED : State.CANCELED);
    }
    assert.equal((await run(engine, turn('released', 'Hello', 'released', 'unbound'))).state, State.COMPLETED);
  }
});

test('a new extension cannot answer a reserved question by starting a fresh task', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 10000 });
  const f = fixture();
  f.rows.interactions[0].session_id = 'main';
  const engine = engineFor(f);
  assert.equal((await run(engine, turn('first', 'Hello'))).state, State.INPUT_REQUIRED);
  engine.cancelAll();
  const restarted = fixture();
  for (const [key, value] of f.store) restarted.store.set(key, value);
  const next = engineFor(restarted);
  assert.equal((await run(next, turn('fresh', 'Hello', 'new', 'another'))).state, State.REJECTED);
  assert.deepEqual(restarted.writes(), []);
  t.mock.timers.tick(600000);
  assert.equal((await run(next, turn('later', 'Hello', 'later', 'another'))).state, State.COMPLETED);
});

test('Cancel during an answer revokes its reply capability and releases its conversation', async () => {
  const f = fixture();
  f.rows.interactions[0].session_id = 'main';
  const engine = engineFor(f);
  const initial = turn('first', 'Hello');
  assert.equal((await run(engine, initial)).state, State.INPUT_REQUIRED);
  const answering = run(engine, turn('first', 'reply', 'answer'));
  assert.equal((await run(engine, initial, 'Cancel')).state, State.CANCELED);
  await answering;
  assert.equal((await run(engine, turn('first', 'reply', 'retry'))).state, State.REJECTED);
  assert.equal(f.writes().length, 1);
  f.rows.interactions = [];
  assert.equal((await run(engine, turn('fresh', 'Hello', 'fresh', 'another'))).state, State.COMPLETED);
});

test('invalid amounts and empty prompts accept typed corrections, never new command dispatch', async () => {
  for (const [initial, correction, field, expected] of [
    ['Add todo:', 'log water', 'title', 'log water'], ['Send to agent: on Computer:', 'add todo: walk', 'text', 'add todo: walk'],
    ['Log water -1', '275 ml', 'amount', 275]
  ]) {
    const f = fixture();
    const engine = engineFor(f);
    const first = turn('correction', initial);
    assert.equal((await run(engine, first)).state, State.INPUT_REQUIRED);
    const answer = { ...turn('correction', correction, 'response'), continuation: true };
    assert.equal((await run(engine, { ...answer, contextId: 'foreign' })).state, State.REJECTED);
    if (field === 'amount') {
      assert.equal((await run(engine, { ...answer, messageId: 'invalid', userInput: 'add todo: walk' })).state, State.INPUT_REQUIRED);
    }
    assert.deepEqual(f.writes(), []);
    assert.equal((await run(engine, answer)).state, State.COMPLETED, initial);
    assert.equal(JSON.parse(f.writes()[0].body)[field], expected);
    assert.equal((await run(engineFor(f), first)).state, State.REJECTED);
    assert.equal(f.writes().length, 1);
  }
});

test('locked service summaries and A2A cards omit destination and workspace, including empty summaries', async () => {
  for (const empty of [false, true]) {
    const f = fixture();
    if (empty) for (const key of Object.keys(f.rows)) f.rows[key] = [];
    f.locked = true;
    for (const method of ['checkStatus', 'checkNextMeeting', 'queryWatches', 'checkSwarmStatus']) {
      const result = await f.hub[method]();
      for (const key of ['profileId', 'managerId']) assert.ok(!(key in result));
      if (result.summary) assert.equal(result.deepLinkUri, '');
      assert.doesNotMatch(JSON.stringify(result), /home|personal|Private |persona:\/\//);
    }
    const engine = engineFor(f);
    for (const [id, text] of ['Next meeting', 'Swarm status', 'Check status'].entries()) {
      const out = await run(engine, turn(`read-${id}`, text));
      assert.equal(out.parts[0].artifact.metadata.deepLinkUri, '');
      assert.doesNotMatch(JSON.stringify(out), /home|personal|Private |profileId|managerId|persona:\/\//);
    }
  }
});

test('a lock after posting an Assistant message completes without a retry or private progress', async () => {
  for (const stage of ['post', 'final', 'progress']) {
    const f = fixture();
    f.respond = path => {
      if ((stage === 'post' && path.endsWith('/messages')) || (stage === 'final' && path.endsWith('/interactions'))) f.locked = true;
      if (stage === 'final' && path.includes('after_seq')) return { items: [] };
      if (stage === 'final' && path.endsWith('/interactions')) return { interactions: [{ ...f.rows.interactions[0], session_id: 'main' }] };
    };
    const bridge = new HeadlessA2ABridge(f.hub);
    if (stage === 'progress') bridge.askPersona = async (_q, _s, _m, progress, _cancel, _target, _ctx, operation) => {
      operation.onCommitted();
      f.locked = true;
      progress('Private progress', true);
      return { answer: 'Private answer' };
    };
    const out = await run(new XiaoYiA2AEngine(bridge), turn('ask', 'Hello'));
    assert.equal(out.state, State.COMPLETED, stage);
    assert.deepEqual(out.parts, []);
    if (stage !== 'progress') assert.equal(f.writes().length, 1);
  }
});

test('PerceptionSuggest avoids locked Hub I/O and never exposes pairing state after a late lock', async () => {
  for (const initial of [true, false]) {
    let locked = initial;
    let calls = 0;
    const engine = new XiaoYiA2AEngine({
      isDeviceLocked: async () => locked,
      async checkStatus() { calls++; locked = true; throw new Error('xiaoyi_not_paired'); },
      async isRecordingAllowed() { calls++; return true; }
    });
    const out = await run(engine, request('suggest', ''), 'PerceptionSuggest');
    assert.equal(calls, initial ? 0 : 2);
    assert.equal(out.state, State.COMPLETED);
    assert.deepEqual(out.parts, []);
  }
});

test('outer security fields veto nested inline approvals; nested status wins with outer fallback', async () => {
  for (const [key, value] of Object.entries({ outward_write: true, message_preview: 'outbound', decision_class: 'money',
    tool_name: 'Write', tool_input: { command: 'change' }, plan_then: 'bypassPermissions', fields: [{ optional: false }],
    sender_options: [{ id: 'a' }], editable_text: '', lint_report: { hard_blocks: ['blocked'] } })) {
    const f = fixture();
    const interaction = { ...f.rows.interactions[0] };
    if (key === 'plan_then') interaction.kind = 'plan';
    f.rows.interactions = [{ interaction, [key]: value }];
    assert.equal((await f.hub.approveFirstPending()).needsScreen, true, key);
    assert.deepEqual(f.writes(), []);
  }
  for (const [inner, outer] of [['closed', 'open'], [undefined, 'closed']]) {
    const f = fixture();
    f.rows.interactions = [{ status: outer, interaction: { ...f.rows.interactions[0], status: inner } }];
    await assert.rejects(f.hub.approveFirstPending(), /nothing_pending/);
    assert.deepEqual(f.writes(), []);
  }
});

test('replaced connection cannot feed, authorize, disconnect or receive the new server response', () => {
  const events = [];
  let respond;
  let id = 0;
  const { PersonaAgentExtensionAbility } = ark(adapter, 'PersonaAgentExtensionAbility', {
    ...sdk, createA2AServer() {
      const server = ++id;
      return { start() {}, stop() { events.push(['stop', server]); }, onAuth: data => data,
        onMessage(data, reply) { events.push([server, data]); respond = reply; } };
    }
  });
  const ability = new PersonaAgentExtensionAbility();
  ability.hub = fixture().hub;
  ability.context = {};
  ability.engine = { cancelAll() {} };
  const proxy = name => ({ sendData: data => events.push([name, data]), authorize: data => events.push([name, data]) });
  const first = proxy('first'), second = proxy('second');
  ability.onConnect({}, first);
  ability.onData(first, 'one');
  ability.onConnect({}, second);
  respond('late');
  ability.onData(first, 'stale');
  ability.onAuth(first, 'stale');
  ability.onDisconnect({}, first);
  ability.onData(second, 'two');
  respond('ok');
  assert.deepEqual(events, [[1, 'one'], ['stop', 1], [2, 'two'], ['second', 'ok']]);
});
