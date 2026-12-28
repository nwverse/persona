import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import {
  buildRewindPointFactSpecs,
  buildRewindPointMark,
  containingRewindTurn,
  listRewindTurns,
  rewindPointBlockStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
  rewindTurnSourceStringKey,
  stuckRewindTurn,
} from '../entry/src/main/ets/core/RewindPoints.ts';
import { evaluateRewindPoint } from '../entry/src/main/ets/core/RewindPoints.ts';

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

// Load actual RewindPointModel & RewindPointSheetHost from models/RewindPointModel.ets without ArkUI runtime.
const sheetSrc = readEts('components/rewind/RewindPointSheet.ets');
const stuckSrc = readEts('components/RewindStuckTurn.ets');
const modelSrc = readEts('models/RewindPointModel.ets');
const modelSection = modelSrc
  .slice(modelSrc.indexOf('export interface RewindPointPageResult'), modelSrc.indexOf('export interface ConversationRewindPointHost'))
  .replace(/@ObservedV2\s*/g, '')
  .replace(/@Trace\s+/g, '')
  .replace(/^export /gm, '');

const { RewindPointModel, RewindPointSheetHost } = new Function(
  'buildRewindPointFactSpecs',
  'buildRewindPointMark',
  'containingRewindTurn',
  'listRewindTurns',
  'rewindPointBlockStringKey',
  'rewindTurnLine',
  'rewindTurnOneLine',
  'rewindTurnSourceStringKey',
  'parseTimeMs',
  'Haptics',
  stripTypeScriptTypes(modelSection) + '\nreturn { RewindPointModel, RewindPointSheetHost };',
)(
  buildRewindPointFactSpecs,
  buildRewindPointMark,
  containingRewindTurn,
  listRewindTurns,
  rewindPointBlockStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
  rewindTurnSourceStringKey,
  (v) => (typeof v === 'number' ? v : Date.parse(v)),
  { error() {}, tap() {} },
);

function sampleConversation() {
  return [
    { id: 'trip#0', seq: 1, role: 'user', kind: 'text', text: 'Plan a trip', before_compact: true },
    { id: 'tripA#0', seq: 2, role: 'assistant', kind: 'text', text: 'Two towns fit', before_compact: true },
    { id: 'old#0', seq: 3, role: 'user', kind: 'text', text: 'Under 300', before_compact: true },
    { id: 'news#0', seq: 10, role: 'user', kind: 'text', text: 'Any strikes?', source: { kind: 'patrol', title: 'Morning news' } },
    { id: 'newsA#0', seq: 11, role: 'assistant', kind: 'text', text: 'None' },
    { id: 'relay#0', seq: 20, role: 'user', kind: 'text', text: 'Check-in moved', source: { kind: 'conversation', conversation_id: 'c2', title: 'Hotel' } },
    { id: 'sup#0', seq: 30, role: 'user', kind: 'text', text: 'Two tasks need a look', source: { kind: 'supervision', title: 'Retry loop' } },
    { id: 'supA#0', seq: 31, role: 'assistant', kind: 'text', text: 'Sent it back' },
    { id: 'ask#0', seq: 40, role: 'user', kind: 'text', text: 'Book the\n second hotel' },
    { id: 'askA#0', seq: 41, role: 'assistant', kind: 'text', text: 'Which dates?' },
  ];
}

function makeWorld(target, opts = {}) {
  const state = {
    history: opts.history ?? 'h1',
    running: opts.running ?? false,
    queuedCount: opts.queuedCount ?? 0,
    items: (opts.items ?? sampleConversation()).slice(),
    previewAnswers: opts.previewAnswers ? opts.previewAnswers.slice() : [],
    defaultPreview: opts.preview ?? { targetItemId: target, turns: 1, boundary: 'askA' },
    rewindResult: opts.rewindResult ?? { done: true, prompt: opts.prompt ?? '' },
    pages: opts.pages ? opts.pages.slice() : [],
    pageError: opts.pageError ?? '',
    asked: [],
    sent: [],
    composed: [],
    composedDrafts: [],
    before: [],
    onPreview: opts.onPreview ?? (() => {}),
    onRewind: opts.onRewind ?? (() => {}),
  };

  const evaluate = (itemId, item) => {
    const candidate = item ?? state.items.find((it) => it.id === itemId);
    const hasSrc = candidate?.source?.kind ?? '';
    const session = {
      sessionId: 'conv',
      assistant: true,
      agent: 'claude',
      sourceKind: null,
      isSubagent: false,
      guest: false,
      archived: false,
      readOnly: false,
      state: state.running ? 'working' : 'idle',
      starting: false,
      pendingInteractions: 0,
      hasQueuedMessages: state.queuedCount > 0,
      hasPendingInput: false,
      switching: false,
      localSending: false,
      capabilities: { read: true, send: true, rewind: true, rewindCode: false, editInPlace: true, rewindAnyPoint: true },
    };
    const itemInput = {
      id: candidate?.id ?? itemId,
      role: candidate?.role ?? 'assistant',
      kind: candidate?.kind ?? 'text',
      text: candidate?.text ?? '',
      hasImages: false,
      imageOnly: false,
      queued: candidate?.queued === true,
      wake: candidate?.wake === true,
      from: candidate?.from ?? '',
      injected: candidate?.injected === true,
      sourceKind: hasSrc,
      beforeCompact: candidate?.before_compact === true,
      retiredSegment: candidate?.retired_segment === true,
      withdrawn: candidate?.withdrawn === true,
    };
    return evaluateRewindPoint('full', session, itemInput, opts.canFork !== false);
  };

  const hub = {
    chat: () => ({ history: state.history, running: state.running, queuedCount: state.queuedCount, items: state.items }),
    evaluate,
    page: async (beforeSeq) => {
      state.before.push(beforeSeq);
      if (state.pages.length === 0) return undefined;
      return state.pages.shift();
    },
    pageError: () => state.pageError,
    item: async () => undefined,
    preview: async (id) => {
      state.asked.push(id);
      state.onPreview(state);
      if (state.previewAnswers.length > 0) return state.previewAnswers.shift();
      return { preview: state.defaultPreview };
    },
    rewind: async (id, rewindOpts) => {
      state.sent.push({ id, ...rewindOpts });
      state.onRewind(state);
      return state.rewindResult;
    },
    compose: (words, draft) => {
      state.composed.push(words);
      state.composedDrafts.push(draft);
    },
  };
  return { state, hub };
}

test('all 4 locale packs define identical unique rewind_point_* keys with zero collisions', () => {
  const perLocale = new Map();
  for (const loc of LOCALES) {
    const dir = new URL(`${loc}/element/`, resRoot);
    const files = readdirSync(dir).filter((f) => f.endsWith('.json'));
    const allKeys = new Set();
    let featureKeys = null;
    for (const file of files) {
      const parsed = JSON.parse(readFileSync(new URL(file, dir), 'utf8'));
      if (!Array.isArray(parsed.string)) continue;
      if (file === 'rewind_any_point.json') {
        const names = parsed.string.map((entry) => entry.name);
        assert.equal(new Set(names).size, names.length, `${loc}: duplicate key inside rewind_any_point.json`);
        featureKeys = new Map();
        for (const entry of parsed.string) {
          assert.ok(entry.name.startsWith('rewind_point_'), `${loc}: unexpected key prefix ${entry.name}`);
          assert.equal(typeof entry.value, 'string');
          assert.ok(entry.value.trim().length > 0, `${loc}: empty value for ${entry.name}`);
          assert.equal(allKeys.has(entry.name), false, `${loc}: ${entry.name} collides with another resource file`);
          featureKeys.set(entry.name, entry.value);
          allKeys.add(entry.name);
        }
      } else {
        for (const entry of parsed.string) allKeys.add(entry.name);
      }
    }
    assert.ok(featureKeys && featureKeys.has('rewind_point_not_stopped'), `${loc}: missing rewind_point_not_stopped`);
    perLocale.set(loc, featureKeys);
  }

  const baseKeys = [...perLocale.get('base').keys()].sort();
  assert.ok(baseKeys.length >= 45);
  const placeholders = (text) => [...text.matchAll(/\{[a-z_]+\}/g)].map((m) => m[0]).sort();
  for (const loc of LOCALES) {
    const map = perLocale.get(loc);
    assert.deepEqual([...map.keys()].sort(), baseKeys, `${loc}: key set mismatch vs base`);
    for (const key of baseKeys) {
      assert.deepEqual(
        placeholders(map.get(key)),
        placeholders(perLocale.get('base').get(key)),
        `${loc}: placeholder mismatch for ${key}`,
      );
    }
  }
});

test('pure turn listing, stuck turn detection, marks, and preview facts match Apple #41768', () => {
  const conv = sampleConversation();
  const turns = listRewindTurns(conv);
  assert.deepEqual(turns.map((t) => t.id), ['trip#0', 'old#0', 'news#0', 'relay#0', 'sup#0', 'ask#0']);
  assert.deepEqual(turns.map((t) => t.source), ['you', 'you', 'scheduled', 'conversation', 'supervision', 'you']);
  assert.equal(turns[5].preview, 'Book the second hotel');
  assert.equal(turns[3].preview, 'Check-in moved');
  assert.deepEqual(turns.map((t) => t.replyBefore), [undefined, 'tripA#0', 'tripA#0', 'newsA#0', 'newsA#0', 'supA#0']);

  // Multi-part image+text merges into one turn; queued messages are skipped; context envelopes stripped.
  const merged = listRewindTurns([
    { id: 'm#0', seq: 1, role: 'user', kind: 'image', text: '' },
    { id: 'm#1', seq: 2, role: 'user', kind: 'text', text: '<persona-context kind="note">meta</persona-context>\nThis one' },
    { id: 'q#0', seq: 3, role: 'user', kind: 'text', text: 'Queued', queued: true },
  ]);
  assert.deepEqual(merged.map((t) => t.id), ['m#0']);
  assert.equal(merged[0].preview, 'This one');
  assert.deepEqual(merged[0].entry.map((it) => it.id), ['m#0', 'm#1']);

  assert.equal(stuckRewindTurn(conv, false), undefined);
  assert.equal(stuckRewindTurn(conv, true)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'text', text: 'API Error: 500 boom' }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'provider_error', text: 'boom' }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'n#0', seq: 42, role: 'system', kind: 'notice', text: 'Interrupted by user' }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'r#0', seq: 42, role: 'assistant', kind: 'text', model_refusal: { category: 'safety' } }], false)?.id, 'ask#0');
  assert.equal(stuckRewindTurn([...conv, { id: 'f#0', seq: 42, role: 'assistant', kind: 'text', model_refusal: { fallback_model: 'alt' } }], false), undefined);
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'provider_error', text: 'boom' }, { id: 'ok#0', seq: 43, role: 'assistant', kind: 'text', text: 'Done' }], false), undefined);
  assert.equal(stuckRewindTurn([...conv, { id: 'e#0', seq: 42, role: 'assistant', kind: 'provider_error', text: 'boom' }, { id: 'u2#0', seq: 43, role: 'user', kind: 'text', text: 'Retry' }], false), undefined);

  assert.equal(rewindTurnLine('supA#12'), 'supA');
  assert.equal(rewindTurnOneLine('  hello\n\tworld  '), 'hello world');
  assert.equal(containingRewindTurn('supA#0', 31, turns)?.id, 'sup#0');
  assert.equal(rewindTurnSourceStringKey('supervision'), 'rewind_point_source_supervision');
  assert.equal(rewindPointBlockStringKey('before_compact', true), 'rewind_point_blocked_before_compact');
  assert.equal(rewindPointBlockStringKey('before_compact', false), 'rewind_point_blocked_before_compact_no_branch');

  const idleMark = buildRewindPointMark('h1', false, 0, conv);
  const runMarkA = buildRewindPointMark('h1', true, 0, conv);
  const runMarkB = buildRewindPointMark('h1', true, 0, [...conv, { id: 'step#0', seq: 42, role: 'assistant', kind: 'text', text: 'Thinking' }]);
  assert.equal(runMarkA, runMarkB);
  assert.notEqual(idleMark, runMarkA);

  const facts = buildRewindPointFactSpecs(
    { targetItemId: 'sup#0', midTurn: true, turns: 2, firstMessage: true, supervision: 1, relayed: 2, toldAgain: true, working: true, waiting: 3 },
    'Persona',
  );
  assert.equal(facts[0].key, 'rewind_point_removes_mid_many');
  assert.equal(facts[0].appendKey, 'rewind_point_first_message');
  assert.deepEqual(facts[1].parts.map((p) => p.key), [
    'rewind_point_includes_supervision_1',
    'rewind_point_includes_relayed_many',
    'rewind_point_told_again',
  ]);
  assert.equal(facts[2].key, 'rewind_point_not_undone');
  assert.equal(facts[3].key, 'rewind_point_working_stops');
  assert.equal(facts[3].name, 'Persona');
  assert.equal(facts[4].key, 'rewind_point_waiting_many');
});

test('RewindPointModel enforces preview-first confirmation, lease-aware compose restore, and running-turn stop', async () => {
  const world = makeWorld('ask#0', {
    rewindResult: {
      done: true,
      prompt: 'Book the second hotel',
      inputCleared: true,
      capturedDraft: '',
      capturedDraftRevision: 'rev-1',
      draftUnchanged: true,
      canFillDraft: true,
    },
  });
  const model = new RewindPointModel('ask#0', world.hub);
  assert.equal(model.ready, false);
  assert.equal(await model.confirm(), false);
  assert.equal(world.state.sent.length, 0);

  await model.runCheck();
  assert.equal(model.ready, true);
  assert.equal(model.changed, false);
  assert.equal(model.stops, false);
  assert.equal(model.cut?.source, 'you');

  assert.equal(await model.confirm(), true);
  assert.deepEqual(world.state.sent, [{ id: 'ask#0', stop: undefined, expectedHistory: 'h1', expectedBoundary: 'askA' }]);
  assert.deepEqual(world.state.composed, ['Book the second hotel']);
  assert.deepEqual(world.state.composedDrafts, [{
    inputCleared: true,
    prompt: 'Book the second hotel',
    capturedDraft: '',
    capturedDraftRevision: 'rev-1',
    draftUnchanged: true,
    canFillDraft: true,
  }]);

  // Its own rewind advancing history must not trigger a fresh preview or duplicate rewind.
  world.state.history = 'h2';
  await model.runCheck();
  assert.equal(await model.confirm(), false);
  assert.equal(world.state.asked.length, 1);
  assert.equal(world.state.sent.length, 1);

  // Skip compose when input was kept or draft changed while rewind was in flight.
  for (const extra of [{ inputCleared: false }, { draftUnchanged: false }]) {
    const guarded = makeWorld('ask#0', { rewindResult: { done: true, prompt: 'Ignored', ...extra } });
    const gm = new RewindPointModel('ask#0', guarded.hub);
    await gm.runCheck();
    assert.equal(await gm.confirm(), true);
    assert.deepEqual(guarded.state.composed, []);
  }

  // Only owner's own unmoved message restores words.
  for (const [start, target, moved] of [
    ['sup#0', 'sup#0', false],
    ['supA#0', 'supA#0', false],
    ['ask#0', 'sup#0', true],
  ]) {
    const other = makeWorld(target, { preview: { targetItemId: target, moved, turns: 1, boundary: 'askA' }, prompt: 'Ignored' });
    const m = new RewindPointModel(start, other.hub);
    await m.runCheck();
    assert.equal(await m.confirm(), true);
    assert.deepEqual(other.state.composed, [], `must not restore composer for ${start} moved=${moved}`);
  }

  // Running turn stops via same request; streaming steps on running turn do not mark changed.
  const active = makeWorld('ask#0', { running: true, preview: { targetItemId: 'ask#0', turns: 1, working: true, boundary: 'askA' } });
  const am = new RewindPointModel('ask#0', active.hub);
  await am.runCheck();
  assert.equal(am.stops, true);
  active.state.items.push({ id: 'step#0', seq: 42, role: 'assistant', kind: 'text', text: 'Working' });
  assert.equal(am.ready, true);
  assert.equal(am.changed, false);
  assert.equal(await am.confirm(), true);
  assert.equal(active.state.sent[0].stop, true);
});

test('RewindPointModel handles chat changes, boundary mismatch, stop timeout retry, and turn re-selection', async () => {
  const mutators = [
    ['turn added', (s) => s.items.push({ id: 'late#0', seq: 50, role: 'user', kind: 'text', text: 'Late' })],
    ['history changed', (s) => { s.history = 'h2'; }],
    ['turn started', (s) => { s.running = true; }],
    ['queue grew', (s) => { s.queuedCount = 1; }],
  ];
  for (const [label, mutate] of mutators) {
    const w = makeWorld('sup#0');
    const m = new RewindPointModel('sup#0', w.hub);
    await m.runCheck();
    mutate(w.state);
    assert.equal(m.ready, false, label);
    assert.equal(m.changed, true, label);
    assert.equal(await m.confirm(), false, label);
    assert.equal(w.state.sent.length, 0, label);
    await m.runCheck();
    assert.equal(m.ready, true, label);
    assert.deepEqual(w.state.asked, ['sup#0', 'sup#0'], label);
  }

  // Overtaken preview is discarded.
  const overtaken = makeWorld('sup#0', { onPreview: (s) => { s.history = 'h2'; } });
  const om = new RewindPointModel('sup#0', overtaken.hub);
  await om.runCheck();
  assert.equal(om.ready, false);
  assert.equal(om.preview, undefined);

  // Boundary mismatch keeps error visible until checkAgain / re-selection.
  const mm = makeWorld('sup#0', {
    previewAnswers: [
      { preview: { targetItemId: 'sup#0', turns: 1, boundary: 'b1' } },
      { preview: { targetItemId: 'sup#0', turns: 2, boundary: 'b2' } },
    ],
    rewindResult: { done: false, errorKey: 'session_revision_mismatch', failureKey: 'changed' },
  });
  const mmm = new RewindPointModel('sup#0', mm.hub);
  await mmm.runCheck();
  assert.equal(await mmm.confirm(), false);
  assert.equal(mmm.isMismatchError, true);
  assert.equal(mmm.canRetryStop, false);
  mmm.choose(null);
  mmm.choose('sup#0');
  assert.equal(mmm.error, '');
  assert.equal(mmm.ready, false);
  await mmm.runCheck();
  assert.equal(mmm.preview?.boundary, 'b2');
  assert.equal(mm.state.asked.length, 2);

  // Stop-first timeout (`rewind_point_not_stopped`) allows direct retry with stop: true, until chat changes.
  const ns = makeWorld('sup#0', {
    running: true,
    preview: { targetItemId: 'sup#0', turns: 1, working: true, boundary: 'b1' },
    rewindResult: { done: false, errorKey: 'rewind_point_not_stopped', failureKey: 'not_stopped' },
  });
  const nsm = new RewindPointModel('sup#0', ns.hub);
  await nsm.runCheck();
  assert.equal(await nsm.confirm(), false);
  assert.equal(nsm.failureKey, 'not_stopped');
  assert.equal(nsm.error, 'rewind_point_not_stopped');
  assert.equal(nsm.canRetryStop, true);
  ns.state.rewindResult = { done: true, prompt: '' };
  assert.equal(await nsm.confirm(), true);
  assert.equal(ns.state.sent.length, 2);
  assert.equal(ns.state.sent[1].stop, true);
});

test('RewindPointModel paginates turn picker newest-first and stops on non-advancing page', async () => {
  const conv = sampleConversation();
  const w = makeWorld('ask#0', {
    pages: [
      { items: conv.slice(3), hasMore: true, history: 'h1' },
      { items: conv.slice(0, 3), hasMore: false, history: 'h1' },
    ],
  });
  const m = new RewindPointModel('ask#0', w.hub);
  m.choose(null);
  await m.refresh();
  assert.deepEqual(m.rows.map((r) => r.id), ['ask#0', 'sup#0', 'relay#0', 'news#0']);
  assert.equal(m.more, true);
  await m.loadOlder();
  assert.deepEqual(w.state.before, [undefined, 10]);
  assert.equal(m.more, false);
  assert.deepEqual(m.rows.map((r) => r.id).slice(-2), ['old#0', 'trip#0']);
  assert.equal(m.rows[4].point.canRewind, false);
  assert.equal(m.rows[4].branch, 'tripA#0');
  assert.equal(m.rows[4].blockedKey, 'rewind_point_blocked_before_compact');
  assert.equal(m.rows[5].branch, undefined);
  assert.equal(m.rows[5].blockedKey, 'rewind_point_blocked_before_compact_no_branch');

  // Non-advancing page terminates list.
  const stuck = makeWorld('ask#0', {
    pages: [
      { items: conv.slice(3), hasMore: true, history: 'h1' },
      { items: conv.slice(3), hasMore: true, history: 'h1' },
    ],
  });
  const sm = new RewindPointModel('ask#0', stuck.hub);
  await sm.refresh();
  await sm.loadOlder();
  assert.equal(sm.more, false);
  assert.equal(sm.rows.length, 4);
});

test('RewindPointSheetHost guards close during running and ignores stale onDone', () => {
  const host = new RewindPointSheetHost();
  const w1 = makeWorld('ask#0');
  host.present('owner-a', 'ask#0', w1.hub);
  const first = host.model;
  assert.equal(host.open, true);
  first.running = true;
  host.close(false);
  assert.equal(host.open, true, 'must not dismiss while running');
  first.running = false;
  host.sync('owner-a', true);
  assert.equal(host.open, true);
  assert.equal(first.markVersion, 1);

  // Switch conversation while open: closes sheet.
  host.sync('owner-b', true);
  assert.equal(host.open, false);
  assert.equal(host.model, undefined);

  // Late onDone from an older sheet leaves newer sheet open.
  host.present('owner-b', 'sup#0', makeWorld('sup#0').hub);
  host.closeIfSame(first);
  assert.equal(host.open, true);
  host.closeIfSame(host.model);
  assert.equal(host.open, false);
});

test('RewindPointSheet & RewindStuckTurn ArkUI V2 hygiene, governance placement, unique IDs, and wiring', () => {
  for (const [label, src] of [
    ['components/rewind/RewindPointSheet.ets', sheetSrc],
    ['components/RewindStuckTurn.ets', stuckSrc],
  ]) {
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) ?? [], [], `${label}: no hardcoded hex colors`);
    assert.doesNotMatch(src, /:\s*(?:any|unknown)\b|\bas\s+(?:any|unknown)\b/, `${label}: ArkTS strict types`);
    const textCount = (src.match(/\bText\(/g) ?? []).length;
    const minCount = (src.match(/\.minFontScale\(Tokens\.typeMinScale\(/g) ?? []).length;
    const maxCount = (src.match(/\.maxFontScale\(Tokens\.typeMaxScale\(/g) ?? []).length;
    assert.ok(textCount > 0, `${label}: expected Text() calls`);
    assert.equal(minCount, textCount, `${label}: every Text() must set minFontScale`);
    assert.equal(maxCount, textCount, `${label}: every Text() must set maxFontScale`);
  }

  // Canonical Apple #41768 naming & discovery.py allowlisted recovery hook (no *Button struct name).
  assert.match(stuckSrc, /export struct RewindStuckTurn\b/);
  assert.doesNotMatch(stuckSrc, /RewindStuckTurnButton/);
  assert.match(stuckSrc, /private recover\(\): void/);
  assert.match(stuckSrc, /\.onClick\(\(\) => this\.recover\(\)\)/);
  assert.doesNotMatch(sheetSrc, /RewindStuckTurn/);

  // Every .id(...) literal across RewindPointSheet.ets and RewindStuckTurn.ets is unique and absent from Conversation.ets.
  const convSrc = readEts('components/Conversation.ets');
  const sheetIds = [...sheetSrc.matchAll(/\.id\('([^']+)'/g)].map((m) => m[1]);
  const stuckIds = [...stuckSrc.matchAll(/\.id\('([^']+)'/g)].map((m) => m[1]);
  const literalIds = [...sheetIds, ...stuckIds];
  assert.ok(sheetIds.length >= 15);
  assert.deepEqual(stuckIds, ['chat.rewind_stuck_turn']);
  assert.equal(new Set(literalIds).size, literalIds.length, 'duplicate literal .id() across rewind UI components');
  for (const id of literalIds) {
    assert.equal(convSrc.includes(`.id('${id}'`), false, `ID collision with Conversation.ets: ${id}`);
  }

  // Subagent guard, visibilityRevision lease, @Trace @Monitor, and rewind-any-point wiring.
  assert.match(convSrc, /this\.messages\.isSubagentSession\(\)/);
  assert.match(convSrc, /this\.messages\.supportsRewindAnyPoint\(\)/);
  assert.match(convSrc, /visibilityRevision:\s*\(\):\s*number\s*=>\s*this\.messages\.revisionVisibilityRevision/);
  assert.match(convSrc, /stuckRewindItemId:\s*this\.messages\.stuckRewindTurnItemId\(\)/);
  assert.match(convSrc, /onWillDismiss:[\s\S]*?!this\.rewindPoint\.model\?\.running/);
  assert.match(convSrc, /@Monitor\('active',\s*'messages\.viewingHistory',\s*'model',\s*'model\.profile',\s*'model\.connected',\s*'model\.selected',\s*'model\.sessions',\s*'model\.conversations',\s*'model\.revisionItemsVersion'\)\s*\n\s*private syncRewindPoint\(\)/);
  assert.doesNotMatch(convSrc, /@Monitor\([^)]*'model\.transcriptVersion'/);
  assert.ok(convSrc.trimEnd().split('\n').length < 3500, `Conversation.ets must stay < 3500 lines`);

  assert.match(readEts('components/ConversationTranscriptList.ets'), /stuckRewindItemId:\s*this\.stuckRewindItemId/);
  const branchViews = readEts('components/BranchHistoryViews.ets');
  assert.match(branchViews, /import \{ RewindPointSheet \} from '\.\/rewind\/RewindPointSheet';/);
  assert.match(branchViews, /import \{ RewindStuckTurn \} from '\.\/RewindStuckTurn';/);
  assert.match(branchViews, /RewindStuckTurn\(\{/);
  assert.doesNotMatch(branchViews, /RewindStuckTurnButton/);
  assert.match(branchViews, /RewindPointSheet\(\{/);

  assert.match(modelSrc, /createConversationRewindPointHub/);
  assert.doesNotMatch(readEts('components/ConversationControllers.ets'), /RewindPointSheet/);
  assert.doesNotMatch(readEts('models/ConversationMessages.ets'), /from '\.\.\/components\//);
  assert.doesNotMatch(modelSrc, /from '\.\.\/components\//);

  // Index.ets stays below 4000 lines.
  const indexLines = readEts('pages/Index.ets').trimEnd().split('\n').length;
  assert.ok(indexLines < 4000, `Index.ets expected < 4000 lines, got ${indexLines}`);
});

test('Conversation messageAction and runMessageAction gate subagents and route rewind_any_point to RewindPointSheet', () => {
  const convSrc = readEts('components/Conversation.ets');
  const extract = (name) => {
    const start = convSrc.indexOf('  private ' + name + '(');
    assert.ok(start >= 0, `missing ${name}`);
    const firstLine = convSrc.slice(start, convSrc.indexOf('\n', start));
    return firstLine.endsWith('}') ? firstLine : convSrc.slice(start, convSrc.indexOf('\n  }', start) + 4);
  };
  const code = ['messageMore', 'messagePinned', 'canUseMessageRevision', 'messageAction', 'runMessageAction'].map(extract).join('\n');
  const Host = new Function(
    'tr',
    'Symbols',
    '$r',
    'translationActionLabel',
    stripTypeScriptTypes('class Host {\n' + code + '\n}') + '\nreturn Host;',
  )((k) => k, {}, (k) => k, () => 'translate');

  const msg = { id: 'm1', itemId: 'item-1#0', ownerTarget: 'chat-a', role: 'assistant', text: 'Reply', historical: false };
  const makeHost = (opts = {}) => {
    const calls = [];
    const host = Object.assign(new Host(), {
      active: true,
      viewingHistory: false,
      model: { target: () => 'chat-a', canAskOnTheSide: () => false, sideParentRow: () => undefined },
      readAloud: { active: false },
      messagePlacements: { visibility: new Map([['core/message.rewind-conversation', 'more'], ['core/message.fork', 'more']]), edited: new Set() },
      messages: {
        isSubagentSession: () => opts.subagent === true,
        supportsRewindAnyPoint: () => opts.rewindAnyPoint === true,
        offersTranslation: () => false,
        captureRevisionMenuLease: () => {},
      },
      revisions: {
        canFork: () => true,
        canRewind: () => opts.legacyRewind !== false,
        canRewindCode: () => false,
        rewindPointEligibility: () => opts.pointEligibility ?? { canRewind: true, blockReason: null },
      },
      messageEligibility: () => ({ blockReason: opts.legacyBlockReason ?? null }),
      openRewindPointSheet: (id) => calls.push(['sheet', id]),
      openRewindConfirmation: (m, mode) => calls.push(['legacy', m.itemId, mode]),
    });
    return { host, calls };
  };

  // Subagent session suppresses message revision actions.
  const sub = makeHost({ subagent: true, rewindAnyPoint: true });
  assert.equal(sub.host.messageAction(msg, 'core/message.rewind-conversation'), undefined);
  assert.equal(sub.host.messageAction(msg, 'core/message.fork'), undefined);

  // Rewind-any-point routes to RewindPointSheet and shows disabled row for before_compact/retired_segment.
  const anyPt = makeHost({ rewindAnyPoint: true });
  assert.deepEqual(anyPt.host.messageAction(msg, 'core/message.rewind-conversation'), {
    id: 'core/message.rewind-conversation',
    label: 'rewind_to_here',
    enabled: true,
  });
  anyPt.host.runMessageAction(msg, 'core/message.rewind-conversation');
  assert.deepEqual(anyPt.calls, [['sheet', 'item-1#0']]);

  for (const reason of ['before_compact', 'retired_segment']) {
    const blocked = makeHost({ rewindAnyPoint: true, pointEligibility: { canRewind: false, blockReason: reason } });
    assert.deepEqual(blocked.host.messageAction(msg, 'core/message.rewind-conversation'), {
      id: 'core/message.rewind-conversation',
      label: 'rewind_to_here',
      enabled: false,
    });
    blocked.host.runMessageAction(msg, 'core/message.rewind-conversation');
    assert.deepEqual(blocked.calls, []);
  }

  // Legacy capability falls back to openRewindConfirmation.
  const legacy = makeHost({ rewindAnyPoint: false });
  legacy.host.runMessageAction(msg, 'core/message.rewind-conversation');
  assert.deepEqual(legacy.calls, [['legacy', 'item-1#0', 'conversation']]);
});
