// Optional reference batch for the Rust property tests. No expected values cross this boundary.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const { urls, titles } = JSON.parse(readFileSync(0, 'utf8'));
const root = realpathSync(fileURLToPath(new URL('../../../', import.meta.url)));
const dir = mkdtempSync(join(realpathSync(tmpdir()), 'link-routing-'));
let go;
try {
  const overlay = join(dir, 'overlay.json');
  writeFileSync(join(dir, 'urls.json'), JSON.stringify(urls));
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/netaddr/native_link_routing_test.go')]:
      realpathSync(new URL('link_routing_go_test.go', import.meta.url)),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^TestNativeLinkClassification$', './internal/netaddr'], {
    cwd: root, env: { ...process.env, PERSONA_LINK_TEST_DIR: dir }, stdio: ['ignore', 2, 2], timeout: 300000,
  });
  go = JSON.parse(readFileSync(join(dir, 'classes.json'), 'utf8'));
} finally {
  rmSync(dir, { recursive: true, force: true });
}

// Vite loads the real Web i18n imports and resolves ArkTS's extensionless ClientLocale import.
const { createServer } = createRequire(join(root, 'web/package.json'))('vite');
const server = await createServer({
  root, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false, ws: false, watch: null },
});
try {
  const { classifyLinkURL } = await server.ssrLoadModule('/web/src/lib/link-routing-engine.ts');
  const { permissionTitleKey } = await server.ssrLoadModule('/web/src/lib/permission-title.ts');
  const { permissionTitleSpec } = await server.ssrLoadModule('/harmony/entry/src/main/ets/core/PermissionTitle.ts');
  process.stdout.write(JSON.stringify({
    go, web: urls.map(classifyLinkURL),
    webTitles: titles.map(({ tool_name, command }) => permissionTitleKey({ toolName: tool_name, command })),
    harmonyTitles: titles.map(({ tool_name, command }) => permissionTitleSpec(tool_name, command)),
  }));
} finally {
  await server.close();
}
