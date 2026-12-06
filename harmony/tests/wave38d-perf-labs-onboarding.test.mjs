import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const testDir = new URL('.', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', testDir);

const stubs = new Map([
  ['w38d-stub:arkts', `
    class URLValue extends URL {
      static parseURL(raw, base) { return new URLValue(raw, base); }
      get params() { return this.searchParams; }
    }
    export const url = { URL: URLValue };
    export const util = {
      generateRandomUUID: () => 'uuid-w38d',
      TextEncoder: class { encodeInto(s) { return Buffer.from(s, 'utf8'); } },
      TextDecoder: { create: () => ({ decodeToString: (u8) => Buffer.from(u8).toString('utf8') }) }
    };
  `],
  ['w38d-stub:ability', 'export const bundleManager = { getBundleInfoForSelfSync: () => ({ versionName: "1.0.0", versionCode: 1 }), BundleFlag: { GET_BUNDLE_INFO_WITH_APPLICATION: 0 } };'],
  ['w38d-stub:basic', 'export const deviceInfo = { marketName: "HarmonyPhone", osFullName: "HarmonyOS", sdkApiVersion: 17 };'],
  ['w38d-stub:i18n', 'export const i18n = { getSystemLanguage: () => "en-US", System: { getSystemLanguage: () => "en-US" } };'],
  ['w38d-stub:hilog', 'export const hilog = { info: () => {}, warn: () => {}, error: () => {} };'],
  ['w38d-stub:crypto', 'export const cryptoFramework = {};'],
  ['w38d-stub:cert', 'export const cert = { EncodingFormat: { FORMAT_PEM: 0 } };'],
  ['w38d-stub:network', 'export const connection = {}; export const socket = {};'],
  ['w38d-stub:rcp', `
    export const rcp = new Proxy({}, {
      get(_t, prop) {
        const active = globalThis.__w38dRcp || {
          Request: class { constructor(target, method, headers, body) { Object.assign(this, { target, method, headers, body }); } },
          createSession: () => ({ close() {}, cancel() {}, async fetch() { return { statusCode: 200, headers: {} }; } })
        };
        return active[prop];
      }
    });
  `],
  ['w38d-stub:native-screen', 'export const NativeScreenVideo = {};'],
  ['w38d-stub:local-store', 'export class LocalStore {}'],
  ['w38d-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } }']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w38d-stub:arkts', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w38d-stub:ability', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w38d-stub:basic', shortCircuit: true };
    if (specifier === '@kit.LocalizationKit') return { url: 'w38d-stub:i18n', shortCircuit: true };
    if (specifier === '@kit.PerformanceAnalysisKit') return { url: 'w38d-stub:hilog', shortCircuit: true };
    if (specifier === '@kit.CryptoArchitectureKit') return { url: 'w38d-stub:crypto', shortCircuit: true };
    if (specifier === '@kit.DeviceCertificateKit') return { url: 'w38d-stub:cert', shortCircuit: true };
    if (specifier === '@kit.NetworkKit') return { url: 'w38d-stub:network', shortCircuit: true };
    if (specifier === '@kit.RemoteCommunicationKit') return { url: 'w38d-stub:rcp', shortCircuit: true };
    if (specifier === './NativeScreenVideo') return { url: 'w38d-stub:native-screen', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w38d-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w38d-stub:mutation-store', shortCircuit: true };
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      const targetUrl = existsSync(tsUrl) ? tsUrl : new URL(specifier + '.ets', context.parentURL);
      return { url: targetUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const feedTail = await import('../entry/src/main/ets/core/FeedTailProtocol.ts');
const assistantFeed = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const messageImage = await import('../entry/src/main/ets/models/MessageImage.ets');
const transportPolicy = await import('../entry/src/main/ets/core/TransportPolicy.ts');
const hubTransport = await import('../entry/src/main/ets/platform/HubTransport.ets');
const meshPairing = await import('../entry/src/main/ets/core/MeshPairing.ts');
const pairingMod = await import('../entry/src/main/ets/platform/Pairing.ets');
const onboarding = await import('../entry/src/main/ets/core/OnboardingReadiness.ts');
const labsSettings = await import('../entry/src/main/ets/core/LabsSettings.ts');
const settingsCopy = await import('../entry/src/main/ets/core/SettingsCopy.ts');

test('FeedTailProtocol & AssistantFeed build mutually-exclusive feed_tail + plans=ref paths and preserve legacy paginate=1', () => {
  assert.equal(
    assistantFeed.conversationFeedPath('main-chat', 'work'),
    '/api/v1/assistant/conversations/main-chat/feed?paginate=1&manager=work'
  );
  assert.equal(
    assistantFeed.conversationFeedPath('main-chat', 'work', '', '2026-12-06T01:00:00Z'),
    '/api/v1/assistant/conversations/main-chat/feed?paginate=1&manager=work&since=2026-12-06T01%3A00%3A00Z'
  );

  // Tail read omits paginate/cursor/since/before_clear and clamps tail to 1..500.
  assert.equal(
    assistantFeed.conversationFeedPath('main-chat', 'work', 'legacy-c', 'legacy-s', { tail: 40, plansRef: true, beforeClear: true }),
    '/api/v1/assistant/conversations/main-chat/feed?tail=40&manager=work&plans=ref'
  );
  assert.equal(
    feedTail.buildConversationFeedPath('main-chat', '', '', '', { tail: 9999 }),
    '/api/v1/assistant/conversations/main-chat/feed?tail=500'
  );
  assert.equal(
    feedTail.buildConversationFeedPath('main-chat', 'work', '', '', { olderCursor: 'older-1', plansRef: true }),
    '/api/v1/assistant/conversations/main-chat/feed?older_cursor=older-1&manager=work&plans=ref'
  );
  assert.equal(
    feedTail.buildConversationFeedPath('main-chat', 'work', '', '', { pendingCursor: 'pend-2', olderCursor: 'older-1', tail: 40, plansRef: true }),
    '/api/v1/assistant/conversations/main-chat/feed?pending_cursor=pend-2&manager=work&plans=ref'
  );
  assert.equal(feedTail.supportsFeedTail({ id: 'm1', feed_tail: true }), true);
  assert.equal(feedTail.supportsFeedTail({ id: 'm1', capabilities: ['feed_tail'] }), true);
  assert.equal(feedTail.supportsFeedTail({ id: 'm1' }), false);
});

test('plans=ref hydrates same-conversation plans, preserves embedded fallbacks, and guards tail watermark & pending pruning', () => {
  const payload = {
    items: [
      { id: 'i1', kind: 'plan', ref: 'local-p1', conversation: 'conv-1', body: { note: 'Keep this field' } },
      { id: 'i2', kind: 'plan', ref: 'gone-p2', conversation: 'conv-1', body: { plan: { id: 'gone-p2', conversation: 'conv-1', state: 'dismissed' } } },
      { id: 'i3', kind: 'plan', ref: 'other-p3', conversation: 'conv-1', body: { plan: { id: 'other-p3', conversation: 'conv-1', state: 'started' } } },
      { id: 'i4', kind: 'notice', ref: 'local-p1', body: { plan: 'Notice data' } }
    ],
    plans: {
      'local-p1': { id: 'local-p1', conversation: 'conv-1', state: 'open', updated_at: '2026-12-06T02:00:00Z' },
      'other-p3': { id: 'other-p3', conversation: 'conv-other', state: 'dismissed', updated_at: '2026-12-06T03:00:00Z' }
    },
    older_cursor: 'older-tok-1',
    pending_cursor: 'pend-tok-1',
    watermark: 'wm-100',
    pending_plan_ids: ['local-p1', 'pending-2']
  };

  const snap1 = assistantFeed.parsePagedFeedResponse(payload, 'conv-1');
  assert.equal(snap1.hydratedItems[0].body.plan.id, 'local-p1');
  assert.equal(snap1.hydratedItems[0].body.note, 'Keep this field');
  assert.equal(snap1.hydratedItems[1].body.plan.id, 'gone-p2');
  // Cross-conversation entry keeps embedded fallback rather than clobbering with another conversation.
  assert.equal(snap1.hydratedItems[2].body.plan.conversation, 'conv-1');
  assert.equal(snap1.hydratedItems[3].body.plan, 'Notice data');

  let state = feedTail.createInitialTailReadState(true);
  state = feedTail.advanceTailReadState(state, snap1, 'initial');
  assert.equal(state.olderCursor, 'older-tok-1');
  assert.equal(state.pendingCursor, 'pend-tok-1');
  assert.equal(state.watermark, 'wm-100');
  assert.equal(feedTail.shouldPrunePendingPlans(state, snap1), false, 'must not prune pending plans before pending_cursor drains');
  assert.equal(
    feedTail.buildNextFeedSyncPath(state, 'conv-1', 'work', 'legacy-s', true),
    '/api/v1/assistant/conversations/conv-1/feed?pending_cursor=pend-tok-1&manager=work&plans=ref'
  );

  // Draining pending_cursor must not overwrite olderCursor.
  const snapPendingDone = assistantFeed.parsePagedFeedResponse({
    items: [],
    pending_cursor: '',
    pending_plan_ids: ['local-p1']
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, snapPendingDone, 'pending');
  assert.equal(state.olderCursor, 'older-tok-1');
  assert.equal(state.pendingCursor, '');
  assert.equal(feedTail.shouldPrunePendingPlans(state, snapPendingDone), true);
  assert.equal(
    feedTail.buildNextFeedSyncPath(state, 'conv-1', 'work', 'legacy-s', true),
    '/api/v1/assistant/conversations/conv-1/feed?paginate=1&manager=work&since=wm-100&plans=ref'
  );

  // Capped since read (next_cursor != '') keeps previous watermark until final page arrives.
  const snapSincePartial = assistantFeed.parsePagedFeedResponse({
    items: [],
    next_cursor: 'nc-1',
    watermark: 'wm-200'
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, snapSincePartial, 'since');
  assert.equal(state.watermark, 'wm-100');

  const snapSinceFinal = assistantFeed.parsePagedFeedResponse({
    items: [],
    next_cursor: '',
    watermark: 'wm-200'
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, snapSinceFinal, 'since');
  assert.equal(state.watermark, 'wm-200');
});

test('MessageImage ?preview=N bounds widths, gates on session_image_preview capability, and falls back to original cleanly', async () => {
  assert.equal(messageImage.clampSessionImagePreviewWidth(10), 32);
  assert.equal(messageImage.clampSessionImagePreviewWidth(2400), 1024);
  assert.equal(messageImage.clampSessionImagePreviewWidth(512), 512);
  assert.equal(messageImage.clampSessionImagePreviewWidth(0), 384);
  assert.equal(
    messageImage.sessionItemImageRoute('m1', 's1', 'item-1', 640, 'v9'),
    '/api/v1/sessions/m1/s1/items/item-1/image?preview=640&v=v9'
  );

  const requestedRoutes = [];
  const pngHeader = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 13, 10, 26, 10, 0, 0, 0, 0]);
  const makeModel = (machineData) => {
    const repoObj = {
      transport: {
        async requestBytes(route) {
          requestedRoutes.push(route);
          if (route.includes('preview=9999')) throw new Error('preview_rejected');
          if (machineData.failPreview && route.includes('preview=')) throw new Error('bad_gateway');
          return { data: pngHeader.buffer.slice(0), contentType: 'image/png' };
        }
      }
    };
    return {
      connected: true,
      profile: { id: 'hub-1' },
      directoryMachines: [
        { id: 'mac-1', group: 'hub-1', state: machineData.online === false ? 'offline' : 'online', data: () => machineData }
      ],
      machines: [],
      selected: { id: 'row-1', machine: 'mac-1', session: 'sess-1', path: '~' },
      owns: () => true,
      connectionGeneration: () => 1,
      scope: () => 'hub-1',
      target: () => 'https://hub.example.test',
      repo: () => repoObj
    };
  };

  // Preview enabled + bounded width > ThumbMax -> ?preview=1024
  requestedRoutes.length = 0;
  const previewImg = await messageImage.loadMessageImage(makeModel({ online: true, session_image_preview: true }), 'img-1', '', true, 2000);
  assert.equal(previewImg.original, false);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-1/image?preview=1024']);

  // Original full-res view (thumbnail=false) -> no ?preview
  requestedRoutes.length = 0;
  const fullImg = await messageImage.loadMessageImage(makeModel({ online: true, session_image_preview: true }), 'img-1', '', false, 384);
  assert.equal(fullImg.original, true);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-1/image']);

  // Preview request fails -> clean fallback to original URL
  requestedRoutes.length = 0;
  const fallbackImg = await messageImage.loadMessageImage(makeModel({ online: true, session_image_preview: true, failPreview: true }), 'img-2', '', true, 384);
  assert.equal(fallbackImg.original, true);
  assert.deepEqual(requestedRoutes, [
    '/api/v1/sessions/mac-1/sess-1/items/img-2/image?preview=384',
    '/api/v1/sessions/mac-1/sess-1/items/img-2/image'
  ]);

  // Older node lacking session_image_preview -> original only
  requestedRoutes.length = 0;
  const legacyImg = await messageImage.loadMessageImage(makeModel({ online: true }), 'img-3', '', true, 384);
  assert.equal(legacyImg.original, true);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-3/image']);

  // Offline source machine -> original only (stored history route)
  requestedRoutes.length = 0;
  const offlineImg = await messageImage.loadMessageImage(makeModel({ online: false, session_image_preview: true }), 'img-4', '', true, 384);
  assert.equal(offlineImg.original, true);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-4/image']);
});

test('Weak ETag & If-None-Match 304 cache caches plain GET /api/v1/assistant, isolates managers, and invalidates on mutations', async () => {
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant'), true);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant?manager=work'), true);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant?archived=1'), false);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant?manager=work&space=s1'), false);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('PUT', '/api/v1/assistant'), false);

  const wireLog = [];
  let serverVersion = 'W/"a1-1111"';
  let serverPayload = { manager: 'work', settings_v2: true };
  globalThis.__w38dRcp = {
    Request: class {
      constructor(target, method, headers, body) {
        Object.assign(this, { target, method, headers, body, destination: null, configuration: null, cacheControl: null });
      }
    },
    createSession: () => ({
      close() {},
      cancel() {},
      async fetch(req) {
        const sentInm = req.headers['If-None-Match'] || '';
        wireLog.push({ target: req.target, method: req.method, ifNoneMatch: sentInm });
        if (req.method === 'GET' && req.target.endsWith('/api/v1/assistant?archived=1')) {
          const buf = Buffer.from(JSON.stringify({ archived: true }), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        if (req.method === 'PUT') {
          serverVersion = 'W/"a1-2222"';
          serverPayload = { manager: 'work', settings_v2: false };
          const buf = Buffer.from(JSON.stringify(serverPayload), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        if (req.method === 'GET' && sentInm && sentInm === serverVersion) {
          return { statusCode: 304, headers: { etag: serverVersion } };
        }
        const buf = Buffer.from(JSON.stringify(serverPayload), 'utf8');
        req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
        return { statusCode: 200, headers: { 'content-type': 'application/json', etag: serverVersion } };
      }
    })
  };

  try {
    const transport = new hubTransport.HubTransport(
      new hubTransport.EndpointConfig('https://hub.example.test', 'hub-1', 'dev-token', '', 'work')
    );

    // 1. Initial plain GET populates weak ETag cache
    const first = JSON.parse(await transport.request('/api/v1/assistant'));
    assert.deepEqual(first, { manager: 'work', settings_v2: true });
    assert.equal(wireLog[0].ifNoneMatch, '');

    // 2. Second plain GET sends If-None-Match and receives transparent cached body on HTTP 304
    const second = JSON.parse(await transport.request('/api/v1/assistant'));
    assert.deepEqual(second, { manager: 'work', settings_v2: true });
    assert.equal(wireLog[1].ifNoneMatch, 'W/"a1-1111"');

    // 3. Explicit allowNotModified=true returns raw 304 cleanly to explicit callers
    const raw304 = await transport.requestWithResponse('/api/v1/assistant', 'GET', '', '', true, 5000, { 'If-None-Match': 'W/"a1-1111"' });
    assert.equal(raw304.status, 304);
    assert.equal(raw304.body, '');

    // 4. Filtered view bypasses cache and never sends If-None-Match
    const filtered = JSON.parse(await transport.request('/api/v1/assistant?archived=1'));
    assert.deepEqual(filtered, { archived: true });
    assert.equal(wireLog[3].ifNoneMatch, '');

    // 5. Mutation clears cache so next plain GET fetches fresh profile without stale ETag
    await transport.request('/api/v1/assistant?manager=work', 'PUT', JSON.stringify({ settings_v2: false }));
    const afterPut = JSON.parse(await transport.request('/api/v1/assistant'));
    assert.deepEqual(afterPut, { manager: 'work', settings_v2: false });
    assert.equal(wireLog[5].ifNoneMatch, '');

    transport.close();
  } finally {
    delete globalThis.__w38dRcp;
  }
});

test('LAN pairing alt candidates support .local & private IPv4/ULA HTTP fallback, strip TLS pins on HTTP, and reject untrusted HTTP', async () => {
  const lanIp = [192, 168, 1, 44].join('.');
  const linkLocalIp = [169, 254, 1, 10].join('.');
  const lanIpUrl = `http://${lanIp}:8080/`;
  const parsed = meshPairing.parsePairingLink(
    `persona://pair?url=https%3A%2F%2Fpub.example.ts.net%2F&token=jp_abc123&hub=hub-lan-1&fp=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&alt=http%3A%2F%2Fstudio.local%3A8080%2F&alt=https%3A%2F%2Fbackup.example.com%2F&alt=${encodeURIComponent(lanIpUrl)}&alt=https%3A%2F%2Fpub.example.ts.net%2F`
  );
  // Ordered HTTPS alternates first, then LAN HTTP fallbacks; deduplicated against primary url.
  assert.deepEqual(parsed.alt, [
    'https://backup.example.com/',
    'http://studio.local:8080/',
    lanIpUrl
  ]);

  // JSON pair-codes payload helper supports LAN IPv4 + ULA IPv6 and rejects untrusted/loopback/link-local HTTP.
  assert.deepEqual(
    meshPairing.parsePairCodeAltPayload({
      alt: ['http://[fd12:3456:789a::1]:8080/', 'https://edge.example.com/']
    }, ['https://edge.example.com']),
    ['http://[fd12:3456:789a::1]:8080/']
  );

  for (const badAlt of [
    'http://untrusted.invalid/',
    'http://127.0.0.1:8080/',
    'http://localhost:8080/',
    `http://${linkLocalIp}:8080/`,
    'http://[fe80::1]:8080/'
  ]) {
    assert.throws(() => meshPairing.normalizeAltCandidateUrl(badAlt), /invalid_pairing/);
  }

  // Candidate builder preserves TLS pin on HTTPS candidates and strips it on LAN HTTP & via candidates.
  const candidates = meshPairing.buildMeshRouteCandidates(
    'https://pub.example.ts.net/',
    ['http://studio.local:8080/', 'https://backup.example.com/'],
    ['https://via1.example.com/'],
    'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'
  );
  assert.equal(candidates[0].url, 'https://pub.example.ts.net/');
  assert.equal(candidates[0].pin, 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA');
  assert.equal(candidates[1].url, 'https://backup.example.com/');
  assert.equal(candidates[1].pin, 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA');
  assert.equal(candidates[2].url, 'http://studio.local:8080/');
  assert.equal(candidates[2].pin, '');
  assert.equal(candidates[3].url, 'https://via1.example.com/');
  assert.equal(candidates[3].pin, '');

  // Public HTTP with credentials/alternates stays rejected.
  assert.throws(
    () => new hubTransport.HubTransport(new hubTransport.EndpointConfig('http://untrusted.invalid/', 'hub-1', 'tok', '')),
    /credentials_require_https/
  );
  assert.throws(
    () => new hubTransport.EndpointConfig('https://pub.example.ts.net/', 'hub-1', 'tok', '', '', ['http://untrusted.invalid/']),
    /invalid_endpoint/
  );

  // End-to-end Pairing fallback over LAN HTTP alt when primary HTTPS is unavailable.
  globalThis.__w38dRcp = {
    Request: class {
      constructor(target, method, headers, body) {
        Object.assign(this, { target, method, headers, body, destination: null, configuration: null, cacheControl: null });
      }
    },
    createSession: () => ({
      close() {},
      cancel() {},
      async fetch(req) {
        if (req.target.startsWith('https://pub.example.ts.net')) {
          const err = new Error('unreachable');
          err.code = 2300007;
          throw err;
        }
        if (req.target === 'http://studio.local:8080/api/v1/health') {
          const buf = Buffer.from(JSON.stringify({ ok: true, hub_id: 'hub-lan-1', hub_name: 'Studio Hub' }), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        if (req.target === 'http://studio.local:8080/api/v1/auth/tokens' && req.method === 'POST') {
          const buf = Buffer.from(JSON.stringify({ id: 'dev-1', token: 'device-tok-lan' }), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        return { statusCode: 404, headers: {} };
      }
    })
  };
  try {
    const p = pairingMod.Pairing.parse(
      'persona://pair?url=https%3A%2F%2Fpub.example.ts.net%2F&token=jp_lan123&hub=hub-lan-1&fp=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&alt=http%3A%2F%2Fstudio.local%3A8080%2F'
    );
    const target = await p.inspect();
    assert.equal(target.baseUrl, 'http://studio.local:8080/');
    assert.equal(target.pin, '');
    const cfg = await p.redeem(target, 'My Phone');
    assert.equal(cfg.baseUrl, 'http://studio.local:8080/');
    assert.equal(cfg.pin, '');
    assert.deepEqual(cfg.alternateUrls, ['https://pub.example.ts.net/']);
  } finally {
    delete globalThis.__w38dRcp;
  }
});

test('OnboardingReadiness skips configured hubs cleanly, settles closed against sleep dips, and resets on unpair', () => {
  const configuredSnapshot = {
    connected: true,
    demo: false,
    profileId: 'hub-configured',
    onlineMachineCount: 1,
    totalMachineCount: 1,
    firstMachineName: 'Studio-Mac',
    alertsEnabled: false,
    pushRegistered: false,
    conversationCount: 2,
    sessionCount: 3,
    hasSentMessage: true,
    hubSteps: [
      { id: 'computer', state: 'ok' },
      { id: 'first_message', state: 'ok' }
    ]
  };
  const initialReadiness = onboarding.computeOnboardingReadiness(configuredSnapshot, onboarding.defaultOnboardingPersistence());
  assert.equal(initialReadiness.steps[2].id, 'notifications');
  assert.equal(initialReadiness.steps[2].status, 'done');
  assert.equal(initialReadiness.allDone, true);
  assert.equal(initialReadiness.showHomeCard, false);

  const settled = onboarding.reconcileOnboardingChecklist(configuredSnapshot, onboarding.defaultOnboardingPersistence(), true, 123456);
  assert.equal(settled.phase, 'closed');
  assert.equal(settled.dismissed, true);

  // Later computer-sleep dip does not reopen settled checklist.
  const sleepingSnapshot = {
    ...configuredSnapshot,
    onlineMachineCount: 0,
    hubSteps: [{ id: 'computer', state: 'problem' }, { id: 'first_message', state: 'ok' }]
  };
  const stillClosed = onboarding.reconcileOnboardingChecklist(sleepingSnapshot, settled, true, 123999);
  assert.equal(stillClosed.phase, 'closed');
  const readAfterSleep = onboarding.computeOnboardingReadiness(sleepingSnapshot, stillClosed);
  assert.equal(readAfterSleep.showHomeCard, false);
  assert.equal(readAfterSleep.showSettingsRow, false);

  // Incomplete fresh hub enters engaged and keeps showing until done/dismissed.
  const freshSnapshot = {
    connected: true,
    demo: false,
    profileId: 'hub-new',
    onlineMachineCount: 0,
    totalMachineCount: 0,
    firstMachineName: '',
    alertsEnabled: false,
    pushRegistered: false,
    conversationCount: 1,
    sessionCount: 0,
    hasSentMessage: false,
    hubSteps: [{ id: 'computer', state: 'todo' }, { id: 'first_message', state: 'todo' }]
  };
  const engaged = onboarding.reconcileOnboardingChecklist(freshSnapshot, onboarding.defaultOnboardingPersistence(), true, 100);
  assert.equal(engaged.phase, 'engaged');
  assert.equal(onboarding.computeOnboardingReadiness(freshSnapshot, engaged).showHomeCard, true);

  // Unpair resets cleanly back to waiting.
  const reset = onboarding.resetOnboardingChecklistForUnpair();
  assert.equal(reset.phase, 'waiting');
  assert.equal(reset.dismissed, false);
  assert.equal(reset.completedAt, 0);
});

test('LabsSettings & SettingsCopy cover all 5 missing Labs controls, copy payloads/receipts, and 4-locale catalog parity', () => {
  // Intelligent UI v1 & Visual Answers Density optimistic payloads
  assert.deepEqual(labsSettings.buildIntelligentUIV1TogglePayload(true, false), {
    intelligent_ui_v1: true,
    expected_intelligent_ui_v1: false
  });
  assert.deepEqual(labsSettings.buildVisualAnswersDensityPayload('compact', 'auto'), {
    visual_answers_density: 'compact',
    expected_visual_answers_density: 'auto'
  });

  // settings_v2, owner_words_triage_enabled, verify_drawer
  assert.equal(labsSettings.isSettingsV2Supported({ settings_v2: false }), true);
  assert.equal(labsSettings.isSettingsV2Supported({}), false);
  assert.deepEqual(labsSettings.buildSettingsV2TogglePayload(true), { settings_v2: true });
  assert.equal(labsSettings.isOwnerWordsTriageSupported({ owner_words_triage_enabled: false }), true);
  assert.equal(labsSettings.isOwnerWordsTriageSupported({}), false);
  assert.deepEqual(labsSettings.buildOwnerWordsTriageTogglePayload(true), { owner_words_triage_enabled: true });
  assert.equal(labsSettings.parseVerifyDrawerEnabled(labsSettings.serializeVerifyDrawerEnabled(true)), true);
  assert.equal(labsSettings.parseVerifyDrawerEnabled(labsSettings.serializeVerifyDrawerEnabled(false)), false);
  assert.equal(labsSettings.assistantProfilePathForManager('m work'), '/api/v1/assistant?manager=m%20work');

  // SettingsCopy key portability & 16-target truncation
  assert.equal(settingsCopy.shouldShowSettingsCopyEntry(2, true), true);
  assert.equal(settingsCopy.shouldShowSettingsCopyEntry(1, true), false);
  assert.equal(settingsCopy.shouldShowSettingsCopyEntry(2, false), false);

  const manyManagers = Array.from({ length: 19 }, (_, idx) => ({
    id: idx === 0 ? 'm-src' : `m-${idx}`,
    name: `Assistant ${idx}`,
    online: idx !== 3
  }));
  const partitioned = settingsCopy.buildSettingsCopyTargets(manyManagers, 'm-src');
  assert.equal(partitioned.targets.length, 16);
  assert.equal(partitioned.truncatedCount, 2);
  assert.equal(partitioned.targets.some((m) => m.id === 'm-src'), false);

  const previewPayload = settingsCopy.buildSettingsCopyPreviewPayload(
    ['main_tasks_quiet', 'idle_auto_compact', 'not_portable'],
    ['m-1', 'm-1', 'm-2']
  );
  assert.deepEqual(previewPayload, {
    keys: ['main_tasks_quiet', 'idle_auto_compact'],
    targets: [{ manager: 'm-1' }, { manager: 'm-2' }]
  });

  const parsedResult = settingsCopy.parseSettingsCopyResult({
    source: 'm-src',
    source_revision: 'rev-src-1',
    source_values: [
      { key: 'main_tasks_quiet', value: true },
      { key: 'unknown_key', value: true }
    ],
    targets: [
      { manager: 'm-1', status: 'ok', revision: 'rev-t1', changed_keys: ['main_tasks_quiet'] },
      { manager: 'm-2', status: 'offline' },
      { manager: 'm-3', status: 'weird_status' }
    ]
  });
  assert.equal(parsedResult.source_values.length, 1);
  assert.deepEqual(settingsCopy.selectDefaultCopyTargets(parsedResult), ['m-1']);
  assert.equal(settingsCopy.countCopyDiffsByKey(parsedResult).main_tasks_quiet, 1);
  assert.equal(parsedResult.targets[2].status, 'unknown');

  const applyPayload = settingsCopy.buildSettingsCopyApplyPayload(
    ['main_tasks_quiet'],
    parsedResult.source_revision,
    [{ manager: 'm-1', revision: 'rev-t1' }]
  );
  assert.deepEqual(applyPayload, {
    keys: ['main_tasks_quiet'],
    source_revision: 'rev-src-1',
    targets: [{ manager: 'm-1', revision: 'rev-t1' }]
  });
  assert.equal(settingsCopy.settingsCopyErrorKey(409, 'configuration_conflict'), 'settings_copy_source_conflict');
  assert.equal(settingsCopy.settingsCopyErrorKey(403, 'settings_v2_disabled'), 'settings_copy_unavailable');

  // Verify 4-locale JSON key parity & zero duplicate names in base/element/*.json
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = locales.map((loc) => {
    const fileUrl = new URL(`${loc}/element/wave38d_perf_labs_onboarding.json`, resRoot);
    const data = JSON.parse(readFileSync(fileUrl, 'utf8'));
    assert.ok(Array.isArray(data.string) && data.string.length >= 60);
    return data.string.map((entry) => {
      assert.equal(typeof entry.name, 'string');
      assert.ok(entry.value && entry.value.trim().length > 0, `empty value in ${loc}:${entry.name}`);
      return entry.name;
    }).sort();
  });
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual(keySets[i], keySets[0], `locale key mismatch for ${locales[i]}`);
  }

  const baseDir = new URL('base/element/', resRoot);
  const existingKeys = new Set();
  for (const name of readdirSync(baseDir)) {
    if (!name.endsWith('.json') || name === 'wave38d_perf_labs_onboarding.json') continue;
    const json = JSON.parse(readFileSync(new URL(name, baseDir), 'utf8'));
    for (const entry of json.string || []) {
      existingKeys.add(entry.name);
    }
  }
  for (const k of keySets[0]) {
    assert.equal(existingKeys.has(k), false, `duplicate resource key ${k}`);
  }
});
