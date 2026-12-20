import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';
import { helperPath as coreHelper } from './support/host-replay.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const harmonyRoot = path.resolve(__dirname, '..');
const etsRoot = path.join(harmonyRoot, 'entry', 'src', 'main', 'ets');
const ohosTestRoot = path.join(harmonyRoot, 'entry', 'src', 'ohosTest', 'ets');

function readText(absPath) {
  return fs.readFileSync(absPath, 'utf8');
}

globalThis.__w79CoreSort = (input) => {
  const payload = Buffer.from(input);
  const frame = Buffer.alloc(5);
  frame.writeUInt32LE(payload.length + 1, 0);
  frame[4] = 10;
  const result = spawnSync(coreHelper, [], {
    input: Buffer.concat([frame, payload]),
    encoding: 'buffer',
    timeout: 10000,
    maxBuffer: 32 * 1024 * 1024
  });
  if (result.error || result.status !== 0) throw new Error('core helper failed');
  const size = result.stdout.readUInt32LE(0);
  const body = result.stdout.subarray(5, 4 + size).toString('utf8');
  if (size < 1 || result.stdout[4] !== 1) throw new Error('core rejected input: ' + body);
  return body;
};

const stubs = new Map([
  ['w79-stub:core', 'export default { coreProjectSort(input) { return globalThis.__w79CoreSort(input); } };'],
  ['w79-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false) {
        super(code || 'request_failed'); this.status = status; this.code = code;
        this.resultUnknown = resultUnknown; this.resultPending = resultPending;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['w79-stub:local-store', 'export class LocalStore {}'],
  ['w79-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { throw new Error("demo_mutation_store_must_not_be_used"); } }'],
  ['w79-stub:arkts', 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_core_ohos.so') return { url: 'w79-stub:core', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w79-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w79-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w79-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w79-stub:arkts', shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (!/\.[a-z]+$/i.test(base.pathname)) {
        const etsUrl = new URL(base.href + '.ets');
        const tsUrl = new URL(base.href + '.ts');
        if (fs.existsSync(fileURLToPath(etsUrl))) return { url: etsUrl.href, shortCircuit: true };
        if (fs.existsSync(fileURLToPath(tsUrl))) return { url: tsUrl.href, shortCircuit: true };
      }
      return { url: base.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('/AgentListAdapter.ts') || url.endsWith('/AgentListProjection.ts')) {
      const source = fs.readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { AgentViewCore } = await import('../entry/src/main/ets/models/AgentViews.ets');
const { hostAgentViews } = await import('./agent-view-core.mjs');
AgentViewCore.fallback = hostAgentViews;
const { AgentWorkspace } = await import('../entry/src/main/ets/models/AgentWorkspace.ets');
const {
  isCallReturnPillVisible,
  computeCallReturnPillTopPadding,
  computeActiveRecordingBannerTopPadding
} = await import('../entry/src/main/ets/core/ShellBannerLayout.ts');

test('Wave 79: DemoRepository /api/v1/workspaces satisfies ProjectCatalog contract and notes work/repo_root', async () => {
  const repo = new DemoRepository();
  const res = await repo.call('/api/v1/workspaces', 'GET');
  assert.ok(Array.isArray(res.workspaces) && res.workspaces.length >= 2);
  assert.deepEqual(res.errors, []);
  assert.equal(res.stale, false);

  for (const row of res.workspaces) {
    assert.ok(typeof row.machine_id === 'string' && row.machine_id.length > 0, 'machine_id required');
    assert.ok(typeof row.source === 'string' && row.source.length > 0, 'source required');
    assert.ok(typeof row.source_id === 'string' && row.source_id.length > 0, 'source_id required');
    assert.ok(typeof row.project_path === 'string' && row.project_path.length > 0, 'project_path required');
    assert.ok(typeof row.project_name === 'string' && row.project_name.length > 0, 'project_name required');
    assert.equal(row.online, true);
    assert.equal(row.available, true);
  }

  const sessions = await repo.sessions();
  const notesAgent = sessions.find((s) => s.id === 'demo-agent-notes');
  assert.ok(notesAgent, 'demo-agent-notes must exist');
  assert.equal(notesAgent.data().repo_root, '/demo/Notes');
  assert.equal(notesAgent.data().space_name, 'Notes');
  assert.equal(notesAgent.data().work.phase, 'done');
  assert.deepEqual(notesAgent.data().work.artifacts[1], { kind: 'commit', ref: '9faede56d' });
  assert.deepEqual(notesAgent.data().work.artifacts[2], { kind: 'branch', ref: 'feat/harmony-wave27c-code-diagrams-closeout' });

  const releaseAgent = sessions.find((s) => s.id === 'demo-agent-review');
  assert.ok(releaseAgent, 'demo-agent-review must exist');
  assert.equal(releaseAgent.data().repo_root, '/demo/ReleaseDesk');
});

test('Wave 79: AgentWorkspace.open on DemoRepository decodes cleanly in Rust core', async () => {
  const repo = new DemoRepository();
  const sessions = await repo.sessions();
  const machines = await repo.machines();
  const client = {
    demo: true, connected: true, ready: true, sessionsReady: true, directoryReady: true, directoryLoading: false,
    profile: { id: 'demo', manager: 'demo', name: 'Local demo' },
    selected: { kind: '' },
    sessions, directorySessions: sessions, machines, directoryMachines: machines,
    features: [], showBotmux: false, showBotmuxSupported: false, hideAgentIntroducedUnread: false,
    hasAnyQuietUnreadActive: () => false, hasBroadQuietUnreadActive: () => false,
    scope: () => 'demo', connectionGeneration: () => 1, owns: () => true, repo: () => repo,
    directoryOwners: () => [client], directoryOwnerFor: () => client, refreshDirectory: async () => {},
    loadView: async () => '', saveView: async () => {}, observeEvents: () => () => {}
  };
  const ws = new AgentWorkspace(undefined, 'repo');
  try {
    await ws.open(client);
    assert.equal(ws.error, '');
    assert.ok(ws.sourceRows.length >= 3, `expected >= 3 sourceRows, got ${ws.sourceRows.length}`);
    assert.ok(ws.groups.length > 0, `expected > 0 groups, got ${ws.groups.length}`);
  } finally {
    ws.hide();
  }
});

test('Wave 79: ShellBannerLayout computes CallReturnPill visibility and banner offsets', () => {
  const base = {
    hasProfile: true,
    overlayVisible: false,
    voiceActive: false,
    viewingActiveVoiceChat: false,
    hasMinimizedCall: false,
    remoteLiveCallCount: 0,
    starterCallPhase: 'idle'
  };

  assert.equal(isCallReturnPillVisible(base), false);
  assert.equal(isCallReturnPillVisible({ ...base, hasProfile: false, remoteLiveCallCount: 1 }), false);
  assert.equal(isCallReturnPillVisible({ ...base, overlayVisible: true, remoteLiveCallCount: 1 }), false);
  assert.equal(isCallReturnPillVisible({ ...base, voiceActive: true, viewingActiveVoiceChat: true }), false);
  assert.equal(isCallReturnPillVisible({ ...base, voiceActive: true, viewingActiveVoiceChat: false }), true);
  assert.equal(isCallReturnPillVisible({ ...base, hasMinimizedCall: true }), true);
  assert.equal(isCallReturnPillVisible({ ...base, remoteLiveCallCount: 1 }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'opening' }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'still_opening' }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'binding' }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'opening', voiceActive: true, viewingActiveVoiceChat: true }), false);

  assert.equal(computeCallReturnPillTopPadding(true, true, 0), 54);
  assert.equal(computeCallReturnPillTopPadding(true, false, 0), 12);
  assert.equal(computeCallReturnPillTopPadding(false, true, 0), 58);
  assert.equal(computeCallReturnPillTopPadding(false, true, 10), 66);
  assert.equal(computeCallReturnPillTopPadding(false, false, 0), 52);
  assert.equal(computeCallReturnPillTopPadding(false, false, 10), 60);

  assert.equal(computeActiveRecordingBannerTopPadding(false, false, false), 4);
  assert.equal(computeActiveRecordingBannerTopPadding(false, true, true, 6), 6);
  assert.equal(computeActiveRecordingBannerTopPadding(true, true, true), 62);
  assert.equal(computeActiveRecordingBannerTopPadding(true, true, false), 60);
  assert.equal(computeActiveRecordingBannerTopPadding(true, false, true), 64);
  assert.equal(computeActiveRecordingBannerTopPadding(true, false, false), 56);
});

test('Wave 79: Static boundaries, concentric pill geometry, commit contrast, and Wave79 ohosTest wiring', () => {
  const indexSrc = readText(path.join(etsRoot, 'pages', 'Index.ets'));
  const convSrc = readText(path.join(etsRoot, 'components', 'Conversation.ets'));
  const overlaySrc = readText(path.join(etsRoot, 'components', 'ShellOverlayHost.ets'));
  const hostsSrc = readText(path.join(etsRoot, 'pages', 'IndexSheetHosts.ets'));
  const pillSrc = readText(path.join(etsRoot, 'components', 'CallReturnPill.ets'));
  const wfSrc = readText(path.join(etsRoot, 'components', 'RolePipelineWorkflowCard.ets'));
  const testAbilitySrc = readText(path.join(ohosTestRoot, 'testability', 'TestAbility.ets'));
  const listTestSrc = readText(path.join(ohosTestRoot, 'test', 'List.test.ets'));

  assert.ok(indexSrc.split('\n').length < 6800, `Index.ets too large: ${indexSrc.split('\n').length}`);
  assert.ok(convSrc.split('\n').length < 6500, `Conversation.ets too large: ${convSrc.split('\n').length}`);
  assert.match(overlaySrc, /isCallReturnPillVisible\(/);
  assert.match(overlaySrc, /computeCallReturnPillTopPadding\(/);
  assert.match(indexSrc, /isCallReturnPillVisible\(/);
  assert.match(hostsSrc, /computeActiveRecordingBannerTopPadding\(/);
  assert.match(pillSrc, /\.controlSize\(ControlSize\.SMALL\)/);
  assert.match(pillSrc, /\.constraintSize\(\{ minHeight: 32 \}\)/);
  assert.match(pillSrc, /\.borderRadius\(20\)/);
  assert.equal(wfSrc.includes('Colors.tertiary'), false);
  assert.match(testAbilitySrc, /Wave79CoreE2E/);
  assert.match(testAbilitySrc, /Wave79VisualAcceptance/);
  assert.match(listTestSrc, /wave79AcceptanceTests/);
});
