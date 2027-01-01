// Opt-in live differential. The hub, Web and Rust receive only inputs. Use a Go
// test overlay and Vite's module loader, not a running hub or a client page.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');
const fixture = kind => JSON.parse(readFileSync(join(root, `spec/fixtures/${kind}/cases.json`), 'utf8'));
const instant = '2026-01-02T03:04:05Z';

function goRows(input) {
  const dir = mkdtempSync(join(tmpdir(), 'bot-sessions-'));
  try {
    const overlay = join(dir, 'overlay.json');
    writeFileSync(join(dir, 'requests.json'), JSON.stringify(input));
    writeFileSync(overlay, JSON.stringify({ Replace: {
      [join(root, 'server/internal/assistant/fleetstate/native_bot_sessions_test.go')]:
        join(root, 'native/app-core/tests/bot_sessions_go_test.go'),
    } }));
    execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
      '-count=1', `-overlay=${overlay}`, '-run=^Test(NativeBotSessions|BotSessionsFixtures|OrcaBotQuestionRowAwaitsNoReply)$',
      './internal/assistant/fleetstate'], { cwd: root, stdio: 'inherit', timeout: 600000,
      env: { ...process.env, PERSONA_BOT_TEST_DIR: dir } });
    return JSON.parse(readFileSync(join(dir, 'rows.json'), 'utf8'));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

function botInputs() {
  const inputs = fixture('bot-sessions').cases.map(c => c.input);
  const base = { machine_id: 'hub', session_id: 'session', source_kind: 'runtime', updated_at: instant,
    last_text: 'Ready. Which option should we pick?', status: 'done' };
  for (const bot of [{}, { home: true }, { name: 'Helper' }, { id: 'b', untitled: true }, { id: 'b', blocked: true }]) {
    inputs.push({ row: { ...base, bot }, seen_at: '' });
  }
  for (const bot of [undefined, { id: 'b', name: 'Helper', home: true }, { id: 'b', name: 'Helper', home: false }]) {
    for (const status of ['done', 'idle', 'working', 'offline', 'blocked', 'interrupted', 'future']) {
      for (const seen_at of ['', '2026-01-02T03:04:02.999999999Z', '2026-01-02T11:04:03+08:00', instant]) {
        for (let n = 0; n < 32; n++) {
          inputs.push({ seen_at, row: { ...base, bot, status, pending_interactions: n & 1, archived: !!(n & 2),
            runtime_read_turn: n & 4 ? 'r' : '', runtime_marked_unread: !!(n & 8), asks_read: !!(n & 16) } });
        }
      }
    }
    for (const patch of [
      { asks: 'Keep?', asks_read: true }, { last_text: 'Changed? …' }, { last_text: ' ' }, { last_text: 'API Error: test' },
      { last_text: 'Prompt is too long.' }, { last_text: 'Usage: API Error: quoted' }, { last_text: 'Please run /login' },
      { last_text: 'Select? `<closeout status="done"></closeout>`' }, { last_text: 'Select? <closeout status="done"></closeout>' },
      { last_text: 'Select? <closeout status="done">missing: examples</closeout>' },
      { last_text: 'Let me know which option.' }, { last_text: 'Is there anything else I can help with?' },
      { last_text: 'Ready. **Which `a.b`?** Let me know if you have any questions.' },
      { last_text: '## Next?\n> Reply?\n~~~\nReady?\n~~~\n```js\nwait?' }, { last_text: '🌱'.repeat(123) + '?' },
      { last_text: '要不要重跑，由负责人决定。' }, { last_text: '是否继续等明天再定' }, { last_text: 'ほかに何かありますか？' },
      { assistant: true }, { starting: true }, { start_error: 'stop' }, { start_error_code: 'unavailable' }, { loop: {} },
      { turn_error: 'fail' }, { turn_error_kind: 'user' }, { turn_error_code: 'fail' }, { failure_reason: 'fail' },
      { work: { phase: 'done', line: 'Done' } }, { work: { phase: 'blocked', on: 'user', deferred: true } },
      { work: { phase: 'blocked', on: 'agent' } }, { work: { phase: 'blocked', on: 'user' }, last_text: '' },
      { workflows: [{ running: true }] }, { subagents: [{ running: true }] }, { background: [{ kind: 'shell' }] },
      { background: [{ kind: 'shell' }], background_stalled_since: instant }, { background: [{ daemon: true }] },
      { quiet_end: true }, { quiet_end: true, said_at: instant }, { quiet_end: true, said_at: instant, runtime_read_at: instant },
      { status: 'interrupted', state: 'offline', starting: true }, { status: 'interrupted', state: 'needs_you' },
      { source_kind: 'other', runtime_read_turn: 'r', runtime_marked_unread: true }, { updated_at: '0001-01-01T00:00:00Z' },
    ]) {
      for (const pending_interactions of [0, 1]) inputs.push({ row: { ...base, bot, pending_interactions, ...patch }, seen_at: '' });
    }
  }
  return inputs;
}

function cardInputs() {
  const inputs = fixture('passed-up-cards').cases.map(c => c.input);
  for (const field of ['what', 'why_now', 'recommend', 'cost', 'reason', 'deadline']) {
    for (let n = 0; n < 512; n++) {
      const input = structuredClone(inputs[n & 1 ? 5 : 0]);
      const [card] = input.interactions;
      const asker = input.sessions.at(-1);
      const key = `hub/${asker.session_id}`;
      card.delegating = !!(n & 2);
      card.delegate = { [field]: n & 4 ? instant : ' \n' };
      if (n & 8) card.manager = 'another';
      if (n & 16) asker.hidden_by_directory = true;
      if (n & 32) asker.session_hidden = true;
      asker.space_name = 'space';
      input.mutes = { sessions: n & 64 ? [key] : [], spaces: n & 128 ? ['hub/space'] : [], allowed: n & 256 ? [key] : [] };
      inputs.push(input);
    }
  }
  for (const change of [{ delegate: {} }, { delegate: { links: [] } }, { answer_delivery: 'queued' },
    { answer_delivery: 'unconfirmed' }, { question_source_unavailable: true }, { kind: 'elicitation' },
    { kind: 'screen' }, { kind: 'future' }, { mirror_of: 'original' }]) {
    const input = structuredClone(inputs[0]);
    Object.assign(input.interactions[0], change);
    inputs.push(input);
  }
  return inputs;
}

function exportInputs() {
  const { words, meta, cases } = fixture('chat-export');
  words.partialUnknown = 'Incomplete.';
  const inputs = cases.map(({ items, work, partial }) => ({ items, meta, work, words, partial, time: 'utc' }));
  const item = (id, kind, patch) => ({ id: String(id), seq: id, role: 'assistant', kind, ts: instant, ...patch });
  const user = (id, text, patch) => item(id, 'text', { role: 'user', text, ...patch });
  const reply = (id, text, patch) => item(id, 'text', { text, ...patch });
  const batches = [[], [reply(1, 'missing', { ts: 'bad' })],
    [user(1, '   '), reply(2, 'A'), user(3, 'do not use', { injected: { line: ' ' } }), reply(4, 'B')],
    [reply(1, 'A\n\nB'), item(2, 'notice', { text: 'one\n\ntwo' }), reply(3, 'C')],
    [item(1, 'fold'), item(2, 'recap'), item(3, 'unknown'), reply(4, 'Body', { ts: '2026-11-10T01:23:04+08:00' })],
    [user(1, 'a', { client_msg_id: 'm' }), item(2, 'image', { role: 'user', client_msg_id: 'm' }), user(3, 'b', { from: 'Worker' })],
    [user(1, 'unused', { from: 'Worker', injected: { kind: 'task_notice', line: ' First ', detail: ' Second ' } })],
    [item(1, 'visualization', { visualization: { path: 'C:\\files\\plot.html\\' } }), item(2, 'visualization')],
    [user(1, '<persona-context kind="compaction-recovery">omit</persona-context>\n<persona-context checkpoint="r" url="">keep</persona-context>')],
    [item(1, 'tool_use', { tool_name: '<&>', tool_use_id: 'call', tool_input: { z: 'x', command: 'a'.repeat(78) + '&<>', a: [true, null, { b: '`````' }] } }),
      item(2, 'tool_result', { role: 'user', tool_use_id: 'call', text: 'a\n\n````\n', is_error: true }),
      item(3, 'image', { role: 'user', tool_use_id: 'call' })],
    [item(1, 'image', { role: 'user', tool_use_id: 'outside' }), item(2, 'image', { role: 'user', tool_use_id: 'outside' })],
    [user(1, '', { full_size: 100 }), item(2, 'thinking', { full_size: 20 })],
    [user(1, 'withdrawn draft', { withdrawn: true }), reply(2, 'kept', { ts: '2026-11-11T09:00:00Z' })],
    [user(1, 'withdrawn draft', { withdrawn: true })],
    [item(1, 'tool_use', { tool_use_id: 't' }), item(2, 'tool_result', { role: 'user', tool_use_id: 't', withdrawn: true, text: 'withdrawn result' }),
      item(3, 'image', { tool_use_id: 't', withdrawn: true })],
    [user(1, '<persona-context kind="compaction-recovery">a<persona-context>nested</persona-context>\nKeep')],
    [user(1, '<persona-context kind="compaction-recovery">omit</persona-context>\nKeep')],
    ...[null, {}, [], ['a', 'b'], 'raw-input'].map(tool_input => [item(1, 'tool_use', { tool_input })]),
  ];
  for (const size of [1, 39, 40, 79, 80, 81, 3999, 4000, 4001, 4103]) {
    const text = '😀'.repeat(size);
    batches.push([item(1, 'tool_use', { tool_name: text, tool_input: { path: 'file', pattern: text } }),
      item(2, 'tool_result', { role: 'user', text }), item(3, 'tool_result', { role: 'user', text, full_size: 32768 })]);
  }
  for (const items of batches) for (const work of [false, true]) for (const partial of [false, true]) {
    inputs.push({ meta: { title: '  Test\n title\t', agent: 'Reader', folder: '  ' }, words, time: 'utc', items, work, partial });
  }
  return inputs;
}

test('live hub and Web readers vs the Rust host', async t => {
  const bots = botInputs();
  const rows = goRows(bots);
  assert.equal(rows.length, bots.length);
  const server = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
  t.after(() => server.close());
  const load = name => server.ssrLoadModule(`/src/lib/${name}.ts`);
  const { activityOf } = await load('format');
  const { awaitsReply } = await load('agent-groups');
  const { getState } = await load('store');
  const { passedUpCards, mainChatCards } = await load('main-chat-cards');
  const { projectDirectWaiting } = await load('direct-waiting');
  const { transcriptMarkdown } = await load('chat-export');
  const core = startCore();
  t.after(() => core.kill());
  for (const [i, row] of rows.entries()) {
    const actual = await core.projection('bot_sessions', bots[i]);
    const expected = { state: row.state, bot: row.bot ?? null, awaits_reply: !!row.awaits_reply,
      unseen_result: !!row.unseen_result, asks: row.asks ?? '' };
    assert.deepEqual(actual, expected, `Go row ${i}: ${JSON.stringify(bots[i])}`);
    assert.equal(activityOf(row), actual.state);
    // The legacy Web view gives a refused start precedence over an inferred question.
    // Compare the wire flag above for every row, and this distinct display rule separately.
    assert.equal(awaitsReply(row), actual.awaits_reply && !row.start_error && !row.start_error_code, `Web reply ${i}`);
  }
  t.diagnostic(`${rows.length} Go session rows and Web activity projections`);
  const cards = cardInputs();
  for (const [i, input] of cards.entries()) {
    const { sessions, interactions, mutes, main, manager } = input;
    Object.assign(getState(), { sessions: Object.groupBy(sessions, s => s.machine_id) });
    const assistant = { main, conversations: sessions.filter(s => s.assistant) };
    const requests = [...interactions.filter(c => c.session_id === main),
      ...passedUpCards(assistant, interactions, mutes ?? { sessions: [], spaces: [] }, manager)];
    const docked = mainChatCards(assistant, requests, main, 'hub', manager);
    const listed = projectDirectWaiting([], docked.filter(c => c.kind === 'question' || !c.delegating));
    const actual = await core.projection('passed_up_cards', input);
    assert.deepEqual(actual.main.toSorted(), listed.ownAsks.map(c => c.mirror_of ?? c.id).sort(), `Web cards ${i}`);
  }
  t.diagnostic(`${cards.length} Web main trays`);
  const exports = exportInputs();
  const trace = [];
  for (const [i, input] of exports.entries()) {
    const { words: w, items, work, partial, meta } = input;
    const words = { ...w, from: name => w.from.replace('{name}', name), cut: n => w.cut.replace('{n}', String(n)),
      partial: stamp => w.partial.replace('{from}', stamp) };
    const time = ts => Number.isNaN(Date.parse(ts)) ? '' : new Date(ts).toISOString().slice(0, 16).replace('T', ' ');
    // Web exports history, including withdrawn drafts. Use only retained items for
    // the common contract. Test Rust with the unfiltered rows as well, and pin the
    // raw reader difference rather than assuming the Web exporter drops drafts.
    const retained = items.filter(item => !item.withdrawn);
    const expected = transcriptMarkdown(retained, meta, { work, partial, words, time });
    const actual = await core.projection('chat_export', input);
    assert.equal(actual, expected, `retained Markdown ${i}`);
    if (retained.length !== items.length) {
      const history = transcriptMarkdown(items, meta, { work, partial, words, time });
      if (items.some(item => item.withdrawn && item.kind === 'text')) assert.match(history, /withdrawn draft/);
      assert.doesNotMatch(actual, /withdrawn draft|withdrawn result/);
      assert.equal(await core.projection('chat_export', { ...input, items: retained }), expected);
    }
    trace.push({ input: { ...input, items: retained }, markdown: expected });
  }
  assert.equal(trace.length, 133);
  // Non-record scalar arguments and CRLF are outside the shared device format.
  // Compare these raw inputs with the real Web reader, not with Kotlin's clipboard rules.
  const boundary = [
    ...[false, true, 0, 42, ''].map(tool_input => ({ kind: 'tool_use', tool_input })),
    { kind: 'notice', text: 'one\r\ntwo' },
    { kind: 'text', role: 'user', text: '<persona-context kind="compaction-recovery">omit</persona-context >Hi' },
    { kind: 'text', role: 'user', text: '<persona-context>outer<persona-context kind="compaction-recovery">inner</persona-context>tail' },
  ];
  for (const patch of boundary) {
    const input = { ...exports[1], items: [{ id: 'raw', seq: 1, role: 'assistant', ...patch }] };
    const expected = transcriptMarkdown(input.items, input.meta, { work: true, words: input.words });
    assert.equal(await core.projection('chat_export', input), expected, `Web boundary ${JSON.stringify(patch)}`);
  }
  // Enumerate unbalanced as well as balanced history, with quotes surrounding
  // recovery spans and recovery spans surrounding quotes. Never hand the host an answer.
  const tokens = ['<persona-context>', '<persona-context kind="compaction-recovery">', '</persona-context>'];
  for (let i = 0; i < 3 ** 6; i++) {
    const text = Array.from({ length: 6 }, (_, j) => tokens[Math.floor(i / 3 ** j) % 3] + j).join('');
    const input = { ...exports[0], items: [{ id: 'context', seq: 1, role: 'user', kind: 'text', text }] };
    const expected = transcriptMarkdown(input.items, input.meta, { work: false, words: input.words });
    assert.equal(await core.projection('chat_export', input), expected, `Web recovery ${i}`);
  }
  t.diagnostic(`${boundary.length} raw Web export boundaries and ${3 ** 6} recovery layouts`);
  await core.end();
  if (process.env.PERSONA_CHAT_EXPORT_TRACE) {
    writeFileSync(process.env.PERSONA_CHAT_EXPORT_TRACE, JSON.stringify(trace), { flag: 'wx' });
  }
  t.diagnostic(`${exports.length} byte-exact Web Markdown documents`);
});
