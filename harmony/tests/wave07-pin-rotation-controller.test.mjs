import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import test from 'node:test';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers } from './support/test-resources.mjs';

const mockPairingNet = { calls: [], responses: new Map() };

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/Pairing.ets')) {
      if (specifier.startsWith('../core/')) {
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      return { url: 'w07-pair:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w07-pair:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `class URLValue extends URL { static parseURL(v) { return new URLValue(v); } get params() { return this.searchParams; } } export const url = { URL: URLValue };`
      };
    }
    if (url === 'w07-pair:@kit.BasicServicesKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const systemDateTime = { TimeType: { STARTUP: 0 }, getUptime: () => Date.now() };`
      };
    }
    if (url === 'w07-pair:./HubTransport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export function hubCredentialOrigin(value) {
            const u = new URL(value);
            return u.protocol + '//' + u.hostname + ':' + (u.port || (u.protocol === 'https:' ? '443' : '80'));
          }
          export function normalizeBaseUrl(value) {
            const u = new URL(value);
            if (!['http:', 'https:'].includes(u.protocol) || u.username || u.password || u.hash || u.search) {
              throw new Error('invalid_endpoint');
            }
            return u.href.replace(/\\/+$/, '') + '/';
          }
          export class EndpointConfig {
            constructor(baseUrl, hubId, token, pin, managerId = '', alternateUrls = [], proxy, access,
              viaUrls = [], activeUrl = '', activeIsVia = false, hubName = '', tlsPort = 0, viaPins = {}, pinNext = '', viaPinNexts = {}) {
              Object.assign(this, {
                baseUrl: normalizeBaseUrl(baseUrl), hubId, token, pin, managerId, alternateUrls, proxy, access,
                viaUrls, activeUrl, activeIsVia, hubName, tlsPort, viaPins, pinNext, viaPinNexts
              });
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            async request(path, method = 'GET', body = '') {
              globalThis.w07PairNet.calls.push({ config: this.config, path, method, body });
              const res = globalThis.w07PairNet.responses.get(this.config.baseUrl);
              if (res instanceof Error) throw res;
              if (path === '/api/v1/auth/tokens') return JSON.stringify({ id: 'dev-1', token: 'tok-1' });
              return JSON.stringify(res || { ok: true, hub_id: this.config.hubId, hub_name: 'Hub' });
            }
            async connect(onMsg) {
              onMsg(JSON.stringify({ type: 'hello', hub_id: this.config.hubId, hub_name: 'Hub' }));
            }
            close() {}
          }
        `
      };
    }
    if (url.endsWith('.ets') && context.parentURL?.endsWith('/Pairing.ets')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' })
      };
    }
    return next(url, context);
  }
});

globalThis.w07PairNet = mockPairingNet;

const { Pairing } = await import('../entry/src/main/ets/platform/Pairing.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');

function makePin(label) {
  return createHash('sha256').update(label).digest('base64url');
}

const PIN_A = makePin('rot-A');
const PIN_B = makePin('rot-B');
const PIN_C = makePin('rot-C');
const VIA_PIN_1 = makePin('via-1');
const VIA_PIN_1_NEXT = makePin('via-1-next');
const HUB_ID = 'b1a33139-db23-4902-b637-76dca6abd714';

function createModel(t, local) {
  const model = new ClientModel(local);
  const profile = new HubProfile(HUB_ID, 'Workspace', 'https://192.0.2.10:18662/');
  profile.hubId = HUB_ID;
  profile.pin = PIN_A;
  profile.pinNext = '';
  profile.tlsPort = 18662;
  profile.viaAddresses = ['https://relay-1.example.com:18662/'];
  profile.viaPins = { 'https://relay-1.example.com:18662/': VIA_PIN_1 };
  profile.viaPinNexts = { 'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT };
  profile.manager = 'work';
  model.profile = profile;
  model.profiles = [profile];
  model.ready = true;
  const pinUpdates = [];
  model.repository = {
    transport: {
      hello() { return true; },
      updatePinSet(p, pn) { pinUpdates.push({ p, pn }); },
      close() {}
    },
    hasSessionRevision() { return true; },
    async decisions() { return []; },
    async call() { return {}; },
    close() {}
  };
  t.after(() => stopClientTimers(model));
  return { model, pinUpdates };
}

test('Pairing preserves fp_next and via_fp_next across inspect/redeem and blocks target pinNext tampering', async () => {
  mockPairingNet.calls = [];
  mockPairingNet.responses = new Map([
    ['https://192.0.2.10:18662/', new Error('offline')],
    ['https://relay-1.example.com:18662/', { ok: true, hub_id: 'member-1', center: { hub_id: HUB_ID, name: 'Primary' } }]
  ]);

  const link =
    `persona://pair?fp=${PIN_A}&fp_next=${PIN_B}&hub=${HUB_ID}&tls=18662&token=jp_pair` +
    `&url=${encodeURIComponent('https://192.0.2.10:18662')}` +
    `&via=${encodeURIComponent('https://relay-1.example.com:18662')}` +
    `&via_fp=${VIA_PIN_1}` +
    `&via_fp_next=${VIA_PIN_1_NEXT}`;

  const pairing = Pairing.parse(link);
  const target = await pairing.inspect();
  assert.equal(target.isVia, true);
  assert.equal(target.pin, VIA_PIN_1);
  assert.equal(target.pinNext, VIA_PIN_1_NEXT);

  // Tampering pinNext must fail target confirmation
  await assert.rejects(
    pairing.redeem({ ...target, pinNext: PIN_C }),
    /pairing_target_not_confirmed/
  );

  // P2 hardening: setSshRoute rejects non-canonical 43-char SPKI pins
  const manualSsh = Pairing.manual('https://192.0.2.10:18662/', 'jp_pair');
  assert.throws(() => manualSsh.setSshRoute({ close() {} }, 'B'.repeat(43)), /ssh_invalid_config/);

  const cfg = await pairing.redeem(target);
  assert.equal(cfg.pin, PIN_A);
  assert.equal(cfg.pinNext, PIN_B);
  assert.equal(cfg.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(cfg.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);

  const relayHealthCall = mockPairingNet.calls.find(c => c.config.baseUrl === 'https://relay-1.example.com:18662/');
  assert.equal(relayHealthCall.config.pin, VIA_PIN_1);
  assert.equal(relayHealthCall.config.pinNext, VIA_PIN_1_NEXT);
});

test('hello pin rotation stages, refuses MITM/malformed, promotes fp_next -> fp, and persists across real initialize() reload', async t => {
  const { model, pinUpdates } = createModel(t);
  await model.saveProfiles();

  // 1. Unknown third pin refused
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_C, fp_next: '' }));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);

  // 2. Soak: stage PIN_B
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: PIN_B }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, PIN_B);
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_A, pn: PIN_B });

  // 3. Malformed non-empty fp_next (string and non-string) leaves staged PIN_B untouched
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: 'not-valid' }));
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: 42 }));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, PIN_B);

  // 4. Cutover: promote PIN_B -> pin and clear pinNext
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, '');
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_B, pn: '' });

  // 5. Verify persisted JSON carries rotated primary pin, cleared pinNext, and retained viaPinNexts
  const stored = JSON.parse(await model.local.get('profiles'));
  assert.equal(stored.profiles[0].pin, PIN_B);
  assert.equal(stored.profiles[0].pinNext, '');
  assert.equal(stored.profiles[0].viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);

  // 6. Real reload via ClientModel.initialize() normalizes self-equal pinNext and drops orphan/malformed viaPinNexts
  const reloaded = new ClientModel(model.local);
  t.after(() => stopClientTimers(reloaded));
  reloaded.local.open = async () => {};
  reloaded.connection.foreground = false;
  await reloaded.local.put('profiles', JSON.stringify({
    active: HUB_ID,
    profiles: [{
      ...stored.profiles[0],
      pinNext: PIN_B, // duplicate of pin -> initialize() must clear to ''
      viaPinNexts: {
        'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT,
        'https://orphan.example.com/': PIN_C,
        'https://malformed.example.com/': 'B'.repeat(43)
      }
    }]
  }));
  await reloaded.initialize({});
  assert.equal(reloaded.profiles.length, 1);
  assert.equal(reloaded.profile.pin, PIN_B);
  assert.equal(reloaded.profile.pinNext, '');
  assert.deepEqual(reloaded.profile.viaPins, { 'https://relay-1.example.com:18662/': VIA_PIN_1 });
  assert.deepEqual(reloaded.profile.viaPinNexts, { 'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT });

  // 7. Via relay route: hello refuses primary pin mutation and never clobbers relay transport or viaPins/viaPinNexts
  const beforeViaUpdates = pinUpdates.length;
  model.activeRouteVia = true;
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: PIN_C }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, '');
  assert.equal(model.profile.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(model.profile.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);
  assert.equal(pinUpdates.length, beforeViaUpdates);
});

test('P1 #1: plaintext LAN http:// hello and stale scope/demo hellos never mutate or persist profile pins', async t => {
  const { model, pinUpdates } = createModel(t);
  model.activeUrl = 'http://192.168.1.10:18660/';
  await model.saveProfiles();

  // Plaintext LAN HTTP route MUST NOT accept fp_next staging or rotation.
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: PIN_B }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_A);
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);
  const storedAfterHttp = JSON.parse(await model.local.get('profiles'));
  assert.equal(storedAfterHttp.profiles[0].pin, PIN_A);
  assert.equal(storedAfterHttp.profiles[0].pinNext, '');

  // Demo mode MUST NOT accept pin rotation even on https://.
  model.activeUrl = 'https://192.0.2.10:18662/';
  model.demo = true;
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_A, fp_next: PIN_B }));
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);
  model.demo = false;

  // Stale helloScope guard: directly invoking applyHelloPinRotation with mismatched helloScope refuses mutation.
  model.connected = true;
  model.connection.helloHub = HUB_ID;
  model.connection.helloGeneration = model.connectionGeneration();
  model.connection.helloScope = 'stale-other-scope';
  model.connection.applyHelloPinRotation({ fp: PIN_A, fp_next: PIN_B });
  assert.equal(model.profile.pinNext, '');
  assert.equal(pinUpdates.length, 0);
});

test('P1 #2: SSH lease owner pin adopts hello pin promotion cleanly, and falls back to controlled reconnect if unadoptable', async t => {
  // Load real SshTunnel class (including SshOwner & adoptRotatedPin) without requiring native libpersona_ssh.so.
  const sshSrc = readFileSync(new URL('../entry/src/main/ets/models/SshTunnel.ets', import.meta.url), 'utf8')
    .replace(/^import [^;]+;\n/gm, '')
    .replace(/^export /gm, '')
    .replace(/@ObservedV2\s*|@Trace\s+/g, '');
  const { SshTunnel, SshProxyLease } = new Function(
    'nativeSsh', 'url', 'util', 'netConnection', 'SshCredentialVault', 'SshDeviceIdentity',
    stripTypeScriptTypes(sshSrc, { mode: 'transform' }) + '\nreturn { SshTunnel, SshProxyLease };'
  )(
    { isOpen: () => true, close: async () => {} },
    { URL: { parseURL: v => new URL(v) } },
    { generateRandomUUID: () => 'ssh-id-1' },
    {},
    class { allow() {} },
    {}
  );

  // Case A: Real SshTunnel + active SshProxyLease stays current across hello pin promotion and sends client hello.
  const { model, pinUpdates } = createModel(t);
  model.profile.pin = PIN_A;
  model.profile.pinNext = PIN_B;
  model.profile.baseUrl = 'https://hub.example.com/'; // reverse-proxy URL with SSH proxy -> activeRouteProxied=true
  model.activeUrl = 'https://hub.example.com/';
  model.connection.activeRouteProxied = true;

  const tunnel = new SshTunnel();
  tunnel.initialize({});
  model.loadView = async () => '';
  model.viewRevision = () => 1;
  model.pairingRevision = () => 1;
  await tunnel.bind(model, () => true);
  const lease = new SshProxyLease({ id: 'lease-1', host: '127.0.0.1', port: 4444, username: 'u', password: 'p' }, () => tunnel.owner.current());
  tunnel.lease = lease;
  model.ssh = tunnel;

  let clientHelloSent = 0;
  let leaseAliveAtHello = false;
  model.repository.transport.hello = () => {
    leaseAliveAtHello = lease.isCurrent();
    clientHelloSent++;
    return leaseAliveAtHello;
  };
  assert.equal(lease.isCurrent(), true);

  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: '' }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, '');
  assert.equal(lease.isCurrent(), true, 'SSH lease must stay current after authenticated pin promotion');
  assert.equal(leaseAliveAtHello, true, 'SSH lease must already be reconciled before transport.hello() sends');
  assert.equal(clientHelloSent, 1);
  assert.deepEqual(pinUpdates.at(-1), { p: PIN_B, pn: '' });

  // Negative checks on adoptRotatedPin: rejects bad pin, wrong previousPin, or mismatched client pin.
  assert.equal(tunnel.adoptRotatedPin(PIN_B, 'B'.repeat(43)), false);
  assert.equal(tunnel.adoptRotatedPin(PIN_A, PIN_C), false);
  assert.equal(tunnel.adoptRotatedPin(PIN_B, PIN_C), false);

  // Case B: If SSH owner cannot adopt the promoted pin on an SSH-proxied route, trigger controlled reconnect instead of broken hello.
  const { model: model2 } = createModel(t);
  model2.profile.pin = PIN_A;
  model2.profile.pinNext = PIN_B;
  model2.connection.activeRouteProxied = true;
  model2.ssh = { adoptRotatedPin: () => false, stop() {} };
  const reconnectReasons = [];
  model2.connection.reconnectNow = reason => reconnectReasons.push(reason);
  let brokenHelloSent = 0;
  model2.repository.transport.hello = () => { brokenHelloSent++; return true; };

  model2.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: '' }));
  await new Promise(r => setImmediate(r));
  assert.equal(model2.profile.pin, PIN_B);
  assert.deepEqual(reconnectReasons, ['route']);
  assert.equal(brokenHelloSent, 0);
});

test('P1 #3: credentials_require_https pauses reconnect cleanly including synchronous roster transport construction and failure()', async t => {
  const { model } = createModel(t);
  model.connected = false;
  model.reconnectPaused = false;
  model.connectionFailure(new Error('credentials_require_https'));
  assert.equal(model.error, 'credentials_require_https');
  assert.equal(model.reconnectPaused, true);
  assert.equal(model.reconnectTimer, -1);

  // Neither scheduleReconnect nor network handover event may restart reconnect loop
  model.scheduleReconnect();
  assert.equal(model.reconnectTimer, -1);
  model.handleNetworkResilienceEvent('available', true, true, false, 'wifi');
  assert.equal(model.reconnectTimer, -1);
  assert.equal(model.error, 'credentials_require_https');

  // Reconnect rejection path failure(credentials_require_https) must preserve pause instead of collapsing to 'failed'
  model.error = '';
  model.reconnectPaused = false;
  model.connection.failure(new Error('credentials_require_https'));
  assert.equal(model.error, 'credentials_require_https');
  assert.equal(model.reconnectPaused, true);
  assert.equal(model.reconnectTimer, -1);

  // Synchronous throw during roster HubTransport construction inside selectProfile/connectProfile must be caught & paused
  const { model: dialModel } = createModel(t);
  const httpProfile = new HubProfile(HUB_ID, 'PublicHTTP', 'http://hub.example.com/');
  httpProfile.hubId = HUB_ID;
  httpProfile.manager = 'work';
  dialModel.profile = httpProfile;
  dialModel.profiles = [httpProfile];
  dialModel.vault = { get: async () => 'tok-non-lan' };
  const prevTransports = globalThis.clientTestTransports;
  globalThis.clientTestTransports = {
    push(cfg) {
      if (cfg.baseUrl.startsWith('http://') && cfg.token) throw new Error('credentials_require_https');
    }
  };
  t.after(() => { globalThis.clientTestTransports = prevTransports; });
  await dialModel.selectProfile(httpProfile, true);
  assert.equal(dialModel.error, 'credentials_require_https');
  assert.equal(dialModel.reconnectPaused, true);
  assert.equal(dialModel.reconnectTimer, -1);
});

test('P1 #5 & #6: HeadlessHubService normalizes reloaded pins, propagates relay pin/pinNext, and aborts roster probe on lost ownership', async () => {
  const { fixture, HeadlessHubService, HubTransport, Pairing } = await import('./xiaoyi-runtime-fixture.mjs');
  const { hub, store } = fixture();
  const relayUrl = 'https://relay-1.example.com:18662/';

  store.set('profiles', JSON.stringify({
    active: HUB_ID,
    profiles: [{
      id: HUB_ID,
      hubId: HUB_ID,
      name: 'Primary',
      baseUrl: 'https://192.0.2.10:18662/',
      manager: '',
      pin: PIN_A,
      pinNext: PIN_A, // duplicate -> parseProfiles must normalize to ''
      tlsPort: 18662,
      viaAddresses: [relayUrl],
      viaPins: { [relayUrl]: VIA_PIN_1 },
      viaPinNexts: {
        [relayUrl]: VIA_PIN_1_NEXT,
        'https://orphan.example.com/': PIN_C,
        'https://bad.example.com/': 'B'.repeat(43)
      }
    }]
  }));
  Object.assign(hub.vault, { async get() { return 'headless-tok'; } });

  // 1. Reload normalization & relay pin/pinNext propagation through Pairing.reachableRoute into roster probe and active transport.
  const routeCalls = [];
  HubTransport.created = [];
  HubTransport.requests = [];
  HubTransport.roster = { default: 'work', managers: [{ id: 'work' }] };
  Pairing.onReachableRoute = async (baseUrl, alts, via, hubId, pin, admit, _access, _reqCheck, _manual, tlsPort, viaPins, pinNext, viaPinNexts) => {
    routeCalls.push({ baseUrl, via, hubId, pin, tlsPort, viaPins, pinNext, viaPinNexts, admitted: admit() });
    return { url: relayUrl, isVia: true, pin: VIA_PIN_1, pinNext: VIA_PIN_1_NEXT };
  };

  try {
    const conn = await HeadlessHubService.prototype.openConnection.call(hub, HUB_ID);
    assert.equal(conn.profile.pin, PIN_A);
    assert.equal(conn.profile.pinNext, '');
    assert.deepEqual(conn.profile.viaPinNexts, { [relayUrl]: VIA_PIN_1_NEXT });
    assert.equal(routeCalls.length, 1);
    assert.equal(routeCalls[0].admitted, true);
    assert.equal(routeCalls[0].pin, PIN_A);
    assert.equal(routeCalls[0].pinNext, '');
    assert.deepEqual(routeCalls[0].viaPinNexts, { [relayUrl]: VIA_PIN_1_NEXT });
    // Both roster probe and final HubTransport received the winning relay's pin & pinNext.
    assert.equal(HubTransport.created.length, 2);
    for (const cfg of HubTransport.created) {
      assert.equal(cfg.baseUrl, relayUrl);
      assert.equal(cfg.activeIsVia, true);
      assert.equal(cfg.pin, VIA_PIN_1);
      assert.equal(cfg.pinNext, VIA_PIN_1_NEXT);
    }

    // 2. P1 #5: Lost ownership during Pairing.reachableRoute (`request_updated`) MUST abort and NEVER probe /api/v1/managers on old primary.
    HubTransport.created = [];
    HubTransport.requests = [];
    Pairing.onReachableRoute = async (_baseUrl, _alts, _via, _hubId, _pin, admit) => {
      store.set('selection_epoch', '99');
      assert.equal(admit(), false);
      throw new Error('request_updated');
    };
    await assert.rejects(
      HeadlessHubService.prototype.openConnection.call(hub, HUB_ID),
      err => err.code === 'xiaoyi_auth_expired'
    );
    assert.equal(HubTransport.requests.length, 0, 'lost ownership must not issue authenticated /api/v1/managers roster probe');

    // 3. P1 #5: Even when route selection throws a generic offline error after ownership switched, checkSnapshotOwner blocks fallback probe.
    store.set('selection_epoch', '100');
    Pairing.onReachableRoute = async () => {
      store.set('selection_epoch', '101');
      throw new Error('offline');
    };
    await assert.rejects(
      HeadlessHubService.prototype.openConnection.call(hub, HUB_ID),
      err => err.code === 'xiaoyi_auth_expired'
    );
    assert.equal(HubTransport.requests.length, 0, 'generic route error after lost ownership must not fall through to old primary roster probe');
  } finally {
    Pairing.onReachableRoute = undefined;
    HubTransport.created = undefined;
    HubTransport.requests = undefined;
  }
});
