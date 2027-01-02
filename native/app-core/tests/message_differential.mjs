// Local differential: run the real readers in their own environment. Only requests come from Rust.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { clipInput } from '../../../integrations/runtime-sdk/lib/items.js';

const root = realpathSync(new URL('../../../', import.meta.url));
const batch = JSON.parse(readFileSync(0, 'utf8'));
const result = { sdk: batch.sdk.map(input => JSON.stringify(clipInput(JSON.parse(input.json)))) };
const dir = mkdtempSync(join(realpathSync(tmpdir()), 'message-clip-'));
try {
  const overlay = join(dir, 'overlay.json');
  writeFileSync(join(dir, 'inputs.json'), JSON.stringify(batch.go.map(input => input.json)));
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/transcript/native_message_clip_test.go')]:
      realpathSync(new URL('message_clip_go_test.go', import.meta.url)),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^(TestNativeMessageClipping|TestClipInputSharedCases)$', './internal/transcript'], {
    cwd: root, env: { ...process.env, PERSONA_CLIP_TEST_DIR: dir }, stdio: ['ignore', 2, 2], timeout: 600000,
  });
  result.go = JSON.parse(readFileSync(join(dir, 'results.json'), 'utf8'));
} finally {
  rmSync(dir, { recursive: true, force: true });
}
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');
const server = await createServer({ root: web, configFile: false, logLevel: 'error', optimizeDeps: { noDiscovery: true },
  server: { middlewareMode: true, hmr: false, ws: false, watch: null } });
try {
  const load = name => server.ssrLoadModule(`/src/lib/${name}.ts`);
  const { whenForm } = await load('format');
  const { contextXML, withContexts } = await load('context-xml');
  const { forwardURL, forwardLimit } = await load('forward-block');
  const { forwardOrigin } = await load('forward');
  const { forwardRuns } = await load('forward-group');
  const { parseUserText } = await load('turns');
  const { inChatOrder } = await load('pick-export');
  result.forward = batch.forward.map(request => {
    switch (request.operation) {
      case 'url': return forwardURL(request.machine, request.session, request.item);
      case 'budget': return forwardLimit(request.count);
      case 'write': {
        const picks = request.blocks.map(({ title, url, msg, attributes, text }) =>
          ({ itemId: msg, kind: 'forward', title, url, text, attrs: { msg, ...attributes } }));
        const refs = inChatOrder(picks, (request.chat_order ?? []).map(id => ({ id })));
        return request.note ? withContexts(refs, request.note) : contextXML(refs[0]);
      }
      case 'read': {
        const { contexts, text: rest } = parseUserText(request.message);
        const blocks = contexts.map(({ kind, title, url, text, attrs: { msg, ...attributes } }) => {
          const origin = kind === 'forward' && forwardOrigin(url, msg);
          return { kind, title, url: url ?? '', text, msg, attributes, ...(origin ? { origin } : {}) };
        });
        return { blocks, groups: forwardRuns(contexts), rest };
      }
      default: throw new Error('unknown forward operation');
    }
  });
  const source = JSON.parse(readFileSync(join(root, 'spec/fixtures/time-rule/cases.json'), 'utf8'));
  result.time_rule = batch.time_rule.map(({ at, now }, i) => {
    process.env.TZ = source.cases[i].input.time_zone;
    const form = whenForm(Date.parse(at), Date.parse(now));
    if (form.form !== 'date') return form;
    const d = new Date(at);
    const pad = n => String(n).padStart(2, '0');
    return { form: 'date', date: `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`, shows_year: form.showsYear };
  });
  process.stdout.write(JSON.stringify(result));
} finally {
  await server.close();
}
