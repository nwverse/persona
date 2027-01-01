// Optional differential for fold_summary_projection.rs. Both clients receive only the raw runs.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const runs = JSON.parse(readFileSync(0, 'utf8'));

// Add a test to the Go package in memory, without exporting the functions or writing in server/.
function goSummaries() {
  const dir = mkdtempSync(join(tmpdir(), 'fold-summary-'));
  try {
    const overlay = join(dir, 'overlay.json');
    writeFileSync(overlay, JSON.stringify({ Replace: {
      [join(root, 'server/internal/transcript/native_fold_summary_test.go')]:
        fileURLToPath(new URL('fold_summary_test.go', import.meta.url)),
    } }));
    writeFileSync(join(dir, 'input.json'), JSON.stringify(runs));
    execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--',
      'go', '-C', 'server', 'test', '-overlay', overlay, '-count=1', '-run', '^TestNativeFoldSummary$', './internal/transcript'],
    { cwd: root, env: { ...process.env, PERSONA_FOLD_TEST_DIR: dir }, stdio: ['ignore', 2, 2] });
    return JSON.parse(readFileSync(join(dir, 'output.json'), 'utf8'));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

const go = goSummaries();
const webRoot = join(root, 'web');
const { createServer } = createRequire(join(webRoot, 'package.json'))('vite');
const server = await createServer({
  root: webRoot, logLevel: 'error', server: { middlewareMode: true, hmr: false, watch: null },
});
try {
  const { turnChanges } = await server.ssrLoadModule('/src/lib/turn-changes.ts');
  const { turnSources } = await server.ssrLoadModule('/src/lib/turn-sources.ts');
  const { segments } = await server.ssrLoadModule('/src/lib/turns.ts');
  const web = runs.map(({ items }) => {
    // Use the same live pairing as TurnChanges.test.tsx, without a display-only working directory.
    const steps = segments(items).flatMap(segment => segment.steps);
    const files = turnChanges(steps)?.files ?? [];
    return { changes: files.map(({ shown, ...change }) => change), sources: turnSources(steps) ?? [] };
  });
  process.stdout.write(JSON.stringify({ go, web }));
} finally {
  await server.close();
}
