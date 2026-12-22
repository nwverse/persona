import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers, testFixture, waitForRequest } from './support/test-resources.mjs';

// Keep Wave 99's client platform mocks, but load the real feed and its dependencies.
registerHooks({
  resolve(specifier, context, next) {
    if (/\/(Assistant(Feed|FeedActions|PlanController|TodoController|Receipt)|BriefRowActions)\.ets$/.test(context.parentURL) && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const models = new URL('../entry/src/main/ets/models/', import.meta.url);
const source = name => readFileSync(new URL(`${name}.ets`, models), 'utf8');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);
const createFeed = testFixture(AssistantFeedModel, feed => feed.close());

// Fingerprint declarations, not bodies. Include multiline parameters, defaults, static methods,
// getters and non-traced properties. Keep the baseline independent of Git history on shallow CI.
function declarations(text) {
  const trace = text.match(/^  @Trace .+$/gm) ?? [];
  const api = [];
  for (const [, name, body] of text.matchAll(/^export class (\w+) \{\n([\s\S]*?)^\}/gm)) {
    for (const match of body.matchAll(/^  (?!private |@Trace )(?:(?:readonly )?\w+\??: [^\n]+|(?:(?:static|async|get|set) )*\w+\([\s\S]*?\)(?::[^\n{]+)?\s*\{)/gm)) {
      api.push(`${name}.${match[0].trim().replace(/\s+/g, ' ')}`);
    }
  }
  const exports = text.match(/^export (?:type \{[^}]+\}|\{[^}]+\}|interface \w+ \{[^}]+\}|function \w+\([\s\S]*?\): [^{]+\{|(?:class|const) .+)/gm);
  return [trace, api, exports].map(rows => [rows.length, createHash('sha256').update(rows.join('\n')).digest('hex')]);
}

test('Wave 100: observable façades retain every Wave 99 trace, public declaration and export', () => {
  const client = source('ClientModel'), feed = source('AssistantFeed');
  assert.ok(client.trimEnd().split('\n').length < 6000);
  assert.ok(feed.trimEnd().split('\n').length < 2000);
  assert.match(client, /@ObservedV2\s+export class ClientModel/);
  assert.match(feed, /@ObservedV2\s+export class AssistantFeedModel/);
  assert.deepEqual(declarations(client), [
    [213, '0b49cecb71fa7f7ebd01a292e1c012cd4f54b085effcda4b5aa385b18e00f3d7'],
    [446, '5fb40ae6d3c7c0cfc4c556d5a5f258c100f34fccdb9c5a83efd46a319e7db6ee'],
    [6, '2cb024e78ef1fae85bdba27cc4d2f9522e75a6e7942e7b4a2f61d5d91799966f']
  ]);
  assert.deepEqual(declarations(feed), [
    [77, '33a3352fa725f2f033306238c231c3683ac39f6aa4e97b3e8726d900398ca762'],
    [114, '2c8dfc2eae6041778285f374b5804657a9bc65bad228b423e3f6624736f0f617'],
    [13, 'a5d7a8a35124685a8fbedbc8481b8deb79f654c8da65fc5adfbd31281f4998ea']
  ]);
});

test('Wave 100: typed hosts use only arrow properties, delegates load without value-importing the owner', async () => {
  const client = createClient(), feed = createFeed();
  for (const [model, file, field, controller, methods] of [
    [client, 'ClientModel', 'interactions', 'ClientInteractionController', ['answer', 'refreshDecisions', 'markQuestionAnswersRead']],
    [client, 'ClientModel', 'messaging', 'ClientMessagingController', ['updateDraft', 'dispatchMessage', 'queueOfflineMessage']],
    [client, 'ClientModel', 'resources', 'ClientResourceController', ['listResources', 'saveResource', 'searchKnowledge']],
    [feed, 'AssistantFeed', 'planController', 'AssistantPlanController', ['previewPlanPermissions', 'startPlan', 'refreshPlan']],
    [feed, 'AssistantFeed', 'todoController', 'AssistantTodoController', ['retryReceipt', 'answerTodoDecision', 'setTodoDoneFromTray']]
  ]) {
    const module = await import(new URL(`${controller}.ets`, models));
    assert.ok(model[field] instanceof module[controller]);
    for (const method of methods) {
      assert.match(source(file), new RegExp(` ${method}\\([^{}]*?\\{\\s+(?:return )?this\\.${field}\\.${method}\\(`));
    }
    const code = source(controller);
    assert.match(code, new RegExp(`import type \\{ ${file === 'ClientModel' ? file : 'AssistantFeedModel'}\\b`));
    assert.doesNotMatch(code, /^(?:import (?!type )[^;]+ from '\.\/(?:ClientModel|AssistantFeed)'|.*@Trace |.*from '.*\/(?:components|pages)\/)/m);
    const host = source(file === 'ClientModel' ? controller : 'AssistantFeedActions');
    const contract = host.match(/export interface \w+Host \{\n([\s\S]+?)\n\}/)?.[1];
    assert.ok(contract, controller);
    for (const line of contract.split('\n')) assert.match(line, /^  \w+: \(.*\) => .+;$/);
  }
});

function clientWith(repository) {
  const model = createClient();
  model.profile = new HubProfile('workspace', '', 'https://example.com/');
  model.profile.manager = 'work';
  model.connected = true;
  model.selected = new ResourceRow('thread', 'Conversation', 'conversation');
  model.selected.manager = 'work';
  model.selected.machine = 'computer';
  model.repository = repository;
  model.canApprove = () => true;
  model.operationBlocked = () => false;
  model.features = ['permissions.task-plan-preview'];
  return model;
}

test('Wave 100: stale decisions, delegated answers and question reads do not publish into a new repository', async () => {
  const decisions = Promise.withResolvers(), answer = Promise.withResolvers(), reads = Promise.withResolvers();
  const client = clientWith({ decisions: () => decisions.promise, reanswer: () => answer.promise, call: () => reads.promise });
  const snapshot = client.refreshDecisions();
  const changed = client.reanswerDelegated({ id: 'question', interactionId: 'question', manager: 'work' }, { Q: 'yes' });
  const loaded = client.loadQuestionReads();
  client.repository = {};
  client.pendingDecisions = [{ id: 'current' }];
  client.error = 'current';
  decisions.resolve([]);
  answer.resolve({});
  reads.resolve({ ids: ['old'] });
  await Promise.all([snapshot, loaded]);
  assert.equal(await changed, 'delegate_error_offline');
  assert.equal(client.reansweredFor('question'), undefined);
  assert.deepEqual(client.pendingDecisions, [{ id: 'current' }]);
  assert.equal(client.questionReadsRevision, 0);
  assert.equal(client.questionReadsFor().loaded, false);
  assert.equal(client.error, 'current');
});

test('Wave 100: late interaction and resource failures cannot replace a new scope’s error', async () => {
  const pending = Promise.withResolvers();
  const client = clientWith({ decisions: () => pending.promise, knowledge: () => pending.promise });
  const work = [client.refreshDecisions(), client.searchKnowledge('topic')];
  client.profile.manager = 'other';
  client.error = 'active';
  pending.reject(new Error('old_error'));
  await Promise.all(work);
  assert.equal(client.error, 'active');
  assert.equal(client.pendingSignalsRev, 0);
});

test('Wave 100: superseded list promises cannot overwrite or retire a newer phone read', async () => {
  const old = Promise.withResolvers(), active = Promise.withResolvers();
  const client = clientWith({ todos: () => old.promise });
  const first = client.refreshTodosSnapshot();
  let attempts = 0;
  client.repository = { todos: () => { attempts++; return active.promise; } };
  const next = client.refreshTodosSnapshot();
  old.resolve([new ResourceRow('stale', '', 'todo')]);
  assert.deepEqual(await first, []);
  const shared = client.refreshTodosSnapshot();
  assert.equal(attempts, 1);
  active.resolve([new ResourceRow('current', '', 'todo')]);
  await Promise.all([next, shared]);
  assert.equal(client.todos[0].id, 'current');
});

test('Wave 100: offline queue completion preserves the next generation’s draft, queue and busy state', async () => {
  const pending = Promise.withResolvers();
  const client = clientWith({});
  client.canCompose = () => true;
  client.draft = 'same draft';
  client.offlineOutbox = { stage: () => pending.promise, loadChat: async () => ({ items: [], optIn: false }) };
  const queued = client.queueOfflineMessage(client.draft);
  assert.equal(client.offlineQueueBusy, true);
  client.generation++;
  client.offlineQueueItems = [{ id: 'new' }];
  pending.resolve();
  await queued;
  assert.equal(client.draft, 'same draft');
  assert.deepEqual(client.offlineQueueItems, [{ id: 'new' }]);
  assert.equal(client.offlineQueueBusy, true);
});

const plan = { id: 'p', conversation: 'thread', state: 'open', tasks: [{ title: 'Review', permission: 'auto' }] };
const permission = { requested: 'auto', revision: 'r1', reason: 'unverified', owner_confirmable: true };
async function openFeed(call) {
  const client = clientWith({ call });
  const feed = createFeed();
  await feed.open(client, client.selected, false);
  feed.plans = { p: plan };
  feed.freshPlanIds = ['p'];
  return { feed, client };
}

test('Wave 100: permission start requires the confirmed revision through final dispatch admission', async () => {
  const started = Promise.withResolvers(), reply = Promise.withResolvers();
  const { feed } = await openFeed(async (path, method, body, op, admit) => {
    if (path.endsWith('/permission-preview')) return { permissions: [permission] };
    if (path.endsWith('/permission-start')) {
      started.resolve({ body, admit });
      return reply.promise;
    }
    return { plan };
  });
  assert.equal(await feed.previewPlanPermissions('p'), true);
  const permissions = feed.planPermissionPreview('p').permissions;
  const start = () => feed.startPlan('p', false, undefined, JSON.stringify(plan), permissions, false, [0]);
  feed.setPlanOwnerConfirmed('p', 0, 'older');
  assert.equal(await start(), false);
  assert.equal(feed.planActionError('p'), 'request_updated');
  feed.setPlanOwnerConfirmed('p', 0, 'r1');
  const work = start();
  await waitForRequest(started.promise, work);
  const { body, admit } = await started.promise;
  assert.deepEqual(body.confirm_unverified, [0]);
  assert.equal(admit(), true);
  assert.equal(feed.planBusy('p'), true);
  feed.clearPlanOwnerConfirmed('p');
  assert.equal(admit(), false);
  reply.reject(new Error('request_updated'));
  assert.equal(await work, false);
  assert.equal(feed.planBusy('p'), false);
});

test('Wave 100: an older failed detail read or preview cannot erase the latest plan and confirmation', async () => {
  const first = Promise.withResolvers(), preview = Promise.withResolvers();
  let reads = 0, previews = 0;
  const { feed } = await openFeed(async path => {
    if (path.endsWith('/permission-preview')) return ++previews === 1 ? preview.promise : { permissions: [permission] };
    return ++reads === 1 ? first.promise : { plan };
  });
  const old = feed.refreshPlan('p'), oldPreview = feed.previewPlanPermissions('p');
  assert.equal(await feed.refreshPlan('p'), true);
  assert.equal(await feed.previewPlanPermissions('p'), true);
  feed.setPlanOwnerConfirmed('p', 0, 'r1');
  first.reject(new Error('stale'));
  preview.reject(new Error('stale'));
  assert.deepEqual(await Promise.all([old, oldPreview]), [false, false]);
  assert.equal(feed.planIsFresh('p'), true);
  assert.equal(feed.error, '');
  assert.deepEqual(feed.planPermissionErrors, {});
  assert.deepEqual(feed.planOwnerConfirmedFor('p'), { 0: 'r1' });
});

test('Wave 100: old todo rejection and preview cannot clear the same keys after reopening', async () => {
  const old = Promise.withResolvers(), active = Promise.withResolvers();
  const { feed, client } = await openFeed(() => old.promise);
  const writes = [feed.setTodoDoneFromTray('p', true), feed.previewPlanPermissions('p')];
  client.generation++;
  client.repository = { call: (path, method) => method === 'PATCH' ? active.promise : Promise.resolve({ todos: [] }) };
  await feed.open(client, client.selected, false);
  const current = feed.setTodoDoneFromTray('p', false);
  assert.equal(await feed.setTodoDoneFromTray('p', true), false);
  old.reject(new Error('stale'));
  assert.deepEqual(await Promise.all(writes), [false, false]);
  assert.deepEqual(feed.busyKeys, ['todo:p']);
  assert.equal(feed.todoError, '');
  assert.deepEqual(feed.planPermissionErrors, {});
  active.resolve({});
  assert.equal(await current, true);
  assert.deepEqual(feed.busyKeys, []);
});

test('Wave 100: an uncertain permission start blocks only that plan until reconciliation or reopen', async () => {
  let blocked = false;
  const { feed, client } = await openFeed(async path => {
    if (path.endsWith('/permission-preview')) return { permissions: [permission] };
    if (path.endsWith('/permission-start')) {
      blocked = true;
      throw Object.assign(new Error('lost_ack'), { resultUnknown: true });
    }
    return path.includes('/todos') ? { todos: [] } : { plan };
  });
  client.operationBlocked = path => blocked && path.endsWith('/permission-start');
  await feed.previewPlanPermissions('p');
  feed.setPlanOwnerConfirmed('p', 0, 'r1');
  assert.equal(await feed.startPlan('p', false, undefined, JSON.stringify(plan), [permission], false, [0]), false);
  blocked = false;
  assert.deepEqual(feed.uncertainKeys, ['/api/v1/task-plans/p/permission-start']);
  assert.equal(feed.planCanStart('p'), false);
  assert.equal(await feed.setTodoDoneFromTray('p', true), true);
  assert.equal(await feed.refreshPlan('p'), true);
  assert.deepEqual(feed.uncertainKeys, []);
  assert.equal(feed.planCanStart('p'), true);
});

test('Wave 100: a reconnect cannot duplicate an in-flight create for the same scope and title', async () => {
  const pending = Promise.withResolvers();
  const client = clientWith({ call: () => pending.promise });
  const create = client.createTodoFromText('Read notes');
  client.generation++;
  let attempts = 0;
  client.repository = { call: async () => { attempts++; }, todos: async () => [] };
  assert.equal(await client.createTodoFromText('Read notes'), false);
  assert.equal(attempts, 0);
  pending.resolve({});
  assert.equal(await create, true);
  assert.equal(client.todoRead.change, 0);
  assert.equal(await client.createTodoFromText('Read notes'), true);
  assert.equal(attempts, 1);
});

test('Wave 100: delegated cards and reanswers are scoped even if manager-local IDs collide', async () => {
  let writes = 0;
  const client = clientWith({ reanswer: async () => { writes++; } });
  client.queueRefresh = () => {};
  const receive = manager => client.event(JSON.stringify({
    type: 'interaction_resolved',
    interaction: { id: 'q', kind: 'question', machine_id: 'computer', session_id: 'thread', manager },
    resolution: { answered_by: 'assistant', answers: { Q: manager } }
  }));
  receive('work');
  const [answer] = client.delegatedForSelected();
  assert.equal(answer.manager, 'work');
  client.noteReanswered('q', { Q: 'edit' });
  assert.equal(client.reansweredFor(answer.id).Q, 'edit');
  client.profile.manager = 'other';
  client.selected.manager = 'other';
  assert.deepEqual(client.delegatedForSelected(), []);
  assert.equal(client.reansweredFor(answer.id), undefined);
  assert.equal(client.canChangeDelegatedAnswer(answer), false);
  assert.equal(await client.reanswerDelegated(answer, { Q: 'late' }), 'delegate_error_offline');
  assert.equal(writes, 0);
  receive('other');
  client.event(JSON.stringify({ type: 'interaction_reanswered', id: 'q', manager: 'work', resolution: { answers: { Q: 'old' } } }));
  assert.equal(client.reansweredFor(answer.id), undefined);
  assert.deepEqual(client.delegatedForSelected().map(row => row.answers.Q), ['other']);
});

test('Wave 100: a permission change releases the reply lock and preserves the draft for retry', async () => {
  let attempts = 0;
  const { feed } = await openFeed(async (path, method) => {
    if (method !== 'POST') return { todos: [] };
    if (++attempts === 1) throw Object.assign(new Error('changed'), { status: 409, code: 'execution_permission_changed' });
    return { delivered: 'sent' };
  });
  const key = feed.decisionRoundKey('task', 'round');
  feed.setDecisionReplyDraft(key, 'review');
  const submit = () => feed.sendTodoDecisionWords('task', 'round', 'ask', 'thread', feed.decisionReplyDraft(key));
  assert.equal(await submit(), false);
  assert.equal(feed.decisionReplyState(key), 'failed');
  assert.equal(feed.decisionReplyDraft(key), 'review');
  assert.equal(feed.decisionError(key), 'perm_changed_notice');
  assert.equal(await submit(), true);
  assert.equal(feed.decisionReplyState(key), 'done');
  assert.equal(feed.decisionError(key), '');
  assert.equal(feed.decisionReplyDraft(key), '');
});

test('Wave 100: a foreign offline row cannot be displayed or dispatched under matching chat IDs', async () => {
  const client = clientWith({});
  const target = client.target();
  const item = { id: 'old', scope: 'foreign', targetKey: target, text: 'old draft', status: 'pending', autoSendOnReconnect: true };
  let dispatches = 0;
  client.offlineOutbox = {
    listScopeTargets: async () => [target],
    loadChat: async () => ({ items: [item], optIn: true }),
    markSending: async () => { dispatches++; return false; }
  };
  client.capabilities = () => ({ canSend: true });
  client.canSend = () => true;
  await client.drainAutoSendOfflineQueue();
  assert.deepEqual(client.offlineQueueItems, []);
  assert.equal(dispatches, 0);
});

test('Wave 100: an option write and a typed reply cannot both submit the same decision round', async () => {
  const pending = Promise.withResolvers();
  let posts = 0;
  const { feed } = await openFeed(async (path, method) => {
    if (method !== 'POST') return { todos: [] };
    posts++;
    return pending.promise;
  });
  const answer = feed.answerTodoDecision('t', 'r', 'yes');
  const words = feed.sendTodoDecisionWords('t', 'r', 'ask', 'thread', 'yes');
  assert.equal(posts, 1);
  pending.resolve({ delivered: 'sent' });
  assert.equal(await words, false);
  assert.equal(await answer, true);
});
