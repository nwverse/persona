import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import {
  buildRewindPointFactSpecs,
  buildRewindPointMark,
  classifyRewindPointFailure,
  containingRewindTurn,
  evaluateRewindPoint,
  listRewindTurns,
  rewindPointBlockStringKey,
  rewindPointFailureToStringKey,
  rewindTurnLine,
  rewindTurnOneLine,
  rewindTurnSourceStringKey,
} from '../entry/src/main/ets/core/RewindPoints.ts';

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');

// Load the real RewindPointModel & RewindPointSheetHost from models/RewindPointModel.ets without ArkUI runtime.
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

function createRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6d2b79f5) >>> 0;
    let t = Math.imul(s ^ (s >>> 15), 1 | s);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function pick(rng, list) {
  return list[Math.floor(rng() * list.length)];
}

function baseTranscript() {
  return [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'First turn before compact', before_compact: true },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Reply one before compact', before_compact: true },
    { id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'Second turn before compact', before_compact: true },
    { id: 'a2#0', seq: 4, role: 'assistant', kind: 'text', text: 'Reply two before compact', before_compact: true },
    { id: 'ret#0', seq: 5, role: 'user', kind: 'text', text: 'Retired turn', retired_segment: true },
    { id: 'patrol#0', seq: 10, role: 'user', kind: 'text', text: 'Morning check', source: { kind: 'patrol', title: 'Patrol' } },
    { id: 'patrolA#0', seq: 11, role: 'assistant', kind: 'text', text: 'All green' },
    { id: 'sup#0', seq: 20, role: 'user', kind: 'text', text: 'Supervision follow-up', source: { kind: 'supervision', title: 'Supervisor' } },
    { id: 'supA#0', seq: 21, role: 'assistant', kind: 'text', text: 'Handled' },
    { id: 'u3#0', seq: 30, role: 'user', kind: 'text', text: 'Editable user turn' },
    { id: 'a3#0', seq: 31, role: 'assistant', kind: 'text', text: 'Latest assistant reply' },
    { id: 'u4#0', seq: 40, role: 'user', kind: 'text', text: 'Newest user prompt' },
  ];
}

const TARGET_CANDIDATES = ['u4#0', 'u3#0', 'a3#0', 'sup#0', 'patrol#0'];

function buildEligibilitySession(world, overrides = {}) {
  return {
    sessionId: world.isSubagent ? 'parent@sub-1' : 'conv-main',
    assistant: true,
    agent: 'claude',
    sourceKind: world.isSubagent ? 'subagent_transcript' : null,
    isSubagent: world.isSubagent,
    guest: false,
    archived: false,
    readOnly: false,
    state: world.running ? 'working' : 'idle',
    starting: false,
    pendingInteractions: 0,
    hasQueuedMessages: world.queuedCount > 0,
    hasPendingInput: false,
    switching: false,
    localSending: false,
    capabilities: {
      read: true,
      send: true,
      rewind: true,
      rewindCode: false,
      editInPlace: true,
      rewindAnyPoint: true,
    },
    ...overrides,
  };
}

function buildEligibilityItem(candidate, fallbackId) {
  const sourceKind = candidate?.source?.kind ?? '';
  return {
    id: candidate?.id ?? fallbackId,
    role: candidate?.role ?? 'assistant',
    kind: candidate?.kind ?? 'text',
    text: candidate?.text ?? '',
    hasImages: false,
    imageOnly: false,
    queued: candidate?.queued === true,
    wake: candidate?.wake === true,
    from: candidate?.from ?? '',
    injected: candidate?.injected === true,
    sourceKind,
    beforeCompact: candidate?.before_compact === true,
    retiredSegment: candidate?.retired_segment === true,
    withdrawn: candidate?.withdrawn === true,
  };
}

function createHarness() {
  const host = new RewindPointSheetHost();
  const world = {
    ownerKey: 'owner-1',
    historyNum: 1,
    running: false,
    queuedCount: 0,
    canFork: true,
    isSubagent: false,
    nextSeq: 50,
    items: baseTranscript(),
  };

  let pendingPreviews = [];
  let pendingRewinds = [];
  let pendingPages = [];
  let staleModels = [];
  let activeModelTracker = null;
  const composedLog = [];
  const rewindDispatches = [];
  const previewDispatches = [];

  const createHubForModel = (modelState) => {
    const evaluate = (itemId, item) => {
      const candidate = item ?? world.items.find((it) => it.id === itemId);
      const session = buildEligibilitySession(world);
      return evaluateRewindPoint('full', session, buildEligibilityItem(candidate, itemId), world.canFork);
    };
    return {
      chat: () => ({
        history: `h${world.historyNum}`,
        running: world.running,
        queuedCount: world.queuedCount,
        items: world.items.slice(),
      }),
      evaluate,
      page: (beforeSeq) => new Promise((resolve) => {
        pendingPages.push({ modelState, beforeSeq, resolve });
      }),
      pageError: () => 'session_revision_timeout',
      item: async (itemId) => world.items.find((it) => it.id === itemId),
      preview: (targetItemId) => new Promise((resolve) => {
        previewDispatches.push({ model: modelState.ref, targetItemId });
        pendingPreviews.push({ modelState, targetItemId, resolve });
      }),
      rewind: (targetItemId, opts) => new Promise((resolve) => {
        const entry = { model: modelState.ref, targetItemId, opts, resolve };
        rewindDispatches.push(entry);
        pendingRewinds.push(entry);
      }),
      compose: (words) => {
        composedLog.push({
          model: modelState.ref,
          words,
          moved: modelState.lastConfirmMoved,
          restoresExpected: modelState.lastConfirmRestoresExpected,
          doneExpected: modelState.lastConfirmSucceeded,
        });
      },
    };
  };

  const openSheet = (startId) => {
    if (host.model) staleModels.push(host.model);
    const tracker = {
      ref: null,
      heldMarkWhenStarted: null,
      lastConfirmMoved: false,
      lastConfirmRestoresExpected: false,
      lastConfirmSucceeded: false,
      lastConfirmSawRetryStop: false,
    };
    const hub = createHubForModel(tracker);
    host.present(world.ownerKey, startId, hub);
    tracker.ref = host.model;
    activeModelTracker = tracker;
    return host.model;
  };

  return {
    host,
    world,
    get pendingPreviews() { return pendingPreviews; },
    set pendingPreviews(v) { pendingPreviews = v; },
    get pendingRewinds() { return pendingRewinds; },
    set pendingRewinds(v) { pendingRewinds = v; },
    get pendingPages() { return pendingPages; },
    set pendingPages(v) { pendingPages = v; },
    staleModels,
    get activeModelTracker() { return activeModelTracker; },
    set activeModelTracker(v) { activeModelTracker = v; },
    composedLog,
    rewindDispatches,
    previewDispatches,
    openSheet,
  };
}

function assertInvariants(h, label) {
  const { host, world } = h;
  // I1: Host open state matches model presence.
  assert.equal(host.open, host.model !== undefined, `${label}: host.open must match host.model presence`);

  const m = host.model;
  if (m) {
    // I2: At most one in-flight rewind for the active model.
    const activeRewinds = h.pendingRewinds.filter((r) => r.model === m);
    assert.ok(activeRewinds.length <= 1, `${label}: overlapping rewinds detected (${activeRewinds.length})`);
    assert.equal(m.running, activeRewinds.length === 1, `${label}: model.running must mirror active rewind flight`);

    // I3: Terminal done absorption.
    if (m.done) {
      assert.equal(m.running, false, `${label}: done model cannot be running`);
      assert.equal(m.canRetryStop, false, `${label}: done model cannot allow canRetryStop`);
    }

    // I4: Held mark stability during running/done.
    if ((m.running || m.done) && h.activeModelTracker?.ref === m && h.activeModelTracker.heldMarkWhenStarted !== null) {
      assert.equal(
        m.currentMark(),
        h.activeModelTracker.heldMarkWhenStarted,
        `${label}: currentMark must stay pinned to heldMark while running/done`,
      );
    }

    // I5: Exact canRetryStop biconditional.
    const expectedCanRetryStop =
      m.failureKey === 'not_stopped' &&
      m.preview !== undefined &&
      !m.changed &&
      !m.running &&
      !m.done;
    assert.equal(m.canRetryStop, expectedCanRetryStop, `${label}: canRetryStop invariant violated`);
    if (m.changed) {
      assert.equal(m.canRetryStop, false, `${label}: changed chat must revoke canRetryStop`);
    }

    // I6: Ready implies non-null point & defined preview.
    if (m.ready) {
      assert.notEqual(m.point, null, `${label}: ready requires non-null point`);
      assert.notEqual(m.preview, undefined, `${label}: ready requires preview`);
    }

    // I7: Turn-picker rows newest-first, unique IDs, and branch-fallback invariants.
    const seenIds = new Set();
    for (let i = 0; i < m.rows.length; i++) {
      const row = m.rows[i];
      assert.equal(seenIds.has(row.id), false, `${label}: duplicate row id ${row.id}`);
      seenIds.add(row.id);
      if (i > 0) {
        assert.ok(
          row.turn.item.seq <= m.rows[i - 1].turn.item.seq,
          `${label}: rows must be newest-first (${row.turn.item.seq} > ${m.rows[i - 1].turn.item.seq})`,
        );
      }
      if (row.point.canRewind) {
        assert.equal(row.blockedKey, '', `${label}: rewindable row must not have blockedKey`);
        assert.equal(row.branch, undefined, `${label}: rewindable row must not offer branch fallback`);
      } else if (row.point.blockReason === 'before_compact') {
        if (row.point.alternative === 'branch' && row.turn.replyBefore) {
          assert.equal(row.branch, row.turn.replyBefore, `${label}: before_compact branch fallback mismatch`);
          assert.equal(row.blockedKey, 'rewind_point_blocked_before_compact', `${label}: wrong before_compact key`);
        } else {
          assert.equal(row.branch, undefined, `${label}: no-branch before_compact must not set branch`);
          assert.equal(row.blockedKey, 'rewind_point_blocked_before_compact_no_branch', `${label}: wrong no-branch key`);
        }
      } else if (row.point.blockReason === 'retired_segment') {
        assert.equal(row.branch, undefined, `${label}: retired_segment must not offer branch fallback`);
        assert.equal(row.blockedKey, 'rewind_point_blocked_retired_segment', `${label}: wrong retired_segment key`);
      }
    }
  }

  // I8: Subagent exclusion invariant holds under every world configuration.
  const subagentSession = buildEligibilitySession({ ...world, isSubagent: true });
  for (const cand of world.items.slice(0, 6)) {
    const elig = evaluateRewindPoint('full', subagentSession, buildEligibilityItem(cand, cand.id), true);
    assert.equal(elig.canRewind, false, `${label}: subagent session must never allow rewind (${cand.id})`);
    assert.equal(elig.alternative, null, `${label}: subagent session must never offer branch alternative`);
    assert.equal(elig.restoresText, false, `${label}: subagent session must never restore text`);
    assert.equal(elig.blockReason, 'unsupported', `${label}: subagent blockReason must be unsupported`);
  }

  // I6b: Compose safety — every recorded compose happened only on done, non-moved, restoresText=true rewinds.
  for (const entry of h.composedLog) {
    assert.equal(entry.moved, false, `${label}: compose must never fire when preview.moved is true`);
    assert.equal(entry.restoresExpected, true, `${label}: compose must only fire when target restoresText`);
    assert.ok(entry.words.trim().length > 0, `${label}: compose must not write empty words`);
  }
}

test('RewindPointModel & RewindPointSheetHost bounded seeded FSM property test (800 transitions across 8 seeds)', async () => {
  const SEEDS = [101, 202, 303, 404, 505, 606, 707, 808];
  const STEPS_PER_SEED = 100;

  const coverage = {
    totalTransitions: 0,
    previewsResolved: 0,
    stalePreviewsIgnored: 0,
    confirmsStarted: 0,
    confirmsBlocked: 0,
    confirmsSucceeded: 0,
    stopRetriesExecuted: 0,
    chatChangeInvalidations: 0,
    softCancelBlockedWhileRunning: 0,
    softCancelSucceeded: 0,
    ownerSwitchClosures: 0,
    subagentSyncClosures: 0,
    staleCloseIfSameIgnored: 0,
    branchFallbacksObserved: 0,
    pagesLoaded: 0,
    stalePagesIgnored: 0,
    composeTriggered: 0,
    composeSuppressedOnMovedOrNonUser: 0,
  };

  for (const seed of SEEDS) {
    const rng = createRng(seed);
    const h = createHarness();
    h.openSheet(pick(rng, TARGET_CANDIDATES));
    assertInvariants(h, `seed=${seed} init`);

    for (let step = 0; step < STEPS_PER_SEED; step++) {
      coverage.totalTransitions++;
      const label = `seed=${seed} step=${step}`;
      const m = h.host.model;

      // Ensure open model frequently enough to test deep sequences while also testing close/reopen.
      if (!m) {
        h.world.isSubagent = false;
        h.world.ownerKey = `owner-${1 + Math.floor(rng() * 3)}`;
        h.openSheet(pick(rng, TARGET_CANDIDATES));
        assertInvariants(h, `${label}:reopen`);
        continue;
      }

      // Build a seeded-random action menu reflecting what can happen in the current state
      // while always keeping illegal/concurrent actions eligible to test fail-closed guards.
      const hasPendingPreviewForCurrent = h.pendingPreviews.some((p) => p.modelState.ref === m);
      const actions = [];
      const add = (name, weight) => {
        for (let k = 0; k < weight; k++) actions.push(name);
      };
      add('start_check', m.point !== null && !m.ready && !m.canRetryStop && !m.running && !m.done ? (hasPendingPreviewForCurrent ? 2 : 8) : 1);
      if (h.pendingPreviews.length > 0) add('settle_preview', 10);
      add('start_confirm', m.canRetryStop ? 24 : (m.ready && !m.running && !m.done ? 12 : 2));
      if (h.pendingRewinds.length > 0) add('settle_rewind', 12);
      add('choose', m.done || m.canRetryStop ? 1 : 2);
      add('mutate_chat', m.ready ? 4 : (m.canRetryStop ? 2 : 1));
      add('paginate', m.canRetryStop ? 1 : 3);
      add('cancel_or_stale_close', m.done ? 6 : (m.canRetryStop ? 1 : 2));
      add('owner_or_subagent_sync', m.canRetryStop ? 1 : 2);

      const action = pick(rng, actions);

      if (action === 'start_check') {
        // Start preview check (may overlap with an existing pending preview to test seq fencing).
        const beforeCount = h.previewDispatches.length;
        const promise = m.runCheck();
        promise.catch(() => {});
        await Promise.resolve();
        if (m.done || m.running || m.point === null) {
          assert.equal(h.previewDispatches.length, beforeCount, `${label}: runCheck must not dispatch when done/running/list`);
        }
      } else if (action === 'settle_preview') {
        // Settle a random pending preview (enabling out-of-order settlement).
        const idx = Math.floor(rng() * h.pendingPreviews.length);
        const flight = h.pendingPreviews.splice(idx, 1)[0];
        const wasCurrent =
          flight.modelState.ref === m &&
          !m.running &&
          !m.done &&
          m.point === flight.targetItemId;
        const prevPreview = m.preview;
        const prevReady = m.ready;

        const mode = rng();
        if (mode < 0.78) {
          const working = rng() < 0.45;
          const moved = rng() < 0.25;
          flight.resolve({
            preview: {
              targetItemId: flight.targetItemId,
              turns: 1 + Math.floor(rng() * 3),
              working,
              moved,
              midTurn: flight.targetItemId === 'a3#0',
              boundary: `b-${seed}-${step}`,
            },
          });
        } else {
          const failKey = pick(rng, ['changed', 'before_compact', 'retired_segment', 'timeout', 'failed']);
          flight.resolve({
            errorKey: rewindPointFailureToStringKey(failKey),
            failureKey: failKey,
          });
        }
        await new Promise((r) => setImmediate(r));
        coverage.previewsResolved++;
        if (!wasCurrent || h.pendingPreviews.some((p) => p.modelState.ref === m)) {
          if (flight.modelState.ref !== m || m.running || m.done) {
            coverage.stalePreviewsIgnored++;
            if (flight.modelState.ref === m && (m.running || m.done)) {
              assert.equal(m.preview, prevPreview, `${label}: stale preview mutated running/done model`);
              assert.equal(m.ready, prevReady, `${label}: stale preview mutated ready on running/done model`);
            }
          }
        }
      } else if (action === 'start_confirm') {
        // Attempt confirm (from ready, canRetryStop, or blocked state).
        const canAttempt = (m.ready || m.canRetryStop) && !m.running && !m.done && m.preview !== undefined && m.point !== null;
        const wasRetryStop = m.canRetryStop;
        const previewBefore = m.preview;
        const pointBefore = m.point;
        const dispatchesBefore = h.rewindDispatches.length;

        let restoresExpected = false;
        if (canAttempt && previewBefore && pointBefore !== null && previewBefore.moved !== true) {
          const reqLine = rewindTurnLine(pointBefore);
          const cand = h.world.items.find((it) => rewindTurnLine(it.id) === reqLine);
          if (cand) {
            const ev = evaluateRewindPoint('full', buildEligibilitySession(h.world), buildEligibilityItem(cand, cand.id), h.world.canFork);
            restoresExpected = ev.restoresText;
          }
        }
        if (canAttempt && h.activeModelTracker?.ref === m) {
          h.activeModelTracker.heldMarkWhenStarted = m.currentMark();
          h.activeModelTracker.lastConfirmMoved = previewBefore.moved === true;
          h.activeModelTracker.lastConfirmRestoresExpected = restoresExpected;
          h.activeModelTracker.lastConfirmSawRetryStop = wasRetryStop;
        }

        const confirmPromise = m.confirm();
        await Promise.resolve();

        if (!canAttempt) {
          const ok = await confirmPromise;
          assert.equal(ok, false, `${label}: disallowed confirm must return false`);
          assert.equal(h.rewindDispatches.length, dispatchesBefore, `${label}: disallowed confirm must not call hub.rewind`);
          coverage.confirmsBlocked++;
        } else {
          coverage.confirmsStarted++;
          assert.equal(h.rewindDispatches.length, dispatchesBefore + 1, `${label}: allowed confirm must dispatch hub.rewind`);
          assert.equal(m.running, true, `${label}: confirm must enter running=true`);
          const latest = h.rewindDispatches[h.rewindDispatches.length - 1];
          if (wasRetryStop) {
            assert.equal(latest.opts.stop, true, `${label}: retry after not_stopped must pass stop: true`);
            coverage.stopRetriesExecuted++;
          }
          // Verify duplicate confirm while running is rejected immediately.
          const dup = await m.confirm();
          assert.equal(dup, false, `${label}: duplicate confirm while running must return false`);
          assert.equal(h.rewindDispatches.length, dispatchesBefore + 1, `${label}: duplicate confirm must not dispatch`);
          coverage.confirmsBlocked++;

          // Verify soft cancel while running is blocked.
          h.host.close(false);
          assert.equal(h.host.open, true, `${label}: soft cancel must not close while running`);
          assert.equal(h.host.model, m, `${label}: soft cancel must preserve running model`);
          coverage.softCancelBlockedWhileRunning++;

          confirmPromise.catch(() => {});
        }
      } else if (action === 'settle_rewind') {
        // Settle an in-flight rewind (success, not_stopped, changed, or failed).
        const flight = h.pendingRewinds.shift();
        const composeCountBefore = h.composedLog.length;
        const outcomeRoll = rng();
        let resolvedDone = false;
        let resolvedPrompt = '';
        if (outcomeRoll < 0.42) {
          resolvedDone = true;
          resolvedPrompt = 'Restored user draft';
          if (h.activeModelTracker?.ref === flight.model) {
            h.activeModelTracker.lastConfirmSucceeded = true;
          }
          flight.resolve({ done: true, prompt: resolvedPrompt });
        } else if (outcomeRoll < 0.84) {
          flight.resolve({ done: false, errorKey: 'rewind_point_not_stopped', failureKey: 'not_stopped' });
        } else {
          const fk = pick(rng, ['changed', 'failed', 'timeout']);
          flight.resolve({ done: false, errorKey: rewindPointFailureToStringKey(fk), failureKey: fk });
        }
        await new Promise((r) => setImmediate(r));
        assert.equal(flight.model.running, false, `${label}: settled rewind must clear running`);
        if (resolvedDone) {
          assert.equal(flight.model.done, true, `${label}: done rewind must mark model.done=true`);
          coverage.confirmsSucceeded++;
          if (h.composedLog.length > composeCountBefore) {
            coverage.composeTriggered++;
          } else if (
            h.activeModelTracker?.ref === flight.model &&
            (h.activeModelTracker.lastConfirmMoved || !h.activeModelTracker.lastConfirmRestoresExpected)
          ) {
            coverage.composeSuppressedOnMovedOrNonUser++;
          }
        }
      } else if (action === 'choose') {
        // Choose another point or switch to turn picker list (null).
        if (!m.running && !m.done) {
          const nextPoint = rng() < 0.30 ? null : pick(rng, TARGET_CANDIDATES);
          m.choose(nextPoint);
          assert.equal(m.point, nextPoint, `${label}: choose must update point`);
          assert.equal(m.error, '', `${label}: choose must clear error`);
          assert.equal(m.ready, false, `${label}: choose must invalidate ready`);
          assert.equal(m.changed, false, `${label}: choose must capture fresh chosenMark`);
        } else {
          m.checkAgain();
        }
      } else if (action === 'mutate_chat') {
        // Mutate underlying chat (chat-change overtake) & sync host.
        const mutKind = rng();
        const markBefore = m.currentMark();
        const wasReady = m.ready;
        const wasRetryStop = m.canRetryStop;
        if (mutKind < 0.34) {
          h.world.historyNum++;
        } else if (mutKind < 0.67) {
          h.world.running = !h.world.running;
        } else {
          h.world.queuedCount = (h.world.queuedCount + 1) % 3;
          h.world.items.push({
            id: `dyn${h.world.nextSeq}#0`,
            seq: h.world.nextSeq++,
            role: 'user',
            kind: 'text',
            text: `Live turn ${h.world.nextSeq}`,
          });
        }
        h.host.sync(h.world.ownerKey, true);
        if (!m.running && !m.done) {
          const markAfter = m.currentMark();
          if (markAfter !== markBefore) {
            assert.equal(m.ready, false, `${label}: chat mark change must invalidate ready`);
          }
          if (m.changed) {
            assert.equal(m.canRetryStop, false, `${label}: changed chat mark must invalidate canRetryStop`);
          }
          if ((wasReady && !m.ready) || (wasRetryStop && !m.canRetryStop)) {
            coverage.chatChangeInvalidations++;
          }
        }
      } else if (action === 'paginate') {
        // Turn picker pagination & branch fallback verification.
        h.world.canFork = rng() < 0.7;
        if (rng() < 0.55) {
          m.refresh().catch(() => {});
        } else {
          m.loadOlder().catch(() => {});
        }
        await Promise.resolve();
        if (h.pendingPages.length > 0 && rng() < 0.85) {
          const idx = rng() < 0.35 ? 0 : h.pendingPages.length - 1;
          const isStale = idx < h.pendingPages.length - 1;
          const pageFlight = h.pendingPages.splice(idx, 1)[0];
          const pRoll = rng();
          if (pRoll < 0.15) {
            pageFlight.resolve(undefined);
          } else if (pageFlight.beforeSeq === undefined) {
            pageFlight.resolve({
              items: h.world.items.slice(5),
              hasMore: true,
              history: `h${h.world.historyNum}`,
            });
          } else if (pRoll < 0.8) {
            pageFlight.resolve({
              items: h.world.items.slice(0, 5),
              hasMore: false,
              history: `h${h.world.historyNum}`,
            });
          } else {
            pageFlight.resolve({
              items: h.world.items.slice(5),
              hasMore: true,
              history: `h${h.world.historyNum}`,
            });
          }
          await new Promise((r) => setImmediate(r));
          if (isStale) {
            coverage.stalePagesIgnored++;
          } else {
            coverage.pagesLoaded++;
            if (m.rows.some((r) => r.branch !== undefined)) {
              coverage.branchFallbacksObserved++;
            }
          }
        }
      } else if (action === 'cancel_or_stale_close') {
        // Cancel / closeIfSame / stale model isolation.
        if (h.staleModels.length > 0 && rng() < 0.45) {
          const stale = pick(rng, h.staleModels);
          h.host.closeIfSame(stale);
          assert.equal(h.host.open, true, `${label}: closeIfSame(stale) must not close active sheet`);
          assert.equal(h.host.model, m, `${label}: closeIfSame(stale) must preserve active model`);
          coverage.staleCloseIfSameIgnored++;
        } else if (!m.running) {
          h.staleModels.push(m);
          h.host.close(false);
          assert.equal(h.host.open, false, `${label}: soft cancel when idle must close sheet`);
          assert.equal(h.host.model, undefined, `${label}: soft cancel when idle must clear model`);
          coverage.softCancelSucceeded++;
        }
      } else {
        // Owner switch or subagent/ineligible sync forces immediate teardown.
        h.staleModels.push(m);
        if (rng() < 0.5) {
          h.world.ownerKey = `owner-${10 + step}`;
          h.host.sync(h.world.ownerKey, true);
          assert.equal(h.host.open, false, `${label}: owner switch must close sheet`);
          coverage.ownerSwitchClosures++;
        } else {
          h.world.isSubagent = true;
          h.host.sync(h.world.ownerKey, false);
          assert.equal(h.host.open, false, `${label}: subagent/ineligible sync must close sheet`);
          coverage.subagentSyncClosures++;
          h.world.isSubagent = false;
        }
      }

      assertInvariants(h, label);
    }

    // Drain any still-pending flights at seed end so late resolutions cannot throw.
    for (const p of h.pendingPreviews.splice(0)) p.resolve({ errorKey: 'request_updated', failureKey: 'failed' });
    for (const r of h.pendingRewinds.splice(0)) r.resolve({ done: false, errorKey: 'request_updated', failureKey: 'failed' });
    for (const pg of h.pendingPages.splice(0)) pg.resolve(undefined);
    await new Promise((r) => setImmediate(r));
  }

  // Anti-vacuity gates: verify every transition family and invariant class actually executed.
  assert.ok(coverage.totalTransitions >= 800, `expected >=800 transitions, got ${coverage.totalTransitions}`);
  assert.ok(coverage.previewsResolved >= 35, `too few previews resolved: ${coverage.previewsResolved}`);
  assert.ok(coverage.stalePreviewsIgnored >= 3, `stale preview overtake not exercised: ${coverage.stalePreviewsIgnored}`);
  assert.ok(coverage.confirmsStarted >= 15, `too few confirms started: ${coverage.confirmsStarted}`);
  assert.ok(coverage.confirmsBlocked >= 15, `confirm blocking not exercised: ${coverage.confirmsBlocked}`);
  assert.ok(coverage.confirmsSucceeded >= 5, `too few confirms succeeded: ${coverage.confirmsSucceeded}`);
  assert.ok(coverage.stopRetriesExecuted >= 2, `stop-retry path not exercised: ${coverage.stopRetriesExecuted}`);
  assert.ok(coverage.chatChangeInvalidations >= 5, `chat-change overtake not exercised: ${coverage.chatChangeInvalidations}`);
  assert.ok(coverage.softCancelBlockedWhileRunning >= 15, `running cancel guard not exercised: ${coverage.softCancelBlockedWhileRunning}`);
  assert.ok(coverage.softCancelSucceeded >= 5, `idle cancel not exercised: ${coverage.softCancelSucceeded}`);
  assert.ok(coverage.ownerSwitchClosures >= 5, `owner switch teardown not exercised: ${coverage.ownerSwitchClosures}`);
  assert.ok(coverage.subagentSyncClosures >= 5, `subagent/ineligible teardown not exercised: ${coverage.subagentSyncClosures}`);
  assert.ok(coverage.staleCloseIfSameIgnored >= 5, `stale closeIfSame isolation not exercised: ${coverage.staleCloseIfSameIgnored}`);
  assert.ok(coverage.pagesLoaded >= 5, `turn picker pagination not exercised: ${coverage.pagesLoaded}`);
  assert.ok(coverage.branchFallbacksObserved >= 2, `branch fallback not exercised: ${coverage.branchFallbacksObserved}`);
  assert.ok(coverage.composeTriggered >= 1, `draft compose path not exercised: ${coverage.composeTriggered}`);
});

test('RewindPointModel explicit overtake & subagent exclusion edge cases', async () => {
  // 1. Out-of-order preview overtake: older preview resolving after a newer choose() must be ignored.
  const resolvers = [];
  const chatState = {
    history: 'h1',
    running: false,
    queuedCount: 0,
    items: baseTranscript(),
  };
  const hub = {
    chat: () => ({ ...chatState, items: chatState.items.slice() }),
    evaluate: (id, item) =>
      evaluateRewindPoint(
        'full',
        buildEligibilitySession({ isSubagent: false, running: chatState.running, queuedCount: chatState.queuedCount }),
        buildEligibilityItem(item ?? chatState.items.find((x) => x.id === id), id),
        true,
      ),
    page: async () => ({ items: chatState.items.slice(), hasMore: false, history: chatState.history }),
    pageError: () => '',
    item: async (id) => chatState.items.find((x) => x.id === id),
    preview: (targetItemId) => new Promise((resolve) => resolvers.push({ targetItemId, resolve })),
    rewind: async () => ({ done: true, prompt: 'Draft restored' }),
    compose: () => {},
  };

  const m = new RewindPointModel('u4#0', hub);
  const firstCheck = m.runCheck();
  m.choose('u3#0');
  const secondCheck = m.runCheck();
  assert.equal(resolvers.length, 2);

  // Newer preview settles first, then older stale preview settles afterwards.
  resolvers[1].resolve({ preview: { targetItemId: 'u3#0', turns: 2, boundary: 'b-u3' } });
  await secondCheck;
  assert.equal(m.ready, true);
  assert.equal(m.preview?.targetItemId, 'u3#0');
  assert.equal(m.preview?.boundary, 'b-u3');

  resolvers[0].resolve({ preview: { targetItemId: 'u4#0', turns: 1, boundary: 'b-u4-stale' } });
  await firstCheck;
  assert.equal(m.preview?.targetItemId, 'u3#0', 'stale older preview must not overwrite newer preview');
  assert.equal(m.preview?.boundary, 'b-u3');
  assert.equal(m.ready, true);

  // 2. Chat change while preview is in flight causes stale preview to be dropped.
  m.choose('sup#0');
  const thirdCheck = m.runCheck();
  chatState.history = 'h2';
  m.noteChatChanged();
  resolvers[2].resolve({ preview: { targetItemId: 'sup#0', turns: 3, boundary: 'b-stale-h1' } });
  await thirdCheck;
  assert.equal(m.ready, false, 'preview from superseded chat history must not mark model ready');
  assert.equal(m.changed, true);

  // 3. Failure classification round-trip for stop-retry vs changed.
  assert.equal(classifyRewindPointFailure(409, 'rewind_busy', { reason: 'not_stopped' }), 'not_stopped');
  assert.equal(classifyRewindPointFailure(409, 'rewind_busy', {}), 'changed');
  assert.equal(classifyRewindPointFailure(409, 'rewind_mismatch', {}), 'changed');

  // 4. Subagent exclusion for both @-id and explicit isSubagent flag (with and without rewindAnyPoint).
  for (const rewindAnyPoint of [true, false]) {
    for (const variant of [
      { sessionId: 'main@worker', isSubagent: false },
      { sessionId: 'plain-id', isSubagent: true },
    ]) {
      const session = buildEligibilitySession(
        { isSubagent: variant.isSubagent, running: false, queuedCount: 0 },
        { sessionId: variant.sessionId, capabilities: { read: true, send: true, rewind: true, rewindAnyPoint } },
      );
      const elig = evaluateRewindPoint('full', session, buildEligibilityItem(chatState.items[9], 'u3#0'), true);
      assert.equal(elig.canRewind, false);
      assert.equal(elig.blockReason, 'unsupported');
      assert.equal(elig.alternative, null);
      assert.equal(elig.restoresText, false);
    }
  }
});
