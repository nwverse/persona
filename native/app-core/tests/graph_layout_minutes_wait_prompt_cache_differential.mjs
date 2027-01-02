// Opt-in. Each reader gets inputs only. Run the reference generator as a library: never rewrite fixtures.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { globSync, realpathSync } from 'node:fs';
import { createRequire } from 'node:module';
import { join } from 'node:path';
import { json } from 'node:stream/consumers';
import { harmonyLayout, harmonyWait } from '../../../harmony/tests/support/layout-wait.mjs';

const { layouts, canvas, waits, costs } = await json(process.stdin);
const root = realpathSync(new URL('../../../', import.meta.url));
const web = join(root, 'web');
const reference = JSON.parse(execFileSync('python3', ['-I', '-B', '-c', `
import json, runpy, sys
layout = runpy.run_path(sys.argv[1])['lay_out']
json.dump([layout(graph) for graph in json.load(sys.stdin)], sys.stdout)
`, join(root, 'scripts/gen/graph_layout.py')], { input: JSON.stringify(layouts), maxBuffer: 16 * 1024 * 1024 }));
assert.equal(reference.length, layouts.length);

const { createServer } = createRequire(join(web, 'package.json'))('vite');
const server = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
try {
  const { layOutGraph } = await server.ssrLoadModule('/src/lib/graph-layout.ts');
  const { modelCost } = await server.ssrLoadModule('/src/lib/turn-cost.ts');
  // Locate the reader by its contract, without binding Core to the provider of a saved document.
  const matches = globSync('src/modules/*/minutes-wait.ts', { cwd: web });
  assert.equal(matches.length, 1);
  const { minutesWait } = await server.ssrLoadModule('/' + matches[0]);
  for (const [i, graph] of layouts.entries()) {
    assert.deepEqual(layOutGraph(graph), reference[i], `Web layout ${i}`);
    assert.deepEqual(harmonyLayout(graph), reference[i], `HarmonyOS layout ${i}`);
  }
  function readLine(input, i) {
    const v = minutesWait(input.transcription, input.minutes_state, input.has_minutes);
    const result = { line: v?.line ?? 'none' };
    if (v?.done !== undefined) result.done_minutes = v.done;
    if (v?.total !== undefined) result.total_minutes = v.total;
    assert.deepEqual(harmonyWait(input), result, `HarmonyOS vs Web wait line ${i}`);
    return result;
  }
  // The old notice is gone. Price a cold write and a warm read with the current Web calculator.
  function estimate({ prompt_cache: cache, price, now }) {
    const n = cache.rewrite_tokens;
    const zero = { model: '', in: 0, out: 0, cache_read: 0, cache_write: 0, cache_write_1h: 0 };
    const write = modelCost({ ...zero, cache_write: n, cache_write_1h: cache.ttl === 'one_hour' ? n : 0 }, price);
    const read = modelCost({ ...zero, cache_read: n }, price);
    const extra_usd = n > 0 && write !== null && read !== null ? Math.max(0, write - read) : null;
    return { expired: Date.parse(now) >= Date.parse(cache.expires_at), extra_usd };
  }
  process.stdout.write(JSON.stringify({ layouts: reference, waits: waits.map(readLine), costs: costs.map(estimate),
    canvas: canvas.map(({ options, ...graph }) => layOutGraph(graph, undefined, options)) }));
} finally {
  await server.close();
}
