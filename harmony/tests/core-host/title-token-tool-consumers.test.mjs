import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { hostPermissionTitle, hostTokenCount, hostToolNames } from '../agent-view-core.mjs';
import { taskpool } from '../support/session-snapshot-taskpool.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections } from './native-core-loader.mjs';

const { clearCoreProjectionCaches } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
const { permissionTitleSpec, resolvePermissionCardTitle } = await import('../../entry/src/main/ets/core/PermissionTitle.ts');
const { TokenFormat } = await import('../../entry/src/main/ets/core/TokenFormat.ts');
const { humanizeTool, mcpServerName, mcpLabel, mcpDisplayName } = await import('../../entry/src/main/ets/core/ToolNaming.ts');
const { bindPermissionTitleCore } = await import('../../entry/src/main/ets/core/PermissionTitleProjection.ts');
const { bindTokenFormatCore } = await import('../../entry/src/main/ets/core/TokenFormatProjection.ts');
const { bindToolNamesCore } = await import('../../entry/src/main/ets/core/ToolNamesProjection.ts');
const fixtures = domain => JSON.parse(readFileSync(new URL(`../../../spec/fixtures/${domain}/cases.json`, import.meta.url))).cases;
const names = { humanize: humanizeTool, server_name: mcpServerName, mcp_label: mcpLabel };
const functions = { coreProjectPermissionTitle: hostPermissionTitle, coreProjectTokenCount: hostTokenCount, coreProjectToolNames: hostToolNames };
const drain = () => new Promise(resolve => setImmediate(resolve));

function reset() {
  for (const key of Object.keys(functions)) delete native[key];
  resetNativeCoreProjections();
}

// Count the original synchronous work, not just worker dispatches. These operations are specific
// to the title/label reader, token formatter and name splitter, and are restored before any await.
function measure(read) {
  const trim = String.prototype.trim, split = String.prototype.split, trunc = Math.trunc;
  let trims = 0, words = 0, counts = 0;
  String.prototype.trim = function () { trims++; return trim.call(this); };
  String.prototype.split = function (sep, ...rest) {
    if (sep instanceof RegExp && sep.source === /[_\-./: ]+/.source) words++;
    return split.call(this, sep, ...rest);
  };
  Math.trunc = n => { counts++; return trunc(n); };
  try { return { value: read(), trims, words, counts }; }
  finally { String.prototype.trim = trim; String.prototype.split = split; Math.trunc = trunc; }
}

function readAll() {
  return [permissionTitleSpec('Bash', 'sample\nnext'), TokenFormat.count(1005), humanizeTool('getPRComments'),
    mcpServerName('github'), mcpLabel('mcp__github__getPRComments')];
}

function assertHit(before) {
  assert.deepEqual(measure(readAll), { value: before.value, trims: 0, words: 0, counts: 0 });
}

test('NativeCore transfers a single string per job, skips all five local reads and clears every slot', async t => {
  t.after(reset);
  const before = measure(readAll);
  assert.ok(before.trims && before.words && before.counts);
  const tasks = [], calls = [];
  const execute = taskpool.execute;
  t.mock.method(taskpool, 'execute', async task => { tasks.push(task); return execute(task); });
  for (const [name, project] of Object.entries(functions)) native[name] = input => { calls.push(input); return project(input); };
  const bound = registerNativeCoreProjections();
  for (const key of Object.keys(functions)) assert.ok(bound.includes(key));
  assert.equal(resolvePermissionCardTitle('Hub summary', 'Bash', 'private'), 'Hub summary');
  assert.deepEqual(measure(readAll), before);
  assert.deepEqual(readAll(), before.value);
  assert.equal(calls.length, 0);
  assert.deepEqual(tasks.map(task => task.fn.name), ['projectPermissionTitle', 'projectTokenCount',
    'projectToolNames', 'projectToolNames', 'projectToolNames']);
  for (const task of tasks) {
    assert.equal(task.args.length, 1);
    assert.equal(typeof task.args[0], 'string');
    assert.doesNotMatch(task.args[0], /expected|Hub summary|private/);
  }
  assert.deepEqual(JSON.parse(tasks[1].args[0]), { tokens: 1005, rounding: 'binary64' });
  await drain();
  assert.equal(calls.length, 5);
  assertHit(before);
  const changed = readAll()[0];
  changed.values.what = 'edited';
  assertHit(before);
  assert.equal(TokenFormat.perMinute(1005), '1K/min');
  assert.equal(mcpDisplayName('mcp__github__getPRComments'), 'GitHub · Get PR comments');
  assert.equal(tasks.length, 5);
  clearCoreProjectionCaches();
  assert.deepEqual(measure(readAll), before);
  assert.equal(tasks.length, 10);
  await drain();
  assertHit(before);
  resetNativeCoreProjections();
  assert.deepEqual(measure(readAll), before);
  assert.equal(tasks.length, 10);
});

test('a cold MCP label never reads or schedules a component projection', async t => {
  reset();
  t.after(reset);
  const calls = [];
  bindToolNamesCore(async raw => { calls.push(JSON.parse(raw).check); return hostToolNames(raw); });
  const label = () => mcpDisplayName('mcp__github__getPRComments');
  const first = measure(label);
  assert.equal(first.value, 'GitHub · Get PR comments');
  assert.equal(first.words, 2);
  await drain();
  assert.deepEqual(measure(label), { value: first.value, words: 0, counts: 0, trims: 0 });
  assert.deepEqual(calls, ['mcp_label']);
  humanizeTool('getPRComments');
  mcpServerName('github');
  await drain();
  assert.deepEqual(calls, ['mcp_label', 'humanize', 'server_name']);
  clearCoreProjectionCaches();
  assert.equal(mcpDisplayName('mcp__github__'), 'GitHub');
  await drain();
  assert.equal(calls.at(-1), 'server_name');
  for (const bare of ['mcp__github__', 'mcp__github__ ', 'mcp__github__\t']) {
    const hit = measure(() => mcpDisplayName(bare));
    assert.equal(hit.value, 'GitHub');
    assert.equal(hit.words, 0);
  }
  assert.equal(calls.length, 4);
});

test('bounded scalar caches keep a working set with at most one new job per synchronous list pass', async t => {
  reset();
  t.after(reset);
  const labels = Array.from({ length: 32 }, (_, i) => 1000 + i * 1000);
  const read = () => labels.map(n => TokenFormat.count(n));
  const before = read();
  let calls = 0;
  bindTokenFormatCore(async raw => {
    calls++;
    const { tokens } = JSON.parse(raw);
    return JSON.stringify({ text: tokens / 1000 + 'K' });
  });
  for (let pass = 1; pass <= 32; pass++) {
    const result = measure(read);
    assert.deepEqual(result.value, before);
    assert.equal(result.counts, 33 - pass);
    assert.equal(calls, pass);
    await drain();
  }
  assert.equal(measure(read).counts, 0);
  assert.equal(calls, 32);
  TokenFormat.count(33000);
  await drain();
  assert.equal(measure(() => TokenFormat.count(2000)).counts, 0);
  assert.equal(measure(() => TokenFormat.count(1000)).counts, 1);
  await drain();
  clearCoreProjectionCaches();
  assert.equal(measure(read).counts, 32);
  await drain();
});

test('each missing, throwing or rejected symbol leaves its reader local without disabling siblings', async t => {
  t.after(reset);
  const before = measure(readAll);
  for (const key of Object.keys(functions)) for (const mode of ['missing', 'lookup', 'throw']) {
    reset();
    Object.assign(native, functions);
    delete native[key];
    if (mode === 'lookup') Object.defineProperty(native, key, { configurable: true, get() { throw Error('older module'); } });
    if (mode === 'throw') native[key] = () => { throw Error('unavailable'); };
    const bound = registerNativeCoreProjections();
    assert.equal(bound.includes(key), mode === 'throw');
    assert.deepEqual(readAll(), before.value);
    await drain();
    const warm = measure(readAll);
    assert.deepEqual(warm.value, before.value);
    assert.equal(warm.counts > 0, key === 'coreProjectTokenCount');
    assert.equal(warm.words > 0, key === 'coreProjectToolNames');
    assert.equal(measure(() => permissionTitleSpec('Bash', 'sample\nnext')).trims > 0, key === 'coreProjectPermissionTitle');
    await drain();
  }
});

// Same products as the upstream permission grammar, including cases where only the original
// HarmonyOS matcher knows the path. None of the local outputs are sent to the helper.
function titleCases() {
  const cases = fixtures('permission-title').map(({ input, expected }) => {
    assert.deepEqual(permissionTitleSpec(input.tool_name, input.command), expected);
    return [input.tool_name, input.command];
  });
  const spaces = [' ', '    ', '\t', '\r\n', '\u00a0', '\ufeff'];
  for (const tool of ['personal_todo_complete', 'todo_complete', 'personal_todo_create', 'todo_create', 'personal_todo_update',
    'todo_update', 'mail_send', 'message_send', 'conversation_send', 'schedule_followup', 'schedule_routine', 'kb_update']) {
    for (const pad of spaces) for (const command of ['', 'ol POST /calendar/events', 'unknown\nsecond']) cases.push([pad + tool + pad, command]);
  }
  for (const [verb, path] of [['POST', '/calendar/events'], ['POST', '/todos'], ['PATCH', '/todos/td_1'],
    ['PATCH', '/todos/td_2?view=all'], ['POST', '/conversations/chat-1/messages']]) {
    for (const a of spaces) for (const b of spaces) for (const slash of ['', '/']) for (const args of ['', "  '{}'", '\nignored']) {
      cases.push([' Bash ', `  ol${a}${verb}${b}${path}${slash}${args}  `]);
    }
  }
  for (const tool of ['', 'Edit', 'Bash', 'MAIL_SEND']) for (const pad of spaces) {
    for (const cmd of ['', 'one \r\ntwo', 'plain\n  ol POST /todos', 'ol\u0085POST /todos', 'run 🌏\nnext']) cases.push([` ${tool} `, pad + cmd + pad]);
  }
  for (const verb of ['GET', 'POST', 'PATCH', 'PUT', 'DELETE', 'post', 'OPTIONS']) {
    for (const path of ['calendar/events', '/', '/unknown', '/calendar/events/extra', '/todos//missing', '/todos/a/b',
      '/conversations//messages', '/conversations/a/b/messages', '/conversations/a/messages?x', '//todos']) {
      for (const gap of [' ', '  ', '\t']) cases.push(['', ` ol${gap}${verb}${gap}${path} '{}'  \nnext`]);
    }
  }
  for (const cmd of ['ol GET /todos', 'ol PUT /todos/id', 'ol DELETE /calendar/events', 'ol PATCH /todos/',
    'ol POST /todos/id', 'ol POST /conversations/ /messages', 'env ol POST /todos', 'olPOST /todos', 'OL POST /todos']) cases.push(['other', cmd]);
  assert.equal(cases.length, 1651);
  const extra = ['POST /tasks', 'PATCH /tasks/id', 'DELETE /tasks/id', 'DELETE /todos/id', 'POST /modules/personal-todos/items',
    'PATCH /modules/personal-todos/items/id', 'DELETE /modules/personal-todos/items/id', 'POST /todos///', 'PATCH /todos/id//',
    'POST /calendar/events//', 'POST /conversations/id/messages//'];
  return [...cases, ...extra.map(path => ['Bash', `ol ${path}`, true])];
}

function toolCases() {
  const cases = fixtures('tool-names').filter(row => Object.hasOwn(names, row.check)).map(({ check, input, expected }) => {
    assert.equal(names[check](input) ?? null, expected);
    return [check, input];
  });
  assert.equal(cases.length, 27);
  const spellings = 'api ai aws ci cli csv devtools dns gcp github gitlab graphql html http https id ids ide ios json llm lsp macos mcp oauth openai pdf pr prs sdk sql ssh ui uri url urls youtube';
  for (const word of spellings.split(' ')) for (const sep of ['_', '-', '.', '/', ':', ' ', '_-:.']) {
    const base = `${word}${sep}build`;
    cases.push(['humanize', sep + base + sep], ['humanize', 'get' + sep + word]);
    for (const prefix of ['', 'plugin_', 'claude_ai_', 'plugin_claude_ai_']) cases.push(['server_name', `${prefix}${base}_${word.toUpperCase()}_BUILD`]);
  }
  for (const prefix of ['get', 'WIP', 'v2', '\u754c_']) for (const suffix of ['ServerStart', 'BuildURL', 'Foo2Bar']) cases.push(['humanize', prefix + suffix]);
  for (const id of ['plugin_', 'claude_ai_', 'plugin_foo_foo_bar']) cases.push(['server_name', id]);
  for (const server of ['github', 'plugin_api_api', 'cloud__persona', 'relay__mcp__files', 'persona__nested', 'relay__mcp__persona']) {
    for (const name of ['Bash', 'PowerShell', 'Monitor', 'Read', 'TaskUpdate', 'TaskList', 'ReportFindings']) {
      cases.push(['mcp_label', `mcp__${server}__${name}`, server.startsWith('relay__')]);
    }
  }
  for (const prefix of ['', 'mcp__persona__', 'mcp__plugin_persona__']) for (const tool of ['Bash', 'PowerShell', 'Monitor']) cases.push(['mcp_label', prefix + tool]);
  for (const id of ['mcp__alpha__', 'mcp__', 'mcp__Bash', 'mcp____Bash']) cases.push(['mcp_label', id]);
  cases.push(['humanize', 'fooᴬBar', true], ['humanize', 'get\u4e00Thing', true], ['server_name', 'plugin_e\u0301_é', true], ['humanize', 'fooǅbar']);
  assert.equal(cases.length, 1655);
  return cases;
}

function tokenCases() {
  const cases = fixtures('token-count').map(({ input, expected }) => {
    assert.equal(TokenFormat.count(input.tokens), expected.text);
    return input.tokens;
  });
  for (const power of [3, 6, 9, 12]) for (const factor of [1, 1.005, 9.995, 10, 99.95, 100, 999.5, 1000]) {
    for (let step = -15; step <= 15; step++) cases.push(Math.round(factor * 10 ** power) + step);
  }
  return [...cases, Number.MAX_SAFE_INTEGER, Number.MAX_SAFE_INTEGER + 1, Number.MAX_VALUE, 1e20,
    NaN, Infinity, -Infinity, -1, -1005, -1.5, 1005.5];
}

test('real Rust helper vs unbound readers: 1662 titles, 1655 names and token boundaries stay identical cold and warm', async t => {
  reset();
  t.after(reset);
  const host = startCore();
  t.after(() => host.kill());
  const cases = [
    ...titleCases().map(([tool, cmd, differs]) => ['permission_title', () => permissionTitleSpec(tool, cmd), differs]),
    ...toolCases().map(([check, id, differs]) => [check, () => names[check](id), differs]),
    ...tokenCases().map(n => ['token_count', () => TokenFormat.count(n), false, !Number.isSafeInteger(n) || n < 0]),
  ];
  const original = cases.map(([, read]) => read());
  // Only this framed test helper requires serialization. Production uses independent taskpool tasks.
  let pending = Promise.resolve();
  const calls = [];
  const worker = kind => input => {
    const request = JSON.parse(input);
    const result = pending.then(() => host.projection(kind, request)).then(value => JSON.stringify(value));
    calls.push([request.check ?? kind, result]);
    pending = result;
    return result;
  };
  bindPermissionTitleCore(worker('permission_title'));
  bindTokenFormatCore(worker('token_count'));
  bindToolNamesCore(worker('tool_names'));
  let hits = 0, differences = 0, local = 0;
  for (const [i, [kind, read, differs, bypass]] of cases.entries()) {
    clearCoreProjectionCaches();
    calls.length = 0;
    const before = measure(read);
    assert.deepEqual(before.value, original[i]);
    if (kind === 'permission_title') assert.ok(before.trims > 0);
    else if (kind === 'token_count' && !bypass) assert.equal(before.counts, 1);
    else if (kind === 'humanize' || kind === 'server_name') assert.equal(before.words, 1);
    else if (kind === 'mcp_label') assert.ok(before.trims > 0);
    await pending;
    const primary = calls.filter(([name]) => name === kind);
    assert.equal(primary.length, bypass ? 0 : 1, `${kind} ${i}`);
    if (bypass) {
      local++;
      assert.deepEqual(measure(read), before);
      assert.equal(calls.length, 0);
      continue;
    }
    const expected = kind === 'token_count' ? { text: original[i] } : original[i] ?? null;
    const nativeAnswer = JSON.parse(await primary[0][1]);
    const warm = measure(read);
    assert.deepEqual(warm.value, original[i]);
    if (differs) {
      differences++;
      assert.notDeepEqual(nativeAnswer, expected);
      assert.ok(warm.trims + warm.words > 0);
      assert.equal(calls.filter(([name]) => name === kind).length, 2);
      await pending;
    } else {
      hits++;
      assert.deepEqual(nativeAnswer, expected, `${kind} ${i}`);
      assert.ok(before.trims + before.words + before.counts > 0);
      assert.equal(warm.trims + warm.words + warm.counts, 0);
      assert.equal(calls.filter(([name]) => name === kind).length, 1);
    }
  }
  assert.deepEqual({ hits, differences, local }, { hits: 1651 + 1638 + 1018, differences: 11 + 17, local: 11 });
  await host.end();
});

function bindAll(worker) {
  bindPermissionTitleCore(worker);
  bindTokenFormatCore(worker);
  bindToolNamesCore(worker);
}

test('malformed, oversized, refused, rejected, wrong and partial replies cannot seed a single hit', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  for (const bad of [undefined, null, 1, '', '{', 'null', '[]', '{}', '""', '"wrong"', '{"text":""}', '{"text":"1.01K"}',
    '{"text":"1K","extra":0}', '{"text":"2K","text":"1K"}', '{"key":"permission_run_fallback"}',
    '{"key":"permission_run_fallback","values":{"what":"different"}}', 'x'.repeat(65537), Error('unavailable'), 'reject']) {
    let calls = 0;
    bindAll(() => {
      calls++;
      if (bad instanceof Error) throw bad;
      return bad === 'reject' ? Promise.reject(Error('refused')) : Promise.resolve(bad);
    });
    assert.deepEqual(measure(readAll), before);
    await drain();
    const first = calls;
    assert.deepEqual(measure(readAll), before);
    assert.equal(calls, first * 2);
    await drain();
  }
});

test('input bounds, single-flight and late completion after clear, reset and rebind', async t => {
  reset();
  t.after(reset);
  const before = measure(readAll);
  const large = 'a'.repeat(65537);
  const out = () => [permissionTitleSpec(large, 'sample'), permissionTitleSpec('Bash', large), humanizeTool(large),
    mcpServerName(large), mcpLabel(large), TokenFormat.count(Number.MAX_VALUE), TokenFormat.count(-1)];
  const expected = out();
  for (const invalidate of ['clear', 'reset', 'rebind']) {
    const replies = [];
    function deferred(raw) {
      const request = JSON.parse(raw);
      const answer = request.check === 'humanize' ? 'Get PR comments' : request.check === 'server_name' ? 'GitHub' :
        request.check === 'mcp_label' ? 'GitHub · Get PR comments' : 'tokens' in request ? { text: '1K' } : before.value[0];
      return new Promise(resolve => replies.push(() => resolve(JSON.stringify(answer))));
    }
    bindAll(deferred);
    assert.deepEqual(out(), expected);
    assert.equal(replies.length, 0);
    for (let i = 0; i < 50; i++) assert.deepEqual(readAll(), before.value);
    assert.equal(replies.length, 5);
    if (invalidate === 'clear') clearCoreProjectionCaches();
    else if (invalidate === 'reset') resetNativeCoreProjections();
    else bindAll(deferred);
    for (const finish of replies.splice(0)) finish();
    await drain();
    assert.deepEqual(measure(readAll), before);
    assert.equal(replies.length, invalidate === 'reset' ? 0 : 5);
    for (const finish of replies) finish();
    await drain();
    if (invalidate !== 'reset') assertHit(before);
  }
});
