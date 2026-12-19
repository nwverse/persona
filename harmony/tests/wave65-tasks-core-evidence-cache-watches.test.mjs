import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      context.parentURL?.endsWith('.ets') &&
      [
        './TaskRouteCompat',
        './Wire',
        './MutationStore',
        './InteractionDecision',
        './UIPlacementsWire',
        '../core/TasksKernel',
        '../core/DecisionEvidenceState',
        '../core/FeedCacheSync',
        '../core/TranscriptCache',
        '../core/AssistantWatches',
        '../core/PhoneDate',
        '../core/CardLinks',
        '../core/TaskIdleReason',
        '../core/DeliveryVerification',
        '../core/RolePipelineWorkflow',
        '../core/InboxSuggestionErrors',
        '../core/DriverDescriptor',
        '../core/StorageOwnership'
      ].includes(specifier)
    ) {
      const ext = specifier.startsWith('../core/') ? '.ts' : '.ets';
      return { url: new URL(specifier + ext, context.parentURL).href, shortCircuit: true };
    }
    if (
      (context.parentURL?.endsWith('/AssistantWatches.ts') && specifier === './PhoneDate.ts') ||
      (context.parentURL?.endsWith('/FeedCacheSync.ts') && specifier === './TranscriptCache.ts')
    ) {
      return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
    }
    if (specifier === '@ohos.abilityAccessCtrl' || specifier.startsWith('@kit.')) {
      if (specifier === '@kit.ArkTS') {
        return { url: 'data:text/javascript,export const util={generateRandomUUID:()=>"u-1"};', shortCircuit: true };
      }
      return { url: 'data:text/javascript,export default {};', shortCircuit: true };
    }
    if (specifier === '../platform/LocalStore') {
      return { url: 'data:text/javascript,export class LocalStore{};', shortCircuit: true };
    }
    if (specifier === '../core/rustcore/WireTypes') {
      return { url: 'data:text/javascript,export {};', shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') {
      return {
        url:
          'data:text/javascript,' +
          'export class HttpFailure extends Error {' +
          'constructor(status,code="",resultUnknown=false,resultPending=false,userMessage="",requestId="",todoId="",todoTitle="",todoUrl="",rawBody=""){' +
          'super(code||String(status));this.status=status;this.code=code;this.resultUnknown=resultUnknown;this.resultPending=resultPending;this.userMessage=userMessage;this.requestId=requestId;this.todoId=todoId;this.todoTitle=todoTitle;this.todoUrl=todoUrl;this.rawBody=rawBody;}' +
          'static requestFailed(m){return new HttpFailure(0,"failed",true,false,m);}}' +
          'export class HubTransport{}export class EndpointConfig{}',
        shortCircuit: true
      };
    }
    if (
      context.parentURL &&
      !context.parentURL.startsWith('data:') &&
      specifier.startsWith('.') &&
      !/\.(ets|ts|js|mjs)$/.test(specifier)
    ) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) {
          return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return nextLoad(url, context);
  }
});

const routeCompat = await import('../entry/src/main/ets/models/TaskRouteCompat.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');
const tasksKernel = await import('../entry/src/main/ets/core/TasksKernel.ts');
const evidenceMod = await import('../entry/src/main/ets/core/DecisionEvidenceState.ts');
const feedCacheMod = await import('../entry/src/main/ets/core/FeedCacheSync.ts');
const watchesMod = await import('../entry/src/main/ets/core/AssistantWatches.ts');

const readText = (rel) => readFileSync(new URL('../' + rel, import.meta.url), 'utf8');

function deferred() {
  let resolveFn;
  let rejectFn;
  const promise = new Promise((res, rej) => {
    resolveFn = res;
    rejectFn = rej;
  });
  return { promise, resolve: resolveFn, reject: rejectFn };
}

test('Pillar 1 (#34278/#35250): Wave 2 TaskRouteCompat twins, empty-body 404, and /timeline non-collision', () => {
  // Explicit '{}' 404 counts as pre-handler route absence (#34614); bare empty-body 404 fails closed
  assert.equal(routeCompat.isRouteAbsenceFailure({ status: 404, rawBody: '{}' }), true);
  assert.equal(routeCompat.isRouteAbsenceFailure({ status: 404, rawBody: '' }), false);
  assert.equal(routeCompat.isRouteAbsenceFailure({ status: 404, rawBody: '  \n ' }), false);
  // Real handler 404 with domain sentence must NOT trigger replay
  assert.equal(
    routeCompat.isRouteAbsenceFailure({ status: 404, rawBody: JSON.stringify({ code: 'task_not_found', error: 'task not found' }) }),
    false
  );
  assert.equal(
    routeCompat.isRouteAbsenceFailure({ status: 404, rawBody: JSON.stringify({ code: 'not_found', error: 'todo not found' }) }),
    false
  );

  // /tasks/{id}/rounds -> /todos/{id}/timeline on GET; /tasks/{id}/timeline NEVER maps to /todos/{id}/timeline
  assert.equal(
    routeCompat.legacyPathForTaskPath('/api/v1/tasks/t1/rounds?limit=20&manager=m1', 'GET'),
    '/api/v1/todos/t1/timeline?limit=20&manager=m1'
  );
  assert.equal(routeCompat.legacyPathForTaskPath('/api/v1/tasks/t1/rounds', 'POST'), undefined);
  assert.equal(routeCompat.legacyPathForTaskPath('/api/v1/tasks/t1/timeline', 'GET'), undefined);

  // Wave 2 /deliverables and DELETE /thread twins
  assert.equal(
    routeCompat.legacyPathForTaskPath('/api/v1/tasks/t1/deliverables?manager=m1', 'GET'),
    '/api/v1/todos/t1/deliverables?manager=m1'
  );
  assert.equal(routeCompat.legacyPathForTaskPath('/api/v1/tasks/t1/deliverables', 'POST'), undefined);
  assert.equal(routeCompat.legacyPathForTaskPath('/api/v1/tasks/t1/thread?manager=m1', 'DELETE'), '/api/v1/todos/t1/thread?manager=m1');
  assert.equal(routeCompat.legacyPathForTaskPath('/api/v1/tasks/t1/thread', 'GET'), undefined);
  assert.equal(routeCompat.taskPathForTodoPath('/api/v1/todos/t1/thread?manager=m1'), undefined);
  assert.equal(routeCompat.canonicalMutationPath('/api/v1/todos/t1/thread?manager=m1', 'DELETE'), '/api/v1/tasks/t1/thread?manager=m1');
  assert.equal(routeCompat.canonicalMutationPath('/api/v1/todos/t1/thread?manager=m1', 'GET'), '/api/v1/todos/t1/thread?manager=m1');
});

test('Pillar 1 (#34614): HubRepository coalesces concurrent /tasks GETs and detaches on push invalidation', async () => {
  let calls = 0;
  const first = deferred();
  const second = deferred();
  const transport = {
    request: async (path) => {
      calls++;
      assert.equal(path, '/api/v1/tasks/t1/deliverables');
      return calls === 1 ? await first.promise : await second.promise;
    },
    close: () => {}
  };
  const repo = new HubRepository({ hubId: 'h1', managerId: 'm1' }, undefined, () => {}, 'm1', transport);

  // Concurrent identical GETs share 1 HTTP request
  const p1 = repo.call('/api/v1/tasks/t1/deliverables', 'GET');
  const p2 = repo.call('/api/v1/tasks/t1/deliverables', 'GET');
  assert.equal(calls, 1);

  // Push invalidation detaches in-flight entry so post-push read issues a fresh HTTP request
  repo.invalidateInFlightGets('/api/v1/tasks');
  const p3 = repo.call('/api/v1/tasks/t1/deliverables', 'GET');
  assert.equal(calls, 2);

  // Stale first request finishing must not corrupt or delete the newer in-flight entry
  first.resolve(JSON.stringify({ items: ['old'] }));
  const r1 = await p1;
  const r2 = await p2;
  assert.deepEqual(r1, { items: ['old'] });
  assert.deepEqual(r2, { items: ['old'] });

  second.resolve(JSON.stringify({ items: ['new'] }));
  const r3 = await p3;
  assert.deepEqual(r3, { items: ['new'] });
  assert.equal(calls, 2);

  // Non-matching prefix invalidation leaves other entries intact
  const third = deferred();
  transport.request = async (path) => {
    calls++;
    assert.equal(path, '/api/v1/tasks/t2/rounds');
    return await third.promise;
  };
  const p4 = repo.call('/api/v1/tasks/t2/rounds', 'GET');
  repo.invalidateInFlightGets('/api/v1/todos');
  assert.equal(calls, 3);
  third.resolve(JSON.stringify({ rounds: [], more: false }));
  assert.deepEqual(await p4, { rounds: [], more: false });
});

test('Pillar 1 (#34459/#34820/#34885/#34567/#34496/#34925/#35421): TaskSummary v2, TaskWritten ack, cancellation normalization & capabilities', () => {
  // Cancelled row without cancelled_at borrows done_at; open row never borrows done_at
  const cancelled = tasksKernel.parseCoreTaskSummary({
    id: 't-cancel',
    manager: 'm1',
    title: 'Cancelled task',
    phase: 'cancelled',
    updated_at: '2026-12-19T02:00:00Z',
    done_at: '2026-12-19T01:55:00Z',
    cancelled_at: null,
    priority: 'urgent',
    quiet: true,
    project: 'persona',
    effective_direction_id: 'dir-1',
    effective_direction_name: 'HarmonyOS',
    ask_pending: false
  });
  assert.equal(cancelled.cancelled_at, '2026-12-19T01:55:00Z');
  assert.equal(cancelled.priority, undefined, 'unknown priority must not be forged');
  assert.equal(cancelled.rawPriority, 'urgent');
  assert.equal(cancelled.quiet, true);
  assert.equal(cancelled.project, 'persona');
  assert.equal(cancelled.effective_direction_id, 'dir-1');
  assert.equal(cancelled.effective_direction_name, 'HarmonyOS');
  assert.equal(cancelled.ask_pending, false);

  const open = tasksKernel.parseCoreTaskSummary({
    id: 't-open',
    manager: 'm1',
    title: 'Open task',
    phase: 'working',
    updated_at: '2026-12-19T02:00:00Z',
    done_at: '2026-12-19T01:00:00Z',
    priority: 'high'
  });
  assert.equal(open.cancelled_at, undefined, 'open task must never borrow done_at as cancelled_at');
  assert.equal(open.priority, 'high');

  // TaskWritten v2 receipt parsing & patch-application onto summary
  const written = tasksKernel.parseTasksKernelWritten({
    task: {
      id: 't-open',
      manager: 'm1',
      phase: 'cancelled',
      done_at: '2026-12-19T03:00:00Z',
      cancelled_at: null,
      due_at: '2026-12-20T09:00:00Z',
      project: 'core',
      priority: 'low',
      quiet: true
    }
  });
  const patched = tasksKernel.applyTaskWrittenToSummary(open, written);
  assert.equal(patched.phase, 'cancelled');
  assert.equal(patched.cancelled_at, '2026-12-19T03:00:00Z');
  assert.equal(patched.due_at, '2026-12-20T09:00:00Z');
  assert.equal(patched.project, 'core');
  assert.equal(patched.priority, 'low');
  assert.equal(patched.quiet, true);

  // Rounds request uses /tasks/{id}/rounds (distinct from /timeline Core events)
  const roundsReq = tasksKernel.buildCoreTaskRoundsRequest('t 1', { manager: 'm1', limit: 25, before: 'c-1' });
  assert.equal(roundsReq.path, '/api/v1/tasks/t%201/rounds?limit=25&before=c-1');
  assert.equal(roundsReq.headers['X-Persona-Manager'], 'm1');
  assert.deepEqual(tasksKernel.parseCoreTaskRoundsResponse({ rounds: [{ id: 'r1' }], more: true }), {
    rounds: [{ id: 'r1' }],
    more: true
  });

  // Capabilities require every online manager on merged view
  const roster = [
    { id: 'm1', online: true, tasks_summary_v2: true, tasks_write_ack_v2: true, tasks_rounds_v1: true },
    { id: 'm2', online: true, tasks_summary_v2: true, tasks_write_ack_v2: false, tasks_rounds_v1: true }
  ];
  assert.equal(tasksKernel.supportsTasksSummaryV2({ roster }), true);
  assert.equal(tasksKernel.supportsTasksWriteAckV2({ roster }), false);
  assert.equal(tasksKernel.supportsTasksWriteAckV2({ roster, targetManager: 'm1' }), true);
  assert.equal(tasksKernel.supportsTasksRoundsV1({ roster }), true);
});

test('Pillar 2 (#34543/#34591): stable shotsKey, transient exponential backoff retry cap & permanent stop', () => {
  const k1 = evidenceMod.decisionEvidenceShotsKey([
    { imageUrl: '/api/v1/tasks/t1/images/decision-1', unavailable: false },
    { imageUrl: '/api/v1/tasks/t1/images/decision-2', unavailable: true }
  ]);
  const k2 = evidenceMod.decisionEvidenceShotsKey([
    { imageUrl: '/api/v1/tasks/t1/images/decision-1', unavailable: false },
    { imageUrl: '/api/v1/tasks/t1/images/decision-2', unavailable: true }
  ]);
  const k3 = evidenceMod.decisionEvidenceShotsKey([
    { imageUrl: '/api/v1/tasks/t1/images/decision-1', unavailable: true },
    { imageUrl: '/api/v1/tasks/t1/images/decision-2', unavailable: true }
  ]);
  assert.equal(k1, k2, 'fresh object references with same url/unavailable keep stable key');
  assert.notEqual(k1, k3, 'unavailable flip changes key');

  assert.equal(evidenceMod.isPermanentDecisionEvidenceStatus(404), true);
  assert.equal(evidenceMod.isPermanentDecisionEvidenceStatus(410), true);
  assert.equal(evidenceMod.isPermanentDecisionEvidenceStatus(503), false);
  assert.equal(evidenceMod.isPermanentDecisionEvidenceStatus(429), false);

  const tracker = new evidenceMod.DecisionEvidenceRetryTracker();
  assert.equal(tracker.shouldFetch('s1', 'img1', 1000), true);
  tracker.markLoading('s1', 'img1');
  assert.equal(tracker.shouldFetch('s1', 'img1', 1000), false);

  // Transient 503 retries after exponential backoff (2s, 4s, 8s) and stops after 4th failure
  tracker.markFailed('s1', 'img1', 503, false, 1000);
  assert.equal(tracker.shouldFetch('s1', 'img1', 2500), false);
  assert.equal(tracker.shouldFetch('s1', 'img1', 3000), true);
  tracker.markFailed('s1', 'img1', 500, false, 3000);
  assert.equal(tracker.shouldFetch('s1', 'img1', 6999), false);
  assert.equal(tracker.shouldFetch('s1', 'img1', 7000), true);
  tracker.markFailed('s1', 'img1', 429, false, 7000);
  assert.equal(tracker.shouldFetch('s1', 'img1', 15000), true);
  tracker.markFailed('s1', 'img1', 502, false, 15000);
  assert.equal(tracker.shouldFetch('s1', 'img1', 999999999), false, 'cap auto-retries at 4');

  // Permanent 404 never auto-retries, but manual reset re-enables fetching
  tracker.markFailed('s1', 'img-404', 404, true, 1000);
  assert.equal(tracker.shouldFetch('s1', 'img-404', 999999999), false);
  tracker.resetForManualRetry('s1', 'img-404');
  assert.equal(tracker.shouldFetch('s1', 'img-404', 1000), true);

  // cancelLoading clears fresh 'loading' (attempts===0) and restores prior transient_failed immediately
  tracker.markLoading('s1', 'img-abort-fresh');
  assert.equal(tracker.shouldFetch('s1', 'img-abort-fresh', 1000), false);
  tracker.cancelLoading('s1', 'img-abort-fresh');
  assert.equal(tracker.state('s1', 'img-abort-fresh'), undefined);
  assert.equal(tracker.shouldFetch('s1', 'img-abort-fresh', 1000), true);

  tracker.markFailed('s1', 'img-abort-retry', 503, false, 1000);
  tracker.markLoading('s1', 'img-abort-retry');
  tracker.cancelLoading('s1', 'img-abort-retry');
  assert.equal(tracker.state('s1', 'img-abort-retry')?.status, 'transient_failed');
  assert.equal(tracker.state('s1', 'img-abort-retry')?.attempts, 1);
  assert.equal(tracker.state('s1', 'img-abort-retry')?.nextRetryAtMs, 0);
  assert.equal(tracker.shouldFetch('s1', 'img-abort-retry', 1000), true);
});

test('Pillar 3 (#34654/#34159): cached delta cursor validation, multi-page more_after & bounded UTF-8 memory cache', () => {
  assert.deepEqual(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h1', fromSeq: 11, toSeq: 15, committedToSeq: 15, moreAfter: true, items: [{ seq: 11 }, { seq: 15 }] }),
    { action: 'apply', reason: 'ok', continuesAfter: true }
  );
  assert.equal(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h2', items: [] }).action,
    'reset_history'
  );
  assert.equal(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h1', toSeq: 8, items: [] }).reason,
    'tail_shrunk'
  );
  assert.equal(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h1', toSeq: 15, items: [{ seq: 13 }] }).reason,
    'gap_after_covered'
  );
  assert.equal(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h1', toSeq: 12, committedToSeq: 14, items: [{ seq: 11 }] }).reason,
    'committed_past_to_seq'
  );
  assert.equal(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h1', committedToSeq: 14, items: [{ seq: 11 }, { seq: 12 }] }).reason,
    'committed_past_to_seq'
  );
  assert.equal(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h1', toSeq: 12, items: [{ seq: 11 }, { seq: 15 }] }).reason,
    'to_seq_below_item'
  );
  assert.equal(
    feedCacheMod.validateCachedDeltaBatch(10, 'h1', { history: 'h1', toSeq: Number.NaN, items: [] }).reason,
    'non_finite_cursor'
  );

  // Bounded UTF-8 byte cache handles multi-byte CJK & rejects oversized entry without wiping healthy entries
  const cache = new feedCacheMod.BoundedFeedMemoryCache(12, 3);
  assert.equal(cache.set('k1', 'abcd'), true); // 4 bytes
  assert.equal(cache.set('k2', '你'), true); // 3 bytes
  assert.equal(cache.set('oversize', '1234567890123'), false); // 13 bytes > 12
  assert.equal(cache.get('k1'), 'abcd');
  assert.equal(cache.get('k2'), '你');
  assert.equal(cache.bytes, 7);
  // Overwriting an existing key with an oversized payload deletes the stale entry
  assert.equal(cache.set('k1', '1234567890123'), false);
  assert.equal(cache.get('k1'), undefined);
  assert.equal(cache.bytes, 3);
  assert.equal(cache.set('k1', 'abcd'), true);
  assert.equal(cache.get('k2'), '你');
  // Adding 6 bytes evicts LRU ('k1', since 'k2' was touched last)
  assert.equal(cache.set('k3', '123456'), true);
  assert.equal(cache.get('k1'), undefined);
  assert.equal(cache.get('k2'), '你');
  assert.equal(cache.get('k3'), '123456');
  assert.equal(cache.bytes, 9);

  // Per-store isolation and exact hub purge matching
  const storeA = {};
  const storeB = {};
  const hubKey = JSON.stringify([JSON.stringify(['hub-1', 'mgr-1']), 'm1', 's1']);
  const otherHubKey = JSON.stringify([JSON.stringify(['hub-10', 'mgr-1']), 'm1', 's1']);
  feedCacheMod.feedMemoryCacheFor(storeA).set(hubKey, '{"items":[]}');
  feedCacheMod.feedMemoryCacheFor(storeA).set(otherHubKey, '{"items":[]}');
  feedCacheMod.feedMemoryCacheFor(storeB).set(hubKey, '{"items":[]}');
  feedCacheMod.purgeFeedMemoryCacheForHub(storeA, 'hub-1');
  assert.equal(feedCacheMod.feedMemoryCacheFor(storeA).get(hubKey), undefined);
  assert.equal(feedCacheMod.feedMemoryCacheFor(storeA).get(otherHubKey), '{"items":[]}');
  assert.equal(feedCacheMod.feedMemoryCacheFor(storeB).get(hubKey), '{"items":[]}');
});

test('Pillar 2 (#34591): AssistantFeedModel.fetchDecisionVisualImageResult classifies 404 permanent vs 503 transient', async () => {
  const feed = new AssistantFeedModel();
  const makeHttpErr = (status) => {
    const err = new Error(`http_${status}`);
    err.status = status;
    return err;
  };
  feed.client = { owns: () => true, scope: () => '', target: () => '' };
  feed.repository = {
    transport: {
      requestBytes: async (path) => {
        if (path.includes('00:00:04Z')) throw makeHttpErr(404);
        if (path.includes('00:00:05Z')) throw makeHttpErr(503);
        return { data: new Uint8Array([1, 2, 3]).buffer };
      }
    }
  };
  const r404 = await feed.fetchDecisionVisualImageResult('t1', '/api/v1/tasks/t1/images/decision-2026-12-19T00:00:04Z');
  assert.deepEqual(r404, { status: 404, permanent: true });
  const r503 = await feed.fetchDecisionVisualImageResult('t1', '/api/v1/todos/t1/images/decision-2026-12-19T00:00:05Z');
  assert.deepEqual(r503, { status: 503, permanent: false });
  const rOk = await feed.fetchDecisionVisualImageResult('t1', '/api/v1/tasks/t1/images/decision-2026-12-19T00:00:06Z');
  assert.equal(rOk.status, 200);
  assert.equal(rOk.permanent, false);
  assert.equal(rOk.bytes?.byteLength, 3);
  const rBad = await feed.fetchDecisionVisualImageResult('t1', '/api/v1/tasks/t1/images/not-a-decision-path');
  assert.deepEqual(rBad, { status: 400, permanent: true });
});

test('Pillar 3 (#34654): TranscriptModel multi-page more_after catch-up defers persist and tail_shrunk/reset_history refetch authoritatively', async () => {
  const mkItem = (seq, text) => ({
    id: `m-${seq}`,
    seq,
    role: 'assistant',
    kind: 'text',
    text,
    ts: '2026-12-19T00:00:00Z'
  });

  // 1) Multi-page more_after catch-up: disk & memory snapshot saved ONLY after page 2 closes
  const savedWrites = [];
  const persisted = deferred();
  const store1 = {
    get: async () => JSON.stringify({ history: 'h1', covered: 1, items: [mkItem(1, 'init')], hasMore: false, loadedOnce: true }),
    put: async (key, val) => {
      savedWrites.push({ key, val });
      persisted.resolve();
    }
  };
  const calls1 = [];
  const repo1 = {
    transport: { send: () => {} },
    call: async (path) => {
      calls1.push(path);
      if (path.includes('after_seq=1')) {
        return { history: 'h1', from_seq: 1, to_seq: 2, more_after: true, items: [mkItem(2, 'p1')] };
      }
      if (path.includes('after_seq=2')) {
        return { history: 'h1', from_seq: 2, to_seq: 3, more_after: false, items: [mkItem(3, 'p2')] };
      }
      return { history: 'h1', from_seq: 0, to_seq: 1, has_more: false, items: [mkItem(1, 'init')] };
    }
  };
  const key1 = JSON.stringify([JSON.stringify(['hub-1', 'mgr-1']), 'm1', 's-multi']);
  const model1 = new TranscriptModel(
    { id: 's-multi', session: 's-multi', machine: 'm1', kind: 'session' },
    repo1,
    store1,
    key1,
    () => {},
    () => {},
    () => {},
    () => {},
    true,
    { continuityCoreFactory: null, autoRetry: false }
  );
  model1._anchored = true;
  model1.reducer.restore({ history: 'h1', covered: 1, items: [mkItem(1, 'init')], hasMore: false, loadedOnce: true });
  model1.fillRunning = true;
  await model1.runFetchAfterEffect(1, model1.historyEpoch, model1.driver.generation, ++model1.fillOpId);
  await Promise.race([
    persisted.promise,
    new Promise((_, rej) => setTimeout(() => rej(new Error('timed out waiting for final persist')), 2000))
  ]);
  await new Promise((r) => setTimeout(r, 15));
  assert.ok(calls1.some((p) => p.includes('after_seq=1')));
  assert.ok(calls1.some((p) => p.includes('after_seq=2')));
  assert.equal(calls1.some((p) => p.includes('limit=80')), false, 'clean multi-page catch-up must not refetch latest()');
  assert.equal(savedWrites.length, 1, 'must persist once after final page, never intermediate partial page');
  const finalSnap = JSON.parse(savedWrites[0].val);
  assert.equal(finalSnap.covered, 3);
  assert.equal(finalSnap.items.length, 3);
  assert.equal(feedCacheMod.feedMemoryCacheFor(store1).get(key1), savedWrites[0].val);
  await model1.close();

  // 2) tail_shrunk invalidates memory cache and triggers authoritative latest()
  const store2 = {
    get: async () => '',
    put: async () => {}
  };
  const calls2 = [];
  const repo2 = {
    transport: { send: () => {} },
    call: async (path) => {
      calls2.push(path);
      if (path.includes('after_seq=5')) {
        return { history: 'h1', from_seq: 1, to_seq: 3, items: [] };
      }
      return { history: 'h1', from_seq: 0, to_seq: 3, has_more: false, items: [mkItem(1, 'a'), mkItem(2, 'b'), mkItem(3, 'c')] };
    }
  };
  const key2 = JSON.stringify([JSON.stringify(['hub-1', 'mgr-1']), 'm1', 's-shrink']);
  feedCacheMod.feedMemoryCacheFor(store2).set(key2, '{"history":"h1","covered":5,"items":[]}');
  const model2 = new TranscriptModel(
    { id: 's-shrink', session: 's-shrink', machine: 'm1', kind: 'session' },
    repo2,
    store2,
    key2,
    () => {},
    () => {},
    () => {},
    () => {},
    true,
    { continuityCoreFactory: null, autoRetry: false }
  );
  model2._anchored = true;
  model2.reducer.restore({ history: 'h1', covered: 5, items: [mkItem(5, 'stale')], hasMore: false, loadedOnce: true });
  model2.fillRunning = true;
  await model2.runFetchAfterEffect(5, model2.historyEpoch, model2.driver.generation, ++model2.fillOpId);
  await new Promise((r) => setTimeout(r, 15));
  const cachedAfterShrink = feedCacheMod.feedMemoryCacheFor(store2).get(key2);
  assert.ok(cachedAfterShrink, 'authoritative latest() should repopulate memory cache cleanly');
  const parsedAfterShrink = JSON.parse(cachedAfterShrink);
  assert.equal(parsedAfterShrink.covered, 3, 'tail_shrunk must replace stale covered=5 with authoritative covered=3');
  assert.deepEqual(parsedAfterShrink.items.map((i) => i.seq), [1, 2, 3], 'stale m-5 must be dropped on tail_shrunk');
  assert.ok(calls2.some((p) => p.includes('after_seq=5')));
  assert.ok(calls2.some((p) => !p.includes('after_seq=')), 'must refetch authoritative latest() page');
  await model2.close();
});

test('Pillar 4 & 5 (#34427/#34356/#34425): watch kinds prefilter, 4-locale parity & retired todos_v2 cleanup', () => {
  const w = watchesMod.parseAssistantWatch({
    id: 'w-kinds',
    title: 'PR Review Watch',
    source: 'github',
    source_label: 'GitHub',
    kinds: ['review_comment', 'ci_failed'],
    senders: ['bot'],
    keywords: ['flake'],
    mentions: ['tony'],
    status: 'active'
  });
  assert.deepEqual(w.kinds, ['review_comment', 'ci_failed']);
  assert.deepEqual(watchesMod.withWatchStatus(w, 'paused').kinds, ['review_comment', 'ci_failed']);

  const trMap = {
    assistant_watches_match_kinds: 'Types: {value}',
    assistant_watches_match_from: 'From {value}',
    assistant_watches_match_keywords: 'Keywords: {value}',
    assistant_watches_match_mentions: 'Mentions {value}',
    assistant_watches_match_any: 'Any new update'
  };
  const line = watchesMod.formatWatchMatchLine(w, (k) => trMap[k] || k);
  assert.ok(line.startsWith('GitHub · Types: review_comment, ci_failed · From bot'));

  // 4-locale parity for assistant_watches_match_kinds
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = JSON.parse(readText(`entry/src/main/resources/${loc}/element/assistant_watches.json`));
    const found = json.string.find((entry) => entry.name === 'assistant_watches_match_kinds');
    assert.ok(found && found.value.includes('{value}'), `missing assistant_watches_match_kinds in ${loc}`);
  }

  // Watch row key includes kinds
  const watchesPage = readText('entry/src/main/ets/components/AssistantWatchesPage.ets');
  assert.match(watchesPage, /watch\.kinds\.join\(','\)/);

  // Protocol 2: retired 'todos_v2' boolean feature removed from DemoRepository assistant payload
  const demoSrc = readText('entry/src/main/ets/models/DemoRepository.ets');
  assert.doesNotMatch(demoSrc, /^\s*'todos_v2',\s*$/m);
  assert.match(demoSrc, /'tasks_summary_v2'/);
  assert.match(demoSrc, /'tasks_write_ack_v2'/);
  assert.match(demoSrc, /'tasks_rounds_v1'/);
});
