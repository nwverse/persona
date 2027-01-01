// Opt-in differential against the actual readers. The shared fixtures and a bounded
// synthetic matrix supply inputs only. No network, manager, Android device or HAP.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';
import { harmonyInboxSources } from '../../../harmony/tests/support/inbox-sources.mjs';
import { matrix } from './session_provider_inbox_matrix.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const tests = join(root, 'native/app-core/tests');
const web = join(root, 'web');
const { createServer } = createRequire(join(web, 'package.json'))('vite');

function readReferences(batch, dir) {
  writeFileSync(join(dir, 'requests.json'), JSON.stringify(batch), { mode: 0o600 });
  const overlay = join(dir, 'overlay.json');
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server/internal/hub/sessioncache/native_contract_reader_test.go')]: join(tests, 'session_info_go_test.go'),
    [join(root, 'server/internal/assistant/models/native_contract_reader_test.go')]: join(tests, 'provider_link_go_test.go'),
  } }));
  const run = (kind, ...args) => execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', kind, '--', ...args], {
    cwd: root, env: { ...process.env, PERSONA_CONTRACT_TRACE: dir }, stdio: 'inherit', timeout: 900000,
  });
  run('go', 'go', '-C', 'server', 'test', '-count=1', `-overlay=${overlay}`, '-run',
    '^(TestNativeProviderLinkReader|TestNativeSessionInfoReader)$', './internal/hub/sessioncache', './internal/assistant/models');
  run('gradle', 'android/gradlew', '-p', 'android', '--max-workers=4', '--console=plain', '--no-configuration-cache',
    '-I', join(tests, 'android-readers/readers.init.gradle'), `-PpersonaContractTrace=${dir}`,
    ':core:hub:test', '--tests', '*SessionReaderTest', ':feature:inbox:testDebugUnitTest', '--tests', '*SourceReaderTest');
  return Object.fromEntries(['detail', 'errors', 'presence', 'server', 'links'].map(op => {
    const results = JSON.parse(readFileSync(join(dir, `${op}.json`), 'utf8'));
    assert.equal(results.length, batch[op].length, op);
    return [op, results];
  }));
}

async function webReaders(t) {
  // Replace only the network function imported by the two readers. Keep ApiError,
  // prefix lookup, row normalization and SessionDetailLoader's deletion gate live.
  let api;
  globalThis.sessionTraceRequest = path => api(path);
  t.after(() => { delete globalThis.sessionTraceRequest; });
  // Load the app's Vite catalog plugin as well as its normal translated titles.
  const server = await createServer({ root: web, logLevel: 'error', optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null }, plugins: [{
      name: 'offline-info', enforce: 'pre', transform(code, id) {
        if (!/\/src\/lib\/(runtime-session|session-info-fallback)\.ts$/.test(id)) return;
        const imported = 'import { api, ApiError,';
        assert.ok(code.includes(imported), 'the network import changed');
        return code.replace(imported, 'const api = globalThis.sessionTraceRequest; import { ApiError,');
      },
    }],
  });
  t.after(() => server.close());
  const { initI18n } = await server.ssrLoadModule('/src/i18n/index.ts');
  await initI18n('en');
  const load = name => server.ssrLoadModule(`/src/lib/${name}.ts`);
  const { linkPayload, encodeImportData, linkKey } = await load('provider-link');
  const { inboxSourceVisibility } = await load('inbox-source-availability');
  const { resolveMissingSession } = await load('session-info-fallback');
  const { ApiError } = await load('api');
  const { getState } = await load('store');
  const { SESSIONS_LOOKUP_FEATURE } = await load('runtime-list');
  const { SessionDetailLoader } = await load('runtime-session');
  const { conversationDeleted, clearConversationDeletions } = await load('conversation-deleted');
  getState().features = [SESSIONS_LOOKUP_FEATURE, 'agent_session_archives'];
  return {
    inboxSourceVisibility,
    encode({ provider, key }) {
      const pasted = key?.trim() ? linkKey(key) : undefined;
      const result = pasted === null ? null : linkPayload(provider, pasted);
      return result ? { ...result, fragment: `import=${encodeImportData(result.payload)}` } : { payload: null };
    },
    async detail({ target, lookup, body }) {
      api = async () => structuredClone(body);
      return (await resolveMissingSession(target.machine_id, target.session_id, { archives: true, lookup })).row;
    },
    async errors({ target, status, body }) {
      const { machine_id: mid, session_id: sid } = target;
      let obj;
      try { obj = JSON.parse(body); } catch (_) { obj = undefined; }
      const readable = Boolean(obj && typeof obj === 'object' && !Array.isArray(obj));
      const error = new ApiError(status, `HTTP ${status}`, readable ? obj : {}, readable);
      clearConversationDeletions();
      const calls = [];
      api = async path => {
        calls.push(path);
        if (path.endsWith('/info')) throw error;
        return { sessions: [], remove: [], total: 0, revision: 'start', has_more: false };
      };
      let rejected = false;
      try { await resolveMissingSession(mid, sid, { archives: true, lookup: true }); }
      catch (e) { assert.equal(e, error); rejected = true; }
      assert.ok(calls[0].endsWith('/info'));
      const prefix = calls.some(path => path.startsWith('/sessions/archived?'));
      if (rejected) {
        const loader = new SessionDetailLoader(mid, sid, () => true, () => undefined, () => assert.fail('unexpected row'), () => {});
        try { await loader.load(); } finally { loader.stop(); }
        assert.ok(calls.at(-1).endsWith('/info') && calls.length === 3);
      }
      const outcome = conversationDeleted(mid, sid) ? 'deleted' : rejected ? 'error' : prefix ? 'not_found' : 'non_detail';
      return { outcome, allow_prefix: prefix, ...(error.code === undefined ? {} : { code: error.code }) };
    },
  };
}

function kotlinDetail({ outcome, row }) {
  if (!row) return { outcome };
  const { machine_id, session_id, archived, unlisted = false } = row;
  const info = { outcome, machine_id, session_id, archived, unlisted };
  if (unlisted) {
    info.can_fork = row.can_fork;
    info.has_pending_switch = row.pending_switch != null;
    info.capabilities = row.capabilities;
  }
  return info;
}

test('session, provider and source decisions match their original readers', async t => {
  const batch = matrix();
  const counts = { detail: 448, errors: 436, server: 1580, encode: 196, links: 1675, presence: 30, options: 9 };
  assert.deepEqual(Object.fromEntries(Object.entries(batch).map(([op, rows]) => [op, rows.length])), counts);
  const dir = mkdtempSync(join(tmpdir(), 'native-readers-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const refs = readReferences(batch, dir);
  const web = await webReaders(t);
  const host = startCore();
  t.after(() => host.kill());
  let otherPaste = 0;
  for (const [operation, rows] of Object.entries(batch)) {
    const kind = ['detail', 'server', 'errors'].includes(operation) ? 'session_info' :
      ['encode', 'links'].includes(operation) ? 'provider_import_link' : 'inbox_sources';
    for (const [i, input] of rows.entries()) {
      const label = `${operation}/${i}`;
      const request = { operation, input };
      const result = await host.projection(kind, request);
      switch (operation) {
        case 'detail': {
          assert.deepEqual(kotlinDetail(result), refs.detail[i], `Kotlin ${label}`);
          // Web adds an Agent presentation label and returns no row on a 200
          // tombstone (it only records permanent deletion on an HTTP error).
          const row = await web.detail(input);
          if (row?.archived && row.agent === 'Agent' && !input.body.agent) delete row.agent;
          // Web preserves a pending switch as inert metadata; the native reader
          // drops it from a read-only result. Check each behavior before comparing.
          if (input.body.pending_switch && row?.unlisted) {
            assert.deepEqual(row.pending_switch, input.body.pending_switch);
            assert.equal(result.row.pending_switch, undefined);
            delete row.pending_switch;
          }
          assert.deepEqual(result.row, row, `Web ${label}`);
          break;
        }
        case 'errors':
          assert.equal(result.outcome, refs.errors[i], `Kotlin ${label}`);
          assert.deepEqual(result, await web.errors(input), `Web ${label}`);
          break;
        case 'server': assert.deepEqual(result, refs.server[i], `Go ${label}`); break;
        case 'encode': {
          const expected = web.encode(input);
          assert.deepEqual(result, expected, `Web ${label}`);
          assert.equal(JSON.stringify(result.payload), JSON.stringify(expected.payload), `compact ${label}`);
          break;
        }
        case 'links': {
          const got = refs.links[i];
          if (got.format === 'shell') {
            // Only the general paste route also tries shell commands. The two
            // non-carriers with '&data=' reach that second reader, not parseLink.
            assert.ok(input.text.startsWith('other://') || input.text.startsWith('see persona://'), label);
            assert.deepEqual(got, { format: 'shell', drafts: [], notes: [{ code: 'not_claude', line: 1 }] });
            assert.deepEqual(result, { format: '', drafts: [], notes: [{ code: 'unrecognized' }] });
            ++otherPaste;
          } else assert.deepEqual(result, got, `Go ${label}`);
          break;
        }
        case 'presence':
          assert.deepEqual(result, refs.presence[i], `Kotlin ${label}`);
          assert.deepEqual(result, web.inboxSourceVisibility(input.offers, input.stored_sources), `Web ${label}`);
          assert.deepEqual(result, harmonyInboxSources(request), `HarmonyOS ${label}`);
          break;
        case 'options': assert.deepEqual(result, harmonyInboxSources(request), `HarmonyOS ${label}`); break;
        default: assert.fail(label);
      }
    }
    console.log(`${operation}: ${rows.length} checked`);
  }
  assert.equal(otherPaste, 2);
  console.log(`Non-carriers with separate shell notes on the general paste route: ${otherPaste}`);
  await host.end();
});
