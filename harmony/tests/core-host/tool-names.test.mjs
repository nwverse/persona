import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { humanizeTool, mcpLabel, mcpServerName } from '../../entry/src/main/ets/core/ToolNaming.ts';
import { hostToolNames } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import { native, registerNativeCoreProjections, resetNativeCoreProjections, registerCoreProjections,
  getCoreProjections, hasCoreProjection } from './native-core-loader.mjs';

const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const doc = read('spec/fixtures/tool-names/cases.json');
const names = read('native/app-core/tests/tool_names_manifest.json');
const invalid = [null, [], {}, { check: 'future', input: {} }, { check: 'humanize', input: 1 },
  { check: 'command_line', input: {} }, { check: 'tool_subject', tool: 'Read' },
  { check: 'arguments', input: {}, skipping: [true] }, { check: 'subject', input: {}, expected: '' }];

async function replay(project) {
  assert.equal(doc.version, 1);
  assert.equal(names.length, 81);
  assert.equal(new Set(names).size, 81);
  assert.deepEqual(doc.cases.map(c => c.name), names);
  for (const { name, expected, ...request } of doc.cases) {
    const actual = await project(request);
    assert.deepEqual(actual, expected, name);
    assert.notDeepEqual(actual, Array.isArray(expected) ? [...expected, {}] : 'wrong', name);
  }
}

test('ArkTS host: tool names, subjects, commands and arguments 81/81', async t => {
  const host = startCore();
  t.after(() => host.kill());
  await replay(request => host.projection('tool_names', request));
  for (const input of invalid) await assert.rejects(host.projection('tool_names', input), /tool_names:/);
  await assert.rejects(host.projectionJSON('["tool_names",{"check":"subject","input":{}}]'), /not an object/);
  for (const frame of ['{"kind":"tool_names","input":{},"input":{}}', '{"kind":"tool_names","kind":"answer","input":{}}',
    '{"kind":"tool_names","input":{},"extra":true}']) {
    await assert.rejects(host.projectionJSON(frame), /projection: expected exactly kind and input/);
  }
  await assert.rejects(host.projectionJSON('{"kind":"tool_names","input":{"check":"subject","input":1,"input":2}}'), /tool_names:/);
  const literal = '$serde_json::private::RawValue';
  const [row] = await host.projection('tool_names', { check: 'arguments', input: { [literal]: 'not JSON' } });
  assert.equal(row.id, literal);
  assert.equal(row.value, 'not JSON');
  await host.end();
});

test('NativeCore: optional tool hook replays 81/81, survives a partial bind and fails explicitly', async t => {
  t.after(() => {
    delete native.coreProjectToolNames;
    resetNativeCoreProjections();
  });
  const { projectToolNamesOrFallback } = await import('../../entry/src/main/ets/core/CoreProjections.ts');
  const input = JSON.stringify({ check: 'humanize', input: 'getPRComments' });
  let fallbacks = 0;
  const pure = () => { fallbacks++; return humanizeTool('getPRComments'); };
  assert.ok(!registerNativeCoreProjections().includes('coreProjectToolNames'));
  assert.equal(hasCoreProjection('coreProjectToolNames'), false);
  assert.equal(projectToolNamesOrFallback(input, JSON.parse, pure), 'Get PR comments');
  native.coreProjectToolNames = hostToolNames;
  assert.ok(registerNativeCoreProjections().includes('coreProjectToolNames'));
  registerCoreProjections({ coreProjectSort: () => '' });
  const hook = getCoreProjections().coreProjectToolNames;
  await replay(request => projectToolNamesOrFallback(JSON.stringify(request), JSON.parse, pure));
  assert.equal(fallbacks, 1, 'no successful result, including null or an empty subject, may use the fallback');
  for (const bad of invalid) assert.equal(hook(JSON.stringify(bad)), '');
  assert.equal(hook('not JSON'), '');
  assert.equal(hook('{"check":"subject","input":null,"input":{}}'), '');
  assert.equal(JSON.parse(hook('{"check":"arguments","input":{"x":{"n":-0.0}}}'))[0].value, '{"n":-0}');
  assert.equal(projectToolNamesOrFallback('{}', JSON.parse, pure), 'Get PR comments');
  // The real naming fallback can submit a task. Drain it before replacing the fake.
  await new Promise(resolve => setImmediate(resolve));
  native.coreProjectToolNames = () => { throw new Error('unavailable'); };
  assert.equal(hook(input), '');
  assert.equal(projectToolNamesOrFallback(input, JSON.parse, pure), 'Get PR comments');
  await new Promise(resolve => setImmediate(resolve));
  native.coreProjectToolNames = () => 'bad JSON';
  assert.equal(projectToolNamesOrFallback(input, JSON.parse, pure), 'Get PR comments');
  await new Promise(resolve => setImmediate(resolve));
  native.coreProjectToolNames = () => '{}';
  assert.equal(projectToolNamesOrFallback(input, () => undefined, pure), 'Get PR comments');
  await new Promise(resolve => setImmediate(resolve));
  resetNativeCoreProjections();
  assert.equal(hasCoreProjection('coreProjectToolNames'), false);
  assert.equal(projectToolNamesOrFallback(input, JSON.parse, pure), 'Get PR comments');
  assert.equal(fallbacks, 6);
});

test('ArkTS host: differential against the three shared ToolNaming.ts functions', async t => {
  const host = startCore();
  t.after(() => host.kill());
  let count = 0;
  for (const prefix of ['', 'plugin_', 'claude_ai_', 'plugin_claude_ai_']) {
    for (const server of ['github', 'ios_ios', 'chrome-devtools', 'files', 'persona']) {
      for (const tool of ['Bash', 'Read', 'getPRComments', 'HTTPServer', 'search_github', 'v2FetchURL']) {
        const id = prefix + server;
        const input = `mcp__${id}__${tool}`;
        assert.equal(await host.projection('tool_names', { check: 'humanize', input: tool }), humanizeTool(tool));
        assert.equal(await host.projection('tool_names', { check: 'server_name', input: id }), mcpServerName(id));
        assert.equal(await host.projection('tool_names', { check: 'mcp_label', input }), mcpLabel(input) ?? null, input);
        count += 3;
      }
    }
  }
  assert.equal(count, 360);
  // ArkTS has a browser-specific relay rule. The shared Apple reference retains the complete outer server.
  const nested = 'mcp__relay__mcp__files__Read';
  assert.equal(mcpLabel(nested), 'Files · Read');
  assert.equal(await host.projection('tool_names', { check: 'mcp_label', input: nested }), 'Relay MCP Files · Read');
  await host.end();
});
