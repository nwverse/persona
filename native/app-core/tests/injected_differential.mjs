// Feed only raw text to the real hub parser and Web reader. No goldens cross this boundary.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const texts = JSON.parse(readFileSync(0, 'utf8'));
const root = realpathSync(fileURLToPath(new URL('../../../', import.meta.url)));
const dir = mkdtempSync(join(realpathSync(tmpdir()), 'injected-'));
let go;
try {
  const overlay = join(dir, 'overlay.json');
  writeFileSync(join(dir, 'texts.json'), JSON.stringify(texts));
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/prompts/native_injected_test.go')]:
      realpathSync(new URL('injected_go_test.go', import.meta.url)),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^TestNativeInjectedBatch$', './internal/prompts'], {
    cwd: root, env: { ...process.env, PERSONA_INJECTED_TEST_DIR: dir }, stdio: ['ignore', 2, 2], timeout: 300000,
  });
  go = JSON.parse(readFileSync(join(dir, 'results.json'), 'utf8'));
} finally {
  rmSync(dir, { recursive: true, force: true });
}

// Use the app's catalog plugin so line and detail are compared, not only classification.
const { createServer } = createRequire(join(root, 'web/package.json'))('vite');
const server = await createServer({
  root: join(root, 'web'), logLevel: 'error', optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false, ws: false, watch: null },
});
try {
  const { initI18n } = await server.ssrLoadModule('/src/i18n/index.ts');
  await initI18n('zh-Hans');
  const { parseInjected } = await server.ssrLoadModule('/src/lib/injected.ts');
  const web = texts.map(text => {
    const notice = parseInjected(text);
    // Web's fixture reader treats absent and empty optional strings alike.
    return notice && Object.fromEntries(Object.entries(notice).filter(([, v]) => v !== undefined && v !== ''));
  });
  process.stdout.write(JSON.stringify({ go, web }));
} finally {
  await server.close();
}
