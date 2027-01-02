// Local differential. The two independent readers receive requests only, never Rust
// results or the fixture answers. Load the Web modules without mounting a page.
import { readFileSync, realpathSync } from 'node:fs';
import { createRequire } from 'node:module';
import { join } from 'node:path';
import { harmonyRewindEdit } from '../../../harmony/tests/support/rewind-edit.mjs';

const requests = JSON.parse(readFileSync(0, 'utf8'));
const root = realpathSync(new URL('../../../web/', import.meta.url));
const { createServer } = createRequire(join(root, 'package.json'))('vite');
const server = await createServer({ root, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
try {
  const load = name => server.ssrLoadModule(`/src/lib/${name}.ts`);
  const { evaluateRewindEdit } = await load('rewind-edit');
  const { evaluateRewindPoint } = await load('rewind-points');
  const { projectBranchView } = await load('branch-view');
  const web = requests.map(({ operation, input }) => {
    switch (operation) {
      case 'eligibility': return evaluateRewindEdit(input);
      case 'rewind_points': return evaluateRewindPoint(input);
      case 'branch_view': {
        const { visible_items, visible_feed, active_payload, ...view } = projectBranchView(input);
        return view;
      }
      default: throw new Error('unexpected rewind operation');
    }
  });
  process.stdout.write(JSON.stringify({ web, harmony: requests.map(harmonyRewindEdit) }));
} finally {
  await server.close();
}
