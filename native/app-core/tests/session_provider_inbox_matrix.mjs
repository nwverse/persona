// Input only, shared by the local cross-reader differential. No calls to the implementation under test.
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const flags = [false, true];
const target = { machine_id: 'box-1', session_id: 'abcd1234' };
const before = '2026-01-01T00:00:00Z', at = '2026-01-01T00:00:01Z', after = '2026-01-01T00:00:01.000000001Z';

function sessions({ detail, errors, server }) {
  const clean = { ...target, archived: false, status: 'offline', capabilities: { read: true, send: false } };
  const row = { ...target, archived: true, status: 'offline', title: 'Snapshot', updated_at: before };
  const request = { target, listed: false, owner: 'mgr' };
  const history = { ...target, title: 'History', transcript_path: '/work/log', history_unavailable: false };
  for (const machine_id of [undefined, '', 'other', 1, target.machine_id]) {
    for (const session_id of [undefined, '', 'other', 1, target.session_id]) {
      for (const deleted of flags) for (const archived of flags) for (const status of ['offline', 'deleted', 'working']) {
        const body = { ...clean, machine_id, session_id, archived, deleted, status };
        detail.push({ target, lookup: true, body });
        for (const listed of flags) server.push({ ...request, listed, row: listed ? row : undefined, raw_body: { ...history, ...body } });
      }
    }
  }
  for (const name of ['terminal', 'interrupt', 'approve', 'attach', 'modes', 'model', 'close', 'rename', 'queue_edit',
    'queue_send_now', 'rewind', 'rewind_code', 'edit_in_place', 'answer_questions', 'permission_modes', 'takeover',
    'claude_takeover', 'future']) {
    for (const value of [true, ['a'], { running: false }]) {
      detail.push({ target, lookup: true, body: { ...clean, capabilities: { ...clean.capabilities, [name]: value } } });
    }
  }
  detail.push({ target, lookup: true, body: { ...clean, pending_switch: { launcher: 'gateway' } } });
  for (const lookup of flags) for (const assistant of flags) for (const archived of flags) {
    for (const read of [...flags, undefined]) for (const send of [...flags, undefined]) {
      detail.push({ target, lookup, body: { ...clean, archived, assistant, capabilities: { read, send } } });
    }
  }
  for (const status of [400, 403, 404, 405, 410, 429, 500, 501, 502]) {
    for (const body of ['{', '', '[]', 'null', '42', '"error"']) errors.push({ target, status, body });
    for (const code of [undefined, null, false, 1, '', 'not_found', 'not_found ', 'session_hidden', 'conversation_deleted', 'future']) {
      for (const confirmed_missing of [false, undefined]) for (const reason of ['no_transcript', 'unknown_session']) {
        errors.push({ target, status, body: JSON.stringify({ code, confirmed_missing, reason }) });
      }
    }
  }
  for (const status of [404, 410]) for (const field of ['machine_id', 'session_id']) {
    errors.push({ target, status, body: JSON.stringify({ code: 'conversation_deleted', [field]: 'other' }) });
  }
  const deleted_ledger = { [target.session_id]: at };
  for (const last_activity of [undefined, before, at, after, 'invalid']) {
    for (const status of [undefined, '', null, 'offline', 'working', 'idle', 'deleted', 'future', 1]) {
      for (const history_unavailable of [...flags, undefined]) for (const transcript_path of ['', '/work/log']) {
        const raw_body = { ...history, title: '', last_activity, status, history_unavailable, transcript_path };
        for (const ledger of [undefined, deleted_ledger]) server.push({ ...request, raw_body, deleted_ledger: ledger });
      }
    }
  }
  for (const status of ['working', 'blocked', 'idle', 'offline', 'done', 'unknown', 'interrupted', 'future']) {
    for (const updated_at of [before, at, after]) for (const assistant of flags) for (const archived of flags) {
      const listed = { ...request, listed: true, row: { ...row, updated_at, assistant, archived, status }, deleted_ledger };
      for (const code of ['not_found', 'conversation_deleted', 'transient']) server.push({ ...listed, call_error: { code } });
      server.push({ ...listed, raw_body: { session_id: target.session_id, title: 'Newer', cwd: '/work' } });
    }
  }
  for (const extra of [{ starting: true }, { pending_interactions: 1 }, { archive_changed_at: after }, { deleted: true },
    { source_kind: 'claude_bg', status: 'blocked' }, { source_kind: 'claude_cli', status: 'blocked', capabilities: { approve: true } }]) {
    server.push({ ...request, listed: true, row: { ...row, ...extra }, raw_body: {}, deleted_ledger });
  }
  for (const machine_id of [undefined, '', target.machine_id]) {
    const archived = { ...request, listed: true, row: { ...row, machine_id } };
    server.push({ ...archived, call_error: { code: 'not_found' } });
    for (const archive_changed_at of ['0001-01-01T00:00:00Z', '0001-01-01T01:00:00+01:00', after]) {
      for (const archive_source of [undefined, { kind: 'user' }, {}]) {
        const raw_body = { session_id: target.session_id, archive_changed_at: before, archive_source: { kind: 'assistant' } };
        server.push({ ...archived, row: { ...archived.row, archive_changed_at, archive_source }, raw_body });
      }
    }
  }
  for (const raw_body of [null, 'not an object', [], 0, { session_id: null, deleted: true }, { ...history, archived: true }]) {
    server.push({ ...request, raw_body });
  }
}

function providers({ links, encode }) {
  const baseUrl = 'https://example.invalid/v1';
  const endpoint = { protocol: 'openai-chat', baseUrl };
  const provider = { source: 'persona', name: 'gateway', kind: 'api', api: 'chat', base_url: baseUrl };
  const custom = { kind: 'custom', name: 'Example', endpoints: [endpoint] };
  const app = 'persona://provider/import?v=1&data=';
  const web = 'https://example.invalid/#import=';
  const data = obj => Buffer.from(JSON.stringify(obj)).toString('base64url');
  const paste = text => links.push({ text });
  const payload = obj => paste(web + data(obj));
  const withEndpoint = extra => payload({ ...custom, endpoints: [{ ...endpoint, ...extra }] });
  for (const scheme of ['persona', 'CINDY', 'PERSONA', 'cindy']) {
    for (const query of ['?v=1&data=', '?data=', '?v=1&v=1&data=', '?v=0012&data=', '?v=secret&data=', '?%76=1&data=']) {
      paste(`${scheme}://provider/import${query}${data(custom)}`);
    }
  }
  for (const suffix of ['', 'e31', 'e30=', '//', '+', '%zz', '%FF', 'QQ', '_w', 'W10', 'bnVsbA', 'e30K',
    data(custom) + ' more', data(custom) + '&other=1', data(custom) + '&v=1', data(custom) + '#other']) {
    for (const start of [app, web]) paste(start + suffix);
  }
  for (const text of ['https://example.invalid/?import=x', 'https://example.invalid/#other=import', 'other://provider/import?v=1&data=x',
    'see ' + app + data(custom), 'https://example.invalid/#imp%6frt=' + data(custom), '\ufeff' + web + data(custom)]) paste(text);
  for (const [start, prefix] of [[app, 'persona://'], [web, 'https://example.invalid/#']]) {
    const length = 32768 - (start.length - prefix.length);
    const content = JSON.stringify(custom).padEnd(Math.floor(length * 3 / 4));
    const value = Buffer.from(content).toString('base64url');
    for (const extra of ['', '&', '&&']) paste(start + value + extra);
  }
  for (const host of ['example.invalid', 'localhost', '127.0.0.1', '[::1]', '[::ffff:127.0.0.1]', 'user@example.invalid', '']) {
    for (const port of ['', ':0', ':443', ':65535', ':65536', ':bad']) {
      for (const method of ['apiKey', 'none']) {
        payload({ ...custom, auth: { method }, endpoints: [{ ...endpoint, baseUrl: `https://${host}${port}/v1` }] });
      }
    }
  }
  for (const version of ['%FF', '%80', '%FF%30', '%zz', '%31', '%FF%']) {
    paste(`persona://provider/import?v=${version}&data=e30`);
    paste(`${web}e30&v=${version}`);
  }
  // The copy dialog parses like a browser. The import path uses Go net/url.
  for (const url of ['https://example.invalid/$API', 'https://example.invalid/`name`', 'https://example.invalid/v1/%zz',
    'https://exa%6dple.invalid/v1', 'https://%C3%BC.example.invalid/v1', 'https://%25.example.invalid',
    'https://[fe80::1%25en0]:8080/v1', 'https://[abc]:90/v1', 'https://[example.invalid]/v1', 'https://example.invalid:',
    'https://example.invalid:00065535', 'https://example.invalid/%FF', 'https://example.invalid/\u0007',
    'https:example.invalid/v1', 'https:///example.invalid', 'https://user@example.invalid', 'https://@example.invalid',
    'https://256.1.1.1', 'https://127.1', 'https://example.invalid/a b', 'https://127.0.0.999', 'https://0x7f.1',
    'https://%40example.invalid', 'https://%zz.invalid', 'https://exa%2fmple.invalid', 'http://[::1]/v1']) {
    encode.push({ provider: { ...provider, base_url: url } });
    withEndpoint({ baseUrl: url });
  }
  // Go unescapes host and zone components as bytes, not UTF-8 strings. Check
  // the complete ASCII set and every possible escaped byte in each position.
  for (let i = 0; i < 256; ++i) {
    const byte = '%' + i.toString(16).padStart(2, '0');
    const baseUrl = `https://${byte}.example.invalid/v1`;
    withEndpoint({ baseUrl });
    withEndpoint({ baseUrl, modelsUrl: 'https://%EF%BF%BD.example.invalid/models' });
    withEndpoint({ baseUrl: `https://[::1%25en${byte}]/v1` });
    paste(`${web}${data(custom)}&v=${byte}`);
    if (i < 128) withEndpoint({ baseUrl: `https://foo${String.fromCharCode(i)}bar.invalid/v1` });
  }
  for (const host of ['%8z.invalid', '%E2%82.invalid', '[::1%25en%C3%BC]', '[::1%25enü]', '[::1%25e]n]', '[::1%25e[n]']) {
    withEndpoint({ baseUrl: `https://${host}/v1` });
  }
  withEndpoint({ baseUrl: 'https://%C3%BC.example.invalid', modelsUrl: 'https://ü.example.invalid/models' });
  for (const suffix of ['/models', ':443/models', ':444/models', ':99999/models', '/?q', '#', '/%xx']) {
    withEndpoint({ modelsUrl: `https://EXAMPLE.invalid${suffix}` });
  }
  for (const path of ['/', '/chat', '/custom', '//host', '/?q', '/#', '/a b', '', 'noslash']) withEndpoint({ requestPath: path });
  const protocols = ['anthropic-messages', 'openai-responses', 'openai-chat', 'google-generative-ai'];
  for (const protocol of protocols) for (const other of protocols) for (const third of [null, ...protocols]) {
    const endpoints = [{ protocol, baseUrl }, { protocol: other, baseUrl }];
    if (third) endpoints.push({ protocol: third, baseUrl });
    payload({ ...custom, endpoints });
  }
  for (const protocol of protocols) for (const targets of [[], ['codex'], ['claude-code'], ['pi'], ['pi', 'pi'], ['other']]) {
    for (const method of ['apiKey','oauth']) payload({ ...custom, auth: { method }, endpoints: [{ ...endpoint, protocol, targets }] });
  }
  for (const path of ['', '/v1', '/v1/v1/messages/', '/messages/', '/api/v1//messages']) {
    withEndpoint({ protocol: 'anthropic-messages', baseUrl: 'https://example.invalid' + path });
  }
  for (const n of [1, 24, 25]) withEndpoint({ headers: Object.fromEntries(Array.from({ length: n }, (_, i) => [`X-${i}`, 'demo'])) });
  for (const headers of [{}, { 'X Tenant': 'bad' }, { 'X.Good': 'demo' }, { 'X-One': 'a\nb' }]) withEndpoint({ headers });
  for (const id of ['a', ' a ', '😀'.repeat(128), '😀'.repeat(129), '']) {
    for (const reasoning of [undefined, false, true]) for (const reasoningEfforts of [undefined, ['low'], ['low','low'], ['future']]) {
      withEndpoint({ models: [{ id, reasoning, reasoningEfforts, reasoningDefaultEffort: 'low' }] });
    }
  }
  for (const m of [null, [null], [' a ', 'a'], [{ id: 'm', contextWindow: 1.5 }], [{ id: 'm', defaultEnabled: 1 }],
    [{ id: 'm', reasoning: true, reasoningEfforts: [] }], [{ id: 'm', extra: 1 }]]) withEndpoint({ models: m });
  for (const apiKey of ['DEMO', ' DEMO ', 'DE MO', 'DE\nMO', '$DEMO', 'a'.repeat(1025), 'a'.repeat(4096), 'a'.repeat(4097)]) {
    payload({ kind: 'builtin', provider: 'gemini', apiKey });
    payload({ kind: 'preset', preset: 'demo', apiKey });
    payload({ ...custom, auth: { method: 'apiKey', apiKey } });
    withEndpoint({ apiKey });
  }
  for (const key of ['extra', 'sk-example-only', 'a b', 'a'.repeat(65), '0word', 'xoxExample']) payload({ ...custom, [key]: 'ignored' });
  for (const n of [0, 1, 29, 30, 31]) payload({ ...custom, name: '😀'.repeat(n) });
  for (const kind of ['api', 'launcher', undefined]) for (const agent of [undefined, 'claude', 'codex']) {
    for (const api of ['responses', 'chat', 'messages']) for (const source of ['persona', 'zshrc', undefined]) {
      encode.push({ provider: { ...provider, source, agent, kind, api } });
    }
  }
  for (const name of ['gateway', 'claude', 'codex', 'agy', 'trae-cli', 'alias']) {
    for (const display_name of ['', name.toUpperCase(), ' New ', 'x'.repeat(59) + '😀', 'x'.repeat(58) + '😀', '\ufeffFoo']) {
      encode.push({ provider: { ...provider, name, display_name } });
    }
  }
  for (const base_url of [undefined, '', baseUrl, 'not a URL', 'ftp://example.invalid/', 'https://user@example.invalid/',
    'https://example.invalid:65536', baseUrl + '?', baseUrl + '#', baseUrl + '/a b']) encode.push({ provider: { ...provider, base_url } });
  for (const key of [undefined, '', '  \t ', ' FALSE-KEY ', 'a'.repeat(4096), 'a'.repeat(4097), 'a\nb', 'a\tb', 'a\u0000b', 'a b']) {
    encode.push({ provider: { ...provider, api_key: 'not-for-export' }, key });
  }
  for (const [n, width] of [[0,0],[256,0],[257,0],[200,100],[200,200],[200,250]]) {
    const models = Array.from({length:n}, (_,i) => ({ id: `m${i}` + 'i'.repeat(width/2), name: 'n'.repeat(width) }));
    encode.push({ provider: { ...provider, models } });
    withEndpoint({ models: Array.from({ length:n }, (_, i) => `m${i}`) });
  }
  for (const model of ['c','a','x', ' z ', '']) for (const no_effort of flags) for (const efforts of [[], ['low','low','unknown','medium']]) {
    encode.push({ provider: { ...provider, model, models: [{ id: ' a ', no_effort, efforts, default_effort: 'medium',
      image_input: false, tool_calls: true }, { id: 'a', name: 'second' }, { id: 'b' }, { id: ' z ', name: 'Z' }] } });
  }
}

export function matrix() {
  const { cases } = JSON.parse(execFileSync('python3', ['-I', fileURLToPath(new URL('session_provider_inbox_cases.py', import.meta.url))]));
  const batch = Object.fromEntries(Object.entries(cases).map(([op, rows]) => [op, rows.map(row => row.input.input)]));
  sessions(batch);
  providers(batch);
  const all = [0,1,2,3].map(bits => ({ lark: Boolean(bits & 1), mail: Boolean(bits & 2) }));
  for (const offers of all) for (const stored_sources of [...all, undefined, null]) batch.presence.push({ offers, stored_sources });
  const entries = [null, { source: 'a' }, { source: 'a', source_label: 'x' }, { source: ' a ', name: 'Repeat' },
    {}, { source: 'b', source_label: '  label  ', name: ' Name ' }, { source: ' ' }, { source: 'c', name: 1 }];
  for (let i = 0; i < entries.length; ++i) batch.options.push({ source_options: entries.slice(i).concat(entries.slice(0,i)) });
  // Omission here must be identical for every reader, including Object.hasOwn checks.
  return JSON.parse(JSON.stringify(batch));
}
