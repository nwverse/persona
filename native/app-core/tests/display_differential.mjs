// Optional, local integration test. Rust emits only requests. Replay each in the real core
// helper and the production readers; do not import fixture answers into the adapters.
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
const requireWeb = createRequire(join(web, 'package.json'));
const { createServer } = requireWeb('vite');

function requests() {
  const trace = execFileSync('cargo', ['test', '--locked', '-p', 'persona-core', '--test', 'display_projection',
    '--', '--nocapture', '--test-threads=1'], {
    cwd: core, env: { ...process.env, PERSONA_DISPLAY_TRACE: '1' }, encoding: 'utf8', maxBuffer: 8 * 1024 * 1024,
  });
  const rows = [...trace.matchAll(/display-input: (\w+) (\w+) (.+)$/gm)];
  function collect(domain, source, expected) {
    const inputs = rows.filter(([, d, s]) => d === domain && s === source).map(m => m[3]);
    assert.equal(inputs.length, expected, `${domain} ${source} count`);
    assert.equal(new Set(inputs).size, expected, `${domain} ${source} distinct requests`);
    return inputs.map(raw => JSON.parse(raw));
  }
  const models = collect('model_names', 'fixture', 56 + 31 + 77)
    .concat(collect('model_names', 'matrix', 10 * 4 * 4 * 4 * 3 + 6 * 6 * 4 * 2 + 18 ** 2 + 10 * 3 + 6 * 8));
  const files = collect('file_kinds', 'fixture', 2 * 208 + 10).concat(collect('file_kinds', 'matrix', 10 * 208));
  assert.equal(rows.length, models.length + files.length);
  return { models, files };
}

function goNames(inputs) {
  const dir = mkdtempSync(join(tmpdir(), 'model-names-'));
  try {
    const input = join(dir, 'requests.json');
    const output = join(dir, 'results.json');
    const overlay = join(dir, 'overlay.json');
    writeFileSync(input, JSON.stringify(inputs));
    writeFileSync(overlay, JSON.stringify({ Replace: {
      [join(root, 'server/internal/modelname/native_display_test.go')]: join(core, 'tests/display_go_test.go'),
    } }));
    execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
      `-overlay=${overlay}`, '-count=1', './internal/modelname'], {
      cwd: root, timeout: 300000, stdio: 'inherit',
      env: { ...process.env, PERSONA_MODEL_REQUESTS: input, PERSONA_MODEL_RESULTS: output },
    });
    return JSON.parse(readFileSync(output, 'utf8'));
  } finally {
    rmSync(dir, { recursive: true });
  }
}

function webName(reader, input) {
  switch (input.operation) {
    case 'display': return { name: reader.modelDisplayName(input.id), context: reader.modelContextSize(input.id) };
    case 'same': return reader.sameModelId(input.picked, input.answered);
    case 'compact': return reader.modelCompactDisplayName(input.input);
    default: assert.fail(`unknown operation ${input.operation}`);
  }
}

// Web distinguishes categories by glyph, not by a kind string. Pin that vocabulary independently
// of the extension list. Directories bypass the table in FileGlyph, as on Apple.
const byIcon = new Map(Object.entries({
  book: 'pdf', 'file-text': 'document', 'gallery-vertical-end': 'slides', sheet: 'sheet', image: 'image',
  video: 'video', 'audio-lines': 'audio', archive: 'archive', type: 'font', globe: 'webPage', terminal: 'script',
  braces: 'data', database: 'database', 'file-code': 'code', file: 'other',
}));

async function fileReader(server) {
  const { fileKinds, FileGlyph } = await server.ssrLoadModule('/src/views/session/files/file-glyph.tsx');
  const { fileKind, BY_EXT } = await fileKinds.load();
  const { ReferenceIcon } = await server.ssrLoadModule('/src/views/chat/reference-icon.tsx');
  const { renderToStaticMarkup } = requireWeb('react-dom/server');
  const fixture = JSON.parse(readFileSync(join(root, 'spec/fixtures/file-kinds/kinds.json'), 'utf8'));
  assert.deepEqual([...BY_EXT.keys()].sort(), fixture.kinds.flatMap(row => row.extensions).sort());
  const glyph = title => ReferenceIcon({ of: { kind: 'file', title } });
  const folder = renderToStaticMarkup(glyph('folder/'));
  assert.notEqual(folder, renderToStaticMarkup(glyph('plain')));
  return ({ name }) => {
    const element = glyph(name);
    assert.equal(element.type, FileGlyph);
    if (element.props.dir) {
      assert.equal(renderToStaticMarkup(element), folder);
      return { kind: 'other', color: null };
    }
    const { icon, color } = fileKind(element.props.name);
    assert.ok(byIcon.has(icon), icon);
    return { kind: byIcon.get(icon), color: color ? /--hue-([a-z]+)/.exec(color)[1] : null };
  };
}

test('model names match Go and Web; file kinds and colors match Web', async t => {
  const { models, files } = requests();
  const go = goNames(models);
  assert.equal(go.length, models.length);
  const server = await createServer({ root: web, configFile: false, logLevel: 'error',
    server: { middlewareMode: true, hmr: false, watch: null }, optimizeDeps: { noDiscovery: true } });
  t.after(() => server.close());
  const names = await server.ssrLoadModule('/src/lib/model-display.ts');
  const file = await fileReader(server);
  const host = startCore();
  t.after(() => host.kill());
  for (const [i, input] of models.entries()) {
    const actual = await host.projection('model_names', input);
    assert.deepEqual(actual, go[i], `Go: ${JSON.stringify(input)}`);
    assert.deepEqual(actual, webName(names, input), `Web: ${JSON.stringify(input)}`);
  }
  for (const input of files) {
    assert.deepEqual(await host.projection('file_kinds', input), file(input), input.name);
  }
  await host.end();
  t.diagnostic(`model names: 164 fixtures + ${models.length - 164} bounded requests matched Go and Web`);
  t.diagnostic(`file kinds: 426 fixture requests + ${files.length - 426} bounded requests matched Web`);
});
