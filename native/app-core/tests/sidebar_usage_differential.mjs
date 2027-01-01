// Optional input-only reference batch for sidebar_usage_projection.rs. Go owns the published
// visibility masks, policy and stale flag, Web the grouping, actual live meters and labels.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { json } from 'node:stream/consumers';
import { fileURLToPath } from 'node:url';

const root = realpathSync(fileURLToPath(new URL('../../../', import.meta.url)));
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');
const { navigation, usage, agents, aliases } = await json(process.stdin);
const dir = mkdtempSync(join(tmpdir(), 'sidebar-usage-'));
let go;
try {
  const requests = join(dir, 'requests.json');
  const results = join(dir, 'results.json');
  const overlay = join(dir, 'overlay.json');
  writeFileSync(requests, JSON.stringify({ navigation, usage, agents: agents.slice(0, 10) }));
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/devices/native_sidebar_usage_test.go')]:
      realpathSync(new URL('sidebar_usage_go_test.go', import.meta.url)),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    `-overlay=${overlay}`, '-count=1', '-run', '^TestNativeSidebarUsageReaders$', './internal/devices'], {
    cwd: root, timeout: 600000, stdio: ['ignore', 2, 2],
    env: { ...process.env, PERSONA_PROJECTION_INPUTS: requests, PERSONA_PROJECTION_RESULTS: results },
  });
  go = JSON.parse(readFileSync(results, 'utf8'));
} finally {
  rmSync(dir, { recursive: true });
}

const server = await createServer({ root: web, logLevel: 'error', optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
try {
  const { initI18n } = await server.ssrLoadModule('/src/i18n/index.ts');
  await initI18n('en');
  const { arrangeSections, readPrefs, readSidebarOmitted, readSidebarEnabled } = await server.ssrLoadModule('/src/lib/sidebar-pages.ts');
  const { displayUsageAccounts } = await server.ssrLoadModule('/src/lib/usage-windows.ts');
  const { agentName } = await server.ssrLoadModule('/src/lib/agent-kind.ts');

  const ids = pages => pages.map(p => p.k);
  function arrange(catalog, record) {
    const plan = arrangeSections(catalog, readPrefs(record.pages), readSidebarOmitted(record.sidebar_omitted),
      readSidebarEnabled(record.sidebar_enabled));
    const sections = plan.sections.map(s => ({ ...s, pages: ids(s.pages) }));
    return { sections, shown: sections.flatMap(s => s.pages), more: ids(plan.more), visible_keys: plan.keys };
  }
  assert.equal(go.Records.length, navigation.length);
  const arrangements = navigation.map(({ catalog, record }, i) => {
    const plan = arrange(catalog, record);
    assert.deepEqual(go.Records[i].sidebar_enabled ?? [], [...readSidebarEnabled(record.sidebar_enabled)]);
    assert.deepEqual(go.Records[i].sidebar_omitted ?? [], [...readSidebarOmitted(record.sidebar_omitted)]);
    assert.deepEqual(arrange(catalog, go.Records[i]), plan, `after Go Apply: ${i}`);
    return plan;
  });

  assert.deepEqual(go.Policy, usage[0].accounts.map(a => !!a.hide_stale_windows));
  assert.equal(go.Stale.length, usage.length);
  const readings = usage.map(({ now, accounts }, i) => {
    const live = displayUsageAccounts(accounts, Date.parse(now));
    const byId = new Map(live.map(a => [a.id, a]));
    assert.equal(go.Stale[i].length, accounts.length);
    const rows = accounts.map(({ id, windows }, j) => {
      const current = byId.get(id);
      const stale = go.Stale[i][j];
      if (current) assert.equal(!!current.stale, stale, id);
      return { id, stale, windows: current ? current.windows.map(w => windows.indexOf(w)) : [] };
    });
    return { visible: live.filter(a => a.windows.length).map(a => a.id), rows };
  });
  const labels = agents.map(({ kind, label, display_name }) => agentName(kind, label, display_name ? { display_name } : undefined));
  assert.equal(go.Names.length, 10);
  assert.equal(go.Names.filter(Boolean).length, 4);
  go.Names.forEach((name, i) => { if (name) assert.equal(labels[i], name); });
  console.error(`Go: ${go.Records.length} records, ${go.Stale.flat().length} stale decisions, ${go.Policy.length} policies, ${go.Names.filter(Boolean).length} built-in descriptor hits`);
  process.stdout.write(JSON.stringify({ navigation: arrangements, aliases: aliases.map(readPrefs), usage: readings, agents: labels }));
} finally {
  await server.close();
}
