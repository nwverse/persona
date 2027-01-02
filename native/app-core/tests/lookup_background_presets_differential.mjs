// Local differential. Go receives synthetic inputs only; no golden results or production files change.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';
import { lookupCases, backgroundCases, presetCases } from './lookup_background_presets_cases.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const people = 'people_lookup_bounds';
const uri = 'persona://person/';
const inputs = rows => rows.map(row => row.input);
const lookup = op => inputs(lookupCases).filter(row => row.operation === op).map(row => row.input);
let seed = 53266;
function pick(values) {
  seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
  return values[Math.floor((seed / 2 ** 32) * values.length)];
}

function go(dir, requests) {
  const overlay = join(dir, 'overlay.json');
  const pkg = 'internal/extmgr/peoplelookup';
  const source = join(root, 'native/app-core/tests/lookup_background_presets_go_test.go');
  writeFileSync(join(dir, 'requests.json'), JSON.stringify(requests), { mode: 0o600 });
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server', pkg, 'native_lookup_background_presets_test.go')]: source,
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', `-overlay=${overlay}`, '-run', '^TestNativeLookupBackgroundPresets$', `./${pkg}`], {
    cwd: root, stdio: 'inherit', env: { ...process.env, PERSONA_REPLAY_DIR: dir },
  });
  return JSON.parse(readFileSync(join(dir, 'results.json'), 'utf8'));
}

// Only the provider rewrite lives in Go. Exercise the Web parser and private resolveBatch itself,
// replacing its IO with a capture of the outgoing list (and no cached matches).
async function webReaders() {
  const source = new URL('../../../web/src/lib/people-lookup.ts', import.meta.url);
  const refs = new URL('person-refs.ts', source);
  const mocks = new Map([
    ['react', 'export const useEffect = null, useMemo = null, useSyncExternalStore = null;'],
    ['./reconnect', 'export const isResumed = null;'],
    ['./store', 'export const getState = null, hubHas = null, onHubEvent = () => {};'],
    ['./api', 'export const onCredentialChange = () => {}; export function api(_, request) { api.sent = request.json.queries; return {}; }'],
  ]);
  const hooks = registerHooks({
    resolve(spec, context, next) {
      if (context.parentURL === source.href) {
        if (spec === './person-refs') return next(refs.href, context);
        assert.ok(mocks.has(spec), spec);
        return { shortCircuit: true, url: `data:text/javascript,${encodeURIComponent(mocks.get(spec))}` };
      }
      return next(spec, context);
    },
    load(url, context, next) {
      if (url !== source.href && url !== refs.href) return next(url, context);
      const body = stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'));
      const capture = `export async function batch(input) {
        resetPeopleLookup(); api.sent = []; stateCache = { value: input };
        await resolveBatch(input.queries); return api.sent;
      }`;
      return { format: 'module', shortCircuit: true, source: body + (url === source.href ? capture : '') };
    },
  });
  try {
    const { batch } = await import(source);
    const { parsePersonaPersonHref } = await import(refs);
    return { batch, parsePersonaPersonHref };
  } finally {
    hooks.deregister();
  }
}

const lengths = [0, 1, 2, 78, 79, 80, 103, 104, 105, 107, 108, 109, 110, 111, 112, 120, 127, 128, 129, 130];
const units = ['x', 'é', '€', '😀', 'e\u0301', 'a+b'];
function* queries() {
  yield* ['', '@handle', 'dir:id', 'a\rb', 'a\nb', 'a\0b', '  id  ', 'raw/id', uri, uri + '  ', uri + '  abc ', uri + 'src/abc'];
  for (const unit of units) for (const n of lengths) {
    for (const prefix of ['', '@', 'dir:', uri, 'PERSONA://PERSON/', uri + 'team/']) yield prefix + unit.repeat(n);
  }
}

async function compareWeb(core) {
  const { parsePersonaPersonHref, batch } = await webReaders();
  const hrefs = lookup('parse_href');
  for (const prefix of ['', 'D_1/', 'a'.repeat(32) + '/', 'x'.repeat(33) + '/', '-x/', '/']) {
    for (const n of lengths) for (const unit of units) {
      for (const id of [unit.repeat(n), encodeURIComponent(unit.repeat(n))]) hrefs.push({ href: ` PERSONA://PERSON/${prefix}${id} ` });
    }
  }
  for (const raw of ['s/a+b', 's/%20A+B%20', 's/%2520', 'dir/a/b', 'a b', 'a?b', 'a#b', 'a%00b', 'a%0Ab']) {
    hrefs.push({ href: uri + raw });
  }
  for (const input of hrefs) {
    const parsed = parsePersonaPersonHref(input.href);
    const expected = parsed && { query: parsed.query, source: parsed.source ?? null };
    assert.deepEqual(await core.projection(people, { operation: 'parse_href', input }), expected, input.href);
  }
  const batches = lookup('client_wire');
  for (const q of queries()) for (const supports_sourceless_uri of [true, false]) {
    batches.push({ supports_sourceless_uri, queries: [q, 'sibling', q, uri + 'sibling', 'a\0b'] });
  }
  for (const input of batches) {
    const wire_queries = await batch(input);
    assert.deepEqual(await core.projection(people, { operation: 'client_wire', input }), { wire_queries }, JSON.stringify(input));
  }
  console.log(`Web parsePersonaPersonHref: ${hrefs.length}; resolveBatch: ${batches.length} matched`);
}

function* providers() {
  yield* lookup('provider_wire');
  // Probe synthetic aliases as well as the manifest's ASCII subset, including simple folds
  // which full uppercase would incorrectly expand, and lookalike whitespace.
  const aliases = ['ä', 'Ä', 'Σ', 'ς', 'σ', 'İ', 'ı', 'i', 'I', 'ß', 'ẞ', 'SS', 'ﬅ', 'ﬆ', 'ΐ', 'ΐ', 'ΰ', 'ΰ', '\u200b', '\u180e'];
  for (const prefix of aliases) for (const target_source of aliases) {
    yield { query: 'id', prefixes: ['first', prefix], target_source };
  }
  const prefixes = [[], ['team'], ['dir', 'GH'], [' ', 'a/b', 'a\0b', ' first ', 'gh'], ['/', ''], ['a'.repeat(32)], ['x', 'k', 's']];
  const targets = ['', 'GH', 'gh', 'team', 'other', 'k', 's', 'K', 'ſ'];
  for (const query of queries()) for (const list of prefixes) for (const target_source of targets) {
    yield { query, prefixes: list, target_source };
  }
  for (let i = 0; i < 4000; ++i) {
    const id = pick(units).repeat(pick(lengths)) + pick(['', '\n', '\0', '/', ' ']);
    yield { query: pick([uri, '', 'DIR:', '@']) + id, prefixes: pick(prefixes), target_source: pick(targets) };
  }
}

function* rounds() {
  yield* inputs(backgroundCases);
  const sources = ['', 'supervision', 'conversation', 'patrol', 'followup', 'scheduled_task', 'notice', 'future'];
  const states = ['', 'limit_continue', 'limit_fallback', 'wake', 'supervise', 'info', 'done', 'failed', 'daily', 'interval'];
  const injected = ['', 'followup', 'task_notice', 'extension_event', 'system', 'future'];
  for (const source_kind of sources) for (const injected_kind of injected) for (const injected_state of states) {
    for (const source_push of ['', 'asked']) for (const quiet_scheduled_run of [true, false]) {
      for (const source_title of ['\u2003', 'Title']) for (const supervision_level of ['', 'user', 'info']) {
        yield { has_items: true, source_kind, source_push, source_title, quiet_scheduled_run, injected_kind, injected_state, supervision_level };
      }
    }
  }
  const vetoes = ['owner_subscribed', 'owner_quoted', 'owner_request_context', 'absorbed_owner_message', 'waiting_on_owner',
    'needs_attention', 'supervision_user', 'has_ask_user', 'has_urgent_call', 'has_notify_user', 'has_user_facing_task_review',
    'has_user_facing_ask_escalate', 'has_terminal_error_or_refusal', 'wake'];
  const header = 'Created At: 2026-01-01T00:00:00.123Z\r\nCompleted At: 2026-01-01T08:00:01+08:00\r\n';
  const receipts = ['plain text', '{}', '{', '{"background":true}', '{"background":true}{}', '{"background":true,"error":""}',
    '{"background":true,"error":null}', '{"background":true,"message":"ok"}', '{"background":true,"owner_action":true}',
    '{"background":false,"backgr\\u006fund":true}', '{"background":true,"needs_user":true}', '{"background":true,"NEEDS_USER":true}',
    '{"background":{"$serde_json::private::RawValue":"true"}}', '{"background":true,"payload":1e999}',
    '{"background":true,"message":{"$serde_json::private::RawValue":"null"}}',
    '{"background":true,"needs_user":true,"payload":1e999}', '{"state":"open","payload":1e999}',
    '{"background":true,"error":{"$serde_json::private::RawValue":"\\"\\""}}',
    '{"verdict":"needs_user"}', '{"state":"open"}', '{"NEEDS_START":true}', '{"needs_start":true,"needs_start":false}',
    'Plan p needs the user\'s Start', 'The owner was asked whether to postpone it', 'waits for the user',
    'started on the next model candidate', 'The card went one level up its custody chain, to lead-1.',
    '2 card(s) of task t-1 went one level up, to lead-2, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.'];
  const replies = [...inputs(backgroundCases).map(ev => ev.reply_text).filter(Boolean), 'No response requested.', 'API Error: 400',
    'Prompt is too long', 'Prompt is too long means...', 'Prompt is too long · automatic compaction failed: bad',
    'Quoted: Please run /login', 'Third-party quota reached', '⚠️ RESOURCE_EXHAUSTED (code 429): Individual quota reached',
    'You’ve hit your ' + '😀'.repeat(40) + 'limit', 'You’ve hit your ' + '😀'.repeat(41) + 'limit',
    'Request too large', "The 'test' model is not supported when using an offline account", 'mediaresolve: request media exceeds limit',
    '⚠ NOT_FOUND (code 404): Requested entity was not found.', 'This conversation was compacted natively by an account; compaction is sealed to that account.'];
  const verdicts = ['accepted', 'parked', 'rework', 'needs_user', 'future'];
  const names = [['Read'], ['Bash', 'Read'], ['mcp__persona__ask_escalate'], ['persona.phone_notify'], ['mcp_persona_1234abcd_urgent_call'],
    ['mcp__other__ask_user'], ['mcp__persona__persona_tool_call'], Array(9).fill('Read'), Array(10).fill('Read')];
  for (const source_kind of sources.slice(1)) {
    const round = { has_items: true, source_kind, source_title: 'Task', source_push: 'asked' };
    for (const key of vetoes) yield { ...round, [key]: true };
    for (const reply_text of replies) yield { ...round, reply_text };
    for (const owner_alert of ['', 'none', 'attempt', 'future']) for (const unrecovered_error of ['', 'none', 'unrecovered', 'future']) {
      for (const legacy_fold_tool_names of names) yield { ...round, owner_alert, unrecovered_error, legacy_fold_tool_names };
    }
    for (const prefix of ['', header, header.repeat(2) + 'Output:\n', header.replace('T00', 't00'),
      header.replace('2026-01-01', '2026-13-01'), header.replace('Z\r\n', 'Z\r\r\n')]) for (const raw of receipts) {
      yield { ...round, ask_escalate_receipt: prefix + raw };
      yield { ...round, task_plan_receipt: prefix + raw };
      for (const task_review_verdict of verdicts) yield { ...round, task_review_verdict, task_review_receipt: prefix + raw };
    }
  }
  for (let i = 0; i < 24000; ++i) {
    const ev = { has_items: i % 53 !== 0, source_kind: pick(sources.slice(1)), source_push: pick(['', 'asked']),
      injected_kind: pick(injected), injected_state: pick(states), source_title: pick(['Title', ' ']), quiet_scheduled_run: pick([true, false]) };
    if (i % 3 === 0) ev[pick(vetoes)] = true;
    if (i % 5 === 0) ev.reply_text = pick(replies);
    if (i % 7 === 0) ev.ask_escalate_receipt = pick(receipts);
    if (i % 11 === 0) ev.task_plan_receipt = pick(receipts);
    if (i % 13 === 0) Object.assign(ev, { task_review_verdict: pick(verdicts), task_review_receipt: pick(receipts) });
    yield ev;
  }
}

function* presets() {
  yield* inputs(presetCases);
  const keys = ['assistant.task_workspace_preference', 'assistant.auto_supervision_mode', 'assistant.autopull_idle_directions'];
  const text = text => ({ kind: 'text', text });
  const values = [[text('prefer-new'), text('prefer-existing')], [text('all'), text('off'), text('outcomes')],
    [{ kind: 'boolean', boolean: true }, { kind: 'boolean' }]];
  const scenarios = ['daily', 'development', 'multi_machine', 'read_only', 'future'];
  function* combinations() {
    for (const w of [null, ...values[0]]) for (const s of [null, ...values[1]]) for (const b of [null, ...values[2]]) {
      yield [w, s, b].map((value, i) => ({ key: keys[i], value })).filter(s => s.value).reverse();
    }
  }
  for (const preset of scenarios) for (const before of combinations()) for (const request_changes of combinations()) {
    yield { preset, enabled: true, before, request_changes };
  }
  const anyKey = [...keys, ...keys, 'modules', 'future'];
  const anyValue = [...values.flat(), text(''), text('future'), { kind: 'unset' }, { kind: 'text', text: 'off', boolean: true }];
  const random = () => Array.from({ length: pick([0, 1, 2, 3, 4]) }, () => ({ key: pick(anyKey), value: pick(anyValue) }));
  for (let i = 0; i < 8000; ++i) yield { enabled: i % 8 !== 0, preset: pick(scenarios), before: random(), request_changes: random() };
}

// Go omits the false payload on the wire; the shared diff fixture spells it out explicitly.
function explicitBooleans(preview) {
  for (const change of preview.changes ?? []) {
    for (const value of [change.before, change.after]) if (value?.kind === 'boolean') value.boolean ??= false;
  }
  return preview;
}

test('native projections agree with production Go and Web readers', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'lookup-replay-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const requests = { Providers: [...providers()], Rounds: [...rounds()], Presets: [...presets()] };
  const answers = go(dir, requests);
  const core = startCore();
  t.after(() => core.kill());
  await compareWeb(core);
  for (const [key, kind] of [['Providers', people], ['Rounds', 'main_chat_background'], ['Presets', 'onboard_presets']]) {
    assert.equal(answers[key].length, requests[key].length);
    const official = key === 'Providers' ? lookupCases.filter(r => r.input.operation === 'provider_wire')
      : key === 'Rounds' ? backgroundCases : presetCases;
    const outcomes = new Map();
    for (const [i, row] of requests[key].entries()) {
      const input = key === 'Providers' ? { operation: 'provider_wire', input: row } : row;
      const expected = key === 'Presets' ? explicitBooleans(answers[key][i]) : answers[key][i];
      if (i < official.length) assert.deepEqual(expected, official[i].expected, official[i].name);
      const actual = await core.projection(kind, input);
      assert.deepEqual(actual, expected, `${kind} ${i}: ${JSON.stringify(row)}`);
      const outcome = key === 'Providers' ? actual.ok : key === 'Rounds' ? actual || 'inline' : actual.error ?? actual.changes.length;
      outcomes.set(outcome, (outcomes.get(outcome) ?? 0) + 1);
    }
    console.log(`Go ${kind}: ${requests[key].length} matched`, Object.fromEntries(outcomes));
  }
  await core.end();
});
