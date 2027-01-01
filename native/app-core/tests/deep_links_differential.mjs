// Optional native differential. Run the real fixture writer with a test-only Go overlay,
// and the Web and Desktop readers in this checkout. No listening server or source edits.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseDeepLink } from '../../../desktop/src/urls.ts';

const { writes, reads, refusals } = JSON.parse(readFileSync(0, 'utf8'));
const root = fileURLToPath(new URL('../../../', import.meta.url));
const work = mkdtempSync(join(tmpdir(), 'deep-links-'));
let go;
try {
  const overlay = join(work, 'overlay.json');
  const input = join(work, 'requests.json');
  const output = join(work, 'results.json');
  writeFileSync(input, JSON.stringify(writes));
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/deeplink/native_links_test.go')]: fileURLToPath(new URL('deep_links_go_test.go', import.meta.url)),
  } }));
  execFileSync('python3', ['../scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', 'test',
    '-count=1', `-overlay=${overlay}`, '-run', '^TestNativeLinkWriters$', './internal/deeplink'], {
    cwd: join(root, 'server'), timeout: 300000, stdio: ['ignore', 'pipe', 'inherit'],
    env: { ...process.env, PERSONA_LINK_WRITERS: input, PERSONA_LINK_RESULTS: output },
  });
  go = JSON.parse(readFileSync(output, 'utf8'));
} finally {
  rmSync(work, { recursive: true });
}

const web = new URL('../../../web/', import.meta.url);
const { createServer } = createRequire(new URL('package.json', web))('vite');
const server = await createServer({
  root: fileURLToPath(web), logLevel: 'error', server: { middlewareMode: true, hmr: false, ws: false, watch: null },
});
try {
  const { appPage, pageOfPath } = await server.ssrLoadModule('/src/lib/deep-links.ts');
  const { linkRoute } = await server.ssrLoadModule('/src/lib/links.ts');
  function page({ url, hubs }) {
    const u = new URL(url);
    const app = appPage(u);
    if (app) return { ...app.page, hub: app.hub };
    // Web knows one hub. Never use first-success routing as an oracle for
    // overlapping native profiles: the native matrix checks that separately.
    if (hubs.filter(h => h.addresses.some(a => new URL(a).origin === u.origin)).length > 1) {
      throw new Error('Multiple paired hubs at one origin require a native reference');
    }
    for (const hub of hubs) {
      for (const address of hub.addresses) {
        const base = new URL(address);
        const prefix = base.pathname.replace(/\/$/, '');
        const { kind } = linkRoute(url, false, [base.origin], prefix);
        if (!['agent', 'task', 'conversation', 'page'].includes(kind)) continue;
        // The router reads view and range from the address, not from linkRoute's fast path.
        const found = pageOfPath(u.pathname.slice(prefix.length), u.search);
        if (found) return { ...found, hub: hub.id };
      }
    }
    return null;
  }
  const { APP_SCHEMES } = await server.ssrLoadModule('/src/lib/compatibility.ts');
  const desktop = url => parseDeepLink(url)?.route;
  const schemes = Array.from(APP_SCHEMES, scheme => {
    const url = `${scheme.toUpperCase()}://Open/j/older?token=discard`;
    return { url, result: { page: page({ url, hubs: [] }), route: desktop(url) } };
  });
  process.stdout.write(JSON.stringify({
    go, schemes, web: reads.map(r => ({ page: page(r), route: desktop(r.url) })),
    desktop: refusals.map(r => desktop(r.url) ?? null),
  }));
} finally {
  await server.close();
}
