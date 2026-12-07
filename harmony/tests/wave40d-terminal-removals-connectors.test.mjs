import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const testDir = new URL('.', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const resRoot = new URL('../entry/src/main/resources/', testDir);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('./') || specifier.startsWith('../')) {
      const parentUrl = context.parentURL && context.parentURL.startsWith('file:')
        ? context.parentURL
        : testDir.href;
      for (const candidate of [specifier, `${specifier}.ts`]) {
        const resolved = new URL(candidate, parentUrl);
        if (existsSync(resolved)) {
          return { url: resolved.href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8');
      const stripped = stripTypeScriptTypes(source, { mode: 'transform' });
      return { format: 'module', source: stripped, shortCircuit: true };
    }
    return next(url, context);
  }
});

const homeTerminal = await import(new URL('core/HomeTerminal.ts', etsRoot).href);
const removalRules = await import(new URL('core/RemovalRules.ts', etsRoot).href);
const extensionLinks = await import(new URL('core/ExtensionLinks.ts', etsRoot).href);
const integrationsV2 = await import(new URL('core/IntegrationsV2.ts', etsRoot).href);
const agentSharing = await import(new URL('core/AgentSharing.ts', etsRoot).href);
const webPublish = await import(new URL('core/WebPublish.ts', etsRoot).href);

function readEts(relPath) {
  return readFileSync(new URL(relPath, etsRoot), 'utf8');
}

// ============================================================================
// 1. home-terminal-space & background command stall timing (#25055 / #25012)
// ============================================================================

test('HomeTerminal resolves home workspace shells, filters out Agent panes, and sorts tabs/panes', () => {
  assert.equal(homeTerminal.supportsHomeTerminal(['terminal_panes'], false), false);
  assert.equal(homeTerminal.supportsHomeTerminal(['pane_home_space'], false), true);
  assert.equal(homeTerminal.supportsHomeTerminal([], true), true);
  assert.equal(homeTerminal.supportsTerminalsDirectory(['pane_home_space'], false), true);

  const computers = [
    { id: 'm-off', name: 'Offline Box', online: false, kind: 'mac', os: 'macos', group: 'g1', manager: 'mgr' },
    { id: 'm-on', name: 'Mac Studio', online: true, kind: 'mac', os: 'macos', group: 'g1', manager: 'mgr' }
  ];

  const panesPayload = {
    hosts: [
      {
        kind: 'wezterm',
        new_tab: true,
        abilities: { home_space: true, rename: true, close_tab: true, close_pane: true },
        workspaces: [
          { id: 'ws-project', role: 'project', label: 'Project' },
          { id: 'ws-home', role: 'home', label: 'Home' }
        ],
        tabs: [
          { id: 'tab-2', workspace_id: 'ws-home', label: 'Second', number: 2 },
          { id: 'tab-1', workspace_id: 'ws-home', label: 'First', number: 1 }
        ],
        panes: [
          { workspace_id: 'ws-home', tab_id: 'tab-2', pane: 'pane:w1:p2', terminal: 'term-2', cwd: '~', foreground: 'zsh', exited: false },
          { workspace_id: 'ws-home', tab_id: 'tab-1', pane: 'pane:w1:p1', terminal: 'term-1', cwd: '~', foreground: 'bash', exited: true },
          { workspace_id: 'ws-home', tab_id: 'tab-1', pane: 'pane:w1:p3', terminal: 'agent-1', agent: 'claude', session_id: 's1' },
          { workspace_id: 'ws-home', tab_id: 'tab-1', pane: 'pane:w1:p4', terminal: 'done-1', agent_session: 's0' },
          { workspace_id: 'ws-project', tab_id: 'tab-x', pane: 'pane:w2:p1', terminal: 'proj-1', cwd: '/repo' }
        ]
      }
    ]
  };

  const resolved = homeTerminal.resolveHomeTerminal(computers, 'm-off', panesPayload, {
    features: ['pane_home_space']
  });
  assert.equal(resolved.computer.id, 'm-off');
  assert.equal(resolved.availability.kind, 'offline');
  assert.equal(resolved.availability.reasonKey, 'home_terminal_offline');

  const onlineResolved = homeTerminal.resolveHomeTerminal(computers, '', panesPayload, {
    features: ['pane_home_space']
  });
  assert.equal(onlineResolved.computer.id, 'm-on');
  assert.equal(onlineResolved.availability.kind, 'available');
  assert.equal(onlineResolved.space.available, true);
  assert.equal(onlineResolved.space.shells.length, 2);
  assert.equal(onlineResolved.space.shells[0].id, 'term-1');
  assert.equal(onlineResolved.space.shells[0].title, 'First');
  assert.equal(homeTerminal.isPlainShellRunning(onlineResolved.space.shells[0]), false);
  assert.equal(onlineResolved.space.shells[1].id, 'term-2');
  assert.equal(homeTerminal.isPlainShellRunning(onlineResolved.space.shells[1]), true);

  assert.deepEqual(homeTerminal.buildHomeShellOpenRequest(true), { home: true, reuse: true, cwd: '~' });
  assert.deepEqual(homeTerminal.buildHomeShellOpenRequest(false, '/tmp'), { home: true, reuse: false, cwd: '/tmp' });
  assert.equal(homeTerminal.nextShellAfterClosing(onlineResolved.space.shells, 'term-1')?.id, 'term-2');
  assert.equal(homeTerminal.mapHomeTerminalHttpFailure({ status: 409, code: 'node_outdated' }), 'home_terminal_node_outdated');
  assert.equal(homeTerminal.mapHomeTerminalHttpFailure({ status: 403 }), 'home_terminal_unsupported');
});

test('Background command stall timing respects background_waiting and freezes shell/monitor timers', () => {
  assert.equal(homeTerminal.parseMeaningfulTimestampMs('0001-01-01T00:00:00Z'), 0);
  assert.equal(homeTerminal.parseMeaningfulTimestampMs('invalid'), 0);
  const ts = Date.parse('2026-12-07T10:00:00Z');
  assert.equal(homeTerminal.resolveBackgroundCommandStallSinceMs({ background_stalled_since: '2026-12-07T10:00:00Z', background_waiting: true }), 0);
  assert.equal(homeTerminal.resolveBackgroundCommandStallSinceMs({ background_stalled_since: '2026-12-07T10:00:00Z', background_waiting: false }), ts);

  assert.equal(homeTerminal.isBackgroundTaskStalled('shell', ts), true);
  assert.equal(homeTerminal.isBackgroundTaskStalled('monitor', ts), true);
  assert.equal(homeTerminal.isBackgroundTaskStalled('agent', ts), false);
  assert.equal(homeTerminal.isBackgroundTaskStalled('workflow', ts), false);

  assert.equal(homeTerminal.formatBackgroundCommandElapsed(1000, 45000), '44 s');
  assert.equal(homeTerminal.formatBackgroundCommandElapsed(0, 125000), '2m 5s');
  assert.equal(homeTerminal.formatBackgroundCommandElapsed(0, 3665000), '1h 1m');

  assert.deepEqual(homeTerminal.resolveBackgroundStallQuiet(0, 10_000), { key: 'bg_stall_quiet_min', value: 1 });
  assert.deepEqual(homeTerminal.resolveBackgroundStallQuiet(0, 120 * 60_000), { key: 'bg_stall_quiet_hr', value: 2 });
  assert.deepEqual(homeTerminal.resolveBackgroundStallQuiet(0, 3 * 24 * 60 * 60_000), { key: 'bg_stall_quiet_days', value: 3 });
});

// ============================================================================
// 2. machine-remove & assistant-conversation-delete (#24997 / #25118)
// ============================================================================

test('RemovalRules enforces hub protection, link switch guard, conversation guards, and deleted tombstones', () => {
  assert.equal(removalRules.canRemoveMachine([], { id: 'm1', kind: 'node' }), false);
  assert.equal(removalRules.canRemoveMachine(['machine_remove'], { id: 'm1', kind: 'hub' }), false);
  assert.equal(removalRules.canRemoveMachine(['machine_remove'], { id: 'm1', kind: 'node', linkSwitchRunning: true }), false);
  assert.equal(removalRules.canRemoveMachine(['machine_remove'], { id: 'm1', kind: 'node' }, true), false);
  assert.equal(removalRules.canRemoveMachine(['machine_remove'], { id: 'm1', kind: 'node' }, false), true);
  assert.equal(removalRules.machineRemovePath('m/1'), '/api/v1/machines/m%2F1');

  assert.deepEqual(removalRules.mapRemovalError({ status: 409, code: 'link_switch_in_progress' }, 'machine'), {
    code: 'link_switch_in_progress',
    messageKey: 'removal_link_switch_in_progress',
    isIdempotentSuccess: false
  });

  // Conversation delete guards
  assert.equal(removalRules.canDeleteAssistantConversation(['assistant_conversation_delete'], {
    conversationId: 'c1', kind: 'conversation', isMain: true
  }), false);
  assert.equal(removalRules.canDeleteAssistantConversation(['assistant_conversation_delete'], {
    conversationId: 'c2', kind: 'conversation', isBackgroundSupervisor: true
  }), false);
  assert.equal(removalRules.canDeleteAssistantConversation(['assistant_conversation_delete'], {
    conversationId: 'c3', kind: 'conversation', isDirectionLead: true
  }), false);
  assert.equal(removalRules.canDeleteAssistantConversation(['assistant_conversation_delete'], {
    conversationId: 'c4', kind: 'conversation', working: true
  }), false);
  assert.equal(removalRules.canDeleteAssistantConversation(['assistant_conversation_delete'], {
    conversationId: 'c5', kind: 'conversation', queued: true
  }), false);
  assert.equal(removalRules.canDeleteAssistantConversation(['assistant_conversation_delete'], {
    conversationId: 'c6', kind: 'conversation', deleted: true
  }), false);
  assert.equal(removalRules.canDeleteAssistantConversation(['assistant_conversation_delete'], {
    conversationId: 'c7', kind: 'conversation', state: 'idle'
  }), true);

  assert.equal(
    removalRules.assistantConversationDeletePath('conv-1', 'mac-1'),
    '/api/v1/assistant/conversations/conv-1?machine_id=mac-1'
  );
  assert.deepEqual(removalRules.parseConversationDeleteResult({ code: 'conversation_deleted' }), {
    deleted: true,
    alreadyDeleted: true
  });
  assert.equal(removalRules.mapRemovalError({ code: 'conversation_deleted' }, 'conversation').isIdempotentSuccess, true);

  const items = [
    { id: 'a', deleted: false },
    { id: 'b', deleted: true },
    { id: 'c' }
  ];
  assert.deepEqual(
    removalRules.filterOutDeletedConversations(items, (x) => x).map((x) => x.id),
    ['a', 'c']
  );
});

// ============================================================================
// 3. extension-hosted-connectors (#24928 / #25492)
// ============================================================================

test('ExtensionLinks matches ONLY exact persona://settings/connectors/phone', () => {
  assert.equal(extensionLinks.isPhoneConnectorSettingsLink('persona://settings/connectors/phone'), true);
  assert.equal(extensionLinks.isPhoneConnectorSettingsLink('persona://settings/connectors/phone/'), false);
  assert.equal(extensionLinks.isPhoneConnectorSettingsLink('persona://settings/connectors/phone?foo=bar'), false);
  assert.equal(extensionLinks.isPhoneConnectorSettingsLink('persona://settings/connectors/phone#sec'), false);
  assert.equal(extensionLinks.isPhoneConnectorSettingsLink('persona://settings/connectors/Phone'), false);
  assert.equal(extensionLinks.isPhoneConnectorSettingsLink(' persona://settings/connectors/phone '), false);
  assert.equal(extensionLinks.isPhoneConnectorSettingsLink('https://example.com/settings/connectors/phone'), false);
});

test('IntegrationsV2 decodes extension_id and deduplicates hosted connectors under installed extensions', () => {
  const connectors = integrationsV2.parseHubConnectorsResponse({
    connectors: [
      { id: 'cal-sync', name: 'Calendar Sync', extension_id: 'com.nwverse.apple', connected: true },
      { id: 'imap-standalone', name: 'IMAP', connected: true },
      { id: 'legacy-same-id', name: 'Mail', connected: false }
    ]
  });
  assert.equal(connectors[0].extensionId, 'com.nwverse.apple');
  assert.equal(integrationsV2.connectorHostingExtensionId(connectors[0]), 'com.nwverse.apple');
  assert.equal(integrationsV2.connectorHostingExtensionId(connectors[1]), 'imap-standalone');

  const standalone = integrationsV2.deduplicateStandaloneConnectors(connectors, ['com.nwverse.apple', 'legacy-same-id']);
  assert.deepEqual(standalone.map((c) => c.id), ['imap-standalone']);

  const hosted = integrationsV2.connectorsHostedByExtension(connectors, 'com.nwverse.apple');
  assert.deepEqual(hosted.map((c) => c.id), ['cal-sync']);

  const catalog = integrationsV2.parseHarmonyIntegrationCatalog({
    counts: { all: 2, channels: 0, data: 2, tools: 0 },
    availability: [],
    items: [
      {
        ref: { manager: 'm1', kind: 'extension', id: 'com.nwverse.apple' },
        name: 'Apple Extension',
        origin: 'installed_extension',
        capabilities: ['data'],
        availability: { state: 'available', reason: '' },
        capability_availability: [],
        relationship_issue: ''
      },
      {
        ref: { manager: 'm1', kind: 'connector', id: 'cal-sync' },
        extension_id: 'com.nwverse.apple',
        name: 'Calendar Sync',
        origin: 'standalone_connector',
        capabilities: ['data'],
        availability: { state: 'available', reason: '' },
        capability_availability: [],
        relationship_issue: ''
      },
      {
        ref: { manager: 'm1', kind: 'connector', id: 'imap-standalone' },
        name: 'IMAP',
        origin: 'standalone_connector',
        capabilities: ['data'],
        availability: { state: 'available', reason: '' },
        capability_availability: [],
        relationship_issue: ''
      }
    ]
  }, 'm1');
  const deduped = integrationsV2.deduplicateCatalogWithHostedConnectors(catalog.items, ['com.nwverse.apple']);
  assert.deepEqual(deduped.map((i) => i.ref.id), ['com.nwverse.apple', 'imap-standalone']);
});

// ============================================================================
// 4. Native Agent & Assistant Sharing (#24445 / #24831 / #24858 / #25543)
// ============================================================================

test('AgentSharing routes agent vs assistant, enforces manager fencing, HTTP risk, and guidance', () => {
  assert.equal(agentSharing.resolveSharingManager({ sessionManager: 'mgr1', machineManager: 'mgr2', rosterConfirmed: true }), '');
  assert.equal(agentSharing.resolveSharingManager({ rosterDefaultId: 'mgr1', rosterConfirmed: false }), '');
  assert.equal(agentSharing.resolveSharingManager({ sessionManager: 'mgr1', rosterConfirmed: true }), 'mgr1');

  assert.equal(agentSharing.canOfferChatShare({ connected: true, isDemo: false, kind: 'session', sessionId: 's1', machineId: 'm1' }), true);
  assert.equal(agentSharing.canOfferChatShare({ connected: true, isDemo: true, kind: 'session', sessionId: 's1', machineId: 'm1' }), false);
  assert.equal(agentSharing.canOfferChatShare({ connected: true, isDemo: false, kind: 'conversation', sessionId: 'c1', machineId: '', space: 'health' }), false);
  assert.equal(agentSharing.canOfferChatShare({ connected: true, isDemo: false, kind: 'conversation', sessionId: 'c1', machineId: '', space: 'work' }), true);

  assert.equal(
    agentSharing.shareCatalogPath('assistant', 'm1', 'c1'),
    '/api/v1/assistant-shares/conversations/m1/c1/share-catalog?limit=100'
  );
  assert.equal(
    agentSharing.shareCatalogPath('agent', 'm1', 's1'),
    '/api/v1/sessions/m1/s1/share-catalog?limit=100'
  );
  assert.equal(agentSharing.mapShareHttpCode({ status: 404, code: 'route_not_found' }, true), 'hub_outdated');
  assert.equal(agentSharing.mapShareHttpCode({ status: 404, code: 'not_found' }, true), 'not_found');

  const payload = agentSharing.buildShareCreatePayload({
    clientRequestId: 'req-1',
    machineId: 'm1',
    sessionId: 'c1',
    snapshotId: 'snap1',
    snapshotVersion: 'v1',
    selection: { mode: 'all' },
    includeFuture: false,
    showTools: true,
    targetKind: 'assistant',
    expiresInDays: 3,
    insecureTransportAck: false
  });
  assert.equal(payload.show_tools, false);
  assert.equal(agentSharing.isInsecureShareOrigin('http://hub.local'), true);
  assert.equal(agentSharing.isInsecureShareOrigin('https://hub.example.com'), false);

  assert.equal(agentSharing.resolveShareGuidance('ownership_unbound', true, false).kind, 'candidate_claim');
  assert.equal(agentSharing.resolveShareGuidance('ownership_unbound', false, false).kind, 'ownership_unbound');
  assert.equal(agentSharing.resolveShareGuidance('owner_enrollment_required', false, false).kind, 'owner_enrollment_required');
  assert.equal(agentSharing.resolveShareGuidance('empty_after_filter', false, true).kind, 'empty_after_filter');
  assert.equal(agentSharing.redactedCreateSummary('sh-1', 'https://hub.example/s/secret-tok').includes('secret-tok'), false);
});

// ============================================================================
// 5. Web Publishing & Hub Web-Dev Update (#25174 / #6d9ba8e03b / #25503)
// ============================================================================

test('WebPublish validates publishing origin, permanent deletion, and Hub web-dev update state', () => {
  const cfg = {
    enabled: true,
    publicOrigin: 'https://pages.example.com',
    mode: 'subdomain',
    limits: { maxSiteBytes: 1024, maxFileBytes: 512, maxFilesPerSite: 10 }
  };
  assert.equal(
    webPublish.validatedPreviewURL('https://pages.example.com/p/tok_123/', cfg, 'https://app.example.com'),
    'https://pages.example.com/p/tok_123/'
  );
  assert.equal(webPublish.validatedPreviewURL('https://app.example.com/p/tok_123/', cfg, 'https://app.example.com'), undefined);
  assert.equal(webPublish.validatedPublishedURL('https://pages.example.com/s/tok_123/', cfg, 'https://app.example.com'), 'https://pages.example.com/s/tok_123/');
  assert.equal(webPublish.validatedPublishedURL('https://pages.example.com/p/tok_123/', cfg, 'https://app.example.com'), undefined);

  const revokedArt = webPublish.parseWebPublishArtifact({
    artifact_id: 'art-1',
    title: 'My Site',
    status: 'revoked',
    revision: 4,
    source_kind: 'agent_session',
    source_machine_id: 'm1',
    source_machine_name: 'Mac Studio',
    source_session_id: 's1',
    source_session_title: 'Build Script'
  });
  assert.equal(revokedArt.effectiveStatus, 'revoked');
  assert.equal(revokedArt.origin.isAgentSession, true);
  assert.equal(webPublish.canPermanentlyDeleteArtifact(revokedArt), true);
  assert.deepEqual(webPublish.buildPermanentDeletePayload(revokedArt.revision), { expected_revision: 4 });

  const activeArt = webPublish.parseWebPublishArtifact({ artifact_id: 'art-2', status: 'active' });
  assert.equal(webPublish.canPermanentlyDeleteArtifact(activeArt), false);
  assert.equal(webPublish.mapWebPublishConflict({ status: 409, code: 'draft_changed' }), 'web_publish_draft_changed');
  assert.equal(webPublish.mapWebPublishConflict({ status: 409, code: 'link_key_unavailable' }), 'web_publish_link_key_unavailable');

  // Hub Web-Dev Update Source Picker (#25464 / #25503)
  const devStatus = {
    version: 'web-dev-abc123',
    source: 'release',
    development: {
      configured: false,
      why: 'Development branch checkout missing',
      branch: 'main',
      current_commit: '0123456789abcdef'
    },
    development_progress: {
      phase: 'building',
      step: 'Compile web bundle',
      step_index: 2,
      step_total: 4,
      percent: 55,
      bytes_done: 512,
      bytes_total: 1024,
      bytes_per_second: 256,
      elapsed_seconds: 2
    }
  };
  const opts = webPublish.hubSourceOptions(devStatus);
  assert.equal(opts.length, 3);
  assert.equal(opts[2].source, 'web-dev');
  assert.equal(opts[2].enabled, false);
  assert.equal(webPublish.hubShortCommit('0123456789abcdef'), '0123456789ab');
  assert.deepEqual(webPublish.buildHubCheckPayload('web-dev'), { preview: true });
  assert.equal(webPublish.parseHubDevelopmentProgress(devStatus)?.percent, 55);
});

// ============================================================================
// 6. UI, Wiring, Line Budget, Design Tokens & 4-Locale Parity Guards
// ============================================================================

test('Wave 40D UI integration guards, Index.ets < 7450 line budget, zero hex/JSON.stringify ForEach, and 4-locale parity', () => {
  const indexSrc = readEts('pages/Index.ets');
  const indexLines = indexSrc.split('\n').length;
  assert.ok(indexLines < 7450, `Index.ets expected < 7450 lines, got ${indexLines}`);

  // Health inside More (#25353): present in arrangedSpaces ('drawer' | 'wide' | 'rail') while keeping compact drawer back-stack behavior
  assert.match(indexSrc, /arrangedSpaces\(context: 'drawer' \| 'wide' \| 'rail'\)[\s\S]*?'health'/);
  assert.match(indexSrc, /if\s*\(name === 'resources' && param === 'health' && !this\.wide\(\)\) return tr\('phone_drawer_health'\)/);

  // Demo Banner Layout (#25367 / #25421): sits in Column above activeRecordingWorkspaceBanner
  assert.match(indexSrc, /DemoModeStrip\(/);
  assert.ok(indexSrc.indexOf('DemoModeStrip(') < indexSrc.indexOf('this.activeRecordingWorkspaceBanner()'));

  // Exact persona://settings/connectors/phone deep-link in ExtensionUI + Index
  const extUISrc = readEts('models/ExtensionUI.ets');
  assert.match(extUISrc, /isPhoneConnectorSettingsLink/);
  assert.match(extUISrc, /kind:\s*'phone_settings'/);
  assert.match(indexSrc, /isPhoneConnectorSettingsLink\(address\)/);
  assert.match(indexSrc, /effect\.kind === 'phone_settings'/);

  // Speech Setup on Call without voice service (#24461)
  const deviceSrc = readEts('components/DevicePage.ets');
  assert.match(deviceSrc, /SpeechSetupSheet/);
  assert.match(deviceSrc, /voiceCallsOffer/);

  // Zero hex literals and zero JSON.stringify inside ForEach keys in all Wave 40D new/modified UI files
  const guardedFiles = [
    'components/HomeTerminalPage.ets',
    'components/RemovalActions.ets',
    'components/AgentSharingSheet.ets',
    'components/WebPublishPage.ets',
    'components/ArchivedConversationsSheet.ets',
    'components/AssistantDetailPage.ets',
    'components/IntegrationsV2Page.ets',
    'components/TerminalsSheet.ets',
    'components/SpacesSheet.ets',
    'components/PhoneBackgroundActivity.ets',
    'components/AdminWorkspacePage.ets',
    'pages/Index.ets'
  ];
  for (const rel of guardedFiles) {
    const src = readEts(rel);
    const lines = src.split('\n');
    for (let i = 0; i < lines.length; i++) {
      assert.equal(/['"`]#[0-9a-fA-F]{3,8}\b['"`]/.test(lines[i]), false, `Hex color literal forbidden in ${rel}:${i + 1}`);
      if (lines[i].includes('ForEach') && lines[i].includes('JSON.stringify')) {
        assert.fail(`JSON.stringify inside ForEach key forbidden in ${rel}:${i + 1}`);
      }
    }
  }

  // 4-locale parity on wave40_terminal_removals.json
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const parsedMaps = locales.map((loc) => {
    const raw = readFileSync(new URL(`${loc}/element/wave40_terminal_removals.json`, resRoot), 'utf8');
    const doc = JSON.parse(raw);
    assert.ok(Array.isArray(doc.string) && doc.string.length > 0, `Expected strings in ${loc}`);
    return new Map(doc.string.map((entry) => [entry.name, entry.value]));
  });
  const baseKeys = Array.from(parsedMaps[0].keys());
  for (let i = 1; i < parsedMaps.length; i++) {
    assert.deepEqual(Array.from(parsedMaps[i].keys()), baseKeys, `Key mismatch in ${locales[i]}`);
    for (const k of baseKeys) {
      assert.ok(parsedMaps[i].get(k) && parsedMaps[i].get(k).trim().length > 0, `Empty translation ${k} in ${locales[i]}`);
    }
  }
});
