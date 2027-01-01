// Optional offline readers for the Rust integration test. No Rust results enter this process.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const root = realpathSync(new URL('../../../', import.meta.url));
const batch = readFileSync(0);
const { replies, colors, tags } = JSON.parse(batch);
const dir = mkdtempSync(join(realpathSync(tmpdir()), 'reply-color-'));
let go;
try {
  const overlay = join(dir, 'overlay.json');
  writeFileSync(join(dir, 'inputs.json'), batch);
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/textlang/native_reply_color_test.go')]:
      realpathSync(new URL('reply_language_look_colors_go_test.go', import.meta.url)),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^TestNativeReplyLanguageLookColors$', './internal/textlang'], {
    cwd: root, env: { ...process.env, PERSONA_REPLY_COLOR_TEST_DIR: dir }, stdio: ['ignore', 2, 2], timeout: 600000,
  });
  go = JSON.parse(readFileSync(join(dir, 'results.json'), 'utf8'));
} finally {
  rmSync(dir, { recursive: true, force: true });
}
assert.equal(go.languages.length, replies.length);
assert.equal(go.seeds.length, colors.length);
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');
const server = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
try {
  const { offersTranslation } = await server.ssrLoadModule('/src/lib/reply-translation.ts');
  const { extractLookColor } = await server.ssrLoadModule('/src/lib/look-colors.ts');
  for (const [i, pixels] of colors.entries()) {
    assert.equal(extractLookColor(Uint8Array.from(pixels)), go.seeds[i], `Web vs Go RGBA row ${i}`);
  }
  // Web ignores trailing bytes and has no native crop budget. They are errors at the FFI boundary.
  for (const size of [0, 1, 2, 3, 5, 4 * 1024 * 1024 + 4]) {
    assert.equal(extractLookColor(new Uint8Array(size)), '#787878');
  }
  const results = go.languages.map(code => ({
    lang: code || null,
    offer: Object.fromEntries(['zh-Hans', 'en', 'ja'].map(tag => [tag, offersTranslation(code || undefined, tag)])),
  }));
  process.stdout.write(JSON.stringify({ replies: results, colors: go.seeds,
    tags: tags.map(([source, target]) => offersTranslation(source, target)) }));
} finally {
  await server.close();
}
