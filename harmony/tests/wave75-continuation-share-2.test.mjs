import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const testDir = dirname(fileURLToPath(import.meta.url));
const mainRoot = resolve(testDir, '../entry/src/main');
const etsRoot = resolve(mainRoot, 'ets');

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

const continuation = await import('../entry/src/main/ets/core/ContinuationState.ts');
const sharePayload = await import('../entry/src/main/ets/core/HarmonySharePayload.ts');
const shareFlow = await import('../entry/src/main/ets/core/ShareExtensionFlow.ts');

test('1. ContinuationState v2 supports sections 0..13, v1 backward compatibility, and pre-truncation credential redaction', () => {
  assert.equal(continuation.CONTINUATION_STATE_VERSION, 2);
  assert.equal(continuation.CONTINUATION_MAX_SECTION, 13);

  // Sections 12 (overview) & 13 (resources), new route kinds, managerId, inspectorOpen, focusId
  const encoded = continuation.encodeContinuationState({
    section: 13,
    routeKind: 'swarm',
    machineId: 'mac-studio',
    sessionId: 'sess-42',
    draftPreview: 'Check Swarm rollout status',
    workbenchTab: 0,
    inspectorOpen: true,
    focusId: 'swarm-alpha',
    demoMode: false,
    profileScope: 'hub-prod',
    managerId: 'mgr-work'
  });
  const decoded = continuation.decodeContinuationState(encoded);
  assert.ok(decoded);
  assert.equal(decoded.version, 2);
  assert.equal(decoded.section, 13);
  assert.equal(decoded.routeKind, 'swarm');
  assert.equal(decoded.workbenchTab, 0);
  assert.equal(decoded.inspectorOpen, true);
  assert.equal(decoded.focusId, 'swarm-alpha');
  assert.equal(decoded.profileScope, 'hub-prod');
  assert.equal(decoded.managerId, 'mgr-work');

  for (const kind of ['overview', 'resources', 'meetings', 'swarm']) {
    const k = continuation.decodeContinuationState(continuation.encodeContinuationState({ routeKind: kind }));
    assert.equal(k?.routeKind, kind);
  }
  assert.equal(continuation.decodeContinuationState({ routeKind: 'evil', section: 1 })?.routeKind, '');

  // Backward compatibility: v1 payload decodes cleanly with safe defaults
  const v1 = continuation.decodeContinuationState(JSON.stringify({
    version: 1,
    section: 10,
    routeKind: 'recordings',
    machineId: '',
    sessionId: '',
    draftPreview: '',
    workbenchTab: 1,
    demoMode: false,
    profileScope: 'hub-legacy'
  }));
  assert.ok(v1);
  assert.equal(v1.version, 1);
  assert.equal(v1.section, 10);
  assert.equal(v1.managerId, '');
  assert.equal(v1.inspectorOpen, false);
  assert.equal(v1.focusId, '');

  // Reject unsupported versions
  assert.equal(continuation.decodeContinuationState({ version: 0, section: 1 }), undefined);
  assert.equal(continuation.decodeContinuationState({ version: 3, section: 1 }), undefined);
  assert.equal(continuation.decodeContinuationState({ version: Number.NaN, section: 1 }), undefined);

  // Demo mode forces profileScope='demo' and managerId=''
  const demo = continuation.decodeContinuationState(continuation.encodeContinuationState({
    section: 1,
    demoMode: true,
    profileScope: 'hub-real',
    managerId: 'mgr-real'
  }));
  assert.equal(demo?.profileScope, 'demo');
  assert.equal(demo?.managerId, '');

  // inspectorOpen:true alone is restorable
  const inspOnly = continuation.decodeContinuationState(continuation.encodeContinuationState({
    section: 0,
    workbenchTab: 0,
    inspectorOpen: true
  }));
  assert.ok(inspOnly);
  assert.equal(inspOnly.inspectorOpen, true);

  // Credential redaction BEFORE truncation (past 2000 chars) and control-char-split bypasses
  const secrets = [
    'Bearer super_secret_token_999',
    'B\u0000earer super_secret_token_999',
    'Authorization: Basic dXNlcjpwYXNz',
    'sk-1234567890abcdef',
    'ghp_1234567890abcdef',
    'github_pat_1234567890abcdef',
    'x-api-key: "my secret key"',
    'password="my secret"',
    'https://meet.example.com/room?pwd=hidden',
    'https://user:pass@hub.internal/api',
    '-----BEGIN RSA PRIVATE KEY-----',
    'x'.repeat(2050) + ' sk-trailing-secret-999'
  ];
  for (const s of secrets) {
    assert.equal(continuation.containsSensitiveContinuationText(s), true, `should detect secret: ${s.slice(0, 40)}`);
    const res = continuation.decodeContinuationState(continuation.encodeContinuationState({
      section: 1,
      machineId: s,
      sessionId: s,
      focusId: s,
      draftPreview: s,
      profileScope: s,
      managerId: s
    }));
    assert.ok(res);
    assert.equal(res.draftPreview, '', `draftPreview must drop secret: ${s.slice(0, 40)}`);
    assert.equal(res.machineId, '', `machineId must drop secret: ${s.slice(0, 40)}`);
    assert.equal(res.sessionId, '', `sessionId must drop secret: ${s.slice(0, 40)}`);
    assert.equal(res.focusId, '', `focusId must drop secret: ${s.slice(0, 40)}`);
    assert.equal(res.profileScope, '', `profileScope must drop secret: ${s.slice(0, 40)}`);
    assert.equal(res.managerId, '', `managerId must drop secret: ${s.slice(0, 40)}`);
  }
});

test('2. Runtime EntryAbility.onContinue exports v2 fields and IndexRouteHelpers enforces profile+manager isolation', async () => {
  const mockClient = {
    ready: true,
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    section: 12,
    selected: { kind: '', machine: '', session: '', id: '' },
    draft: 'Continue checking overview',
    continuationWorkbenchTab: 0,
    continuationInspectorOpen: true
  };
  globalThis.__w75Client = mockClient;
  const hooks = registerHooks({
    resolve(specifier, context, next) {
      if (context.parentURL?.endsWith('/EntryAbility.ets')) {
        if (specifier === '../core/ContinuationState') return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        if (specifier === '../core/WireCompatibility' || specifier === '../core/XiaoYiRoutes' ||
          specifier === '../core/NativeShortcuts' || specifier === '../core/HomeShortcuts' ||
          specifier === '../core/ShareExtensionFlow' || specifier === '../core/MeetingGuard') {
          return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        }
        if (specifier === '../models/Wire') return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
        return { url: 'w75-ea:' + specifier, shortCircuit: true };
      }
      if (context.parentURL?.endsWith('/IndexRouteHelpers.ets')) {
        if (specifier === '../core/ContinuationState' || specifier === '../core/ShareExtensionFlow' ||
          specifier === '../core/XiaoYiRoutes') {
          return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        }
        return { url: 'w75-rh:' + specifier, shortCircuit: true };
      }
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url.startsWith('w75-ea:')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const phoneTextSize={attach(){},refresh(){},detach(){}};
            export const phonePasswordLogin={receive(){return false;}};
            export const AbilityConstant={OnContinueResult:{AGREE:0,REJECT:1},LaunchReason:{CONTINUATION:4},MemoryLevel:{}};
            export const ConfigurationConstant={ColorMode:{}};
            export const Want={}; export const common={}; export const appMemoryOptimizer={};
            export const rpc={}; export class UIAbility { context={}; callee={on(){},off(){}}; }
            export const window={}; export const Strings={bind(){},refresh(){}}; export const tr=(k)=>k;
            export const client=globalThis.__w75Client;
            export const ClientModel={registerForgetHook(){},registerStatusHook(){},registerMemoryTrimHook(){},registerModelSyncHook(){}};
            export const TranscriptModel={}; export const DeviceFeatures={}; export const deviceFeatures={};
            export const UrgentCallCenter={}; export const urgentCallCenter={}; export const nativeVoipCall={};
            export const XiaoYiRuntimeContext={}; export const IntentSuggestionsService={}; export const ShareReceiver={};
            export const nativeNotifications={}; export const NOTIFICATION_ACTION='persona.notification.OPEN';
            export const nativeLiveView={}; export const LIVE_VIEW_ACTION='persona.liveview.OPEN'; export const LIVE_VIEW_BACKGROUND_GRACE_MS=15000;
            export const parseLiveViewOpenRoute=()=>({kind:'none'});
            export const AgentViewCore={}; export const nativeAgentViews=(x)=>x; export const clearAgentListSortCaches=()=>{};
            export const clearNativeCoreCaches=()=>{}; export const registerNativeCoreContinuity=()=>{}; export const registerNativeCoreProjections=()=>{};
            export const registerNativeScreenVideoDecoder=()=>{}; export const nativeMemoryOptimizer={};
            export const KnowledgeRecording={}; export const activeRecordingsStore={}; export const toastCenter={};
            export const NativeRecording={}; export const HttpFailure=Error; export const HubTransport={};
            export const packTranscriptSnapshot=async()=>'{}'; export const nativeNetResilience={}; export const nativeBackgroundContinuity={};
            export const nativePushKit={}; export const deviceLook={}; export const NativeDictation={}; export const nativeEnvironment={};
            export const nativeHomeShortcuts={}; export const clearHomeShortcutsOnForget=async()=>{};
            export const readCachedRecentChatShortcutsSync=()=>[]; export const syncHomeShortcutsFromModel=()=>{};
            export const nativeHandPreference={}; export const nativeReadAloud={}; export const nativeHarmonyShare={};
            export const drainPendingWidgetTodoToggles=async()=>0; export const prunePendingWidgetTogglesForHub=async()=>{};
            export const refreshWidgetFromModelNow=async()=>{}; export const cancelWorkSchedulerOnForget=async()=>{};
            export const nativeWorkScheduler={}; export const clipboardOfferWatcher={}; export const documentScanBridge={};
            export const nativeDesktopStatusBar={}; export const nativeFloatWindow={};
            export const consumePendingShareHandoff=async()=>undefined; export const purgeShareHandoffsForHub=async()=>{};
            export const nativeMeetingServices={};
          `
        };
      }
      if (url.startsWith('w75-rh:')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const KeyCode={}; export const common={}; export const photoAccessHelper={}; export const util={};
            export const detectBarcode={}; export const scanBarcode={}; export const scanCore={};
            export const UIContext={}; export const BusinessError=Error;
            export const isPairingAddress=()=>false; export const Pairing={}; export const PairingTarget={}; export const PairingSsh=class{};
            export const phonePasswordLogin={}; export const ProjectCatalog=class{}; export const ProjectWorktree=class{};
            export const AgentReconnectRetryCoordinator=class{}; export const AgentStartBlocker={};
            export const resolveDefaultAgentFolder=()=>''; export const ClientModel={};
            export const NavigationContext={}; export const ResourceRow=class{};
            export const Wire={text:(o,k)=>o?.[k]||'',parse:(s)=>JSON.parse(s||'{}'),payload:(ks,vs)=>Object.fromEntries(ks.map((k,i)=>[k,vs[i]]))};
            export const deviceFeatures={canStartVoice:()=>true}; export const urgentCallCenter={};
            export const nativeVoipCall={}; export const toastCenter={}; export const Haptics={};
            export const tr=(k)=>k; export const trError=(k)=>k;
          `
        };
      }
      if (url.endsWith('.ets') || url.endsWith('.ts')) {
        const raw = readFileSync(new URL(url), 'utf8')
          .replace(/^@ObservedV2\s*$/gm, '')
          .replace(/^(\s*)@Trace\s+/gm, '$1');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
      }
      return next(url, context);
    }
  });

  try {
    const { default: EntryAbility } = await import('../entry/src/main/ets/entryability/EntryAbility.ets');
    const { dispatchPendingContinuation, runIndexApplyShareHandoff } = await import('../entry/src/main/ets/pages/IndexRouteHelpers.ets');

    const ability = new EntryAbility();
    const outParam = {};
    const res = ability.onContinue(outParam);
    assert.equal(res, 0);
    const cont = continuation.decodeContinuationState(outParam.personaContinuation);
    assert.ok(cont);
    assert.equal(cont.version, 2);
    assert.equal(cont.section, 12);
    assert.equal(cont.routeKind, 'overview');
    assert.equal(cont.profileScope, 'hub-a');
    assert.equal(cont.managerId, 'mgr-1');
    assert.equal(cont.inspectorOpen, true);
    assert.equal(cont.workbenchTab, 0);

    // Unready rejects
    mockClient.ready = false;
    assert.equal(ability.onContinue({}), 1);
    mockClient.ready = true;

    // Cross-manager mismatch fails closed & clears draft
    const makeHost = (overrides = {}) => {
      const events = [];
      const model = {
        ready: true,
        demo: false,
        connected: true,
        profile: { id: 'hub-a', manager: 'mgr-1' },
        scope: () => 'hub-a::mgr-1',
        connectionGeneration: () => 1,
        owns: () => true,
        section: 0,
        mainId: 'main-1',
        mainMachineId: 'm-main',
        selected: { machine: '', session: '', id: '' },
        draft: '',
        draftLoading: false,
        sessions: [],
        conversations: [],
        pendingContinuation: '',
        inboxPageVisible: () => true,
        todosPageVisible: () => false,
        knowledgePageVisible: () => true,
        clearPendingContinuationDraft: () => events.push('clearDraft'),
        setPendingContinuationDraft: (sc, m, s, d, mgr) => events.push({ op: 'setDraft', sc, m, s, d, mgr }),
        setPendingShareDraft: (sc, m, s, d, mgr) => events.push({ op: 'setShareDraft', sc, m, s, d, mgr }),
        consumePendingShareDraftNow: () => { events.push('consumeShareNow'); return true; },
        prepareShareHandoffTarget: async () => true,
        updateDraft: (d) => events.push({ op: 'updateDraft', d }),
        ...overrides
      };
      return {
        events,
        host: {
          model,
          currentModel: () => model,
          navigationRestoredScope: model.scope(),
          supportsFoldInspector: true,
          closeOverlays: () => events.push('closeOverlays'),
          closeDrawerOverlays: () => events.push('closeDrawerOverlays'),
          openPickedChat: (r) => events.push({ op: 'openChat', id: r.id }),
          openSpace: (sp) => events.push({ op: 'openSpace', sp }),
          changeSection: (sec) => events.push({ op: 'changeSection', sec }),
          openRow: () => {},
          clearStackAndSave: () => {},
          pushChat: () => {},
          switchFoldWorkbenchTab: (tab) => events.push({ op: 'switchTab', tab })
        }
      };
    };

    // 2a. Cross-manager rejection
    const crossMgr = makeHost({
      pendingContinuation: continuation.encodeContinuationState({
        section: 12,
        routeKind: 'overview',
        profileScope: 'hub-a',
        managerId: 'mgr-other'
      })
    });
    dispatchPendingContinuation(crossMgr.host);
    assert.equal(crossMgr.host.model.pendingContinuation, '');
    assert.deepEqual(crossMgr.events, ['clearDraft']);

    // 2b. Manager without profileScope fails closed
    const mgrNoProfile = makeHost({
      pendingContinuation: continuation.encodeContinuationState({
        section: 1,
        managerId: 'mgr-1'
      })
    });
    dispatchPendingContinuation(mgrNoProfile.host);
    assert.equal(mgrNoProfile.host.model.pendingContinuation, '');
    assert.deepEqual(mgrNoProfile.events, ['clearDraft']);

    // 2c. Swarm route opens agents + inspector tab 0 explicitly
    const swarmRestore = makeHost({
      pendingContinuation: continuation.encodeContinuationState({
        section: 1,
        routeKind: 'swarm',
        workbenchTab: 0,
        inspectorOpen: true,
        profileScope: 'hub-a',
        managerId: 'mgr-1'
      })
    });
    dispatchPendingContinuation(swarmRestore.host);
    assert.deepEqual(swarmRestore.events, [
      'closeOverlays',
      { op: 'openSpace', sp: 'agents' },
      { op: 'switchTab', tab: 0 }
    ]);

    // 2d. Hidden todo page falls back to persona
    const hiddenTodo = makeHost({
      pendingContinuation: continuation.encodeContinuationState({
        section: 5,
        profileScope: 'hub-a',
        managerId: 'mgr-1'
      })
    });
    dispatchPendingContinuation(hiddenTodo.host);
    assert.deepEqual(hiddenTodo.events, [
      'closeOverlays',
      { op: 'openSpace', sp: 'persona' }
    ]);

    // 2e. Matched session passes managerId to setPendingContinuationDraft
    const sessMatch = makeHost({
      sessions: [{ id: 's1', session: 's1', machine: 'm1' }],
      pendingContinuation: continuation.encodeContinuationState({
        section: 1,
        routeKind: 'session',
        machineId: 'm1',
        sessionId: 's1',
        draftPreview: 'Resumed draft',
        profileScope: 'hub-a',
        managerId: 'mgr-1'
      })
    });
    dispatchPendingContinuation(sessMatch.host);
    assert.deepEqual(sessMatch.events, [
      'closeOverlays',
      { op: 'setDraft', sc: 'hub-a', m: 'm1', s: 's1', d: 'Resumed draft', mgr: 'mgr-1' },
      { op: 'openChat', id: 's1' }
    ]);

    // 2f. runIndexApplyShareHandoff rejects manager-without-profile & stages media-only summary
    const badHandoff = makeHost();
    await runIndexApplyShareHandoff(badHandoff.host, {
      version: 1, token: 't1', createdAtMs: 1, expiresAtMs: 9999999999999,
      mode: 'draft', autoSend: false, targetProfileId: '', targetManagerId: 'mgr-orphan',
      targetMachineId: '', targetSessionId: '', title: '', text: 'hello', url: '',
      mediaUris: [], ocrText: '', draftText: 'hello', todoTitle: '', todoDueDate: '',
      todoDueAt: '', todoLocation: '', urls: [], emails: []
    });
    assert.deepEqual(badHandoff.events, []);

    const mediaOnly = makeHost();
    await runIndexApplyShareHandoff(mediaOnly.host, {
      version: 1, token: 't2', createdAtMs: 1, expiresAtMs: 9999999999999,
      mode: 'draft', autoSend: false, targetProfileId: 'hub-a', targetManagerId: 'mgr-1',
      targetMachineId: '', targetSessionId: '', title: '', text: '', url: '',
      mediaUris: ['file://media/Photo/1/snap.png', 'file://media/Photo/2/doc.pdf'],
      ocrText: '', draftText: '', todoTitle: '', todoDueDate: '',
      todoDueAt: '', todoLocation: '', urls: [], emails: []
    });
    assert.equal(mediaOnly.events[1].op, 'setShareDraft');
    assert.equal(mediaOnly.events[1].mgr, 'mgr-1');
    assert.match(mediaOnly.events[1].d, /snap\.png.*doc\.pdf/);
  } finally {
    hooks.deregister();
    delete globalThis.__w75Client;
  }
});

test('3. HarmonyShare 2.0 redacts secrets pre-truncation, gates Swarm/Meeting/multi-record bundles, and enforces async suspend safety', async () => {
  // Extended secret patterns + control-char split + trailing secret beyond 4000 chars
  assert.equal(sharePayload.containsSensitiveShareData('ghp_1234567890abcdef'), true);
  assert.equal(sharePayload.containsSensitiveShareData('x-api-key: "abc 123"'), true);
  assert.equal(sharePayload.containsSensitiveShareData('B\u0000earer secret_value_123'), true);
  assert.equal(sharePayload.containsSensitiveShareData('a'.repeat(4200) + ' password=hunter2'), true);
  assert.equal(sharePayload.sanitizeShareText('a'.repeat(4200) + ' password=hunter2'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://meet.example.com/123?pwd=hide'), '');

  // Swarm summary
  assert.equal(sharePayload.buildSwarmSharePayload(true, { title: 'Swarm', active: true, workingCount: 2, workerCount: 3 }), undefined);
  assert.equal(sharePayload.buildSwarmSharePayload(false, { title: 'Swarm sk-secret123456', active: true, workingCount: 2, workerCount: 3 }), undefined);
  const swarmOk = sharePayload.buildSwarmSharePayload(false, {
    title: 'Release Swarm',
    active: true,
    workingCount: 5,
    workerCount: 2,
    highlights: ['Clean line', 'Bearer very_secret_token_999', 'Build green']
  });
  assert.ok(swarmOk);
  assert.match(swarmOk.text, /5\/5 workers/);
  assert.match(swarmOk.text, /Clean line/);
  assert.doesNotMatch(swarmOk.text, /very_secret_token_999/);

  // Meeting summary requires explicit isPrivate === false
  assert.equal(sharePayload.buildMeetingSharePayload(true, { title: 'Sync', isPrivate: false }), undefined);
  assert.equal(sharePayload.buildMeetingSharePayload(false, { title: 'Private Sync', isPrivate: true }), undefined);
  assert.equal(sharePayload.buildMeetingSharePayload(false, { title: 'Unmarked Sync', isPrivate: undefined }), undefined);
  const meetingOk = sharePayload.buildMeetingSharePayload(false, {
    title: 'Architecture Review',
    isPrivate: false,
    timeLabel: '14:00',
    provider: 'Zoom',
    notes: 'Agenda ready',
    joinUrl: 'https://zoom.us/j/123?pwd=secret'
  });
  assert.ok(meetingOk);
  assert.equal(meetingOk.url, '');
  assert.doesNotMatch(meetingOk.text, /secret/);

  // Multi-record bundle: dedupes canonical URIs, rejects unsafe/sensitive files, caps at 8
  assert.equal(sharePayload.buildMultiRecordShareBundle(true, 'Demo', 'hi').blockedReason, 'demo');
  assert.equal(sharePayload.buildMultiRecordShareBundle(false, 'Title token=secret123', 'hi').blockedReason, 'sensitive');
  const bundle = sharePayload.buildMultiRecordShareBundle(
    false,
    'Release Pack',
    'Summary text',
    'https://example.com/release',
    [
      { uri: 'file://media/Photo/1/a.png', utd: 'general.png', title: 'a.png' },
      { uri: 'FILE://media/Photo/1/a.png?thumb=1', utd: 'general.png', title: 'dup' },
      { uri: 'file:///etc/passwd', utd: 'general.plain-text' },
      { uri: 'file://media/Photo/%252e%252e/etc/shadow', utd: 'general.plain-text' },
      { uri: 'file://evil-host/secret.txt', utd: 'general.plain-text' },
      { uri: 'file://com.example.persona/data/storage/el2/base/b.png', utd: 'general.png', description: 'token=oops' },
      ...Array.from({ length: 8 }, (_, idx) => ({
        uri: `file://media/Photo/${idx + 10}/img${idx}.png`,
        utd: 'general.png'
      }))
    ]
  );
  assert.equal(bundle.blockedReason, '');
  assert.equal(bundle.records.length, sharePayload.MAX_HARMONY_SHARE_RECORDS);
  assert.equal(bundle.records[0].kind, 'text');
  assert.equal(bundle.records[1].kind, 'url');
  assert.equal(bundle.records[2].uri, 'file://media/Photo/1/a.png');
  assert.ok(bundle.droppedCount >= 6);

  // Runtime NativeHarmonyShare: buildMultiRecordSharedData + mid-flight suspend() fail-closed
  const events = [];
  let releaseProvider;
  globalThis.__w75ShareKit = {
    on(event, cap, cb) { events.push({ op: 'on', event, cb }); },
    off(event) { events.push({ op: 'off', event }); },
    SharableErrorCode: { NO_CONTENT_ERROR: 1 }
  };
  const prevCanIUse = globalThis.canIUse;
  globalThis.canIUse = (cap) => cap === 'SystemCapability.Collaboration.HarmonyShare';
  const shareHooks = registerHooks({
    resolve(specifier, context, next) {
      if (context.parentURL?.includes('/NativeHarmonyShare.ets')) {
        if (specifier === '../core/HarmonySharePayload') return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        return { url: 'w75-hs:' + specifier, shortCircuit: true };
      }
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url === 'w75-hs:@kit.ShareKit') {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const harmonyShare = globalThis.__w75ShareKit;
            export const systemShare = {
              SharedData: class SharedData {
                constructor(r) { this.records = [r]; }
                addRecord(r) { this.records.push(r); }
                getRecords() { return this.records; }
              }
            };
          `
        };
      }
      if (url.startsWith('w75-hs:')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export const uniformTypeDescriptor = { UniformDataType: { PLAIN_TEXT: "general.plain-text", PNG: "general.png" } }; export const UIContext = {}; export const window = {};'
        };
      }
      if (url.includes('/NativeHarmonyShare.ets')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' })
        };
      }
      return next(url, context);
    }
  });
  try {
    const mod = await import('../entry/src/main/ets/platform/NativeHarmonyShare.ets?w75=' + Date.now());
    assert.equal(mod.buildFileSharedData('general.png', 'file:///etc/passwd', 'Bad'), undefined);
    assert.equal(mod.buildFileSharedData('general.png', 'file://media/Photo/1/a.png', 'Bearer secret_12345'), undefined);
    assert.equal(mod.buildFileSharedData('general.png', 'file://media/Photo/1/a.png', 'OK', 'token=secret'), undefined);
    const sharedMulti = mod.buildMultiRecordSharedData(bundle);
    assert.ok(sharedMulti);
    assert.equal(sharedMulti.getRecords().length, sharePayload.MAX_HARMONY_SHARE_RECORDS);

    mod.nativeHarmonyShare.register('async-1', 99, () => new Promise((resolveFn) => {
      releaseProvider = resolveFn;
    }));
    const onKnock = events.find((e) => e.op === 'on' && e.event === 'knockShare').cb;
    let sharedCount = 0;
    let rejectedCount = 0;
    onKnock({
      async share() { sharedCount++; },
      async clarifyNonShare() {},
      async reject() { rejectedCount++; }
    });
    // Suspend mid-flight while provider promise is still unresolved
    mod.nativeHarmonyShare.suspend();
    releaseProvider({ data: mod.buildTextSharedData('Late', 'Should not share') });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(sharedCount, 0);
    assert.equal(rejectedCount, 1);
    mod.nativeHarmonyShare.unregisterAll();
  } finally {
    shareHooks.deregister();
    delete globalThis.__w75ShareKit;
    if (prevCanIUse === undefined) delete globalThis.canIUse;
    else globalThis.canIUse = prevCanIUse;
  }
});

test('4. ShareExtension 2.0 deduplicates canonical URIs before cap, hydrates UTDs/rejectedUris, and aligns module.json5', () => {
  // Canonical dedupe with >16 records (duplicates must NOT crowd out unique attachments!)
  const dupedRecords = [
    { uri: 'file://media/Photo/1/one.png', utd: 'general.png' },
    { uri: 'FILE://media/Photo/1/one.png?width=100', utd: 'general.png' },
    { uri: 'file://media/Photo/1/one%2Epng', utd: 'general.png' },
    ...Array.from({ length: 18 }, (_, i) => ({
      uri: `file://media/Photo/${i + 2}/img${i + 2}.png`,
      utd: 'general.png'
    }))
  ];
  const normalized = shareFlow.normalizeShareExtensionPayload(dupedRecords);
  assert.equal(normalized.mediaUris.length, shareFlow.MAX_SHARE_EXT_MEDIA_URIS);
  assert.equal(normalized.mediaItems[0].uri, 'file://media/Photo/1/one.png');
  assert.equal(normalized.mediaItems[1].uri, 'file://media/Photo/2/img2.png');
  assert.equal(normalized.overflowMediaCount, 11);
  assert.equal(normalized.rejectedUris.length, 0);
  assert.match(normalized.draftText, /\(\+15\)/);

  // Hydration preserves per-item UTD (fd://19 with general.png -> isImage: true), rejectedUris, overflowMediaCount
  const hydrated = shareFlow.hydrateSharePayloadFromSerializedJson(JSON.stringify({
    title: '',
    text: '',
    url: '',
    mediaItems: [
      { uri: 'fd://19', fileName: 'photo.png', utd: 'general.png', isImage: true },
      { uri: 'file:///etc/passwd', fileName: 'passwd', utd: 'general.plain-text', isImage: false }
    ],
    mediaUris: ['fd://19'],
    rejectedUris: ['javascript:alert(1)'],
    overflowMediaCount: 2
  }));
  assert.equal(hydrated.mediaItems.length, 1);
  assert.equal(hydrated.mediaItems[0].uri, 'fd://19');
  assert.equal(hydrated.mediaItems[0].utd, 'general.png');
  assert.equal(hydrated.mediaItems[0].isImage, true);
  assert.ok(hydrated.rejectedUris.includes('javascript:alert(1)'));
  assert.ok(hydrated.rejectedUris.includes('file:///etc/passwd'));
  assert.equal(hydrated.overflowMediaCount, 2);
  assert.match(hydrated.draftText, /\(\+2\)/);

  // Handoff envelope dedupes mediaUris and always forces autoSend: false
  const env = shareFlow.buildShareHandoffEnvelope(
    shareFlow.createInitialShareExtensionState({
      ...normalized,
      mediaUris: [
        'file://media/Photo/1/a.png',
        'FILE://media/Photo/1/a.png?v=2',
        'file://media/Photo/2/b.png'
      ]
    }),
    'tok-dedupe',
    1000000
  );
  assert.deepEqual(env.mediaUris, ['file://media/Photo/1/a.png', 'file://media/Photo/2/b.png']);
  assert.equal(env.autoSend, false);

  // module.json5 maxFileSupported raised to 8 for general.image & general.file
  const moduleJson = JSON.parse(readFileSync(resolve(mainRoot, 'module.json5'), 'utf8'));
  const shareExt = moduleJson.module.extensionAbilities.find((e) => e.name === 'PersonaShareExtensionAbility');
  const uris = shareExt.skills[0].uris;
  assert.equal(uris.find((u) => u.utd === 'general.image').maxFileSupported, 8);
  assert.equal(uris.find((u) => u.utd === 'general.file').maxFileSupported, 8);

  // Structural guards: Index.ets < 6800, demo guards in ChatExportSheet & SpacesSheet
  const indexLines = readEts('pages/Index.ets').split('\n').length;
  assert.ok(indexLines <= 6800, `Index.ets line count ${indexLines} must stay <= 6800`);
  assert.match(readEts('components/ChatExportSheet.ets'), /harmony_share_demo_blocked/);
  assert.match(readEts('components/ChatExportSheet.ets'), /containsSensitiveShareData/);
  assert.match(readEts('components/SpacesSheet.ets'), /harmony_share_demo_blocked/);
  assert.match(readEts('pages/ShareSheetPage.ets'), /hydrateSharePayloadFromSerializedJson\(/);
});
