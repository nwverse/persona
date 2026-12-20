import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const harmonyRoot = path.resolve(__dirname, '..');
const etsRoot = path.join(harmonyRoot, 'entry', 'src', 'main', 'ets');

function readEts(relPath) {
  return fs.readFileSync(path.join(etsRoot, relPath), 'utf8');
}

const {
  BoundedLruMap,
  CODE_BLOCK_CACHE_LIMIT,
  COMPUTER_STATUS_CACHE_LIMIT,
  DEFAULT_MARKDOWN_DOC_MAX_CHARS,
  DEFAULT_MARKDOWN_DOC_MAX_ENTRIES,
  DEFAULT_RENDER_CACHE_MAX_BYTES,
  DEFAULT_RENDER_RAW_BYTES_MAX_BYTES,
  DEFAULT_RENDER_RAW_BYTES_MAX_ENTRIES,
  EXPANDED_ATTACHMENTS_CACHE_LIMIT,
  MESSAGE_METADATA_CACHE_LIMIT,
  clampActivePaneCount,
  planMemoryTrim,
  resolveActivePaneCountForMorph,
  resolveListCachedCount,
  resolveMemoryPressureTier
} = await import('../entry/src/main/ets/core/RuntimeMemoryBudget.ts');

const { MarkdownRenderMemoryCache } = await import('../entry/src/main/ets/core/MarkdownRenderCache.ts');
const { ConversationMarkdownCache } = await import('../entry/src/main/ets/core/Markdown.ts');

test('RuntimeMemoryBudget resolves morph pane counts, pressure tiers, 4x3x2 trim plans, and adaptive cachedCount', () => {
  assert.equal(resolveActivePaneCountForMorph('slab'), 1);
  assert.equal(resolveActivePaneCountForMorph('dual_unfolded'), 2);
  assert.equal(resolveActivePaneCountForMorph('hover_flex'), 2);
  assert.equal(resolveActivePaneCountForMorph('tri_fold'), 3);

  assert.equal(clampActivePaneCount(0), 1);
  assert.equal(clampActivePaneCount(-5), 1);
  assert.equal(clampActivePaneCount(2.9), 2);
  assert.equal(clampActivePaneCount(9), 3);
  assert.equal(clampActivePaneCount(Number.NaN), 1);

  assert.equal(resolveMemoryPressureTier(-1), 'normal');
  assert.equal(resolveMemoryPressureTier(0), 'moderate');
  assert.equal(resolveMemoryPressureTier(1), 'low');
  assert.equal(resolveMemoryPressureTier(2), 'critical');
  assert.equal(resolveMemoryPressureTier(9), 'critical');
  assert.equal(resolveMemoryPressureTier(Number.NaN), 'moderate');
  assert.equal(resolveMemoryPressureTier(Number.POSITIVE_INFINITY), 'moderate');

  // Verify default constants
  assert.equal(DEFAULT_RENDER_CACHE_MAX_BYTES, 48 * 1024 * 1024);
  assert.equal(DEFAULT_RENDER_RAW_BYTES_MAX_ENTRIES, 96);
  assert.equal(DEFAULT_RENDER_RAW_BYTES_MAX_BYTES, 16 * 1024 * 1024);
  assert.equal(DEFAULT_MARKDOWN_DOC_MAX_ENTRIES, 32);
  assert.equal(DEFAULT_MARKDOWN_DOC_MAX_CHARS, 128 * 1024);
  assert.equal(MESSAGE_METADATA_CACHE_LIMIT, 1024);
  assert.equal(COMPUTER_STATUS_CACHE_LIMIT, 64);
  assert.equal(EXPANDED_ATTACHMENTS_CACHE_LIMIT, 128);
  assert.equal(CODE_BLOCK_CACHE_LIMIT, 64);

  // Full 4-tier x 3-pane x chatVisible matrix
  for (const panes of [1, 2, 3]) {
    for (const chatVisible of [true, false]) {
      const normal = planMemoryTrim(-1, panes, chatVisible);
      const moderate = planMemoryTrim(0, panes, chatVisible);
      const low = planMemoryTrim(1, panes, chatVisible);
      const critical = planMemoryTrim(2, panes, chatVisible);

      assert.equal(normal.tier, 'normal');
      assert.equal(moderate.tier, 'moderate');
      assert.equal(low.tier, 'low');
      assert.equal(critical.tier, 'critical');

      // Monotonic shrinking across tiers
      assert.ok(normal.renderCacheTargetBytes > moderate.renderCacheTargetBytes);
      assert.ok(moderate.renderCacheTargetBytes > low.renderCacheTargetBytes);
      assert.equal(critical.renderCacheTargetBytes, 0);

      assert.ok(normal.renderRawBytesMaxEntries > moderate.renderRawBytesMaxEntries);
      assert.ok(moderate.renderRawBytesMaxEntries > low.renderRawBytesMaxEntries);
      assert.equal(critical.renderRawBytesMaxEntries, 0);

      assert.ok(normal.renderRawBytesMaxBytes > moderate.renderRawBytesMaxBytes);
      assert.ok(moderate.renderRawBytesMaxBytes > low.renderRawBytesMaxBytes);
      assert.equal(critical.renderRawBytesMaxBytes, 0);

      assert.ok(normal.markdownDocMaxEntries > moderate.markdownDocMaxEntries);
      assert.ok(moderate.markdownDocMaxEntries > low.markdownDocMaxEntries);
      assert.equal(critical.markdownDocMaxEntries, 0);

      assert.equal(normal.clearComputerStatusCache, false);
      assert.equal(moderate.pruneStaleComputerStatus, true);
      assert.equal(moderate.clearComputerStatusCache, false);
      assert.equal(low.clearComputerStatusCache, true);
      assert.equal(low.pruneInactiveMessageMetadata, true);
      assert.equal(low.clearImagePreviews, !chatVisible);
      assert.equal(low.clearRenderFailures, false);
      assert.equal(low.evictNativeFiles, true);
      assert.equal(low.evictNativeModules, false);

      assert.equal(critical.clearComputerStatusCache, true);
      assert.equal(critical.pruneInactiveMessageMetadata, true);
      assert.equal(critical.clearImagePreviews, !chatVisible);
      assert.equal(critical.clearRenderFailures, true);
      assert.equal(critical.evictNativeFiles, true);
      assert.equal(critical.evictNativeModules, true);
      assert.equal(critical.expandedAttachmentsMaxEntries, chatVisible ? 16 : 0);
    }
  }

  // Tri-pane budgets strictly tighter than dual/single-pane at non-critical tiers
  assert.ok(planMemoryTrim(-1, 3, true).renderCacheTargetBytes < planMemoryTrim(-1, 2, true).renderCacheTargetBytes);
  assert.ok(planMemoryTrim(0, 3, true).renderRawBytesMaxEntries < planMemoryTrim(0, 2, true).renderRawBytesMaxEntries);
  assert.ok(planMemoryTrim(1, 3, true).renderRawBytesMaxBytes < planMemoryTrim(1, 2, true).renderRawBytesMaxBytes);

  // Adaptive cachedCount monotonicity and >=1 floor across all 6 roles
  const roles = ['transcript', 'agents', 'todos', 'core_tasks', 'background_activity', 'inspector'];
  for (const role of roles) {
    for (const panes of [1, 2, 3]) {
      const cNormal = resolveListCachedCount(role, panes, 'normal');
      const cMod = resolveListCachedCount(role, panes, 'moderate');
      const cLow = resolveListCachedCount(role, panes, 'low');
      const cCrit = resolveListCachedCount(role, panes, 'critical');
      assert.ok(cNormal >= cMod && cMod >= cLow && cLow >= cCrit && cCrit >= 1, `${role} panes=${panes}: ${cNormal}/${cMod}/${cLow}/${cCrit}`);
      assert.equal(cCrit, 1);
    }
    assert.ok(resolveListCachedCount(role, 1, 'normal') >= resolveListCachedCount(role, 3, 'normal'));
  }
});

test('BoundedLruMap enforces LRU promotion, exception-safe eviction, pruning, prototype safety, and O(1) throughput', () => {
  const evicted = [];
  const lru = new BoundedLruMap(3, (k, v) => {
    evicted.push(`${k}:${v}`);
    if (k === 'throw-me') throw new Error('boom');
  });

  lru.set('a', 1);
  lru.set('b', 2);
  lru.set('c', 3);
  assert.equal(lru.size, 3);
  assert.equal(lru.capacity, 3);
  // Promote 'a' to MRU via get(), then 'b' stays LRU
  assert.equal(lru.get('a'), 1);
  // Peek must not promote 'b'
  assert.equal(lru.peek('b'), 2);
  // Overwriting existing key must NOT fire onEvict
  lru.set('c', 30);
  assert.equal(lru.evictedCount, 0);
  // Inserting 'd' evicts LRU 'b'
  lru.set('d', 4);
  assert.equal(lru.has('b'), false);
  assert.equal(lru.has('a'), true);
  assert.equal(lru.has('c'), true);
  assert.equal(lru.has('d'), true);
  assert.deepEqual(evicted, ['b:2']);
  assert.equal(lru.evictedCount, 1);

  // Exception inside onEvict must not break eviction or state integrity
  lru.set('throw-me', 99); // evicts 'a', leaving ['c', 'd', 'throw-me']
  assert.equal(lru.trimToCapacity(2), 1);
  assert.equal(lru.size, 2);
  assert.ok(lru.has('throw-me'));
  assert.equal(lru.clear(), 2);
  assert.equal(lru.size, 0);
  assert.ok(evicted.some((e) => e === 'throw-me:99'));

  // pruneNotIn & pruneWhere
  const p = new BoundedLruMap(10);
  p.set('keep1', 1);
  p.set('drop1', 2);
  p.set('keep2', 3);
  p.set('stale', 4);
  assert.equal(p.pruneNotIn(new Set(['keep1', 'keep2', 'stale'])), 1);
  assert.equal(p.pruneWhere((v) => v === 4), 1);
  assert.deepEqual(Array.from(p.keys()), ['keep1', 'keep2']);

  // Zero / negative / NaN capacities & prototype keys
  for (const badCap of [0, -1, Number.NaN]) {
    const z = new BoundedLruMap(badCap);
    assert.equal(z.capacity, 0);
    z.set('x', 1);
    assert.equal(z.size, 0);
  }
  const proto = new BoundedLruMap(4);
  proto.set('__proto__', 'p');
  proto.set('constructor', 'c');
  proto.set('toString', 't');
  assert.equal(proto.get('__proto__'), 'p');
  assert.equal(proto.get('constructor'), 'c');
  assert.equal(proto.get('toString'), 't');
  assert.equal(proto.size, 3);

  // 2,500-entry O(1) stress benchmark
  const stress = new BoundedLruMap(256);
  const t0 = process.hrtime.bigint();
  for (let i = 0; i < 2500; i++) {
    stress.set(`k-${i}`, i);
    if (i % 3 === 0) stress.get(`k-${Math.max(0, i - 10)}`);
  }
  const elapsedMs = Number(process.hrtime.bigint() - t0) / 1e6;
  assert.equal(stress.size, 256);
  assert.equal(stress.evictedCount, 2500 - 256);
  assert.ok(elapsedMs < 100, `BoundedLruMap 2500-entry stress took ${elapsedMs.toFixed(2)}ms (>=100ms)`);
});

test('MarkdownRenderMemoryCache tracks exact byte costs, trimToBytes, storeSuccessEvicting, clearFailures, and active jobs', () => {
  const mem = new MarkdownRenderMemoryCache(300, 4);
  assert.equal(mem.maxByteBudget(), 300);

  const e1 = { key: 'k1', kind: 'inlineMath', widthVp: 10, heightVp: 10, byteCost: 120 };
  const e2 = { key: 'k2', kind: 'inlineMath', widthVp: 10, heightVp: 10, byteCost: 120 };
  const e3 = { key: 'k3', kind: 'displayMath', widthVp: 10, heightVp: 10, byteCost: 120 };

  assert.deepEqual(mem.storeSuccessEvicting(e1), []);
  assert.deepEqual(mem.storeSuccessEvicting(e2), []);
  // Refresh k1 so k2 becomes oldest
  assert.equal(mem.getCached('k1')?.key, 'k1');
  assert.deepEqual(mem.storeSuccessEvicting(e3), ['k2']);
  assert.equal(mem.byteSize(), 240);
  assert.equal(mem.entryCount(), 2);

  // Overwriting k1 with byteCost 0 must still account Math.max(1, cost)
  assert.deepEqual(mem.storeSuccessEvicting({ key: 'k1', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: 0 }), []);
  assert.equal(mem.byteSize(), 121);

  // Active & queued jobs must survive trimToBytes(0) and clearFailures()
  mem.enqueue({ key: 'job-a', kind: 'mermaid', source: 'graph TD; A-->B;', dark: false, points: 14 }, 'w1');
  mem.enqueue({ key: 'job-b', kind: 'inlineMath', source: 'x^2', dark: false, points: 14 }, 'w2');
  const active = mem.nextPending();
  assert.equal(active?.key, 'job-a');
  mem.storeFailure('bad-1', 'syntax_error');
  assert.equal(mem.failureCount(), 1);

  assert.deepEqual(mem.trimToBytes(100), ['k3']);
  assert.equal(mem.byteSize(), 1);
  assert.deepEqual(mem.trimToBytes(0), ['k1']);
  assert.equal(mem.byteSize(), 0);
  assert.equal(mem.entryCount(), 0);
  assert.equal(mem.isDrawing(), true);
  assert.equal(mem.pendingCount(), 1);
  assert.equal(mem.clearFailures(), 1);
  assert.equal(mem.failureCount(), 0);

  // Zero-byte cache never stores
  const zero = new MarkdownRenderMemoryCache(0, 2);
  assert.deepEqual(zero.storeSuccessEvicting(e1), []);
  assert.equal(zero.entryCount(), 0);
  assert.equal(zero.byteSize(), 0);
});

test('ConversationMarkdownCache enforces trimToBudget, clear, safe char counts, and 2,000-message parse/recycle stress', () => {
  const cache = new ConversationMarkdownCache();
  for (let i = 0; i < 10; i++) {
    cache.parse(`# Heading ${i}\n\nParagraph ${'x'.repeat(40)} #${i}`);
  }
  assert.equal(cache.entryCount(), 10);
  assert.ok(cache.characterCount() > 0);

  const evictedByEntries = cache.trimToBudget(4, 1024 * 1024);
  assert.equal(evictedByEntries, 6);
  assert.equal(cache.entryCount(), 4);

  const evictedByChars = cache.trimToBudget(100, 120);
  assert.ok(evictedByChars >= 2);
  assert.ok(cache.characterCount() <= 120);

  assert.ok(cache.clear() > 0);
  assert.equal(cache.entryCount(), 0);
  assert.equal(cache.characterCount(), 0);

  // 2,000-message parse/recycle stress test
  const t0 = process.hrtime.bigint();
  for (let i = 0; i < 2000; i++) {
    const blocks = cache.parse(`Msg ${i}: **hello** \`code_${i % 20}\``);
    assert.ok(blocks.length >= 1);
    if (i % 250 === 0) {
      cache.trimToBudget(8, 16 * 1024);
      assert.ok(cache.entryCount() <= 8);
    }
  }
  const elapsedMs = Number(process.hrtime.bigint() - t0) / 1e6;
  assert.ok(cache.entryCount() <= 32);
  assert.ok(elapsedMs < 250, `ConversationMarkdownCache 2000-msg stress took ${elapsedMs.toFixed(2)}ms (>=250ms)`);
});

test('MarkdownRenderQueue syncs rawBytes LRU/byte caps and responds to NativeMemoryOptimizer without dropping waiters', async () => {
  const trimListeners = [];
  const mockEnv = { activePaneCount: 1 };
  const stubs = {
    '@kit.AbilityKit': 'export const common = {}; export const AbilityConstant = { MemoryLevel: { MEMORY_LEVEL_MODERATE: 0, MEMORY_LEVEL_LOW: 1, MEMORY_LEVEL_CRITICAL: 2 } };',
    '@kit.CoreFileKit': 'export const fileIo = { OpenMode: { READ_ONLY: 0, CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 }, accessSync() { return false; }, mkdirSync() {}, openSync() { throw new Error("no-disk"); }, closeSync() {}, writeSync() {}, statSync() { throw new Error("no-disk"); }, readTextSync() { return "{}"; } };',
    '@kit.ArkTS': 'export const util = { Base64Helper: class { encodeToStringSync() { return ""; } decodeSync() { return new Uint8Array(0); } } };',
    '@kit.ImageKit': 'export const image = { createImageSource() { throw new Error("no-image"); } };'
  };

  globalThis.__wave78TrimListeners = trimListeners;
  globalThis.__wave78MockEnv = mockEnv;

  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: `data:text/javascript,${encodeURIComponent(stubs[specifier])}`, shortCircuit: true };
      }
      if (specifier === './NativeMemoryOptimizer' && context.parentURL?.endsWith('/MarkdownRenderQueue.ets')) {
        return {
          url: `data:text/javascript,${encodeURIComponent('export const nativeMemoryOptimizer = { addTrimListener(fn) { globalThis.__wave78TrimListeners.push(fn); return () => {}; } };')}`,
          shortCircuit: true
        };
      }
      if (specifier === './NativeEnvironment' && context.parentURL?.endsWith('/MarkdownRenderQueue.ets')) {
        return {
          url: `data:text/javascript,${encodeURIComponent('export const nativeEnvironment = globalThis.__wave78MockEnv;')}`,
          shortCircuit: true
        };
      }
      if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.')) {
        const base = new URL(specifier, context.parentURL);
        if (fs.existsSync(base)) return { url: base.href, shortCircuit: true };
        const tsUrl = new URL(specifier + '.ts', context.parentURL);
        if (fs.existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
        const etsUrl = new URL(specifier + '.ets', context.parentURL);
        if (fs.existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
      }
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url.startsWith('file:') && url.endsWith('.ets')) {
        const source = stripTypeScriptTypes(fs.readFileSync(fileURLToPath(url), 'utf8'));
        return { format: 'module', shortCircuit: true, source };
      }
      return nextLoad(url, context);
    }
  });

  try {
    const mod = await import('../entry/src/main/ets/platform/MarkdownRenderQueue.ets');
    const { MarkdownRenderQueue, markdownRenderQueue } = mod;
    assert.ok(markdownRenderQueue instanceof MarkdownRenderQueue);
    assert.equal(trimListeners.length, 1, 'MarkdownRenderQueue singleton must register on nativeMemoryOptimizer');

    const q = new MarkdownRenderQueue();
    let resolveExec;
    q.registerExecutor(() => new Promise((resolve) => { resolveExec = resolve; }));

    // Fill 4 entries of 5 MiB each (total 20 MiB > 16 MiB rawBytes cap)
    const fiveMb = new ArrayBuffer(5 * 1024 * 1024);
    const completedEntries = [];
    for (let i = 0; i < 4; i++) {
      const p = q.render('mermaid', `graph TD; A${i}-->B${i};`, false, 14);
      // Wait for executor assignment on next microtask
      await new Promise((r) => setTimeout(r, 0));
      resolveExec({
        key: (await import('../entry/src/main/ets/core/MarkdownRenderCache.ts')).renderCacheKey('mermaid', `graph TD; A${i}-->B${i};`, false, 14),
        kind: 'mermaid',
        widthVp: 100,
        heightVp: 100,
        pngBytes: fiveMb.slice(0)
      });
      completedEntries.push(await p);
    }

    assert.ok(q.rawByteSize() <= 16 * 1024 * 1024, `rawBytes exceeded 16 MiB cap: ${q.rawByteSize()}`);
    assert.equal(q.rawByteSize(), 15 * 1024 * 1024);

    // Promote entry #1 (oldest retained) via bytesForEntry
    assert.ok(q.bytesForEntry(completedEntries[1]));

    // Start an in-flight render job BEFORE triggering CRITICAL trimMemory(2, 3)
    const inflightPromise = q.render('inlineMath', 'a+b=c', false, 14);
    await new Promise((r) => setTimeout(r, 0));

    const modReport = q.trimMemory(0, 3);
    assert.equal(modReport.tier, 'moderate');
    assert.ok(q.rawByteSize() <= 6 * 1024 * 1024);

    const lowReport = q.trimMemory(1, 3);
    assert.equal(lowReport.tier, 'low');
    assert.ok(q.rawByteSize() <= 2 * 1024 * 1024);

    const critReport = q.trimMemory(2, 3);
    assert.equal(critReport.tier, 'critical');
    assert.equal(q.rawByteSize(), 0);
    assert.equal(q.cacheByteSize(), 0);

    // In-flight waiter MUST survive critical trim and resolve cleanly
    const { renderCacheKey } = await import('../entry/src/main/ets/core/MarkdownRenderCache.ts');
    resolveExec({
      key: renderCacheKey('inlineMath', 'a+b=c', false, 14),
      kind: 'inlineMath',
      widthVp: 20,
      heightVp: 16
    });
    const done = await inflightPromise;
    assert.equal(done.kind, 'inlineMath');

    // Registered singleton listener respects activePaneCount
    mockEnv.activePaneCount = 3;
    trimListeners[0](2);
  } finally {
    hooks.deregister();
    delete globalThis.__wave78TrimListeners;
    delete globalThis.__wave78MockEnv;
  }
});

test('ClientModel, EntryAbility, and ArkUI views satisfy Wave 78 bounded-cache, trim, virtualization, and line-budget guards', () => {
  const clientSrc = readEts('models/ClientModel.ets');
  const entrySrc = readEts('entryability/EntryAbility.ets');
  const convSrc = readEts('components/Conversation.ets');
  const coreTasksSrc = readEts('components/CoreTasksView.ets');
  const bgActSrc = readEts('components/PhoneBackgroundActivity.ets');
  const mdTextSrc = readEts('components/MarkdownText.ets');
  const reviewDocSrc = readEts('components/ReviewDocument.ets');
  const agentListSrc = readEts('components/AgentListPage.ets');
  const todoSrc = readEts('components/TodoWorkspacePage.ets');
  const indexSrc = readEts('pages/Index.ets');

  // Exact ClientModel.trimMemory signature & authoritative state preservation
  const trimStart = clientSrc.indexOf('trimMemory(level: number): void');
  assert.ok(trimStart > 0);
  const trimBody = clientSrc.slice(trimStart, trimStart + 1800);
  assert.equal(trimBody.includes('echoedMessages.clear'), false);
  assert.equal(trimBody.includes('sendAttempts.clear'), false);
  assert.ok(trimBody.includes('planMemoryTrim('));
  assert.ok(trimBody.includes('this.computerStatusCache.clear()'));
  assert.ok(trimBody.includes('this.computerStatusCache.pruneWhere('));
  assert.ok(trimBody.includes('this.messageSideRequests.pruneNotIn(activeIds)'));
  assert.ok(trimBody.includes('this.messageCardReplies.pruneNotIn(activeIds)'));
  assert.ok(trimBody.includes('this.expandedAttachments.trimToCapacity('));

  // BoundedLruMap declarations in ClientModel
  assert.ok(clientSrc.includes('private messageSideRequests: BoundedLruMap<string, SideRequestExtraction>'));
  assert.ok(clientSrc.includes('private messageCardReplies: BoundedLruMap<string, CardReplyParsed>'));
  assert.ok(clientSrc.includes('private expandedAttachments: BoundedLruMap<string, ExpandedAttachmentList>'));
  assert.ok(clientSrc.includes('private computerStatusCache: BoundedLruMap<string, CachedComputerStatus>'));
  assert.ok(clientSrc.includes("activateForeground(): void { this.foreground = true; this.memoryPressureTier = 'normal'; this.lastMemoryTrimLevel = -1;"));
  assert.ok(clientSrc.includes('private lastMemoryTrimLevel: number = -1;'));
  assert.ok(clientSrc.includes('const plan = planMemoryTrim(this.lastMemoryTrimLevel, activePaneCount, chatVisible);'));
  // Foreground recovery (-1) maps to normal markdown budget rather than moderate (0)
  const recoveredPlan = planMemoryTrim(-1, 1, true);
  assert.equal(recoveredPlan.tier, 'normal');
  assert.equal(recoveredPlan.markdownDocMaxEntries, DEFAULT_MARKDOWN_DOC_MAX_ENTRIES);
  assert.equal(recoveredPlan.markdownDocMaxChars, DEFAULT_MARKDOWN_DOC_MAX_CHARS);
  assert.ok(entrySrc.includes('ClientModel.registerActivePaneCountProvider('));

  // Virtualization & adaptive cachedCount
  assert.ok(coreTasksSrc.includes('@Computed get displayedTasks(): TasksKernelItemSummary[]'));
  assert.ok(coreTasksSrc.includes('Repeat<TasksKernelItemSummary>(this.displayedTasks)'));
  assert.ok(coreTasksSrc.includes('totalCount: this.displayedTasks.length'));
  assert.ok(coreTasksSrc.includes('.virtualScroll({'));
  assert.ok(coreTasksSrc.includes("this.model.listCachedCount('core_tasks', this.env.activePaneCount)"));
  assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(coreTasksSrc), false);
  assert.equal(/JSON\.stringify/.test(coreTasksSrc), false);

  assert.ok(bgActSrc.includes('if (this.unifiedSummary && this.unifiedSummary.total > 0) {\n            ListItem() {\n              this.unifiedSummaryRow()\n            }\n          }'));
  assert.ok(bgActSrc.includes('if (this.standaloneServerFolds.length > 0) {\n            ListItem() {\n              this.standaloneServerFoldRows()\n            }\n          }'));
  assert.ok(bgActSrc.includes('Repeat<BackgroundRecord>(this.records)'));
  assert.ok(bgActSrc.includes('.virtualScroll({'));
  assert.ok(bgActSrc.includes("this.model.listCachedCount('background_activity', this.env.activePaneCount)"));
  assert.ok(bgActSrc.includes(".id('activity.scroll')"));

  // MarkdownText recycle/disappear clears caches with BoundedLruMap
  assert.ok(mdTextSrc.includes('private codeMetricsCache: BoundedLruMap<string, CodeBlockMetrics>'));
  assert.ok(mdTextSrc.includes('private codeRunsCache: BoundedLruMap<string, CodeRun[]>'));
  const recycleStart = mdTextSrc.indexOf('aboutToRecycle(): void');
  assert.ok(recycleStart > 0);
  const recycleBody = mdTextSrc.slice(recycleStart, recycleStart + 420);
  assert.ok(recycleBody.includes('this.codeMetricsCache.clear()'));
  assert.ok(recycleBody.includes('this.codeRunsCache.clear()'));
  assert.ok(recycleBody.includes('this.shortFileLabels.clear()'));

  // ReviewDocument memory trim listener lifecycle
  assert.ok(reviewDocSrc.includes('nativeMemoryOptimizer.addTrimListener('));
  assert.ok(reviewDocSrc.includes('aboutToDisappear(): void'));
  assert.ok(reviewDocSrc.includes('this.documents.clear()'));

  // Adaptive cachedCount in Conversation, AgentListPage, TodoWorkspacePage
  assert.ok(convSrc.includes("this.model.listCachedCount('transcript', this.environment.activePaneCount)"));
  assert.ok(convSrc.includes("@Monitor('model.memoryTrimGeneration') onMemoryTrim()"));
  assert.ok(convSrc.includes('this.documents.clear()'));
  assert.ok(agentListSrc.includes("this.model.listCachedCount('agents', this.environment.activePaneCount)"));
  assert.ok(todoSrc.includes("this.model.listCachedCount('todos', this.env.activePaneCount)"));

  // Strict line-count budgets
  const convLines = convSrc.trimEnd().split('\n').length;
  const indexLines = indexSrc.trimEnd().split('\n').length;
  assert.ok(convLines < 6500, `Conversation.ets lines=${convLines} must be < 6500`);
  assert.ok(indexLines < 6800, `Index.ets lines=${indexLines} must be < 6800`);
});
