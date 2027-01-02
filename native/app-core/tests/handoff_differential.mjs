// Optional offline comparisons. Supply only requests to the Go test overlays,
// Web readers and Rust host. Never give a projection the name or the expected value.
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
const read = path => readFileSync(join(root, path), 'utf8');
const fixture = suite => JSON.parse(read(`spec/fixtures/${suite}/cases.json`));
const previews = fixture('preview-handoff');
const plans = fixture('plan-continuation');
const cards = fixture('persona-cards');
const clock = Date.parse('2026-12-01T00:00:00Z');
const at = ms => new Date(clock + ms).toISOString();

function goReferences(preview, pending) {
  const dir = mkdtempSync(join(tmpdir(), 'handoff-reference-'));
  const packages = ['internal/node/preview/local', 'internal/assistant/fleetcount/fleetcountadapt'];
  const overlay = join(dir, 'overlay.json');
  try {
    for (const [name, inputs] of [['preview', preview], ['cards', pending]]) {
      writeFileSync(join(dir, `${name}.json`), JSON.stringify(inputs.map(input => ({ input }))));
    }
    writeFileSync(overlay, JSON.stringify({ Replace: {
      [join(root, 'server', packages[0], 'native_handoff_test.go')]: join(import.meta.dirname, 'preview_handoff_go_test.go'),
      [join(root, 'server', packages[1], 'native_handoff_test.go')]: join(import.meta.dirname, 'persona_cards_go_test.go'),
    } }));
    execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
      '-count=1', '-overlay', overlay, '-run', '^TestNative(PreviewHandoff|PersonaCards)$', ...packages.map(p => `./${p}`)], {
      cwd: root, env: { ...process.env, GOPROXY: 'off', PERSONA_HANDOFF_TEST_DIR: dir }, stdio: ['ignore', 2, 2], timeout: 600000,
    });
    const replies = file => JSON.parse(readFileSync(join(dir, file), 'utf8'));
    return { offers: replies('offers.json'), counted: replies('counted.json') };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

const schemes = read('server/internal/node/preview/local/handoff_custom_schemes.txt').trim().split(/\s+/);

function previewInputs() {
  const rows = previews.cases.map(c => c.input);
  const hosts = ['applink.larkoffice.com', 'applink.larksuite.com', 'applink.feishu.cn',
    'login.microsoftonline.com', 'login.microsoft.com', 'login.live.com', 'okta.com', 'oktapreview.com'];
  for (const domain of hosts) {
    for (const scheme of ['http', 'HTTPS', 'ftp']) for (const prefix of ['', 'sub.', 'a.b.', 'evil', 'evil-', 'user@']) {
      for (const suffix of ['', '.', '..', ':', ':1', ':65535', ':65536', ':0', '.example.org', '@example.org', '%2e']) {
        rows.push({ kind: 'page', url: `${scheme}://${prefix}${domain.toUpperCase()}${suffix}/p?q=1#t`, allow_private: false });
      }
    }
  }
  const addresses = [[0, 0, 0, 0], [10, 0, 0, 1], [100, 63, 0, 1], [100, 64, 0, 1], [100, 127, 0, 1], [100, 128, 0, 1],
    [127, 0, 0, 1], [169, 254, 0, 23], [169, 254, 42, 42], [169, 254, 169, 254], [169, 254, 170, 2], [169, 254, 170, 23],
    [100, 100, 100, 200], [168, 63, 129, 16], [192, 0, 0, 192], [172, 16, 0, 1], [192, 168, 0, 1], [192, 0, 2, 1], [224, 0, 0, 1]];
  const literals = addresses.flatMap(octets => {
    const ip = octets.join('.');
    const pair = ([a, b, c, d]) => `${(a * 256 + b).toString(16)}:${(c * 256 + d).toString(16)}`;
    const v4 = pair(octets);
    return [ip, `${ip}.`, octets.join('。'), `[::ffff:${ip}]`, `[::${v4}]`, `[64:ff9b::${v4}]`, `[2002:${v4}::]`,
      `[::ffff:0:${v4}]`, `[2001:0:1::${pair(octets.map(b => b ^ 255))}]`];
  });
  const origins = [...literals, 'localhost', 'x.localhost.', 'example.org:', 'example.org:00080', 'example.org:0',
    'example.org:-1', 'example.org:80:90', 'example.org:65536', 'example.org', 'example.org..', 'a..b',
    'metadata', 'metadata.azure.com', 'instance-data', 'metadata.tencentyun.com', 'x.metadata.google.internal.',
    'metadata。google。internal', 'meta\u00addata', 'ＭＥＴＡＤＡＴＡ', 'METADATA.GOOGLE.\u0130nternal', 'metadata.example.org',
    '127.1', '0177.1', '0x7f.0.0.1', '0xdeadbeef.example', '2130706433', '%31%32%37.0.0.1', 'me@example.com', '@example.org',
    '[::1]', '[::]', '[2001:db8::1]', '[fd00:ec2::254]', '[fd00:ec2::23]', '[fd20:ce::254]', '[fd00:42::42]',
    '[fd00:c1::a9fe:a9fe]', '[fd00:a9fe:a9fe::1]', '[fd00:100::100:200]', '[fe80::1%25zone]', '[fe80::1]', '[x]',
    '::1', '[::1]:', '[::1]:0', '[::1]:65536', 'okta.com\\@example.org', 'example.org\u0000'].map(host => `http://${host}/page`);
  for (const tail of ['', '/a b', '/a%20b', '/a%', '/#%', '/?x=%', '/?x=%#%20', '/\n', '/\u007f', '/\u00a0', '/\u2003', '/🗺']) {
    origins.push(`HTTPS://OKTA.COM.${tail}`);
  }
  origins.push('', 'about:blank', 'file:///tmp', 'https:opaque', 'https:///a', 'javascript:x');
  for (const allow_private of [false, true]) for (const origin of origins) {
    rows.push({ kind: 'page', url: origin, allow_private });
    for (const scheme of schemes) rows.push({ kind: 'blocked', url: `${scheme.toUpperCase()}:payload`, origin, allow_private });
  }
  for (const candidate of [...schemes, 'javascript', 'file', 'data', 'chrome', 'chrome-extension', 'vbscript', 'about',
    'blob', 'http', 'https', '', '1x', 'future', 'custom+ext', 'custom.name']) {
    for (const prefix of ['', ' ', '1', '.', '+', 'x', '\n']) for (const suffix of [':', '://a', ':https://okta.com/', '', ' :', 'x:']) {
      rows.push({ kind: 'blocked', url: `${prefix}${candidate}${suffix}`, origin: 'https://example.org/', allow_private: false });
    }
  }
  for (const n of [8191, 8192, 8193]) for (const suffix of ['a', '🗺']) {
    const base = 'https://okta.com/';
    const url = base + 'b'.repeat(n - Buffer.byteLength(base + suffix)) + suffix;
    rows.push({ kind: 'blocked', url: `${schemes[0]}:`, origin: url, allow_private: false }, { kind: 'page', url, allow_private: false });
  }
  return rows;
}

function cardInputs() {
  const rows = cards.cases.map(c => c.input);
  for (let bits = 0; bits < 256; ++bits) {
    const bit = n => Boolean(bits & (1 << n));
    const asker = { machine_id: 'm', session_id: 's/child', assistant: bit(0), quiet: bit(1), session_hidden: bit(2),
      hidden_by_directory: bit(3), hidden_in_agents: bit(4), folded_under: 'parent', folded_as: bit(5) ? 'side' : 'child' };
    const sessions = [asker, { machine_id: 'm', session_id: 'parent', assistant: !bit(0) },
      { machine_id: 'other', session_id: 's/child', quiet: true }];
    const muted = bit(6) ? ['m/s/child'] : ['m/parent'];
    for (const answer_delivery of ['', 'queued', 'unconfirmed', 'input_draft', 'dialog_open', 'codex_answer_gone', 'future']) {
      for (const kind of ['permission', 'question', 'plan', 'screen', 'elicitation', 'future']) {
        const base = { machine_id: 'm', session_id: 's/child', kind, answer_delivery, mirror_main: bit(7) };
        const interactions = [{}, { delegating: true }, { mirror_of: 'ix0' }, { question_source_unavailable: true },
          { session_id: 'parent' }, { session_id: 'missing' }, { session_id: '' }, { session_id: '', delegating: true },
          { session_id: '', mirror_of: 'ix0' }, { machine_id: 'other' }, { kind: 'elicitation', answer_delivery: '' }]
          .map((patch, n) => ({ ...base, ...patch, id: `ix${n}`, created_at: at(n * 1000) }));
        rows.push({ sessions, muted, interactions });
      }
    }
  }
  return rows;
}

function planInputs() {
  const rows = plans.cases.map(({ plans: list, todos }) => ({ conversation: plans.conversation, plans: list, todos }));
  const plan = (id, ms, tasks, conversation = 'main', state = 'started') => ({ id, created_at: at(ms), conversation, state,
    tasks: tasks.map(t => ({ title: 'Example work', machine: 'm', ...t })) });
  const agent = (session_id, ms, patch) => ({ machine_id: 'm', session_id, linked_at: ms == null ? undefined : at(ms), ...patch });
  const todo = { id: 't', plan_id: 'p', origin: 'main', title: 'Example work', created_at: at(0), updated_at: at(600000) };
  const later = [
    { todo_id: 't' }, { continues: 't' }, { reuse_todo: 't', todo_write_seq: 7 }, { reuse_todo: 't', error: 'refused' },
    { continues: 't', permission_deferred: true }, { todo_id: 't', skipped: true }, { continues: 't', covered_by: { todo_id: 'u' } },
    { continues: 't', todo_id: 't' }, { reserved_todo_id: 't' }, { continues: 'u', reuse_todo: 't' },
  ];
  for (const first of [{}, { reserved_todo_id: 't' }, { reserved_todo_id: 't', todo_write_seq: 9 }, { todo_id: 't' },
    { continues: 't', todo_write_seq: 1 }, { reuse_todo: 't' }, { error: 'failed' }]) {
    for (const task of later) for (const conversation of ['main', 'other']) for (const when of [-1, 0, 120000, 120001, 600000]) {
      const a = plan('p', 0, [first]);
      const b = plan('q', when, [task], conversation);
      for (const links of [undefined, [], [agent('a', 1)], [agent('a', -1), agent('b', when)],
        [agent('a', null, { released_at: at(1000000) }), agent('b', when + 1)],
        [agent('a', null, { released_at: at(1) }), agent('b', null, { released_at: at(1) })],
        [agent('a', 0, { source: 'spawned' }), agent('b', 1, { start_error: 'offline' })],
        [agent('c', 120001), agent('b', 120000), agent('a', 0, { released_at: at(300000) })]]) {
        rows.push({ conversation: 'main', plans: [b, a], todos: links ? [{ ...todo, agents: links }] : [] });
      }
    }
  }
  for (const state of ['started', 'open', 'dismissed']) for (const step of later) {
    for (const first of [{ reserved_todo_id: 't' }, { todo_id: 't' }, { error: 'first failure' }, { continues: 't' }]) {
      for (const flags of [{}, { agents: null }, { agents: [] }, { done_at: at(700000) }, { done_at: at(700000), cancelled_at: at(700000) },
        { start_error: 'failed' }, { failed_start_superseded: true }, { start_error: 'failed', phase: 'working' },
        { agents: [agent('s', 5, { start_error: 'failed' })] }, { agents: [agent('s', 0, { source: 'spawned' })] }]) {
        const placement = { session_id: ' placed ', choice: 'm' };
        rows.push({ conversation: 'main', plans: [plan('p', 0, [first, { todo_id: 'other' }]),
          plan('r', 50000, [{ ...step, placement }], 'other', state), plan('q', 60000, [{ ...step, placement }], 'main', state)],
          todos: [{ ...todo, ...flags }, { ...todo, id: 'other', title: 'Different sibling' }] });
      }
    }
  }
  for (const failed of [false, true]) for (const closed of [false, true]) for (const replace of [false, true]) {
    for (const patch of [{}, { phase: 'working' }, { needs: { kind: 'retry' } }, { view: { reason: 'failed_start' } },
      { failed_start_superseded: true }, { view: { line: { key: 'superseded' } } }, { done_by: 'cancelled' }]) {
      const row = { ...todo, agents: [], start_error: failed ? 'offline' : '', done_at: closed ? at(10) : undefined, ...patch };
      rows.push({ conversation: 'main', plans: [plan('p', 0, [{ todo_id: 't' }])],
        todos: replace ? [row, { ...todo, id: 'u', plan_id: 'other' }] : [row] });
    }
  }
  // Vary the proposed replacement as well as the failed row. A close timestamp
  // can record an unsuccessful attempt without closing the task for history.
  for (const closed of [false, true]) for (const sameTitle of [false, true]) for (const sibling of [false, true]) {
    for (const done_at of [undefined, at(300000)]) for (const start_error of [undefined, 'late diagnostic']) {
      for (const patch of [{}, { phase: 'working' }, { phase: 'done' }, { phase: 'needs_you' },
        { done_by: 'reported', phase: 'working' }, { done_by: 'cancelled' }, { done_by: 'review' },
        { view: { phase: 'ready' } }, { view: { phase: 'done' } }, { view: { reason: 'failed_start' } },
        { failed_start_superseded: false }, { kind: 'concern' }, { view: { section: 'someday' } }]) {
        const original = { ...todo, agents: [], done_at: closed ? at(60000) : undefined, start_error: 'offline' };
        const replacement = { ...todo, id: 'u', plan_id: sibling ? 'p' : 'q', title: sameTitle ? todo.title : 'Another task',
          done_at, start_error, ...patch };
        rows.push({ conversation: 'main', plans: [plan('p', 0, [{ todo_id: 't' }])], todos: [original, replacement] });
      }
    }
  }
  for (const gap of [' ', '\u00a0', '\u0085', '\ufeff', '.', '-', '★', '\u0301']) {
    const title = `abc${gap}def`;
    for (const alternative of ['ABCDE F', 'abc def', 'abcd', 'abcd#42', 'ab_c.de*f']) {
      const retry = { title: alternative, todo_id: 'u' };
      const original = { ...todo, title, start_error: 'failed' };
      const replacement = { ...todo, id: 'u', plan_id: 'q', title: alternative };
      rows.push({ conversation: 'main', plans: [plan('p', 0, [{ title, error: 'failed' }, retry])], todos: [replacement] });
      rows.push({ conversation: 'main', plans: [plan('p', 0, [{ title, todo_id: 't' }]), plan('q', 1, [retry])],
        todos: [original, replacement] });
    }
  }
  return rows;
}

// This is the shared Web test's card shape. No plan selection or ownership logic lives here.
function cardOf(h) {
  if (h.sid) return { todo: h.todo ?? null, agent: h.sid, superseded: Boolean(h.superseded) };
  const state = h.failure ? 'failed' : h.missingTodoId ? 'missing' : h.ended ? 'closed' : 'starting';
  return { todo: h.todo ?? h.missingTodoId ?? null, agent: null, state };
}

test('Go handoff rules and counts, Web event readers and planHandoffs vs the Rust host', async t => {
  const preview = previewInputs(), pending = cardInputs(), lines = planInputs();
  // The raw node classifier and the browser's event consumer guard different
  // boundaries. Pin both outcomes on the exact counterexamples from review.
  const probes = [
    { kind: 'blocked', url: `${schemes[0]}://open`, origin: 'http://example.org]/', allow_private: false },
    { kind: 'page', url: 'http://a]b.applink.feishu.cn/', allow_private: false },
  ];
  const { offers, counted } = goReferences([...preview, ...probes], pending);
  assert.equal(offers.length, preview.length + probes.length);
  assert.equal(counted.length, pending.length);
  const server = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
  t.after(() => server.close());
  const { parsePageHandoffMessage, parseBlockedHandoffMessage, safeHandoffHTTPURL } = await server.ssrLoadModule('/src/lib/preview-handoff.ts');
  const { planHandoffs } = await server.ssrLoadModule('/src/views/assistant/HandoffGroup.tsx');
  const { getState } = await server.ssrLoadModule('/src/lib/store.ts');
  const core = startCore();
  t.after(() => core.kill());
  for (const [i, input] of preview.entries()) {
    const offer = await core.projection('preview_handoff', input);
    assert.deepEqual(offer, offers[i], `Go navigation ${i}: ${JSON.stringify(input)}`);
    if (i < previews.cases.length) assert.deepEqual(offer, previews.cases[i].expected);
    // The Web reader consumes the node's event, not the blocked navigation URL.
    const { handoff_eligible: eligible, handoff_reason: reason, handoff_url: url, handoff_host: host } = offer;
    if (eligible) assert.equal(safeHandoffHTTPURL(url), url, `Web URL ${i}`);
    if (input.kind === 'blocked') {
      assert.deepEqual(parseBlockedHandoffMessage(offers[i]), { eligible, ...(reason && { reason }), ...(url && { url }) }, `Web blocked ${i}`);
    } else {
      assert.deepEqual(parsePageHandoffMessage(offers[i]), eligible ? { reason, url, host } : null, `Web page ${i}`);
    }
  }
  t.diagnostic(`${preview.length} preview offers: Go classification + Web event parsing, including ${previews.cases.length} official`);
  for (const [i, input] of probes.entries()) {
    const offer = offers[preview.length + i];
    assert.deepEqual(await core.projection('preview_handoff', input), offer);
    assert.equal(offer.handoff_eligible, true);
    assert.equal(offer.handoff_url, input.origin ?? input.url);
    assert.equal(safeHandoffHTTPURL(offer.handoff_url), null);
    if (input.kind === 'blocked') {
      assert.deepEqual(parseBlockedHandoffMessage(offer), { eligible: false, reason: 'custom_scheme' });
    } else {
      assert.equal(parsePageHandoffMessage(offer), null);
    }
  }
  t.diagnostic(`${probes.length} stray closing brackets: Rust = Go offer; independent Web URL and event checks refuse both`);
  for (const [i, input] of pending.entries()) {
    const actual = await core.projection('persona_cards', input);
    assert.deepEqual(actual, counted[i], `Go fleet ${i}: ${JSON.stringify(input)}`);
    if (i < cards.cases.length) assert.deepEqual(actual, cards.cases[i].expected);
  }
  t.diagnostic(`${pending.length} Go counts views, including ${cards.cases.length} official`);
  for (const [i, input] of lines.entries()) {
    const byId = Object.fromEntries(input.plans.map(p => [p.id, p]));
    const state = { ...getState(), todos: input.todos, todosLoaded: true };
    const drawn = Object.fromEntries(input.plans.filter(p => p.conversation === input.conversation)
      .map(p => [p.id, planHandoffs(p, byId, state, p.created_at).map(cardOf)]));
    const actual = await core.projection('plan_continuation', input);
    assert.deepEqual(actual, drawn, `Web plan ${i}: ${JSON.stringify(input)}`);
    if (i < plans.cases.length) assert.deepEqual(actual, plans.cases[i].expected);
  }
  t.diagnostic(`${lines.length} Web plan snapshots, including ${plans.cases.length} official`);
  await core.end();
});
