import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import * as actions from '../entry/src/main/ets/core/XiaoYiActions.ts';
import * as catalog from '../entry/src/main/ets/core/XiaoYiIntentCatalog.ts';
import * as routes from '../entry/src/main/ets/core/XiaoYiRoutes.ts';
import * as meetings from '../entry/src/main/ets/core/MeetingsBooking.ts';
import * as watches from '../entry/src/main/ets/core/AssistantWatches.ts';
import { evaluateInteractiveApprovalSafety } from '../entry/src/main/ets/core/XiaoYiInteractiveCardState.ts';
import { scopeKey } from '../entry/src/main/ets/core/Domain.ts';

const main = new URL('../entry/src/main/', import.meta.url);
const read = path => readFileSync(new URL(path, main), 'utf8');
registerHooks({
  resolve(specifier, ctx, next) {
    if (ctx.parentURL?.includes('/ets/core/') && /^\.\/\w+$/.test(specifier)) {
      return next(specifier + '.ts', ctx);
    }
    return next(specifier, ctx);
  }
});
const { approvalImpact } = await import('../entry/src/main/ets/core/ApprovalExplanation.ts');
const a2a = await import('../entry/src/main/ets/core/XiaoYiA2AEngine.ts');
const { XiaoYiA2AEngine, A2ATaskState: State } = a2a;

// Execute the actual ArkTS methods, not a second implementation of the dispatch policy.
// Only the SDK decorators, storage, network and ability launch are replaced by local doubles.
function ark(path, exports, dependencies = {}) {
  const source = read('ets/' + path + '.ets')
    .replace(/^import [^;]+;\n/gm, '').replace(/^export (default )?/gm, '')
    .replace(/^@InsightIntent(?:Entity|Entry)\(\{[\s\S]*?^\}\)\n/gm, '')
    .replace(/@ObservedV2\s*|@Trace\s+/g, '');
  const js = stripTypeScriptTypes(source, { mode: 'transform' });
  return new Function(...Object.keys(dependencies), `${js}\nreturn { ${exports} };`)(...Object.values(dependencies));
}
const { Wire, HubProfile } = ark('models/Wire', 'Wire, HubProfile');
const { intakeRoute, intakeAmount } = ark('models/HealthIntake', 'intakeRoute, intakeAmount', { Wire });
const compat = ark('models/TaskRouteCompat', 'taskAckRow, isRouteAbsenceFailure');
const screenLock = {};
class HttpFailure extends Error {
  constructor(status) { super('http_error'); this.status = status; }
}
class HubTransport {
  constructor(config) { this.config = config; }
  async request(path) {
    assert.equal(path, '/api/v1/managers');
    return JSON.stringify(HubTransport.roster);
  }
  close() {}
}
const service = ark('xiaoyi/HeadlessHubService', 'HeadlessHubService, HeadlessHubFailure', {
  ...actions, ...catalog, ...meetings, ...watches, ...routes, ...compat, Wire, HubProfile,
  intakeAmount, intakeRoute, screenLock, HttpFailure, HubTransport, EndpointConfig: class {}, scopeKey, approvalImpact, evaluateInteractiveApprovalSafety,
  util: { generateRandomUUID: () => 'op-1' }, LocalStore: class {}, CredentialVault: class {},
  loadAgentSetups: JSON.parse, setTimeout: (fn) => setTimeout(fn, 0)
});
const { HeadlessHubService, HeadlessHubFailure } = service;
const tr = key => key;
const { XiaoYiRuntimeContext } = ark('xiaoyi/XiaoYiRuntimeContext', 'XiaoYiRuntimeContext', { ...service, ...actions, tr });
const runtime = { ...service, ...actions, ...catalog, ...routes, tr, XiaoYiRuntimeContext,
  Strings: { bind() {} }, insightIntent: { AppIntentEntity: class {}, QueryType: { BY_PROPERTY: 1 } },
  InsightIntentEntryExecutor: class {} };
const entities = ark('xiaoyi/intents/PersonaIntentEntities',
  'okIntentResult, errorIntentResult, runPersonaIntent, PersonaMachineEntity, PersonaSessionEntity', runtime);
const profile = { id: 'home', manager: 'personal', baseUrl: 'https://example.com' };
const storageKey = 'xiaoyi:["home","personal"]:a2a-contexts';
const lockedReads = new Set(['CheckPersonaStatus', 'CheckNextMeeting', 'CheckSwarmStatus', 'QueryPersonaWatches']);
const samples = {
  AskPersona: { question: 'Hello' }, CheckPersonaStatus: {}, SendAgentTask: { prompt: 'Review' },
  ApproveFirstPending: {}, AddPersonaTodo: { title: 'Walk' }, LogPersonaWater: { amountMl: 250 },
  PushPersonaItem: { body: 'News', link: 'https://example.com/' }, StartPersonaRecording: {},
  OpenPersonaDestination: { destination: 'session', machine: 'm1', session: 's1' },
  SearchPersonaKnowledge: { query: 'Plan' }, QueryPersonaWatches: { status: 'active' },
  TogglePersonaWatch: { watchId: 'w1', action: 'pause' }, CheckNextMeeting: {},
  ManageMeetingJoin: { meetingId: 'e1', action: 'join' }, CheckSwarmStatus: {},
  QuickVoiceCapture: { content: 'Walk', target: 'todo' }
};
const executors = new Map();
for (const name of Object.keys(samples)) {
  const id = name + 'Intent';
  executors.set(name, ark('xiaoyi/intents/' + id, id, { ...runtime, ...entities })[id]);
}
function fixture() {
  const hub = new HeadlessHubService({});
  const store = new Map([['profiles', JSON.stringify({ active: 'home', profiles: [profile] })]]);
  const rows = {
    machines: [{ id: 'm1', name: 'Computer', online: true, manager: 'personal' }],
    sessions: [{ id: 's1', machine_id: 'm1', title: 'Private session', state: 'working', swarm: { present: true, active: true } }],
    interactions: [{ id: 'd1', kind: 'permission', tool_name: 'Read', tool_input: { file_path: '/workspace/notes.txt' }, summary: 'Private approval', status: 'open', machine_id: 'm1', session_id: 's1' }],
    watches: [{ id: 'w1', title: 'Private watch', status: 'active' }],
    events: [{ provider: 'zoom', event_id: 'e1', title: 'Private schedule', private: false,
      start: new Date(Date.now() + 300000).toISOString(), end: new Date(Date.now() + 3600000).toISOString() }]
  };
  const f = { hub, store, rows, locked: false, calls: [], launches: [], closed: 0 };
  screenLock.isScreenLocked = async () => f.locked;
  hub.local = { keys: (prefix, part) => [...store.keys()].filter(key => key.startsWith(prefix) && store.get(key).includes(part)),
    open() {}, close() { f.closed++; }, remove: key => store.delete(key), get: key => store.get(key) ?? '', put: (key, val) => store.set(key, val) };
  hub.effectiveLocale = () => 'en';
  hub.isRecordingModuleAllowed = async () => true;
  // Keep the real requestJson, including its last lock and cancellation check before transport.
  hub.openConnection = async (id, manager) => {
    const owner = await hub.loadActiveProfile(id);
    if (manager !== undefined) owner.manager = manager;
    return { profile: owner, scope: scopeKey({ groupId: owner.id, managerId: owner.manager }), host: 'example.com',
      transport: { close() {}, async request(path, method, body) {
        f.calls.push({ path, method, body, owner });
        if (f.respond) {
          const response = f.respond(path, method);
          if (response !== undefined) return JSON.stringify(response);
        }
        if (path.endsWith('/assistant')) return JSON.stringify({ main: 'main', main_machine_id: 'm1' });
        if (path.includes('/items?')) return JSON.stringify({ items: path.includes('after_seq')
          ? [{ seq: 1, role: 'assistant', kind: 'text', text: 'Private answer' }] : [] });
        if (path.includes('/meetings/upcoming')) return JSON.stringify({ events: rows.events });
        if (path.includes('/kb-search')) return JSON.stringify({ hits: [{ path: 'Private note' }] });
        if (path.endsWith('/tasks')) return JSON.stringify({ task: { id: 't1', title: 'Walk' } });
        if (path.endsWith('/pause')) return JSON.stringify({ watch: { ...rows.watches[0], status: 'paused' } });
        const key = path.split('?')[0].split('/').at(-1);
        return JSON.stringify({ [key]: rows[key] });
      } } };
  };
  XiaoYiRuntimeContext.get = () => ({ applicationInfo: { name: 'app' } });
  XiaoYiRuntimeContext.openHub = () => hub;
  f.run = name => f.execute(name, samples[name]);
  f.execute = (name, args) => {
    const intent = new (executors.get(name))();
    intent.context = { async startAbility(want) { f.launches.push(want); } };
    return Object.assign(intent, args).onExecute();
  };
  f.writes = () => f.calls.filter(c => c.method !== 'GET');
  return f;
}

test('profile, catalog, decorator, execute modes, schema and executor classes form a bijection', () => {
  const descriptors = catalog.XIAOYI_INTENT_CATALOG;
  const entries = JSON.parse(read('resources/base/profile/insight_intent.json')).insightIntentsSrcEntry;
  assert.equal(descriptors.length, 16);
  assert.deepEqual(descriptors.map(d => d.intentName).sort(), Object.keys(samples).sort());
  assert.deepEqual(entries.map(e => e.srcEntry).sort(), descriptors.map(d => d.srcEntry).sort());
  assert.deepEqual(readdirSync(new URL('ets/xiaoyi/intents/', main)).filter(n => n.endsWith('Intent.ets')).sort(),
    descriptors.map(d => d.intentName + 'Intent.ets').sort());
  for (const d of descriptors) {
    const src = read(d.srcEntry);
    assert.equal(d.srcEntry, `./ets/xiaoyi/intents/${d.intentName}Intent.ets`);
    for (const key of ['intentName', 'intentVersion', 'domain']) assert.ok(src.includes(`${key}: '${d[key]}'`));
    assert.deepEqual([...src.matchAll(/ExecuteMode\.UI_ABILITY_(\w+)/g)].map(m => m[1].toLowerCase()), d.executeModes);
    assert.equal(d.requiresUnlock, !lockedReads.has(d.intentName));
    assert.ok(src.includes(`runPersonaIntent('${d.intentName}',`));
    assert.match(src, /choices: \{ type: 'array', items: \{ type: 'string' \}/);
  }
});
for (const name of Object.keys(samples)) {
  test(`${name}: locked, unavailable, unlocked and unpaired execution`, async () => {
    const f = fixture();
    for (const state of [true, undefined, 'throw']) {
      screenLock.isScreenLocked = async () => { if (state === 'throw') throw new Error(); return state; };
      const { result } = await f.run(name);
      assert.equal(result.status, lockedReads.has(name) ? 'redacted' : 'needs_screen');
      assert.deepEqual(result.choices, []);
      assert.equal(result.machine + result.session + result.deepLinkUri, '');
      assert.doesNotMatch(JSON.stringify(result), /Private|personal|m1|s1/);
    }
    assert.deepEqual(f.calls, []);
    assert.deepEqual(f.launches, []);
    screenLock.isScreenLocked = async () => false;
    const response = await f.run(name);
    assert.equal(response.code, 0, JSON.stringify(response));
    assert.equal(response.result.status, name === 'CheckPersonaStatus' ? 'needs_screen' : 'ok');
    if (['OpenPersonaDestination', 'StartPersonaRecording'].includes(name)) {
      assert.equal(f.launches.length, 1);
      const route = routes.parseXiaoYiUri(f.launches[0].uri);
      assert.equal(route.profile, 'home');
      assert.equal(route.manager, 'personal');
      assert.equal(route.autoStart, name === 'StartPersonaRecording');
    } else if (lockedReads.has(name) || name === 'SearchPersonaKnowledge') assert.deepEqual(f.writes(), []);
    else assert.equal(f.writes().length, 1);
    XiaoYiRuntimeContext.openHub = () => { throw new HeadlessHubFailure('xiaoyi_not_paired'); };
    assert.equal((await f.run(name)).result.status, 'auth_required');
  });
}

test('duplicate names, missing targets, duplicate identities and foreign owners never dispatch', async () => {
  for (const [name, key, extra, params] of [
    ['SendAgentTask', 'machines', { id: 'm2' }, { machineName: 'Computer' }],
    ['SendAgentTask', 'machines', { id: 'm2' }, { machineName: 'Comp' }],
    ['SendAgentTask', 'machines', { id: 'm2' }],
    ['SendAgentTask', 'machines', { manager: 'other' }],
    ['SendAgentTask', 'sessions', { id: 's2' }],
    ['SendAgentTask', 'sessions', { id: 's2' }, { sessionName: 'Private session' }],
    ['SendAgentTask', 'sessions', { manager_id: 'other' }],
    ['OpenPersonaDestination', 'sessions', { manager: 'other' }],
    ['ApproveFirstPending', 'interactions', { id: 'd2' }],
    ['ApproveFirstPending', 'interactions', { interaction: { manager: 'other' } }],
    ['TogglePersonaWatch', 'watches', { id: 'w2' }, { watchId: '', watchName: 'Private watch' }],
    ['TogglePersonaWatch', 'watches', { id: 'w2' }, { watchId: '', watchName: 'Priv' }],
    ['TogglePersonaWatch', 'watches', { manager: 'other' }],
    ['ManageMeetingJoin', 'events', { event_id: 'e2' }, { meetingId: '', titleQuery: 'schedule' }],
    ['ManageMeetingJoin', 'events', { event_id: 'e3', start: new Date(Date.now() + 900000).toISOString() }, { meetingId: '' }],
    ['ManageMeetingJoin', 'events', { hub_id: 'foreign' }]
  ]) {
    const f = fixture();
    const items = f.rows[key];
    items.push({ ...items[0], ...extra });
    for (const order of [0, 1]) {
      if (order) items.reverse();
      const { result } = await f.execute(name, { ...samples[name], ...params });
      assert.equal(result.status, 'disambiguation', `${name} ${key}: ${JSON.stringify(result)}`);
      assert.ok(result.choices.length >= 2);
      assert.deepEqual(f.writes(), []);
      assert.deepEqual(f.launches, []);
    }
  }
});

test('no fallback to the first account; explicit profile and manager must agree', async () => {
  for (const profiles of [[profile, { ...profile, id: 'office' }], [profile, { ...profile, manager: 'other' }]]) {
    const f = fixture();
    f.store.set('profiles', JSON.stringify({ active: profiles[1].id === 'home' ? 'home' : 'missing', profiles }));
    for (const name of Object.keys(samples)) assert.equal((await f.run(name)).result.status, 'disambiguation', name);
    assert.deepEqual(f.calls, []);
    assert.deepEqual(f.launches, []);
  }
  const { hub } = fixture();
  for (const manager of ['', 'other']) {
    await assert.rejects(HeadlessHubService.prototype.openConnection.call(hub, 'home', manager), /xiaoyi_ambiguous/);
  }
});

test('late lock gates transport and entity queries, and suppresses private receipts', async () => {
  for (const name of ['SendAgentTask', 'ApproveFirstPending', 'ManageMeetingJoin', 'TogglePersonaWatch', 'LogPersonaWater', 'AskPersona']) {
    const f = fixture();
    f.respond = () => { f.locked = true; };
    assert.equal((await f.run(name)).result.status, 'needs_screen', name);
    assert.deepEqual(f.writes(), []);
  }
  const f = fixture();
  f.respond = () => { f.locked = true; };
  assert.equal((await f.run('AddPersonaTodo')).result.status, 'redacted');
  assert.equal(f.writes().length, 1);
  assert.deepEqual(await new entities.PersonaMachineEntity().onQueryEntity({}), []);
  assert.deepEqual(await new entities.PersonaSessionEntity().onQueryEntity({}), []);
  for (const result of [await f.hub.checkStatus(), await f.hub.queryWatches(), await f.hub.checkNextMeeting(), await f.hub.checkSwarmStatus()]) {
    assert.doesNotMatch(JSON.stringify(result), /Private |machine=m1|session=s1/);
  }
  await assert.rejects(f.hub.approveFirstPending(false), /unlock_required/);
});

test('unsafe parameters, malformed routes and coercible values cannot initiate a side effect', async () => {
  const invalid = {
    AskPersona: [{ question: {} }, { question: '\u0000' }, { question: 'x'.repeat(8001) }],
    SendAgentTask: [{ newSession: 'false' }, { machineName: '..' }, { sessionName: 'x\n' }, { prompt: 1 }, { prompt: 'x'.repeat(8001) }],
    AddPersonaTodo: [{ title: 1 }, { title: ' '.repeat(513) }, { notes: 'x'.repeat(8001) }],
    LogPersonaWater: [0, -1, 3001, NaN, Infinity, null, '10', [1]].map(amountMl => ({ amountMl })),
    PushPersonaItem: [{ body: 'x'.repeat(8001) }, ...['file:///a', 'https://name@example.com', 'https://example.com:99999', 'javascript:x'].map(link => ({ link }))],
    OpenPersonaDestination: [{ destination: 'bad' }, { machine: {} }, { session: '' }, { machine: '../a' }, { destination: 'assistant' }],
    SearchPersonaKnowledge: [{ query: false }, { query: '\ud800' }, { query: 'x'.repeat(1025) }],
    QueryPersonaWatches: [{ status: 'active&all=1' }, { status: {} }],
    TogglePersonaWatch: [{ action: false }, { watchName: 'other' }, { action: '' }, { action: 'delete' }],
    ManageMeetingJoin: [{ action: '' }, { action: 'cancel' }, { meetingId: [] }, { titleQuery: 'other' }],
    QuickVoiceCapture: [{ target: 'send' }, { content: 'x'.repeat(241) }, { notes: {} }, { content: 'a\0b' }]
  };
  for (const [name, cases] of Object.entries(invalid)) {
    for (const args of cases) {
      const f = fixture();
      const { result } = await f.execute(name, { ...samples[name], ...args });
      assert.ok(['error', 'needs_screen'].includes(result.status), `${name}: ${JSON.stringify(result)}`);
      assert.deepEqual(f.writes(), []);
      assert.deepEqual(f.launches, []);
    }
  }
  assert.equal(routes.parseXiaoYiUri('persona://open?dest=agents&profile=a&profile=b'), undefined);
});

test('blocked approval, disabled recording, scoped context expiry and failed baselines never retry against main', async () => {
  const f = fixture();
  f.rows.interactions[0].command = 'sudo example';
  assert.equal((await f.run('ApproveFirstPending')).result.status, 'needs_screen');
  f.hub.isRecordingModuleAllowed = async () => false;
  assert.equal((await f.run('StartPersonaRecording')).result.status, 'error');
  assert.deepEqual(f.launches, []);
  for (const updatedAt of [0, Date.now() - 86400001, Date.now() + 60000]) {
    f.store.set(storageKey, JSON.stringify({ ctx: { machineId: 'm1', sessionId: 'old', updatedAt } }));
    await assert.rejects(f.hub.askPersona('test', { contextId: 'ctx' }), /needs_screen/);
  }
  await f.hub.setContextConversation('ctx', 'm1', 'old');
  f.respond = path => { if (path.includes('/old/')) throw new HttpFailure(404); };
  await assert.rejects(f.hub.askPersona('test', { contextId: 'ctx' }), /needs_screen/);
  assert.deepEqual(f.writes(), []);
  assert.ok(!f.calls.some(c => c.path.endsWith('/assistant')));
  f.respond = (path, method) => {
    if (method === 'POST') f.store.set('profiles', JSON.stringify({ active: 'work', profiles: [{ ...profile, id: 'work' }] }));
  };
  await f.hub.askPersona('test', { contextId: 'ctx' });
  assert.equal(f.writes()[0].path, '/api/v1/sessions/m1/old/messages');
  await assert.rejects(f.hub.getContextConversation('ctx'), /needs_screen/);
  const restart = fixture();
  restart.hub.local = f.hub.local;
  await assert.rejects(restart.hub.askPersona('follow-up', { contextId: 'ctx' }), /needs_screen/);
  assert.deepEqual(restart.calls, []);
  await assert.rejects(f.hub.askPersona('test', { contextId: 'ctx' }), /needs_screen/);
  assert.equal(f.writes().length, 1);
});

function sink() {
  return { states: [], parts: [], updateStatus(id, state) { this.states.push([id, state]); },
    addArtifact(id, artifact) { this.parts.push({ id, artifact }); } };
}
const request = (taskId, userInput, contextId = 'ctx') => ({ taskId, userInput, contextId, parts: [], locale: 'en' });

test('A2A dispatch, choice handoff, malformed and replayed turns, and lock classification', async () => {
  const f = fixture();
  const engine = new XiaoYiA2AEngine({ isDeviceLocked: () => f.hub.isDeviceLocked(), formatError: e => e.message,
    sendAgentTask: (text, machine, session, cancel) => f.hub.sendAgentTask(text, machine, session, false, cancel),
    addTodo: title => f.hub.addTodo(title), checkStatus: () => f.hub.checkStatus() });
  f.rows.sessions.push({ ...f.rows.sessions[0], id: 's2' });
  const output = sink();
  await engine.handleMethod('Execute', request('choice', 'send to agent: review'), output);
  assert.deepEqual(output.states.map(s => s[1]), [State.SUBMITTED, State.WORKING, State.INPUT_REQUIRED]);
  assert.deepEqual(output.parts[0].artifact.metadata.choices, ['s1', 's2']);
  assert.deepEqual(f.writes(), []);
  const turn = { ...request('first', 'add todo: walk'), messageId: 'msg-1' };
  await engine.handleMethod('Execute', turn, output);
  assert.deepEqual(output.states.at(-1), ['first', State.COMPLETED]);
  for (const req of [turn, { ...turn, taskId: 'repeat' }, request('constructor', 'add todo: walk'),
    request('x', 'add todo: walk', '__proto__'), request('y', 'a'.repeat(8001)),
    { ...request('z', 'add todo: walk'), parts: [{ text: 42 }] }]) {
    await engine.handleMethod('Execute', req, output);
    assert.equal(output.states.at(-1)[1], State.REJECTED);
  }
  f.locked = true;
  for (const text of ['Hello', 'approve', 'add todo: walk', 'log water', 'send to agent: review', 'start recording', 'voice note: review', 'join meeting', 'search knowledge: note']) {
    await engine.handleMethod('Execute', request('lock-' + output.states.length, text), output);
    assert.equal(output.states.at(-1)[1], State.REJECTED, text);
  }
  const safe = sink();
  await engine.handleMethod('Execute', request('status', 'check status'), safe);
  assert.doesNotMatch(JSON.stringify(safe), /Private|m1|s1/);
  assert.equal(f.writes().length, 1);
});

test('A2A cancel belongs to one live turn and context; late callbacks cannot affect another task', async () => {
  let release, late, started;
  const ready = new Promise(resolve => { started = resolve; });
  const pending = new Promise(resolve => { release = resolve; });
  const engine = new XiaoYiA2AEngine({ isDeviceLocked: async () => false, formatError: e => e.message,
    async askPersona(text, session, machine, progress, cancelled, target, contextId) {
      assert.equal(contextId, 'ctx');
      late = progress;
      started();
      await pending;
      assert.ok(cancelled());
      progress('late', true);
      return { answer: 'late', machineId: 'm1', sessionId: 'main', pending: false, askUserPrompt: '' };
    } });
  const out = sink();
  const req = request('live', 'Hello');
  const running = engine.handleMethod('Execute', req, out);
  await ready;
  for (const [method, msg] of [['Cancel', { ...req, contextId: 'other' }], ['Cancel', { ...req, taskId: 'unknown' }],
    ['Execute', req], ['Execute', { ...req, taskId: 'other' }]]) {
    const rejected = sink();
    await engine.handleMethod(method, msg, rejected);
    assert.equal(rejected.states.at(-1)[1], State.REJECTED);
  }
  await engine.handleMethod('Cancel', req, out);
  release();
  await running;
  late('after completion', true);
  assert.deepEqual(out.states.map(s => s[1]), [State.SUBMITTED, State.WORKING, State.CANCELED]);
  assert.deepEqual(out.parts, []);
});


test('an unbound legacy profile requires a unique authenticated manager, not a convenient default', async () => {
  const { hub, store } = fixture();
  store.set('profiles', JSON.stringify({ active: 'home', profiles: [{ ...profile, manager: '' }] }));
  hub.vault = { async get() { return 'fixture'; } };
  const open = () => HeadlessHubService.prototype.openConnection.call(hub);
  HubTransport.roster = { default: 'one', managers: [{ id: 'one' }, { id: 'two' }] };
  await assert.rejects(open(), e => e.code === 'xiaoyi_ambiguous' && e.choices.join() === 'one,two');
  HubTransport.roster = { default: 'other', managers: [{ id: 'one' }] };
  await assert.rejects(open(), /needs_screen/);
  HubTransport.roster = { default: 'one', managers: [{ id: 'one' }] };
  assert.equal((await open()).scope, '["home","one"]');
});

test('API 26 adapter verifies the current task, message owner, role and terminal state before routing', async () => {
  const { PersonaAgentExtensionAbility } = ark('xiaoyi/agent/PersonaAgentExtensionAbility', 'PersonaAgentExtensionAbility', {
    ...a2a, util: { generateRandomUUID: () => 'fresh' }, AgentExtensionAbility: class {}, Role: { USER: 'user' }, TaskState: State
  });
  const agent = new PersonaAgentExtensionAbility();
  const received = [];
  agent.hub = fixture().hub;
  agent.server = {};
  agent.engine = { async handleMethod(method, req) { received.push([method, req]); } };
  const task = { id: 't', contextId: 'c', status: { state: State.WORKING } };
  const message = { taskId: 't', contextId: 'c', role: 'user', messageId: 'one', parts: [{ text: 'Hello' }] };
  const dispatch = (current, override, method = 'Execute') => agent.handleA2ARequest(method, {
    getTaskId: () => 't', getContextId: () => 'c', getCurrentTask: () => current,
    getMessage: () => ({ ...message, ...override }), getUserInput: () => 'Hello'
  });
  for (const state of [State.COMPLETED, State.CANCELED, State.FAILED, State.REJECTED]) dispatch({ ...task, status: { state } });
  dispatch({ ...task, id: 'other' });
  dispatch({ ...task, contextId: 'foreign' });
  for (const invalid of [{ taskId: 'other' }, { contextId: 'other' }, { role: 'agent' }, { messageId: '__proto__' },
    { parts: [{ raw: 'binary' }] }, { parts: Array(33).fill({ text: 'Hello' }) }]) dispatch(task, invalid);
  assert.deepEqual(received, []);
  dispatch(task);
  dispatch(task, {}, 'Cancel');
  assert.deepEqual(received.map(([method, r]) => [method, r.taskId, r.contextId, r.messageId]),
    [['Execute', 't', 'c', 'one'], ['Cancel', 't', 'c', undefined]]);
  const initial = { getTaskId: () => undefined, getContextId: () => 'c', getCurrentTask: () => undefined,
    getMessage: () => ({ role: 'user', messageId: 'two', parts: [{ text: 'Hello' }] }), getUserInput: () => 'Hello' };
  agent.handleA2ARequest('Execute', initial);
  agent.handleA2ARequest('Cancel', initial);
  assert.equal(received.length, 3);
  assert.equal(received[2][1].taskId, 'fresh');
});

test('A2A never downgrades a bad lock probe, oversized payload, invalid amount or mixed command', async () => {
  let calls = 0;
  const bridge = { formatError: e => e.message, async logWater() { calls++; }, async addTodo() { calls++; }, async askPersona() { calls++; } };
  const engine = new XiaoYiA2AEngine(bridge);
  for (const probe of [undefined, async () => undefined, async () => { throw new Error('unknown'); }]) {
    bridge.isDeviceLocked = probe;
    const out = sink();
    await new XiaoYiA2AEngine(bridge).handleMethod('Execute', request('lock', 'add todo: walk'), out);
    assert.equal(out.states.at(-1)[1], State.REJECTED);
  }
  bridge.isDeviceLocked = async () => false;
  let index = 0;
  for (const parts of [[{ url: 'javascript:void(0)' }], [{ text: 'add todo: different' }], [{ data: { input: 'x'.repeat(1501) } }],
    [{ text: 'add todo: walk', filename: 'extra.txt' }], Array(33).fill({ text: 'a' })]) {
    const out = sink();
    await engine.handleMethod('Execute', { ...request(`bad-${index++}`, 'add todo: walk'), parts }, out);
    assert.equal(out.states.at(-1)[1], State.REJECTED);
  }
  for (const text of ['log water -1', 'log water 3001', 'log water NaN', 'log water 200 then 300']) {
    const out = sink();
    await engine.handleMethod('Execute', request(`amount-${index++}`, text), out);
    assert.equal(out.states.at(-1)[1], State.INPUT_REQUIRED);
  }
  assert.equal(calls, 0);
});


test('a fresh message can answer an unexpired question, but cannot replay it or route the reply as a command', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 1000 });
  const calls = [];
  let binding;
  const engine = new XiaoYiA2AEngine({
    isDeviceLocked: async () => false, formatError: err => err.message,
    async getContextConversation() { return binding; },
    async setContextConversation(context, machineId, sessionId) { binding = { machineId, sessionId }; },
    async askPersona(text, session, machine) {
      calls.push([text, session, machine]);
      return { machineId: 'm1', sessionId: 'main', answer: '', askUserPrompt: 'What next?', deepLinkUri: '' };
    }
  });
  const run = async (messageId, context = 'ctx') => {
    const out = sink();
    await engine.handleMethod('Execute', { ...request('turn', messageId === 'a' ? 'Hello' : 'log water', context), messageId }, out);
    return out.states.at(-1)[1];
  };
  assert.equal(await run('a'), State.INPUT_REQUIRED);
  assert.equal(await run('a'), State.REJECTED);
  assert.equal(await run('b', 'other'), State.REJECTED);
  assert.equal(await run('b'), State.INPUT_REQUIRED);
  t.mock.timers.tick(600001);
  assert.equal(await run('c'), State.REJECTED);
  assert.deepEqual(calls, [['Hello', '', ''], ['log water', 'main', 'm1']]);
});


test('changing account during selection blocks the write, and approval cards never select among duplicates', async () => {
  const f = fixture();
  f.respond = path => {
    if (path.endsWith('/sessions')) {
      f.store.set('profiles', JSON.stringify({ active: 'office', profiles: [{ ...profile, id: 'office' }] }));
    }
  };
  assert.equal((await f.run('SendAgentTask')).result.status, 'needs_screen');
  assert.deepEqual(f.writes(), []);
  const second = fixture();
  second.rows.interactions.push({ ...second.rows.interactions[0], id: 'd2' });
  const out = sink();
  await new XiaoYiA2AEngine({ isDeviceLocked: async () => false, formatError: e => e.message,
    checkStatus: () => second.hub.checkStatus() }).handleMethod('Execute', request('review', 'approve'), out);
  assert.equal(out.states.at(-1)[1], State.INPUT_REQUIRED);
  assert.deepEqual(out.parts[0].artifact.metadata.choices, ['d1', 'd2']);
  assert.doesNotMatch(JSON.stringify(out), /canApproveInline|decisionId|Private approval/);
});


test('approval uses canonical tool arguments and never auto-approves unknown or privileged operations', async () => {
  for (const tool_input of [{ command: 'sudo example' }, { cmd: ['sudo', 'example'] }, { command: {} }, null]) {
    const f = fixture();
    Object.assign(f.rows.interactions[0], { tool_name: 'Bash', tool_input, summary: 'Check status' });
    assert.equal((await f.run('ApproveFirstPending')).result.status, 'needs_screen');
    assert.deepEqual(f.writes(), []);
  }
});

test('unrelated foreign machines do not prevent explicit selection; meeting titles are not path segments', async () => {
  const f = fixture();
  f.rows.machines.push({ id: 'm2', name: 'Other', manager: 'other', online: true });
  assert.equal((await f.execute('SendAgentTask', { prompt: 'Review', machineName: 'm1' })).result.status, 'ok');
  assert.equal(f.writes()[0].path, '/api/v1/sessions/m1/s1/messages');
  f.rows.events[0].title = 'Design/QA sync';
  assert.equal((await f.execute('ManageMeetingJoin', { titleQuery: 'Design/QA' })).result.status, 'ok');
});

test('a delayed scoped receipt cannot navigate a different active workspace or inject its draft', () => {
  const src = read('ets/pages/IndexRouteHelpers.ets');
  const body = src.slice(src.indexOf('export function dispatchXiaoYiRoute('), src.indexOf('export interface IndexContinuationHost'));
  const dispatch = new Function('Wire', stripTypeScriptTypes(body.replace('export ', '')) + ';return dispatchXiaoYiRoute;')(Wire);
  for (const dest of ['agents', 'todos', 'share', 'recording', 'watches', 'knowledge']) {
    for (const [profile, manager] of [['elsewhere', 'personal'], ['home', 'other'], ['', 'other']]) {
      const route = JSON.stringify({ dest, profile, manager, text: 'Private' });
      const model = { pendingXiaoYiRoute: route, ready: true, profile: { id: 'home', manager: 'personal' }, scope: () => 'ok' };
      dispatch({ model, navigationRestoredScope: 'ok', closeOverlays: () => assert.fail('navigated') });
      assert.equal(model.pendingXiaoYiRoute, '');
    }
  }
});

test('a locked cancellation interrupts only the originally dispatched conversation', async () => {
  const f = fixture();
  let cancel = false;
  f.respond = (path, method) => {
    if (method === 'POST' && path.endsWith('/messages')) {
      cancel = true;
      f.locked = true;
    }
  };
  await assert.rejects(f.hub.askPersona('Hello', { isCancelled: () => cancel }), /unlock_required/);
  assert.deepEqual(f.writes().map(c => c.path), ['/api/v1/sessions/m1/main/messages', '/api/v1/sessions/m1/main/interrupt']);
});

test('production A2A bridge accepts only fresh, exact, scope-bound choice replies and revokes pending choices on Cancel', async () => {
  const { HeadlessA2ABridge } = ark('xiaoyi/agent/PersonaAgentExtensionAbility', 'HeadlessA2ABridge', {
    ...runtime, ...a2a, AgentExtensionAbility: class {}
  });
  for (const mode of ['session', 'meeting', 'switch', 'cancel', 'stale', 'invalid']) {
    const f = fixture();
    const engine = new XiaoYiA2AEngine(new HeadlessA2ABridge(f.hub));
    f.rows.sessions.push({ ...f.rows.sessions[0], id: 's2' });
    f.rows.events.push({ ...f.rows.events[0], event_id: 'e2' });
    const out = sink();
    const initial = { ...request('choice', mode === 'meeting' ? 'join meeting schedule' : 'Send to agent: Review'), messageId: 'a' };
    await engine.handleMethod('Execute', initial, out);
    assert.equal(out.states.at(-1)[1], State.INPUT_REQUIRED);
    assert.deepEqual(f.writes(), []);
    if (mode === 'switch') f.store.set('profiles', JSON.stringify({ active: 'office', profiles: [{ ...profile, id: 'office' }] }));
    if (mode === 'stale') f.rows.sessions = [{ ...f.rows.sessions[0], id: 's22' }];
    if (mode === 'cancel') await engine.handleMethod('Cancel', initial, out);
    const id = mode === 'meeting' ? 'e2' : mode === 'invalid' ? 'log water' : 's2';
    await engine.handleMethod('Execute', { ...request('choice', id), messageId: 'b', continuation: true }, out);
    const ok = mode === 'session' || mode === 'meeting';
    assert.equal(out.states.at(-1)[1], ok ? State.COMPLETED : State.REJECTED, mode);
    assert.equal(f.writes().length, ok ? 1 : 0, mode);
    if (mode === 'session') {
      assert.equal(f.writes()[0].path, '/api/v1/sessions/m1/s2/messages');
      assert.equal(JSON.parse(f.writes()[0].body).text, 'Review');
    }
    if (mode === 'meeting') assert.equal(JSON.parse(f.writes()[0].body).event_id, 'e2');
  }
});
