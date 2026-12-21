import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import * as share from '../entry/src/main/ets/core/AgentSharing.ts';
import * as review from '../entry/src/main/ets/core/ReviewShares.ts';
import { mainConversationData } from '../entry/src/main/ets/core/DefaultConversation.ts';
import { AssistantStartGate, StarterCallCoordinator, buildCallFirstStartBody, callFirstStartPath,
  evaluateStarterVoiceAvailability } from '../entry/src/main/ets/core/StarterCallCoordinator.ts';
import { voiceInfoPath, voiceWebSocketPath } from '../entry/src/main/ets/core/VoiceManagerRouting.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
const probe = '/mock/sharing';
const hubAddress = 'https://hub.example.test';

// Execute TestAbility, the runner, the harness and both selected UI suites. Only platform APIs and unrelated tests are inert.
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@') || specifier.endsWith('/NativeContext') ||
      (specifier.endsWith('.test') && !/\/(PlanOwnerConfirm|ShareHubAddressStarterCall)E2E\.test$/.test(specifier))) {
      return { url: 'wave88:platform', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const ext = specifier.includes('/core/') ? '.ts' : '.ets';
      return { url: new URL(specifier + ext, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave88:platform') return { format: 'module', shortCircuit: true, source: `
      export const args = {}, suites = [], TEST_MODULE = 'entry_test', bindNativeTestContext = () => {};
      export const abilityDelegatorRegistry = { getArguments: () => ({ parameters: args }), getAbilityDelegator: () => ({}) };
      export const fixtureArgument = key => args[key] || args['-s ' + key] || '';
      export class UIAbility {}
      export const Hypium = { hypiumTest: (delegator, options, register) => register() };
      export const describe = name => suites.push(name), it = {}, expect = {}, http = {}, ConfigurationConstant = {};
      export const TestRunner = {}, Driver = {}, ON = {}, On = {}, Component = {}, MatchPattern = {};
      export const nativeIPv6TransportTests = {}, nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {};
      export const wave79CoreTests = {}, wave79VisualTests = {};
      export default function unrelatedSuite() {}
    ` };
    if (url.endsWith('.ets')) {
      let source = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('/models/Wire.ets')) source = source.slice(0, source.indexOf('export class ImageLimits'));
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source) };
    }
    return next(url, context);
  }
});
const { args, suites } = await import('wave88:platform');
const { default: TestAbility } = await import('../entry/src/ohosTest/ets/testability/TestAbility.ets');
hooks.deregister();

test('-s mockHubSuite shareHubAddressStarterCall registers only Wave 88, never the default list', () => {
  for (const [name, expected] of [['shareHubAddressStarterCall', 'ShareHubAddressStarterCallE2E'],
    ['planOwnerConfirm', 'PlanOwnerConfirmE2E'], ['smoke', 'MockHubHarnessSmoke']]) {
    args['-s mockHubSuite'] = name;
    new TestAbility().onCreate();
    assert.deepEqual(suites.splice(0), [expected]);
  }
  args['-s mockHubSuite'] = 'typo';
  assert.throws(() => new TestAbility().onCreate(), /Unsupported mockHubSuite/);
  delete args['-s mockHubSuite'];
  for (const classArg of ['', 'ShareHubAddressStarterCallE2E', 'ShareHubAddressStarterCallE2E#case']) {
    args['-s class'] = classArg;
    new TestAbility().onCreate();
    assert.deepEqual(suites, []);
  }
  delete args['-s class'];
  assert.doesNotMatch(read('../entry/src/ohosTest/ets/test/List.test.ets'), /ShareHubAddressStarterCall|mockHubSuite/i);
  for (const [path, limit] of [['pages/Index', 6800], ['components/Conversation', 6500]]) {
    assert.ok(read('../entry/src/main/ets/' + path + '.ets').trimEnd().split('\n').length < limit, path);
  }
});

async function startHub(t, flags) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const child = spawn('python3', ['-IB', script], {
    env: { PATH: process.env.PATH, PORT: '0', MOCK_DEVICE_TOKEN: 'mock', ...flags },
    stdio: ['ignore', 'pipe', 'inherit']
  });
  const lines = createInterface({ input: child.stdout });
  const ready = Promise.withResolvers();
  child.once('error', ready.reject);
  const closed = new Promise(resolve => child.once('close', (code, signal) => {
    ready.reject(new Error(`Mock Hub closed before startup: ${signal || code}`));
    resolve();
  }));
  t.after(async () => {
    lines.close();
    if (child.exitCode === null && child.signalCode === null) child.kill();
    await closed;
  });
  lines.on('line', line => {
    const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
    if (match) ready.resolve('http://' + match[1]);
  });
  const timeout = setTimeout(() => ready.reject(new Error('Mock Hub startup timed out')), 20000);
  const url = await ready.promise.finally(() => clearTimeout(timeout));
  async function call(path, method = 'GET', body, status = 200) {
    const response = await fetch(url + path, { method, body: JSON.stringify(body), signal: AbortSignal.timeout(35000),
      headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json' } });
    assert.equal(response.status, status, method + ' ' + path);
    return response.json();
  }
  return { url, call };
}

test('without the opt-in fixture there is no probe or sharing site', async t => {
  const { call } = await startHub(t, {});
  await call(probe, 'GET', undefined, 404);
  await call(share.SHARING_SITE_PATH, 'GET', undefined, 404);
});

test('live first-use opening checks three resources, classifies the Hub address and manages one link', async t => {
  const { call } = await startHub(t, { MOCK_SHARING: '1' });
  const { machine_id: machine, session_id: session } = mainConversationData(await call('/api/v1/assistant'));
  const links = '/api/v1/assistant-shares';
  const paths = [`${links}?machine=${machine}&session_id=${session}`,
    `${links}/conversations/${machine}/${session}/share-catalog?limit=100`, '/api/v1/sharing/site'];
  async function open(mode) {
    const { reads } = await call(probe, 'POST', { site: mode });
    const result = await share.readShareOpening('assistant', machine, session, path => call(path));
    assert.deepEqual((await call(probe)).reads.slice(reads.length).sort(), paths.slice().sort());
    return result;
  }
  const blocked = await open('private');
  assert.deepEqual(blocked.missing, [{ code: 'site' }]);
  assert.equal(blocked.site.privateNetwork, true);
  assert.equal(blocked.site.canEdit, false);
  assert.equal(blocked.site.origin, '');
  // A valid connection origin is not necessarily a public address the client can suggest.
  assert.equal(share.isPublicSharingHost('127.0.0.1'), false);
  assert.equal(share.isPublicSharingHost('hub.local'), false);
  assert.equal(share.isPublicSharingHost(new URL(hubAddress).hostname), true);
  for (const [mode, label, origin] of [['same', 'hub', hubAddress], ['public', 'custom', 'https://share.example.test'],
    ['default', 'default', hubAddress]]) {
    const { site, missing, shares } = await open(mode);
    assert.deepEqual(missing, []);
    assert.deepEqual(shares, []);
    assert.equal(share.sharingAddressLabel(site), 'sharing_address_' + label);
    assert.equal(site.defaultOrigin, hubAddress);
    assert.equal(site.origin, origin);
  }
  const { catalog, site } = await open('default');
  assert.equal(catalog.can_share, true);
  assert.equal(share.shareSnapshotProblem(catalog), '');
  assert.deepEqual((await call(probe)).writes, []);
  const body = share.buildShareCreatePayload({ targetKind: 'assistant', clientRequestId: 'request-1',
    machineId: machine, sessionId: session, snapshotId: catalog.snapshot_id, snapshotVersion: catalog.snapshot_version,
    selection: { mode: 'all' }, includeFuture: false, showTools: false, expiresInDays: 3, insecureTransportAck: site.http });
  const result = await call(share.shareBasePath('assistant'), 'POST', body);
  const link = share.parseShareMetadata(result.share);
  assert.equal(share.copyableShareUrl(result.public_url, link.status), hubAddress + '/share/' + 's'.repeat(64));
  assert.deepEqual((await open('default')).shares, [link]);
  await call(share.shareBasePath('assistant', link.share_id), 'DELETE', { expected_revision: link.revision });
  const [stopped] = (await open('default')).shares;
  assert.equal(stopped.status, 'revoked');
  assert.equal(share.copyableShareUrl(result.public_url, stopped.status), '');
  assert.deepEqual((await call(probe)).writes, [
    { method: 'POST', path: links, body: { client_request_id: 'request-1', machine, session_id: session,
      snapshot_id: 'snapshot-1', snapshot_version: 'v1', selection: { mode: 'all' }, include_future: false,
      show_tools: false, open_at: 'start', expires_in_days: 3 } },
    { method: 'DELETE', path: links + '/link-1', body: { expected_revision: 3 } }
  ]);
});

test('ReviewShares uses the default Hub for relative document links and reads back revocation', async t => {
  const { call } = await startHub(t, { MOCK_SHARING: '1' });
  const site = share.parseSharingSite(await call(share.SHARING_SITE_PATH));
  const { machine_id, session_id } = mainConversationData(await call('/api/v1/assistant'));
  const list = async () => review.parseReviewListResponse(await call(review.reviewSharesListPath(machine_id, session_id)));
  assert.deepEqual(await list(), []);
  const draft = { title: 'Trip', markdown: '# Trip', confirmed: true, source_machine: machine_id, source_session: session_id };
  const created = review.parseReviewCreateResponse(await call(review.reviewSharesListPath(), 'POST',
    review.buildReviewCreatePayload(draft)));
  assert.equal(review.resolveReviewPublicUrl(site.origin, created.public_url), hubAddress + '/r/mock-review');
  assert.equal(created.review.status, 'active');
  assert.equal((await list())[0].id, created.review.id);
  await call(review.reviewSharePath(created.review.id), 'DELETE', {});
  const [stopped] = await list();
  assert.equal(stopped.status, 'revoked');
  assert.ok(review.isReviewReceiptTime(stopped.revoked_at));
  assert.deepEqual((await call(probe)).writes, [
    { method: 'POST', path: '/api/v1/review-shares', body: { ...draft, assets: [] } },
    { method: 'DELETE', path: '/api/v1/review-shares/review-1', body: {} }
  ]);
});

async function voiceHandoff(url, extension, target) {
  const socket = new WebSocket(url.replace('http:', 'ws:') + voiceWebSocketPath(extension, '') + '?token=mock');
  const signal = AbortSignal.timeout(8000);
  try {
    await once(socket, 'open', { signal });
    socket.send(JSON.stringify({ type: 'start', protocol: 2, target, speech_gate: false }));
    const [event] = await once(socket, 'message', { signal });
    const ready = JSON.parse(event.data);
    assert.equal(ready.type, 'ready');
    assert.equal(ready.protocol, 2);
    assert.equal(ready.target.machine_id, target.machine_id);
    assert.equal(ready.target.session_id, target.session_id);
  } finally { socket.close(); }
}

test('new-conversation-call: a real slow open retains one bind; hanging up discards a late receipt', async t => {
  const { call, url } = await startHub(t, { MOCK_SHARING: '1', MOCK_VOICE: '1', MOCK_ASSISTANT_START_SECONDS: '21' });
  const extension = (await call('/api/v1/extensions')).extensions.find(row => row.kind === 'voice' && row.status === 'running');
  const { protocol } = await call(voiceInfoPath(extension.id));
  const availability = evaluateStarterVoiceAvailability({ hubConnected: true, demo: false, starting: false,
    hasSetupGate: false, activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: extension.id, protocol, voiceStatus: 'voice_ready', callsOfferPresent: false });
  assert.equal(availability.kind, 'available');
  assert.deepEqual((await call('/api/v1/assistant/live-calls')).calls, []);
  const gate = new AssistantStartGate();
  async function dial(scope, cancel) {
    const phases = [];
    const dialer = new StarterCallCoordinator(undefined, snapshot => phases.push(snapshot.phase));
    t.after(() => dialer.reset(gate));
    const id = dialer.startDial(scope, 'Persona', false, 'starter', '', false, gate);
    assert.ok(id > 0);
    const path = callFirstStartPath(cancel ? 'cancel' : '');
    const receipt = call(path, 'POST', buildCallFirstStartBody({ main: false }));
    const observed = async () => {
      const signal = AbortSignal.timeout(5000);
      while (!(await call(probe)).writes.some(row => row.path === path)) await delay(50, undefined, { signal });
      dialer.onStarterVisibilityChanged(false, 'starter');
      dialer.onStarterVisibilityChanged(true, 'starter');
      if (cancel) dialer.hangUp(gate);
      assert.equal(dialer.snapshot().phase, cancel ? 'hanging_up' : 'opening');
      assert.equal(dialer.isHoldingComposer(scope), true);
      assert.equal(gate.tryAcquire(scope, 'typed'), 0);
    };
    const [{ session }] = await Promise.all([receipt, observed()]);
    assert.equal(session.status, 'idle');
    assert.equal(session.main, false);
    assert.ok(session.machine_id && session.session_id);
    assert.equal(gate.activeKind(scope), 'call');
    assert.deepEqual(phases, ['opening', cancel ? 'hanging_up' : 'still_opening']);
    assert.equal(dialer.markConversationOpened(id, session.machine_id, session.session_id, gate), !cancel);
    assert.equal(gate.isLocked(scope), false);
    assert.equal(dialer.takePendingBind(session.machine_id, 'wrong'), undefined);
    const bind = dialer.takePendingBind(session.machine_id, session.session_id);
    assert.equal(dialer.takePendingBind(session.machine_id, session.session_id), undefined);
    if (cancel) {
      assert.equal(bind, undefined);
      assert.equal(dialer.snapshot().phase, 'cancelled');
      return;
    }
    assert.ok(bind.openedAtMs - dialer.snapshot().startedAtMs > 20000);
    assert.equal(bind.expiresAtMs - bind.openedAtMs, 30000);
    const target = { machine_id: bind.machineId, session_id: bind.sessionId };
    await voiceHandoff(url, extension.id, target);
    dialer.markLiveEnded(id);
    assert.equal(dialer.snapshot().phase, 'idle');
    return target;
  }
  // Independent scopes let the two real 21-second requests overlap without sharing a gate lease.
  const [target] = await Promise.all([dial('keep', false), dial('cancel', true)]);
  const { starts } = await call('/mock/voice2');
  assert.deepEqual(starts.map(row => [row.protocol, row.target]), [[2, target]]);
  const { writes } = await call(probe);
  assert.deepEqual(writes.sort((a, b) => a.path.localeCompare(b.path)), ['', '?defer_start=cancel'].map(suffix => ({
    method: 'POST', path: '/api/v1/assistant/conversations' + suffix, body: { main: false, prompt: '' }
  })));
});
