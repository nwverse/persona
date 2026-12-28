import test from 'node:test';
import assert from 'node:assert/strict';
import { XiaoYiReplyWindow } from '../entry/src/main/ets/core/XiaoYiDelivery.ts';
import { utf8Bytes } from '../entry/src/main/ets/core/TranscriptCache.ts';
import { fixture } from './xiaoyi-runtime-fixture.mjs';

const MAX_ANSWER_BYTES = 128 * 1024;
const MAX_ANSWER_SEGMENTS = 512;

function mulberry32(seed) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function randInt(rand, min, max) {
  return min + Math.floor(rand() * (max - min + 1));
}

function pick(rand, values) {
  return values[Math.floor(rand() * values.length)];
}

/**
 * Clean independent reference oracle for the XiaoYiReplyWindow contract.
 * Models the mathematical specification over immutable state snapshots so any
 * failed transition leaves state untouched by construction.
 */
function createOracle({ operation, prompt, baseline, history, legacy }) {
  return {
    operation,
    prompt: prompt.trim(),
    baseline,
    history,
    legacy,
    cursor: baseline,
    reconciling: false,
    reconcileCursor: -1,
    echoSeq: -1,
    matchedLegacy: false,
    closeSeq: -1,
    replies: new Map()
  };
}

function cloneOracle(s) {
  const replies = new Map();
  for (const [k, v] of s.replies) replies.set(k, v.slice());
  return { ...s, replies };
}

function oracleAnswer(s) {
  if (s.echoSeq < 0) return '';
  const seqs = [...s.replies.keys()]
    .filter(seq => seq > s.echoSeq && (s.closeSeq < 0 || seq < s.closeSeq))
    .sort((a, b) => a - b);
  const parts = [];
  for (const seq of seqs) {
    for (const seg of s.replies.get(seq)) parts.push(seg);
  }
  return parts.join('\n\n');
}

function observeOracle(s) {
  return {
    cursor: s.cursor,
    closed: s.closeSeq >= 0,
    acceptsQuestion: s.echoSeq >= 0 && s.closeSeq < 0,
    answer: oracleAnswer(s),
    pollCursor: s.reconciling ? s.reconcileCursor : s.cursor,
    isReconciling: s.reconciling,
    matchedSeq: s.echoSeq,
    hasTailAfterEcho: s.echoSeq > 0 && s.cursor > s.echoSeq
  };
}

function observeWindow(win) {
  return {
    cursor: win.cursor,
    closed: win.closed,
    acceptsQuestion: win.acceptsQuestion(),
    answer: win.answer(),
    pollCursor: win.pollCursor(),
    isReconciling: win.isReconciling(),
    matchedSeq: win.matchedSeq(),
    hasTailAfterEcho: win.hasTailAfterEcho()
  };
}

function dedupeGroupById(entries) {
  const out = [];
  const slot = new Map();
  for (const e of entries) {
    const id = e.id || '';
    if (id && slot.has(id)) {
      out[slot.get(id)] = e;
    } else {
      if (id) slot.set(id, out.length);
      out.push(e);
    }
  }
  return out;
}

function oracleBeginReconcile(state) {
  if (state.echoSeq <= 0) return { ok: false, state };
  return {
    ok: true,
    state: {
      ...cloneOracle(state),
      reconciling: true,
      reconcileCursor: Math.max(state.baseline, state.echoSeq - 1)
    }
  };
}

function oracleCancelReconcile(state) {
  return { ...cloneOracle(state), reconciling: false, reconcileCursor: -1 };
}

function oracleAdvance(state, items, from, to, history, more) {
  if (history && state.history && history !== state.history) return { ok: false, state };
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < -1 || to < -1) return { ok: false, state };
  if (from >= 0 && to >= 0 && to < from) return { ok: false, state };

  const expected = state.reconciling ? state.reconcileCursor : state.cursor;
  if (from > expected) return { ok: false, state };
  if (!state.reconciling && to >= 0 && to < state.cursor) return { ok: false, state };
  if (state.reconciling && !more && to >= 0 && to < state.cursor) return { ok: false, state };

  let prev = 0;
  let maxSeq = 0;
  for (const item of items) {
    if (!Number.isSafeInteger(item.seq) || item.seq <= 0 || (to >= 0 && item.seq > to)) return { ok: false, state };
    if (item.seq < prev) return { ok: false, state };
    prev = item.seq;
    if (item.seq > maxSeq) maxSeq = item.seq;
  }

  const target = to < 0 ? Math.max(expected, maxSeq) : to;
  if (more && target <= expected) return { ok: false, state };

  const next = cloneOracle(state);
  if (history) next.history = history;
  if (to >= 0 || from >= 0 || history !== '' || more) next.legacy = false;

  // Group items by seq in order.
  const groups = new Map();
  for (const item of items) {
    if (!groups.has(item.seq)) groups.set(item.seq, []);
    groups.get(item.seq).push(item);
  }

  for (const [seq, rawGroup] of groups) {
    if (seq <= next.baseline) continue;
    const group = dedupeGroupById(rawGroup);
    const users = group.filter(it => it.role === 'user');
    const isOwn = it => next.operation !== '' && it.clientMsgId === next.operation;

    if (users.some(it => isOwn(it) && it.withdrawn)) return { ok: false, state };

    const activeUsers = users.filter(it => !it.withdrawn);
    const hasOwnActive = activeUsers.some(isOwn);
    const hasNonOwnActive = activeUsers.some(it => !isOwn(it));
    const hasLegacyMatch = activeUsers.some(it => !it.clientMsgId && (it.text || '').trim() === next.prompt);

    if (next.echoSeq < 0) {
      if (activeUsers.length > 0 && (hasOwnActive || (next.legacy && hasLegacyMatch))) {
        next.echoSeq = seq;
        next.matchedLegacy = !hasOwnActive;
        next.replies.clear();
      }
      continue;
    }

    if (seq < next.echoSeq) continue;

    if (seq === next.echoSeq) {
      const anyWithdrawnUser = users.some(it => it.withdrawn);
      if (users.length === 0 || anyWithdrawnUser || activeUsers.length === 0) return { ok: false, state };
      const stillOwn = hasOwnActive || (next.matchedLegacy && hasLegacyMatch);
      if (!stillOwn) return { ok: false, state };
      continue;
    }

    // seq > next.echoSeq
    if (users.length > 0) {
      next.replies.delete(seq);
      if (hasNonOwnActive) {
        next.closeSeq = next.closeSeq < 0 ? seq : Math.min(next.closeSeq, seq);
        for (const k of [...next.replies.keys()]) {
          if (k >= next.closeSeq) next.replies.delete(k);
        }
      }
      continue;
    }

    if (next.closeSeq >= 0 && seq >= next.closeSeq) continue;

    const assistantText = group.filter(it => it.role === 'assistant' && it.kind === 'text' && !it.withdrawn);
    if (assistantText.some(it => it.truncated)) return { ok: false, state };
    const cleanSegments = assistantText.map(it => (it.text || '').trim()).filter(Boolean);
    if (cleanSegments.length > 0) next.replies.set(seq, cleanSegments);
    else next.replies.delete(seq);
  }

  if (from >= 0 && to >= 0) {
    if (next.echoSeq > from && next.echoSeq <= to && !groups.has(next.echoSeq)) {
      return { ok: false, state };
    }
    for (const seq of [...next.replies.keys()]) {
      if (seq > from && seq <= to && !groups.has(seq)) next.replies.delete(seq);
    }
  }

  // Enforce global segment count and UTF-8 byte bounds.
  const ordered = [...next.replies.keys()].sort((a, b) => a - b);
  let count = 0;
  let bytes = 0;
  for (const seq of ordered) {
    for (const part of next.replies.get(seq)) {
      if (count >= MAX_ANSWER_SEGMENTS || part.length > MAX_ANSWER_BYTES) return { ok: false, state };
      bytes += utf8Bytes(part) + (count > 0 ? 2 : 0);
      if (bytes > MAX_ANSWER_BYTES) return { ok: false, state };
      count++;
    }
  }

  if (next.reconciling) {
    if (more) {
      next.reconcileCursor = target;
      next.cursor = Math.max(next.cursor, target);
    } else {
      next.cursor = Math.max(next.cursor, target);
      next.reconciling = false;
      next.reconcileCursor = -1;
    }
  } else {
    next.cursor = Math.max(next.cursor, target);
  }
  return { ok: true, state: next };
}

/**
 * Execute one deterministic seeded trace against a candidate window factory and
 * compare every step against the independent reference oracle.
 */
function runSeededTrace(seed, createWindow, stats) {
  const rand = mulberry32(seed * 2654435761 + 0x9e3779b9);
  const isLegacyTrace = seed > 480;
  const baseline = randInt(rand, 0, 12);
  const operation = `op-${seed}`;
  const prompt = `Question ${seed}`;
  const initHistory = isLegacyTrace ? '' : (rand() < 0.7 ? `hist-${seed}` : '');
  const cfg = { operation, prompt, baseline, history: initHistory, legacy: isLegacyTrace };

  const win = createWindow(cfg);
  let oracle = createOracle(cfg);
  assert.deepEqual(observeWindow(win), observeOracle(oracle), `seed=${seed} initial state mismatch`);

  // Simulated authoritative server transcript keyed by seq.
  const transcript = new Map();
  let serverTop = baseline;
  let version = 0;
  let activeHistory = initHistory || (isLegacyTrace ? '' : `hist-${seed}`);
  let lastAcceptedPage = null;

  const nextToken = prefix => `${prefix}-s${seed}-v${++version}`;

  const emitServerSlice = (afterSeq, upToSeq) => {
    const items = [];
    const seqs = [...transcript.keys()].filter(s => s > afterSeq && s <= upToSeq).sort((a, b) => a - b);
    for (const seq of seqs) {
      for (const entry of transcript.get(seq)) items.push({ ...entry });
    }
    return items;
  };

  const applyAdvance = (items, from, to, history, more, label) => {
    const beforeWin = observeWindow(win);
    const beforeOracle = observeOracle(oracle);
    const gotOk = win.advance(items, from, to, history, more);
    const expected = oracleAdvance(oracle, items, from, to, history, more);
    assert.equal(gotOk, expected.ok, `seed=${seed} label=${label}: advance() return mismatch`);
    oracle = expected.state;
    const afterWin = observeWindow(win);
    const afterOracle = observeOracle(oracle);
    if (!gotOk) {
      stats.rejectionAtomicityChecks++;
      assert.deepEqual(afterWin, beforeWin, `seed=${seed} label=${label}: failed advance() mutated window state`);
      assert.deepEqual(afterOracle, beforeOracle, `seed=${seed} label=${label}: failed oracle mutated state`);
    } else {
      lastAcceptedPage = { items: items.map(e => ({ ...e })), from, to, history, more };
    }
    assert.deepEqual(afterWin, afterOracle, `seed=${seed} label=${label}: state diverged from oracle`);
    return gotOk;
  };

  const applyBeginReconcile = label => {
    const gotOk = win.beginReconcile();
    const expected = oracleBeginReconcile(oracle);
    assert.equal(gotOk, expected.ok, `seed=${seed} label=${label}: beginReconcile() mismatch`);
    oracle = expected.state;
    assert.deepEqual(observeWindow(win), observeOracle(oracle), `seed=${seed} label=${label}: post-beginReconcile mismatch`);
    return gotOk;
  };

  const applyCancelReconcile = label => {
    win.cancelReconcile();
    oracle = oracleCancelReconcile(oracle);
    assert.deepEqual(observeWindow(win), observeOracle(oracle), `seed=${seed} label=${label}: post-cancelReconcile mismatch`);
  };

  const appendNewLine = entries => {
    serverTop++;
    const normalized = entries.map((e, idx) => ({
      id: e.id ?? `${serverTop}#${idx}`,
      seq: serverTop,
      kind: e.kind ?? 'text',
      role: e.role,
      text: e.text ?? '',
      clientMsgId: e.clientMsgId ?? '',
      withdrawn: !!e.withdrawn,
      truncated: !!e.truncated
    }));
    transcript.set(serverTop, normalized);
    return serverTop;
  };

  const steps = randInt(rand, 28, 42);
  for (let step = 0; step < steps; step++) {
    // If mid-reconcile, finish or abort reconciliation.
    if (oracle.reconciling) {
      const r = rand();
      if (r < 0.15) {
        applyCancelReconcile(`step${step}:cancel_reconcile`);
        continue;
      }
      if (r < 0.3 && oracle.reconcileCursor < oracle.cursor) {
        // Early-stop fault: more=false with to < cursor must be rejected.
        const shortTo = Math.max(oracle.reconcileCursor, oracle.cursor - 1);
        const items = emitServerSlice(oracle.reconcileCursor, shortTo);
        const ok = applyAdvance(items, isLegacyTrace ? -1 : oracle.reconcileCursor, isLegacyTrace ? -1 : shortTo,
          isLegacyTrace ? '' : activeHistory, false, `step${step}:reconcile_early_stop`);
        if (!isLegacyTrace && !ok) stats.reconcileEarlyStopRejected++;
        continue;
      }
      // Continue reconciliation (either intermediate page with more=true or final page with more=false).
      const canSplit = !isLegacyTrace && oracle.reconcileCursor + 1 < serverTop && rand() < 0.55;
      const pageTo = canSplit ? randInt(rand, oracle.reconcileCursor + 1, serverTop - 1) : serverTop;
      const more = canSplit;
      const items = emitServerSlice(oracle.reconcileCursor, pageTo);
      const ok = applyAdvance(items, isLegacyTrace ? -1 : oracle.reconcileCursor, isLegacyTrace ? -1 : pageTo,
        isLegacyTrace ? '' : activeHistory, more, `step${step}:reconcile_page`);
      if (ok) {
        if (more) stats.reconcileMultiPage++;
        else stats.reconcileSinglePage++;
      }
      continue;
    }

    const roll = rand();

    // 1. Before echo is matched: emit delayed prior answers, other users, or our owner echo.
    if (oracle.echoSeq < 0 && roll < 0.55) {
      const sub = rand();
      if (sub < 0.25) {
        // Delayed answer from a previous turn (possibly truncated!) before owner echo.
        const trunc = rand() < 0.3;
        appendNewLine([{ role: 'assistant', kind: 'text', text: nextToken('prior-ans'), truncated: trunc }]);
        if (trunc) stats.truncatedOutsideTurnIgnored++;
      } else if (sub < 0.4) {
        // Another user's input or withdrawn user input.
        appendNewLine([{ role: 'user', kind: 'text', text: 'Other question', clientMsgId: 'other-op', withdrawn: rand() < 0.4 }]);
      } else if (sub < 0.5) {
        // Own echo withdrawn -> must fail closed atomically when delivered!
        const badSeq = serverTop + 1;
        const badItems = [{ id: `${badSeq}#0`, seq: badSeq, role: 'user', kind: 'text', text: prompt, clientMsgId: operation, withdrawn: true }];
        const ok = applyAdvance(badItems, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : badSeq,
          isLegacyTrace ? '' : activeHistory, false, `step${step}:own_echo_withdrawn`);
        if (!ok) stats.ownEchoWithdrawnRejected++;
        continue;
      } else {
        // Emit our owner echo!
        appendNewLine([{
          role: 'user',
          kind: 'text',
          text: `  ${prompt}  `,
          clientMsgId: isLegacyTrace ? '' : operation
        }]);
        if (rand() < 0.7) {
          // Often followed immediately by partial or empty assistant line.
          appendNewLine([{ role: 'assistant', kind: 'text', text: rand() < 0.35 ? '' : nextToken('partial') }]);
        }
      }
      const items = emitServerSlice(oracle.cursor, serverTop);
      const ok = applyAdvance(items, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : serverTop,
        isLegacyTrace ? '' : activeHistory, false, `step${step}:pre_or_echo_page`);
      if (ok && oracle.echoSeq > 0) {
        if (oracle.matchedLegacy) stats.matchedLegacy++;
        else stats.matchedModern++;
      }
      continue;
    }

    // 2. Same-seq rewrites (partial->final, multi-step streaming, empty->nonempty, withdrawn, multi-block, same-ID dedup, pre-echo, post-close).
    if (oracle.echoSeq > 0 && roll < 0.42) {
      const inTurnSeqs = [...transcript.keys()].filter(s => s > oracle.echoSeq && (oracle.closeSeq < 0 || s < oracle.closeSeq));
      const preEchoSeqs = [...transcript.keys()].filter(s => s > baseline && s < oracle.echoSeq);
      const postCloseSeqs = oracle.closeSeq > 0 ? [...transcript.keys()].filter(s => s >= oracle.closeSeq) : [];

      const sub = rand();
      if (sub < 0.12 && preEchoSeqs.length > 0) {
        // Pre-echo delayed answer renewed in place -> must stay isolated.
        const s = pick(rand, preEchoSeqs);
        const renewed = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken('prior-renewed') }];
        transcript.set(s, renewed);
        const beforeAns = oracle.echoSeq > 0 ? oracleAnswer(oracle) : '';
        const ok = applyAdvance(renewed, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
          isLegacyTrace ? '' : activeHistory, false, `step${step}:pre_echo_rewrite`);
        if (ok) {
          assert.equal(win.answer(), beforeAns);
          stats.preEchoRewriteIgnored++;
        }
        continue;
      }
      if (sub < 0.24 && postCloseSeqs.length > 0) {
        // Post-close answer renewed in place (possibly truncated!) -> must stay isolated.
        const s = pick(rand, postCloseSeqs);
        if (s > oracle.closeSeq) {
          const trunc = rand() < 0.35;
          const renewed = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken('post-renewed'), truncated: trunc }];
          transcript.set(s, renewed);
          const beforeAns = oracleAnswer(oracle);
          const ok = applyAdvance(renewed, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:post_close_rewrite`);
          if (ok) {
            assert.equal(win.answer(), beforeAns);
            stats.postCloseRewriteIgnored++;
            if (trunc) stats.truncatedOutsideTurnIgnored++;
          }
          continue;
        }
      }
      if (inTurnSeqs.length > 0) {
        const s = pick(rand, inTurnSeqs);
        const priorText = (transcript.get(s) || []).filter(e => e.role === 'assistant' && e.kind === 'text' && !e.withdrawn)
          .map(e => (e.text || '').trim()).filter(Boolean).join('\n\n');
        const mode = rand();
        let updatedEntries;
        if (mode < 0.28) {
          // Multi-step streaming same-seq rewrite (3 consecutive updates on same seq).
          let ok = true;
          for (let k = 1; k <= 3 && ok; k++) {
            updatedEntries = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken(`stream-${k}`) }];
            transcript.set(s, updatedEntries);
            ok = applyAdvance(updatedEntries, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
              isLegacyTrace ? '' : activeHistory, false, `step${step}:multi_stream_${k}`);
          }
          if (ok) {
            stats.multiStepStreamingRewrite++;
            stats.sameSeqPartialToFinal++;
            if (s < oracle.cursor) stats.earlierSeqInTurnRewrite++;
          }
          continue;
        } else if (mode < 0.44) {
          // Empty-to-nonempty (or nonempty-to-empty then nonempty).
          if (priorText !== '') {
            const emptyEntries = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: '   ' }];
            transcript.set(s, emptyEntries);
            applyAdvance(emptyEntries, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
              isLegacyTrace ? '' : activeHistory, false, `step${step}:nonempty_to_empty`);
          }
          updatedEntries = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken('filled') }];
          transcript.set(s, updatedEntries);
          if (applyAdvance(updatedEntries, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:empty_to_nonempty`)) {
            stats.emptyToNonemptyRewrite++;
          }
          continue;
        } else if (mode < 0.6) {
          // Assistant withdrawal in place (#41424).
          updatedEntries = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: '', withdrawn: true }];
          transcript.set(s, updatedEntries);
          if (applyAdvance(updatedEntries, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:assistant_withdrawn`)) {
            stats.nonemptyToWithdrawn++;
          }
          continue;
        } else if (mode < 0.76) {
          // Multi-block #part sibling rewrite.
          updatedEntries = [
            { id: `${s}#0`, seq: s, role: 'assistant', kind: 'thinking', text: 'internal' },
            { id: `${s}#1`, seq: s, role: 'assistant', kind: 'text', text: nextToken('blkA') },
            { id: `${s}#2`, seq: s, role: 'assistant', kind: 'text', text: nextToken('blkB') }
          ];
          transcript.set(s, updatedEntries);
          if (applyAdvance(updatedEntries, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:multi_block`)) {
            stats.multiBlockSameSeq++;
          }
          continue;
        } else if (mode < 0.9) {
          // Same-ID duplicate inside one seq group (last write wins).
          const finalText = nextToken('dedup-final');
          const dupPayload = [
            { id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: 'stale-copy' },
            { id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: finalText }
          ];
          transcript.set(s, [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: finalText }]);
          if (applyAdvance(dupPayload, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:same_id_dedup`)) {
            stats.sameIdDedup++;
          }
          continue;
        } else {
          // Truncated in-turn rewrite -> must fail closed atomically without mutating server transcript!
          const truncPayload = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: 'cut…', truncated: true }];
          const ok = applyAdvance(truncPayload, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:truncated_in_turn`);
          if (!ok) stats.truncatedInTurnRejected++;
          continue;
        }
      }
    }

    // 3. Normal forward progression (new assistant text, non-text tail, withdrawn user, closing user, post-close items).
    if (roll < 0.68) {
      const sub = rand();
      if (sub < 0.45) {
        appendNewLine([{ role: 'assistant', kind: 'text', text: rand() < 0.2 ? '' : nextToken('ans') }]);
      } else if (sub < 0.65) {
        appendNewLine([{ role: 'assistant', kind: pick(rand, ['thinking', 'tool_use', 'turn_duration']), text: 'meta' }]);
      } else if (sub < 0.78) {
        // Withdrawn non-own user -> never closes turn!
        appendNewLine([{ role: 'user', kind: 'text', text: 'aborted prompt', clientMsgId: 'other-aborted', withdrawn: true }]);
      } else {
        // Closing non-own user message (+ optional next-turn assistant answer).
        appendNewLine([{ role: 'user', kind: 'text', text: 'Follow-up on other device', clientMsgId: isLegacyTrace ? '' : 'other-device' }]);
        if (rand() < 0.6) {
          appendNewLine([{ role: 'assistant', kind: 'text', text: nextToken('next-turn-ans') }]);
        }
      }
      const items = emitServerSlice(oracle.cursor, serverTop);
      const ok = applyAdvance(items, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : serverTop,
        isLegacyTrace ? '' : activeHistory, false, `step${step}:forward_page`);
      if (ok && oracle.closeSeq >= 0) stats.closed++;
      continue;
    }

    // 4. Authoritative reconciliation cycle (with possible hidden rewrite or folded/vanished seq before reconcile!).
    if (oracle.echoSeq > 0 && roll < 0.82) {
      const inTurnSeqs = [...transcript.keys()].filter(s => s > oracle.echoSeq && (oracle.closeSeq < 0 || s < oracle.closeSeq));
      if (inTurnSeqs.length > 0 && rand() < 0.65) {
        const s = pick(rand, inTurnSeqs);
        if (!isLegacyTrace && rand() < 0.35) {
          // Simulate fold_work pruning seq s out of the authoritative (from, to] window.
          transcript.delete(s);
          stats.authoritativeSpanPrune++;
        } else {
          // Silent server-side rewrite before idle reconcile.
          transcript.set(s, [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken('reconciled') }]);
          stats.sameSeqPartialToFinal++;
          if (s < oracle.cursor) stats.earlierSeqInTurnRewrite++;
        }
      }
      applyBeginReconcile(`step${step}:begin_reconcile`);
      continue;
    }

    // 5. Fault injection & duplicate / out-of-order deliveries!
    const fault = rand();
    if (fault < 0.15 && lastAcceptedPage && !lastAcceptedPage.more) {
      // Exact duplicate delivery of last accepted page -> idempotent!
      const p = lastAcceptedPage;
      if (applyAdvance(p.items, p.from, p.to, p.history, p.more, `step${step}:duplicate_page`)) {
        stats.duplicatePageIdempotent++;
      }
    } else if (fault < 0.3) {
      // Unsorted out-of-order items within one page -> must reject atomically.
      const hi = Math.max(oracle.cursor + 2, 3);
      const lo = hi - 1;
      const unsorted = [
        { id: `${hi}#0`, seq: hi, role: 'assistant', kind: 'text', text: 'later' },
        { id: `${lo}#0`, seq: lo, role: 'assistant', kind: 'text', text: 'earlier' }
      ];
      const ok = applyAdvance(unsorted, isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : hi,
        isLegacyTrace ? '' : activeHistory, false, `step${step}:unsorted_items`);
      if (!ok) stats.unsortedPageRejected++;
    } else if (fault < 0.45 && oracle.cursor > 0 && !isLegacyTrace) {
      // Stale out-of-order page with to < cursor and more=false -> must reject atomically.
      const staleTo = oracle.cursor - 1;
      const staleFrom = Math.max(0, staleTo - 1);
      const ok = applyAdvance([], staleFrom, staleTo, activeHistory, false, `step${step}:stale_to`);
      if (!ok) stats.staleToRejected++;
    } else if (fault < 0.6 && !isLegacyTrace) {
      // Forward gap: from > cursor -> must reject atomically.
      const gapFrom = oracle.cursor + 1;
      const gapTo = gapFrom + 1;
      const ok = applyAdvance(
        [{ id: `${gapTo}#0`, seq: gapTo, role: 'assistant', kind: 'text', text: 'after-gap' }],
        gapFrom, gapTo, activeHistory, false, `step${step}:forward_gap`
      );
      if (!ok) stats.forwardGapRejected++;
    } else if (fault < 0.74 && oracle.history !== '') {
      // History generation reset -> must reject atomically.
      const ok = applyAdvance(
        [{ id: `${oracle.cursor + 1}#0`, seq: oracle.cursor + 1, role: 'assistant', kind: 'text', text: 'new-hist' }],
        oracle.cursor, oracle.cursor + 1, `${oracle.history}-reset`, false, `step${step}:history_reset`
      );
      if (!ok) stats.historyResetRejected++;
    } else if (fault < 0.86) {
      // more_after=true without advancing cursor -> must reject atomically.
      const ok = applyAdvance([], isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
        isLegacyTrace ? '' : activeHistory, true, `step${step}:no_progress_more`);
      if (!ok) stats.noProgressMoreRejected++;
    } else if (oracle.echoSeq > 0 && !isLegacyTrace) {
      // Authoritative span covering echoSeq with echoSeq missing -> must fail closed atomically.
      const from = Math.max(0, oracle.echoSeq - 1);
      const to = Math.max(oracle.cursor, oracle.echoSeq);
      const items = emitServerSlice(from, to).filter(it => it.seq !== oracle.echoSeq);
      const ok = applyAdvance(items, from, to, activeHistory, false, `step${step}:vanished_echo`);
      if (!ok) stats.vanishedEchoRejected++;
    } else {
      // Empty no-op poll at current cursor.
      applyAdvance([], isLegacyTrace ? -1 : oracle.cursor, isLegacyTrace ? -1 : oracle.cursor,
        isLegacyTrace ? '' : activeHistory, false, `step${step}:empty_poll`);
    }
  }
}

function emptyStats() {
  return {
    matchedModern: 0,
    matchedLegacy: 0,
    closed: 0,
    sameSeqPartialToFinal: 0,
    multiStepStreamingRewrite: 0,
    emptyToNonemptyRewrite: 0,
    nonemptyToWithdrawn: 0,
    multiBlockSameSeq: 0,
    sameIdDedup: 0,
    earlierSeqInTurnRewrite: 0,
    preEchoRewriteIgnored: 0,
    postCloseRewriteIgnored: 0,
    duplicatePageIdempotent: 0,
    authoritativeSpanPrune: 0,
    vanishedEchoRejected: 0,
    unsortedPageRejected: 0,
    staleToRejected: 0,
    forwardGapRejected: 0,
    historyResetRejected: 0,
    noProgressMoreRejected: 0,
    ownEchoWithdrawnRejected: 0,
    truncatedInTurnRejected: 0,
    truncatedOutsideTurnIgnored: 0,
    reconcileSinglePage: 0,
    reconcileMultiPage: 0,
    reconcileEarlyStopRejected: 0,
    rejectionAtomicityChecks: 0
  };
}

test('model checker: 600 seeded traces match independent reference oracle with non-vacuous coverage', () => {
  const stats = emptyStats();
  const factory = ({ operation, prompt, baseline, history, legacy }) =>
    new XiaoYiReplyWindow(operation, prompt, baseline, history, legacy);

  for (let seed = 1; seed <= 600; seed++) {
    runSeededTrace(seed, factory, stats);
  }

  for (const [metric, count] of Object.entries(stats)) {
    assert.ok(count >= 10, `expected non-vacuous coverage for ${metric}, got ${count}`);
  }
});

test('anti-vacuity: seeded model checker kills the pre-fix item.seq <= cursor skip mutant', () => {
  /**
   * Minimal reproduction of the PR #45708 P1 #1 defect (`XiaoYiDelivery.ts:87`):
   * skipping `item.seq <= this.cursor` drops same-sequence partial -> final rewrites.
   */
  class PreFixSeqSkipMutant {
    constructor(operation, prompt, baseline, history, legacy) {
      this.operation = operation;
      this.prompt = prompt.trim();
      this.baseline = baseline;
      this.cursor = baseline;
      this.history = history;
      this.legacy = legacy;
      this.closed = false;
      this.matched = false;
      this.echoSeq = -1;
      this.segments = [];
      this.bytes = 0;
      this.reconciling = false;
      this.reconcileCursorPos = -1;
    }
    beginReconcile() {
      if (!this.matched || this.echoSeq <= 0) return false;
      this.reconciling = true;
      this.reconcileCursorPos = Math.max(this.baseline, this.echoSeq - 1);
      return true;
    }
    cancelReconcile() { this.reconciling = false; this.reconcileCursorPos = -1; }
    isReconciling() { return this.reconciling; }
    pollCursor() { return this.reconciling ? this.reconcileCursorPos : this.cursor; }
    matchedSeq() { return this.echoSeq; }
    hasTailAfterEcho() { return this.matched && this.echoSeq > 0 && this.cursor > this.echoSeq; }
    acceptsQuestion() { return !this.closed && this.matched; }
    answer() { return this.matched ? this.segments.join('\n\n') : ''; }
    advance(items, from, to, history, more) {
      if (history && this.history && history !== this.history) return false;
      if (history) this.history = history;
      if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from > this.cursor ||
        (to >= 0 && to < this.cursor)) return false;
      if (to >= 0 || from >= 0 || history || more) this.legacy = false;
      let last = this.cursor;
      for (const item of items) {
        if (!Number.isSafeInteger(item.seq) || item.seq <= 0 || (to >= 0 && item.seq > to)) return false;
        if (item.seq <= this.cursor) continue; // <-- THE PRE-FIX DEFECT
        if (item.seq < last) return false;
        last = item.seq;
        if (this.closed) continue;
        if (item.role === 'user') {
          const own = item.clientMsgId === this.operation;
          if (own && item.withdrawn) return false;
          if (item.withdrawn) continue;
          if (this.matched) {
            if (!own) this.closed = true;
            continue;
          }
          this.segments = [];
          this.bytes = 0;
          this.matched = own || (!item.clientMsgId && this.legacy && item.text.trim() === this.prompt);
          if (this.matched) this.echoSeq = item.seq;
          continue;
        }
        if (item.role !== 'assistant' || item.kind !== 'text' || item.withdrawn) continue;
        if (!this.matched) continue;
        const clean = (item.text || '').trim();
        if (item.truncated || !clean) { if (item.truncated) return false; continue; }
        this.segments.push(clean);
      }
      const next = to < 0 ? last : to;
      if (more && next <= this.cursor) return false;
      this.cursor = next;
      if (!more) { this.reconciling = false; this.reconcileCursorPos = -1; }
      return true;
    }
  }

  let killedSeed = -1;
  let failureMessage = '';
  for (let seed = 1; seed <= 25; seed++) {
    try {
      runSeededTrace(seed, cfg => new PreFixSeqSkipMutant(cfg.operation, cfg.prompt, cfg.baseline, cfg.history, cfg.legacy), emptyStats());
    } catch (err) {
      killedSeed = seed;
      failureMessage = String(err.message || err);
      break;
    }
  }
  assert.ok(killedSeed > 0, 'model checker must kill the item.seq <= cursor skip mutant');
  assert.match(failureMessage, /mismatch|diverged/i);
});

test('minimized: multi-step streaming same-seq rewrite (600 updates) never overflows segment or byte budgets', () => {
  const win = new XiaoYiReplyWindow('op-stream', 'Summarize', 10, 'h1', false);
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Summarize', clientMsgId: 'op-stream' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Token 0' }
  ], 10, 12, 'h1', false), true);
  assert.equal(win.answer(), 'Token 0');

  for (let step = 1; step <= 600; step++) {
    assert.equal(win.advance([
      { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: `Token ${step}` }
    ], 12, 12, 'h1', false), true, `rewrite step ${step} failed`);
  }
  assert.equal(win.answer(), 'Token 600');
  assert.equal(win.cursor, 12);
});

test('minimized: empty-to-nonempty, multi-block #part, same-ID dedup, and withdrawal in place', () => {
  const win = new XiaoYiReplyWindow('op-1', 'Q', 5, 'h1', false);
  // Start with empty assistant line at seq 7.
  assert.equal(win.advance([
    { id: '6#0', seq: 6, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-1' },
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: '   ' }
  ], 5, 7, 'h1', false), true);
  assert.equal(win.answer(), '');
  assert.equal(win.hasTailAfterEcho(), true);

  // Empty -> multi-block #part rewrite with same-ID duplicate superseded in place.
  assert.equal(win.advance([
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: 'draft-a' },
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: 'Part A' },
    { id: '7#1', seq: 7, role: 'assistant', kind: 'text', text: 'Part B' }
  ], 7, 7, 'h1', false), true);
  assert.equal(win.answer(), 'Part A\n\nPart B');

  // Same-seq withdrawal clears seq 7 completely.
  assert.equal(win.advance([
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: '', withdrawn: true }
  ], 7, 7, 'h1', false), true);
  assert.equal(win.answer(), '');
});

test('minimized: multi-page reconciliation allows intermediate to < cursor and rejects early-stop to < cursor', () => {
  const win = new XiaoYiReplyWindow('op-mp', 'Q', 10, 'h1', false);
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-mp' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Partial 1' },
    { id: '13#0', seq: 13, role: 'assistant', kind: 'text', text: 'Folded draft' },
    { id: '15#0', seq: 15, role: 'assistant', kind: 'text', text: 'Partial 2' }
  ], 10, 15, 'h1', false), true);

  assert.equal(win.beginReconcile(), true);
  assert.equal(win.pollCursor(), 10);

  // Page 1 covers (10, 14] with more=true (to=14 < cursor=15 is valid mid-reconcile);
  // seq 12 is finalized and seq 13 disappeared (folded away).
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-mp' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Final 1' }
  ], 10, 14, 'h1', true), true);
  assert.equal(win.isReconciling(), true);
  assert.equal(win.pollCursor(), 14);
  assert.equal(win.cursor, 15);
  assert.equal(win.answer(), 'Final 1\n\nPartial 2');

  // Early-stop fault: more=false with to=14 < cursor=15 must fail closed atomically.
  assert.equal(win.advance([], 14, 14, 'h1', false), false);
  assert.equal(win.isReconciling(), true);
  assert.equal(win.pollCursor(), 14);

  // Final reconcile page catches back up to cursor=15 and finalizes seq 15.
  assert.equal(win.advance([
    { id: '15#0', seq: 15, role: 'assistant', kind: 'text', text: 'Final 2' }
  ], 14, 15, 'h1', false), true);
  assert.equal(win.isReconciling(), false);
  assert.equal(win.pollCursor(), 15);
  assert.equal(win.answer(), 'Final 1\n\nFinal 2');
});

test('minimized: legacy re-delivery of own echo at echoSeq never falsely closes the window', () => {
  const win = new XiaoYiReplyWindow('op-legacy', 'Hello', 1, '', true);
  assert.equal(win.advance([
    { seq: 2, role: 'assistant', kind: 'text', text: 'Delayed prior answer' },
    { seq: 3, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 4, role: 'assistant', kind: 'text', text: 'Partial legacy' }
  ], -1, -1, '', false), true);
  assert.equal(win.matchedSeq(), 3);
  assert.equal(win.closed, false);
  assert.equal(win.answer(), 'Partial legacy');

  assert.equal(win.beginReconcile(), true);
  assert.equal(win.pollCursor(), 2);
  assert.equal(win.advance([
    { seq: 2, role: 'assistant', kind: 'text', text: 'Delayed prior renewed' },
    { seq: 3, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 4, role: 'assistant', kind: 'text', text: 'Final legacy' }
  ], -1, -1, '', false), true);
  assert.equal(win.closed, false);
  assert.equal(win.acceptsQuestion(), true);
  assert.equal(win.answer(), 'Final legacy');

  // A subsequent identical prompt at seq > echoSeq still closes the turn.
  assert.equal(win.advance([
    { seq: 5, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 6, role: 'assistant', kind: 'text', text: 'Second turn' }
  ], -1, -1, '', false), true);
  assert.equal(win.closed, true);
  assert.equal(win.answer(), 'Final legacy');
});

test('minimized: rejection atomicity on truncated item, byte overflow, and vanished/corrupted echo', () => {
  const win = new XiaoYiReplyWindow('op-atom', 'Q', 0, 'h1', false);
  assert.equal(win.advance([
    { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-atom' },
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Good' }
  ], 0, 2, 'h1', false), true);
  const snap = observeWindow(win);

  // Valid item 2 + truncated item 3 in same page -> whole page rejected atomically.
  assert.equal(win.advance([
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Should not commit' },
    { id: '3#0', seq: 3, role: 'assistant', kind: 'text', text: 'Cut…', truncated: true }
  ], 2, 3, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);

  // Byte budget overflow (> 128 KiB) -> rejected atomically.
  assert.equal(win.advance([
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'x'.repeat(MAX_ANSWER_BYTES + 1) }
  ], 2, 2, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);

  // Own echo overwritten at seq 1 -> rejected atomically.
  assert.equal(win.advance([
    { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Someone else', clientMsgId: 'other' },
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Hijacked' }
  ], 0, 2, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);

  // Own echo missing inside authoritative (0, 2] -> rejected atomically.
  assert.equal(win.advance([
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Orphaned' }
  ], 0, 2, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);
});

test('seeded HeadlessHubService idle-settlement reconciliation converges to authoritative server transcript (40 seeds)', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rand = mulberry32(seed * 1664525 + 1013904223);
    const f = fixture();
    f.rows.interactions = [];

    const baseline = randInt(rand, 2, 10);
    const transcript = [];
    for (let s = 1; s <= baseline; s++) {
      transcript.push({ id: `${s}#0`, seq: s, role: 'user', kind: 'text', text: `Old ${s}`, client_msg_id: `old-${s}` });
    }
    let nextSeq = baseline;
    let opId = '';
    let workingStepsLeft = randInt(rand, 1, 3);
    let replySeqs = [];
    let settled = false;
    let authoritativeExpected = '';

    const pushLine = entry => {
      nextSeq++;
      const row = { id: `${nextSeq}#0`, seq: nextSeq, ...entry };
      transcript.push(row);
      return row;
    };

    f.respond = (path, method) => {
      if (method === 'POST' && path.endsWith('/messages')) {
        opId = f.calls.at(-1).opId;
        // Optional delayed prior-turn answer before our owner echo.
        if (rand() < 0.5) {
          pushLine({ role: 'assistant', kind: 'text', text: `Delayed prior ${seed}` });
        }
        pushLine({ role: 'user', kind: 'text', text: `Prompt ${seed}`, client_msg_id: opId });
        const segCount = randInt(rand, 1, 3);
        for (let k = 0; k < segCount; k++) {
          const row = pushLine({ role: 'assistant', kind: 'text', text: k === 0 && rand() < 0.35 ? '' : `Partial-${seed}-${k}` });
          replySeqs.push(row);
          if (rand() < 0.4) {
            pushLine({ role: 'assistant', kind: 'thinking', text: 'internal' });
          }
        }
        return { delivered: 'yes' };
      }
      if (path.includes('/items?')) {
        const afterParam = new URL(path, 'https://example.com').searchParams.get('after_seq');
        if (afterParam === null) {
          return { items: transcript.slice(-2), to_seq: baseline, history: `h-${seed}` };
        }
        const after = Number(afterParam);
        const items = transcript.filter(it => it.seq > after).map(it => ({ ...it }));
        return { from_seq: after, to_seq: nextSeq, history: `h-${seed}`, items };
      }
      if (path === '/api/v1/sessions') {
        if (workingStepsLeft > 0) {
          workingStepsLeft--;
          // Mutate partial lines in place while working.
          for (let k = 0; k < replySeqs.length; k++) {
            replySeqs[k].text = `Stream-${seed}-${k}-r${workingStepsLeft}`;
          }
          if (workingStepsLeft === 0 && !settled) {
            settled = true;
            // Final authoritative in-place rewrite right as turn settles to idle!
            const finalParts = [];
            for (let k = 0; k < replySeqs.length; k++) {
              replySeqs[k].text = `Final-${seed}-${k}`;
              finalParts.push(replySeqs[k].text);
            }
            authoritativeExpected = finalParts.join('\n\n');
            return { sessions: [{ machine_id: 'm1', id: 'main', state: 'idle' }] };
          }
          return { sessions: [{ machine_id: 'm1', id: 'main', state: 'working' }] };
        }
        return { sessions: [{ machine_id: 'm1', id: 'main', state: 'idle' }] };
      }
    };

    const result = await f.hub.askPersona(`Prompt ${seed}`);
    assert.equal(f.writes().length, 1, `seed=${seed}`);
    assert.equal(result.pending, false, `seed=${seed}`);
    assert.equal(result.answer, authoritativeExpected, `seed=${seed}: failed to converge to authoritative final text`);
  }
});
