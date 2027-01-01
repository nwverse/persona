// Optional integration run: actual manager placement -> Web readers, independently compared
// with the Rust host. Only requests cross into each implementation. No service or listening port.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';

const core = fileURLToPath(new URL('../', import.meta.url));
const root = join(core, '../..');
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');

function inputs() {
  const doc = JSON.parse(readFileSync(join(root, 'spec/fixtures/side-fold/cases.json'), 'utf8'));
  const trace = execFileSync('cargo', ['test', '--locked', '-p', 'persona-core', '--test', 'side_fold_projection',
    '--', '--nocapture', '--test-threads=1'], {
    cwd: core, env: { ...process.env, PERSONA_SIDE_FOLD_TRACE: '1' }, encoding: 'utf8', maxBuffer: 16 * 1024 * 1024,
  });
  const matrix = [...trace.matchAll(/side-fold-input: (.+)$/gm)].map(m => JSON.parse(m[1]));
  assert.equal(doc.cases.length, 15);
  // State and page matrices, four-node graphs, boundaries, tabs, identity, placements and compatibility.
  const original = 2592 + 384 + 2401 + 14 + 240 + 2 + 2 + 6 + 24 + 2 + 4;
  // Two orders and six states per pairing. Assistant panes have two seats, two lead choices and three links.
  const pairs = matrix.filter(({ sessions }) => sessions.length === 2 &&
    sessions.some(s => s.session_id === 'aside' && s.parent_agent_id === 'chat'));
  const panes = matrix.filter(({ sessions }) => sessions.some(s => s.session_id === 'aside' && s.pane_index !== undefined));
  assert.equal(pairs.length, 4 * 2 * 6);
  assert.equal(panes.length, 2 * 2 * 3);
  assert.equal(matrix.length, original + pairs.length + panes.length);
  assert.equal(new Set(matrix.map(row => JSON.stringify(row))).size, matrix.length);
  const inventory = [...doc.cases.map(c => c.input), ...matrix];
  const metadata = [...trace.matchAll(/side-fold-roots: (.+)$/gm)].map(m => JSON.parse(m[1]));
  assert.equal(metadata.length, 3 * 6 * 2);
  const requests = [...inventory, ...metadata];
  assert.equal(new Set(requests.map(row => JSON.stringify(row))).size, requests.length);
  return { requests, inventoryCount: inventory.length };
}

function manager(requests) {
  const dir = mkdtempSync(join(tmpdir(), 'side-fold-'));
  try {
    const input = join(dir, 'requests.json');
    const output = join(dir, 'manager.jsonl');
    const overlay = join(dir, 'overlay.json');
    const path = join(root, 'server/internal/assistant/side_fold_native_reference_test.go');
    writeFileSync(input, JSON.stringify(requests.map(input => ({ input }))));
    writeFileSync(overlay, JSON.stringify({ Replace: { [path]: join(core, 'tests/side_fold_manager_test.go') } }));
    execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
      '-tags=assistant_shard,assistant_fleet', `-overlay=${overlay}`, './internal/assistant', '-count=1',
      '-run=^TestSideFoldNativeReference$'], {
      cwd: root, stdio: 'inherit', env: { ...process.env, PERSONA_SIDE_FOLD_INPUT: input, PERSONA_SIDE_FOLD_OUTPUT: output },
    });
    return readFileSync(output, 'utf8').trim().split('\n').map(line => JSON.parse(line));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test('side-fold: Rust matches Go and Web on the unchanged corpus and every bounded input', async t => {
  const { requests, inventoryCount } = inputs();
  const go = manager(requests);
  assert.equal(go.length, requests.length);
  const server = await createServer({ root: web, configFile: false, logLevel: 'error',
    server: { middlewareMode: true, hmr: false, watch: null }, optimizeDeps: { noDiscovery: true } });
  t.after(() => server.close());
  const { requestHome } = await server.ssrLoadModule('/src/lib/child-sessions.ts');
  const { foldRows } = await server.ssrLoadModule('/src/lib/folded-rows.ts');
  const { activityOf } = await server.ssrLoadModule('/src/lib/format.ts');
  const { cardChat, setSideFold } = await server.ssrLoadModule('/src/lib/side-fold.ts');
  setSideFold(true);
  t.after(() => setSideFold(false));
  const host = startCore();
  t.after(() => host.kill());
  const key = s => `${s.machine_id}/${s.session_id}`;
  const shown = sessions => foldRows(sessions).map(s => ({ id: key(s), state: activityOf(s) }));
  let metadataOnly = 0;
  for (const [i, input] of requests.entries()) {
    const actual = await host.projection('side_fold', input);
    const { sent, roots, ...reference } = go[i];
    assert.deepEqual(actual, reference, `manager mismatch at ${i}: ${JSON.stringify(input)}`);
    // Keep the full-inventory check for every original input. Old metadata-only delegates lack
    // Web's explicit bit: pin the unfiltered reader too, then check the actual roots=1 page.
    const inventory = shown(sent);
    if (i >= inventoryCount) {
      assert.deepEqual(inventory, [{ id: 'm/visible', state: 'idle' }, { id: 'm/delegate', state: 'needs_you' }]);
      if (roots.length === 1) metadataOnly++;
    }
    const rows = i < inventoryCount ? inventory : shown(roots);
    const bySession = new Map(sent.map(s => [key(s), s]));
    const cards = input.interactions.map(ix => {
      const s = bySession.get(key(ix));
      const card = input.paged && ix.folded_under ? ix : {
        ...ix, folded_under: s?.folded_under, folded_as: s?.folded_as, folded_side: s?.folded_side,
      };
      return { id: ix.id, home: `${ix.machine_id}/${requestHome(card)}`, chat: `${ix.machine_id}/${cardChat(card)}` };
    });
    assert.deepEqual({ rows, cards }, { rows: actual.rows, cards: actual.cards }, `Web mismatch at ${i}: ${JSON.stringify(input)}`);
  }
  assert.equal(metadataOnly, 12, 'only legacy delegates without the explicit flag differ on an unfiltered Web inventory');
  await host.end();
  t.diagnostic(`${inventoryCount} snapshots matched: 15 fixtures + ${inventoryCount - 15} bounded cases`);
  t.diagnostic(`${requests.length - inventoryCount} metadata probes matched Go and Web roots pages; ${metadataOnly} raw-inventory differences pinned`);
});
