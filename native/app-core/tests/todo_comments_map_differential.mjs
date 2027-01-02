// Opt-in comparison with production Go, Kotlin and Web readers. Use temporary
// overlays and test sources, not dependencies between client and server packages.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';
import { matrix } from './todo_comments_map_matrix.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const tests = join(root, 'native/app-core/tests');
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');

function references(t, { outcome, settle, descriptor }) {
  const dir = mkdtempSync(join(tmpdir(), 'native-write-tile-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, 'requests.json'), JSON.stringify({ outcome, settle, descriptor }), { mode: 0o600 });
  const overlay = join(dir, 'overlay.json');
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/hub/native_todo_write_test.go')]: join(tests, 'todo_writes_go_test.go'),
    [join(root, 'server/internal/extmgr/native_map_tile_test.go')]: join(tests, 'map_tiles_go_test.go'),
  } }));
  function run(kind, ...args) {
    execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', kind, '--', ...args], {
      cwd: root, env: { ...process.env, PERSONA_CONTRACT_TRACE: dir }, stdio: 'inherit', timeout: 900000,
    });
  }
  run('go', 'go', '-C', 'server', 'test', '-count=1', `-overlay=${overlay}`, '-run',
    '^(TestNativeTodoWriteReader|TestNativeTileReader)$', './internal/hub', './internal/extmgr');
  run('gradle', 'android/gradlew', '-p', 'android', '--max-workers=4', '--console=plain', '--no-configuration-cache',
    '-I', join(tests, 'android-readers/todo.init.gradle'), `-PpersonaContractTrace=${dir}`,
    ':core:domain:test', '--tests', '*NativeTodoReaderTest', '--rerun');
  function results(name, rows) {
    const values = JSON.parse(readFileSync(join(dir, name + '.json'), 'utf8'));
    assert.equal(values.length, rows.length, name);
    return values;
  }
  return { outcome: results('outcome', outcome), settle: results('settle', settle), descriptor: results('descriptor', descriptor),
    replies: results('android-replies', outcome), events: results('android-events', settle) };
}

function checkSize(rows) {
  assert.deepEqual(Object.fromEntries(Object.entries(rows).map(([k, v]) => [k, v.length])), {
    outcome: 4940, settle: 295, write: 131, read: 358, descriptor: 495, read_base: 335, gcj02: 1703,
  });
}

const rows = matrix();
checkSize(rows);

test('route and answer replies, retained IDs, manager notifications and Android tracking', async t => {
  const refs = references(t, rows);
  const host = startCore();
  t.after(() => host.kill());
  let replies = 0;
  let pending = 0;
  for (const [i, input] of rows.outcome.entries()) {
    const result = await host.projection('todo_writes', { operation: 'outcome', input });
    assert.deepEqual(result, refs.outcome[i], `Go outcome ${i}`);
    if (input.status >= 200 && input.status < 300 && result) {
      const delivered = refs.replies[i];
      assert.ok(['Pending', 'RecordedForSupervisor', 'Delivered'].includes(delivered));
      assert.equal(result.state, delivered === 'Pending' ? 'unknown' : 'delivered', `Android success ${i}`);
      ++replies;
    }
  }
  for (const [i, input] of rows.settle.entries()) {
    const result = await host.projection('todo_writes', { operation: 'settle', input });
    assert.deepEqual(result, refs.settle[i], `Go settlement ${i}`);
    const { status, delivered } = input.write;
    if (status >= 200 && status < 300 && delivered === 'pending') {
      assert.deepEqual({ op_id: result.op_id, state: result.state }, refs.events[i], `Android pending ${i}`);
      ++pending;
    } else assert.equal(refs.events[i], null);
  }
  assert.ok(replies > 1000 && pending > 100);
  console.log(`Go replies ${rows.outcome.length}, settlements ${rows.settle.length}; Android 2xx ${replies}, pending ${pending}`);
  for (const [i, input] of rows.descriptor.entries()) {
    assert.deepEqual(await host.projection('map_tiles', { operation: 'descriptor', input }), refs.descriptor[i], `Go source ${i}`);
  }
  console.log(`Go source, refusal and complete descriptor ${rows.descriptor.length}`);
  await host.end();
});

// Normalize only the shared fields, like comments.spec-fixtures.test.ts. The
// reference readers, not the Rust output, supply the round-trip messages.
function commentReader(comments, drafts) {
  const draft = ({ quoted, note, code, element }) => ({ text: quoted, comment: { body: note, element,
    spot: code && { ...code, path: code.file, diff: comments.parseDiffLabel(code.diff ?? '') } } });
  function back({ text: quoted, comment: { body: note, spot, element } }) {
    const row = { quoted, note };
    if (spot) {
      const { file, from, to, old, lang, diff, omitted } = spot;
      row.code = { file, from, to };
      if (old) row.code.old = old;
      if (lang) row.code.lang = lang;
      if (diff) row.code.diff = comments.diffLabel(diff);
      if (omitted) row.code.omitted = omitted;
    }
    if (element) {
      row.element = { ...element };
      if (!element.component) delete row.element.component;
      if (!element.omitted) delete row.element.omitted;
    }
    return row;
  }
  return {
    write: ({ comments, text }) => ({ message: drafts.withQuoteBlock(comments.map(draft), text) }),
    read({ message }) {
      const split = drafts.splitQuotes(message);
      if (!split) return null;
      const result = { quote: null, comments: [], rest: split.rest };
      for (const [i, block] of split.quotes.entries()) {
        const parsed = comments.parseCommentBlock(block);
        if (parsed) result.comments.push(back(parsed));
        else if (i === 0) result.quote = block;
      }
      return result;
    },
  };
}

test('Web comment blocks, hub paths and both GCJ-02 directions', async t => {
  const server = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
  t.after(() => server.close());
  const load = name => server.ssrLoadModule(`/src/lib/${name}.ts`);
  const reader = commentReader(await load('comments'), await load('drafts'));
  const { readBaseMap } = await load('map-tiles');
  const { toGCJ02, fromGCJ02, isShifted } = await load('gcj02');
  const host = startCore();
  t.after(() => host.kill());
  const messages = [...rows.read];
  for (const [i, input] of rows.write.entries()) {
    const sent = reader.write(input);
    assert.deepEqual(await host.projection('comments', { operation: 'write', input }), sent, `write ${i}`);
    messages.push(sent);
  }
  for (const [i, input] of messages.entries()) {
    assert.deepEqual(await host.projection('comments', { operation: 'read', input }), reader.read(input), `read ${i}`);
  }
  const bases = [...rows.read_base];
  for (const input of rows.descriptor) {
    const { map_tiles } = await host.projection('map_tiles', { operation: 'descriptor', input });
    bases.push({ map_tiles });
  }
  for (const [i, input] of bases.entries()) {
    assert.deepEqual(await host.projection('map_tiles', { operation: 'read_base', input }), readBaseMap(input.map_tiles), `base ${i}`);
  }
  let maxError = 0;
  for (const [i, input] of rows.gcj02.entries()) {
    assert.equal(await host.projection('map_tiles', { operation: 'is_shifted', input }), isShifted(input), `box ${i}`);
    for (const [operation, expected] of [['gcj02', toGCJ02(input)], ['from_gcj02', fromGCJ02(input)]]) {
      const got = await host.projection('map_tiles', { operation, input });
      assert.deepEqual(Object.keys(got).sort(), ['lat', 'lon']);
      for (const axis of ['lat', 'lon']) {
        const delta = Math.abs(got[axis] - expected[axis]);
        assert.ok(Number.isFinite(got[axis]) && delta < 1e-8, `${operation} ${i}/${axis}: ${delta}`);
        maxError = Math.max(maxError, delta);
      }
    }
  }
  console.log(`Web writes ${rows.write.length}, reads ${messages.length}, bases ${bases.length}, points ${rows.gcj02.length} x 3; max error ${maxError}`);
  await host.end();
});
