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
    async call() { return {}; }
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

  const cfg = await pairing.redeem(target);
  assert.equal(cfg.pin, PIN_A);
  assert.equal(cfg.pinNext, PIN_B);
  assert.equal(cfg.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(cfg.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);

  const relayHealthCall = mockPairingNet.calls.find(c => c.config.baseUrl === 'https://relay-1.example.com:18662/');
  assert.equal(relayHealthCall.config.pin, VIA_PIN_1);
  assert.equal(relayHealthCall.config.pinNext, VIA_PIN_1_NEXT);
});

test('hello pin rotation stages, refuses MITM/malformed, promotes fp_next -> fp, and persists across reload', async t => {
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

  // 6. Verify reload via clone & initialize normalization logic retains rotated state and clears self-equal fp_next
  const reloaded = new ClientModel(model.local);
  t.after(() => stopClientTimers(reloaded));
  await reloaded.local.put('profiles', JSON.stringify({
    active: HUB_ID,
    profiles: [{
      ...stored.profiles[0],
      pinNext: PIN_B, // duplicate of pin -> must normalize to ''
      viaPinNexts: {
        'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT,
        'https://orphan.example.com/': PIN_C
      }
    }]
  }));
  const cloned = model.profile.clone('work');
  assert.equal(cloned.pin, PIN_B);
  assert.equal(cloned.pinNext, '');
  assert.deepEqual(cloned.viaPinNexts, { 'https://relay-1.example.com:18662/': VIA_PIN_1_NEXT });

  // 7. Via relay route: hello updates primary pin/pinNext without clobbering relay transport or viaPins/viaPinNexts
  const beforeViaUpdates = pinUpdates.length;
  model.activeRouteVia = true;
  model.event(JSON.stringify({ type: 'hello', hub_id: HUB_ID, fp: PIN_B, fp_next: PIN_C }));
  await new Promise(r => setImmediate(r));
  assert.equal(model.profile.pin, PIN_B);
  assert.equal(model.profile.pinNext, PIN_C);
  assert.equal(model.profile.viaPins['https://relay-1.example.com:18662/'], VIA_PIN_1);
  assert.equal(model.profile.viaPinNexts['https://relay-1.example.com:18662/'], VIA_PIN_1_NEXT);
  assert.equal(pinUpdates.length, beforeViaUpdates);
});

test('credentials_require_https pauses reconnect cleanly instead of swallowing into offline loop', t => {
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
});
