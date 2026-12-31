// The real Rust host projection and ArkTS registration path; no device NAPI runtime is loaded.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { test } from 'node:test';
import { hostAgentViews, hostNeedsYou } from '../agent-view-core.mjs';
import { resolveArkTSImport } from '../support/arkts-import.mjs';
import { startCore } from './host.mjs';

const { version, cases } = JSON.parse(readFileSync(new URL('../../../spec/fixtures/needs-you/cases.json', import.meta.url), 'utf8'));
const names = [
  'cards_of_one_session_are_one_row',
  'a_session_waiting_in_its_terminal_is_a_row',
  'rows_go_oldest_first',
  'a_card_with_no_session_is_its_own_row',
  'a_card_makes_its_session_wait_whatever_its_state',
  'persona_conversations_are_not_agents',
  'muted_and_quiet_agents_are_rows_but_not_on_the_badge',
  'other_states_do_not_need_the_user',
  'a_childs_card_counts_under_its_parent',
  'a_side_counts_under_its_parent',
  'a_quiet_tasks_card_is_a_row_but_not_on_the_badge',
  'a_directory_hidden_card_counts_nowhere',
  'a_held_card_is_listed_but_counts_nowhere',
  'a_handed_card_beside_a_held_one_counts',
  'a_routed_terminal_question_is_held',
  'a_supervisor_held_card_beside_an_open_one_leaves_the_row',
  'an_elicitation_makes_its_session_wait',
  'waiting_bot_home_chat_counts_beside_ordinary_agents',
];
assert.equal(version, 1);
assert.deepEqual(cases.map(c => c.name), names, 'exact Agents manifest');

// The manager sample, not a client-specific known difference, owns the additional nonzero subset.
const samples = JSON.parse(readFileSync(new URL('../../../spec/fixtures/counts/view_samples.json', import.meta.url), 'utf8'));
const bot = samples.cases.find(c => c.name === 'waiting_bot_home_chat_is_counted_in_bot_homes');
assert.equal(bot.input.needs_you, names.at(-1));
const homes = bot.expected.view.counts.agents_needs_you.bot_homes;
assert.equal(homes, 1);
function canonical(c) {
  return c.name === bot.input.needs_you ? { ...c.expected, bot_homes: homes } : c.expected;
}

test('ArkTS host: 18 complete Agents Needs You projections and negative controls', async t => {
  const host = startCore();
  t.after(() => host.kill());
  for (const c of cases) {
    const actual = await host.projection('needs_you', c.input);
    const expected = canonical(c);
    assert.deepEqual(actual, expected, c.name);
    assert.notDeepEqual(actual, { ...expected, header: expected.header + 1 }, `${c.name}: wrong header`);
  }
  for (const bad of [{}, [], { ...cases[0].input, interactions: [{}] },
    { ...cases[0].input, sessions: [{ ...cases[0].input.sessions[0], state_since: '2026-11-10T08:00:00+25:00' }] },
    { ...cases[0].input, sessions: [{ machine_id: 'm', session_id: '' }] }]) {
    await assert.rejects(host.projection('needs_you', bad), /needs_you:/);
  }
  await assert.rejects(host.projectionJSON('not JSON'), /not valid JSON/);
  await host.end();
});

// Import the production registry and consumer. Only the native module is substituted, using the
// synchronous host helper so the exact payload emitted by the consumer reaches Rust.
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_core_ohos.so') return { url: 'needs-you-native:', shortCircuit: true };
    if (context.parentURL?.endsWith('/PersonaCore.ts') && specifier === '../generated/Wire') {
      return resolveArkTSImport('./rustcore/Wire', context.parentURL);
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'needs-you-native:') return { format: 'module', shortCircuit: true, source: 'export default {};' };
    if (!url.endsWith('.ets') && !url.endsWith('.ts')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '').replace(/^@Concurrent\s*$/gm, '');
    return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source, { mode: 'transform' }) };
  },
});
const { default: native } = await import('libpersona_core_ohos.so');
const { registerNativeCoreProjections, resetNativeCoreProjections } = await import('../../entry/src/main/ets/platform/NativeCore.ets');
const { registerCoreProjections, hasCoreProjection } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { ResourceRow } = await import('../../entry/src/main/ets/models/Wire.ets');
const { agentAttentionCards, waitingAgentBadgeTally } = await import('../../entry/src/main/ets/models/AgentAttention.ets');

function tally({ sessions, interactions, mutes, quiet }, authoritative = true) {
  const rows = sessions.map(s => ResourceRow.from(s, 'session'));
  const agents = quiet.map(key => {
    const [machine_id, session_id] = key.split('/');
    return { machine_id, session_id };
  });
  const muted = (row, space) => {
    const id = `${row.machine}/${row.session}`;
    return mutes.sessions.includes(id) || !mutes.allowed.includes(id) && mutes.spaces.includes(`${row.machine}/${space}`);
  };
  return waitingAgentBadgeTally(rows, [ResourceRow.from({ id: 'q', quiet: true, agents }, 'todo')],
    agentAttentionCards(interactions, 'owner'), 'group', 'owner', muted, authoritative);
}

test('HarmonyOS: muted askers still explain their wait under a different, unmuted host', t => {
  t.after(resetNativeCoreProjections);
  registerNativeCoreProjections();
  let projected;
  registerCoreProjections({ coreProjectNeedsYou: raw => {
    projected = JSON.parse(hostNeedsYou(raw));
    return JSON.stringify(projected);
  } });
  const input = structuredClone(cases.find(c => c.name === 'a_childs_card_counts_under_its_parent').input);
  const [parent, child] = input.sessions;
  child.folded_under_machine_id = parent.machine_id;
  child.machine_id = 'other';
  const card = input.interactions[0];
  card.machine_id = child.machine_id;
  card.folded_under_machine_id = parent.machine_id;
  card.muted = true;
  card.delegating = true;
  input.mutes.sessions = ['other/worker'];
  const rows = [{ id: 'agent:studio/lead', cards: ['ix-child'] }];
  for (const kind of ['question', 'screen', 'permission']) {
    card.kind = kind;
    projected = undefined;
    assert.equal(tally(input).count, 0, kind);
    assert.deepEqual(projected, { rows: kind === 'question' ? rows : [], badge_rows: [], badge: 0, header: 0 });
  }
  card.delegating = false;
  assert.equal(tally(input).count, 1, 'only the host mute decides whether a folded owner card counts');
  assert.deepEqual(projected.badge_rows, rows);
  input.mutes.sessions.push('studio/lead');
  assert.equal(tally(input).count, 0);
  assert.deepEqual(projected.rows, rows);
  // Widgets may not have a local mute callback. A hub-stamped root is still listed, but silent.
  const direct = structuredClone(cases[4].input);
  direct.interactions[0].muted = true;
  assert.equal(tally(direct).count, 0);
  assert.deepEqual(projected.rows, cases[4].expected.rows);
  direct.interactions[0].hidden_by_directory = true;
  assert.equal(tally(direct).count, 0);
  assert.deepEqual(projected.rows, []);
});

test('HarmonyOS: display copies carry their delivery state without contributing a card', t => {
  t.after(resetNativeCoreProjections);
  registerNativeCoreProjections();
  let projected;
  registerCoreProjections({ coreProjectNeedsYou: raw => {
    projected = JSON.parse(hostNeedsYou(raw));
    return JSON.stringify(projected);
  } });
  const input = structuredClone(cases[4].input);
  const card = { ...input.interactions[0], kind: 'question' };
  for (const state of [{ question_source_unavailable: true }, { answer_delivery: 'queued' },
    { answer_delivery: 'unconfirmed' }, { answer_delivery: 'future_delivery' }]) {
    for (const interaction of [{ ...card, ...state }, { ...state, interaction: card }]) {
      input.interactions = [interaction];
      projected = undefined;
      assert.equal(tally(input).count, 0);
      assert.deepEqual(projected, { rows: [], badge_rows: [], badge: 0, header: 0 });
    }
  }
  input.interactions = [{ ...card, answer_delivery: 'queued' }, { ...card, id: 'open', answer_delivery: 'dialog_open' }];
  assert.equal(tally(input).count, 1);
  assert.deepEqual(projected.badge_rows, [{ id: 'agent:studio/s1', cards: ['open'] }]);
});

test('HarmonyOS: registered old-hub badge reaches Rust, never overrides sent views, and falls back safely', t => {
  t.after(resetNativeCoreProjections);
  let fallbacks = 0;
  native.coreProjectAgentViews = raw => { fallbacks++; return hostAgentViews(raw); };
  assert.ok(!registerNativeCoreProjections().includes('coreProjectNeedsYou'));
  assert.equal(tally(cases[0].input).count, 1);
  assert.equal(fallbacks, 1);
  let response, payload;
  native.coreProjectNeedsYou = raw => {
    payload = JSON.parse(raw);
    response = JSON.parse(hostNeedsYou(raw));
    return JSON.stringify(response);
  };
  assert.ok(registerNativeCoreProjections().includes('coreProjectNeedsYou'));
  registerCoreProjections({ coreProjectSort: () => '' }); // merging hooks must retain the projection
  for (const c of cases) {
    response = undefined;
    const result = tally(c.input);
    assert.deepEqual(response, canonical(c), `${c.name}: payload projected through registered hook`);
    for (const card of payload.interactions) {
      assert.deepEqual(Object.keys(card).sort(), ['created_at', 'delegating', 'id', 'kind', 'machine_id', 'session_id']);
    }
    assert.ok(payload.sessions.every(s => !('title' in s) && !('cwd' in s)));
    assert.deepEqual(result, { count: c.expected.badge, botHomes: canonical(c).bot_homes ?? 0 }, c.name);
  }
  // The last card is one nanosecond after the dialog despite its earlier local date.
  const ordered = cases.find(c => c.name === 'rows_go_oldest_first');
  const mixed = structuredClone(ordered.input);
  mixed.sessions[1].state_since = '2024-03-01T08:00:00.123456+08:00';
  mixed.sessions[1].updated_at = '2024-02-29T18:30:01-05:30';
  mixed.interactions[0].created_at = '2024-02-29T18:30:00.123456001-05:30';
  mixed.interactions[1].created_at = '2024-03-01T00:00:00.123Z';
  // Neither a held child dialog nor an earlier display copy should change the expected rows.
  mixed.sessions.push(
    { machine_id: 'studio', session_id: 'parent', state: 'working' },
    { machine_id: 'studio', session_id: 'child', state: 'needs_you', folded_under: 'parent' },
  );
  mixed.interactions.push(
    { id: 'held', machine_id: 'studio', session_id: 'child', kind: 'screen', delegating: true },
    { ...mixed.interactions[0], id: 'copy', answer_delivery: 'queued', created_at: '2024-02-29T23:59:59Z' },
  );
  response = undefined;
  assert.deepEqual(tally(mixed), { count: 3, botHomes: 0 });
  assert.deepEqual(response, ordered.expected, 'registered hook orders mixed zones by instant');
  assert.equal(fallbacks, 1, 'no silent fallback on a valid snapshot');
  response = undefined;
  const sent = structuredClone(cases[0].input);
  sent.sessions[0].view = { phase: 'idle', rank: 40 };
  assert.equal(tally(sent).count, 0, 'a manager view wins over pending cards');
  assert.equal(fallbacks, 1);
  assert.equal(tally(cases[0].input, false).count, 1);
  assert.equal(fallbacks, 2, 'before the read, use session-only inference');
  const large = structuredClone(cases[1].input);
  large.sessions = Array.from({ length: 201 }, (_, i) => ({ ...large.sessions[0], session_id: `s${i}` }));
  assert.equal(tally(large).count, large.sessions.length, 'never truncate the old path to the bridge budget');
  assert.equal(fallbacks, 3);
  sent.sessions.push({ machine_id: 'm', session_id: 'other', state: 'needs_you' });
  assert.equal(tally(sent).count, 1, 'a mixed snapshot preserves the manager decision');
  assert.equal(fallbacks, 4);
  assert.equal(response, undefined);
  for (const bad of [() => { throw new Error('unavailable'); }, () => 'not JSON', () => '{}',
    () => '{"rows":[],"badge_rows":[],"header":0,"badge":0,"bot_homes":1}']) {
    registerCoreProjections({ coreProjectNeedsYou: bad });
    const before = fallbacks;
    assert.equal(tally(cases[0].input).count, 1);
    assert.equal(fallbacks, before + 1);
  }
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectNeedsYou'), false);
  assert.equal(tally(cases[0].input).count, 1);
});
