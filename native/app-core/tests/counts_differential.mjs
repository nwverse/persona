// Optional local differential. The same input-only trace drives all readers, including
// Kotlin vs real JNI. Never convert the integer requests through Number on the way to Rust or Go.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';
import { reduceCountsViews } from '../../../harmony/entry/src/main/ets/core/CountsView.ts';
import { TokenFormat } from '../../../harmony/entry/src/main/ets/core/TokenFormat.ts';

const core = fileURLToPath(new URL('../', import.meta.url));
const root = join(core, '../..');
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');

function requests() {
  const trace = execFileSync('cargo', ['test', '--locked', '-p', 'persona-core', '--test', 'counts_projection',
    '--', '--nocapture', '--test-threads=1'], {
    cwd: core, env: { ...process.env, PERSONA_COUNTS_TRACE: '1' }, encoding: 'utf8', maxBuffer: 8 * 1024 * 1024,
  });
  const rows = [...trace.matchAll(/counts-input: (\w+) (\w+) (.+)$/gm)];
  function group(kind, source, count) {
    const found = rows.filter(([, domain, set]) => domain === kind && set === source).map(m => m[3]);
    assert.equal(found.length, count, `${kind} ${source}`);
    return found;
  }
  const matrix = group('counts_views', 'matrix', 16 * 50);
  assert.equal(new Set(matrix).size, matrix.length);
  const views = [...group('counts_views', 'fixture', 14), ...matrix,
    ...group('counts_views', 'sequence', 13), ...group('counts_views', 'extension', 32)].map(raw => JSON.parse(raw));
  const numeric = group('token_count', 'matrix', 320);
  assert.equal(new Set(numeric).size, numeric.length);
  const tokens = [...group('token_count', 'fixture', 26), ...numeric]
    .map(raw => /^\{"tokens":(-?\d+)\}$/.exec(raw)[1]);
  assert.equal(rows.length, views.length + tokens.length);
  return { views, tokens };
}

function goAndKotlin(file, dir) {
  const output = join(dir, 'go.json');
  const overlay = join(dir, 'overlay.json');
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/hub/native_counts_test.go')]: join(core, 'tests/counts_go_test.go'),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    `-overlay=${overlay}`, '-count=1', '-run', '^TestNativeCountsReaders$', './internal/hub'], {
    cwd: root, stdio: 'inherit', timeout: 600000,
    env: { ...process.env, PERSONA_COUNTS_REQUESTS: file, PERSONA_COUNTS_RESULTS: output },
  });
  const gradle = execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'gradle', '--', 'android/gradlew',
    '--project-dir', join(root, 'android'), '--max-workers=4', '--console=plain', `-PpersonaCountsTrace=${file}`,
    ':core:rustcore:test', '--tests', '*CountsBindingFixtureTest', '--rerun'], {
    cwd: root, stdio: ['ignore', 'pipe', 'inherit'], encoding: 'utf8', timeout: 900000, maxBuffer: 8 * 1024 * 1024,
  });
  // A successful build with the wrong test filter or without the trace would prove nothing.
  assert.match(gradle, /JNI and Kotlin differential: 859 transitions, 346 labels/);
  return JSON.parse(readFileSync(output, 'utf8'));
}

function replay(reduce, { given, when }) {
  const before = {};
  for (const row of given.kept) (before[row.hub] ??= {})[row.manager] = row.view;
  const event = when.event === 'arrived' && when.view === null
    ? { event: 'arrivedEmpty', hub: when.hub, manager: when.manager } : when;
  const after = reduce(before, event);
  const kept = [];
  const totals = {};
  for (const hub of Object.keys(after).sort()) {
    for (const manager of Object.keys(after[hub]).sort()) {
      const view = after[hub][manager];
      kept.push({ hub, manager, view });
      for (const [id, { n }] of Object.entries(view.counts)) totals[id] = (totals[id] ?? 0) + n;
    }
  }
  return { kept, totals };
}

test('kept views and both token rounding rules match the original readers', async t => {
  const { views, tokens } = requests();
  const dir = mkdtempSync(join(tmpdir(), 'counts-readers-'));
  t.after(() => rmSync(dir, { recursive: true }));
  const file = join(dir, 'requests.json');
  writeFileSync(file, `{"views":${JSON.stringify(views)},"tokens":[${tokens.join(',')}]}`);
  const go = goAndKotlin(file, dir);
  assert.equal(go.relayed, views.reduce((sum, v) => sum + v.given.kept.length + Number(v.when.event === 'arrived'), 0));
  assert.equal(go.labels.length, tokens.length);
  const server = await createServer({ root: web, configFile: false, logLevel: 'error',
    server: { middlewareMode: true, hmr: false, watch: null }, optimizeDeps: { noDiscovery: true } });
  t.after(() => server.close());
  const counts = await server.ssrLoadModule('/src/lib/counts-view.ts');
  const { formatTokens } = await server.ssrLoadModule('/src/lib/tokens.ts');
  const host = startCore();
  t.after(() => host.kill());
  for (const input of views) {
    const actual = await host.projection('counts_views', input);
    assert.deepEqual(actual, replay(counts.reduceCountsViews, input), `Web: ${JSON.stringify(input)}`);
    assert.deepEqual(actual, replay(reduceCountsViews, input), `HarmonyOS: ${JSON.stringify(input)}`);
  }
  let different = 0;
  for (const [i, n] of tokens.entries()) {
    const project = rounding => host.projectionJSON(`{"kind":"token_count","input":{"tokens":${n},"rounding":"${rounding}"}}`);
    const binary = await project('binary64');
    assert.deepEqual(binary, { text: go.labels[i] }, `Go: ${n}`);
    assert.deepEqual(binary, { text: formatTokens(Number(n)) }, `Web: ${n}`);
    assert.deepEqual(binary, { text: TokenFormat.count(Number(n)) }, `HarmonyOS: ${n}`);
    if (binary.text !== (await project('decimal')).text) {
      assert.ok(i >= 26, `unexpected fixture difference: ${n}`);
      different++;
    }
  }
  assert.ok(different > 0, 'expected different rounding at 1005 and beyond 1000T');
  await host.end();
  t.diagnostic(`${views.length} transitions matched Web, HarmonyOS and Kotlin; ${go.relayed} payloads passed the Go relay`);
  t.diagnostic(`${tokens.length} labels matched Kotlin (decimal) and Go, Web and HarmonyOS (binary64); ` +
    `${different} non-fixture differences between the two existing rules`);
});
