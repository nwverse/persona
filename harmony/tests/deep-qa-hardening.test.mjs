import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = fs.readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

import { summaryEnvelopeItem } from '../entry/src/main/ets/core/PinnedProgressModel.ts';
import { plainPreview } from '../entry/src/main/ets/core/AgentRowPreview.ts';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const etsRoot = path.resolve(__dirname, '../entry/src/main/ets');

test('summaryEnvelopeItem is null-safe when summaryProgressView transitions to null during ArkUI V2 teardown', () => {
  const fromNull = summaryEnvelopeItem(null);
  assert.equal(fromNull.id, '');
  assert.equal(fromNull.kind, 'view');
  assert.deepEqual(fromNull.body, { view: {} });

  const fromUndef = summaryEnvelopeItem(undefined);
  assert.equal(fromUndef.id, '');
  assert.equal(fromUndef.kind, 'view');

  const traySrc = fs.readFileSync(path.join(etsRoot, 'components/AssistantTrayPanel.ets'), 'utf8');
  assert.doesNotMatch(traySrc, /summaryEnvelopeItem\(this\.summaryProgressView\(\)!\)/);
  assert.doesNotMatch(traySrc, /this\.summaryProgressView\(\)!\.id/);
  assert.doesNotMatch(traySrc, /this\.summaryProgressView\(\)!\.status/);
  assert.doesNotMatch(traySrc, /parseAcceptanceRecheck\(todo\)!\.queued/);
});

test('plainPreview strips Markdown emphasis, code spans, and Markdown table dividers/pipes while preserving shell pipes', () => {
  assert.equal(
    plainPreview('已完成 **`internal-code-bench/vmp-v0-build`** 校验'),
    '已完成 internal-code-bench/vmp-v0-build 校验'
  );
  assert.equal(
    plainPreview('| Item | Status |\n|---|---|\n| **Build** | `green` |'),
    'Item · Status Build · green'
  );
  assert.equal(
    plainPreview('Run `ps aux | grep node` now'),
    'Run ps aux | grep node now'
  );

  const catalogSrc = fs.readFileSync(path.join(etsRoot, 'models/ProjectCatalog.ets'), 'utf8');
  assert.match(catalogSrc, /plainPreview\(\(Wire\.text\(data,'last_text'\) \|\| row\.detail\)\.trim\(\)\)/);
});

test('InboxWorkspacePage eliminates O(N^2) focusedInboxId listView recomputation and caches filter/folder bars', () => {
  const pageSrc = fs.readFileSync(path.join(etsRoot, 'components/InboxWorkspacePage.ets'), 'utf8');
  assert.match(pageSrc, /private visibleInboxRows\(\): ResourceRow\[\] \{\s*return this\.cachedVisibleInboxRows;/);
  assert.match(pageSrc, /if \(this\.focusedRowIndex < 0 \|\| this\.focusedRowIndex >= this\.cachedVisibleInboxRows\.length\) return '';/);
  assert.match(pageSrc, /ForEach\(this\.cachedChannelOptions,/);
  assert.match(pageSrc, /ForEach\(this\.cachedFolderTreeNodes,/);
});

test('HubTransport pools rcp.Session for regular HTTP requests and uses per-request pin validation state', () => {
  const src = fs.readFileSync(path.join(etsRoot, 'platform/HubTransport.ets'), 'utf8');
  assert.match(src, /acquirePooledHttpSession\(\): rcp\.Session/);
  assert.match(src, /let requestPinValidation = 'not_called'/);
  assert.match(src, /const useDedicated = dedicatedSession \|\| !!binaryOptions/);
});

test('ClientConnectionController + ClientSessionStore throttle background item/feed events and interaction polling', () => {
  const connSrc = fs.readFileSync(path.join(etsRoot, 'models/ClientConnectionController.ets'), 'utf8');
  assert.match(connSrc, /'item','items','task_plan','assistant_feed'/);
  assert.match(connSrc, /markInteractionsRefreshDirty\(\)/);

  const storeSrc = fs.readFileSync(path.join(etsRoot, 'models/ClientSessionStore.ets'), 'utf8');
  assert.match(storeSrc, /const minIntervalMs = this\.backgroundBurstCount >= 6 \? 5000 : this\.backgroundBurstCount >= 3 \? 2500 : 800;/);
  assert.match(storeSrc, /interactionsRefreshDirty/);
  assert.doesNotMatch(storeSrc, /shouldRefreshInbox = !directoryEvent \|\| this\.inboxRefreshDirty \|\| this\.model\.section === 2/);
  assert.doesNotMatch(storeSrc, /shouldRefreshTodo = !directoryEvent \|\| this\.todoRefreshDirty \|\| this\.model\.section === 5/);

  const resSrc = fs.readFileSync(path.join(etsRoot, 'models/ClientResourceController.ets'), 'utf8');
  assert.match(resSrc, /const reconciledInbox = ResourceRow\.reconcile\(this\.model\.inbox, rows\);/);
  assert.match(resSrc, /const reconciledTodos = ResourceRow\.reconcile\(this\.model\.todos, rows\);/);

  const repoSrc = fs.readFileSync(path.join(etsRoot, 'models/HubRepository.ets'), 'utf8');
  assert.match(repoSrc, /path === '\/api\/v1\/inbox' \|\| path\.startsWith\('\/api\/v1\/inbox\?'\)/);
  assert.match(repoSrc, /this\.invalidateInFlightGets\('\/api\/v1\/inbox'\);/);

  const formSrc = fs.readFileSync(path.join(etsRoot, 'components/InteractionDecisionForm.ets'), 'utf8');
  assert.match(formSrc, /shouldShowPlainApprovalSummary\(\): boolean/);
});

test('reconcileBoundRows preserves array identity on unchanged projections and SidebarGroupList/Index/Inbox avoid no-op @Trace storms', async () => {
  const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
  const owner = {};
  const rowA = { id: 'a' };
  const rowB = { id: 'b' };
  const first = reconcileBoundRows([], [rowA, rowB], r => r.id, undefined, owner, '', 's1');
  const second = reconcileBoundRows(first, [rowA, rowB], r => r.id, owner, owner, 's1', 's1');
  assert.equal(second, first, 'unchanged rows in same owner/scope must reuse exact array reference');

  const rowA2 = { id: 'a' };
  const third = reconcileBoundRows(first, [rowA2, rowB], r => r.id, owner, owner, 's1', 's1');
  assert.equal(third, first, 'in-place BoundRow value updates in same order reuse wrapper array');
  assert.equal(third[0].value, rowA2);

  const reordered = reconcileBoundRows(first, [rowB, rowA2], r => r.id, owner, owner, 's1', 's1');
  assert.notEqual(reordered, first, 'reordered rows must emit a new array');
  assert.equal(reordered[0], first[1]);
  assert.equal(reordered[1], first[0]);

  const rescoped = reconcileBoundRows(first, [rowA2, rowB], r => r.id, owner, owner, 's1', 's2');
  assert.notEqual(rescoped, first, 'scope change must allocate fresh BoundRow instances');
  assert.notEqual(rescoped[0], first[0]);

  const sidebarSrc = fs.readFileSync(path.join(etsRoot, 'components/SidebarConversationGroups.ets'), 'utf8');
  assert.match(sidebarSrc, /if \(nextOrder !== this\.orderBindings\) this\.orderBindings = nextOrder;/);
  assert.match(sidebarSrc, /if \(!this\.sameSections\(this\.sections, nextSections\)\) this\.sections = nextSections;/);

  const indexSrc = fs.readFileSync(path.join(etsRoot, 'pages/Index.ets'), 'utf8');
  assert.match(indexSrc, /if \(!this\.sidebarMounted \|\| \(!this\.wide\(\) && !this\.spacesShown && !this\.conversationGroupActions\.editor\)\) return;/);
  assert.match(indexSrc, /!isDeletedConversation\(c\.readData\(\)\)/);

  const inboxPageSrc = fs.readFileSync(path.join(etsRoot, 'components/InboxWorkspacePage.ets'), 'utf8');
  assert.match(inboxPageSrc, /return plainPreview\(row\.detail \|\| Wire\.text\(data,'last_text'\)/);
  assert.match(inboxPageSrc, /scheduleBackgroundRefresh\(\): void/);
  assert.match(inboxPageSrc, /pendingBgRefresh/);

  const traySrc = fs.readFileSync(path.join(etsRoot, 'components/AssistantTrayPanel.ets'), 'utf8');
  assert.match(traySrc, /plainPreview\(entry\.note\)/);

  const overviewSrc = fs.readFileSync(path.join(etsRoot, 'components/OverviewPage.ets'), 'utf8');
  assert.match(overviewSrc, /item\.summary\.trim\(\)\.toLowerCase\(\) !== 'ungrouped'/);
});

test('OverviewPage removes ArkUI V2 by-value @Builder traps so summary pills, KB, calendar, digest, and attention stay reactive', () => {
  const src = fs.readFileSync(path.join(etsRoot, 'components/OverviewPage.ets'), 'utf8');
  assert.doesNotMatch(src, /@Builder knowledgeTileCard\(kb:/);
  assert.doesNotMatch(src, /@Builder calendarTileCard\(nextEvent:/);
  assert.match(src, /ForEach\(this\.overview\.digest \? \[this\.overview\.digest\] : \[\], \(digest: OverviewDigestData\)/);
  assert.doesNotMatch(src, /@Builder attentionCardInner\(attention:/);
  assert.match(src, /@Builder summaryPill\(label: \(\) => string, accent: \(\) => boolean/);
});

test('AssistantApprovalCard handles notice and inbox_suggestion kinds without drawing a grey Activity unavailable box', () => {
  const src = fs.readFileSync(path.join(etsRoot, 'components/AssistantApprovalCard.ets'), 'utf8');
  assert.match(src, /Wire\.text\(item, 'kind'\) === 'notice'/);
  assert.match(src, /Wire\.text\(item, 'kind'\) === 'inbox_suggestion'/);
  assert.doesNotMatch(src, /tr\('assistant_feed_unsupported_activity'\)/);
});

test('ExtensionPage aligns short extension views to TopStart and IndexRouteHelpers preserves computer-link and TLS pin mismatch errors', () => {
  const extSrc = fs.readFileSync(path.join(etsRoot, 'components/ExtensionPage.ets'), 'utf8');
  assert.match(extSrc, /\.align\(Alignment\.TopStart\)\.scrollBar\(BarState\.Auto\)/);

  const helperSrc = fs.readFileSync(path.join(etsRoot, 'pages/IndexRouteHelpers.ets'), 'utf8');
  assert.match(helperSrc, /name === 'phone_pair_computer_link'/);
  assert.match(helperSrc, /'hub_identity_mismatch', 'hub_pin_mismatch', 'tls_pin_mismatch'/);
  assert.match(helperSrc, /errorKey: 'hub_identity_error'/);

  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const raw = fs.readFileSync(path.resolve(__dirname, `../entry/src/main/resources/${loc}/element/phone_pairing_form.json`), 'utf8');
    const parsed = JSON.parse(raw);
    assert.ok(parsed.string.some(e => e.name === 'hub_identity_error' && e.value.trim().length > 0), `missing hub_identity_error in ${loc}`);
  }

  const transportSrc = fs.readFileSync(path.join(etsRoot, 'platform/HubTransport.ets'), 'utf8');
  assert.match(transportSrc, /pooledSessionActive: Map<rcp\.Session, number>/);
  assert.match(transportSrc, /releasePooledHttpSession\(session, overLimit \|\| sessionFailed\)/);
});

test('iOS UI parity: truncated markdown links stripped, knowledge chips unclipped, settings scope banner unique, feed cards rounded', async () => {
  const { plainPreview } = await import('../entry/src/main/ets/core/AgentRowPreview.ts');
  assert.equal(
    plainPreview('已在指定目录完成交付。 - watch.py - README.md - [DONE.json](</workspace/example/foo'),
    '已在指定目录完成交付。 - watch.py - README.md - DONE.json'
  );
  assert.equal(plainPreview('[spec.md](https://example.com/spec) and [bar.ts](/tmp/bar'), 'spec.md and bar.ts');

  const kbSrc = fs.readFileSync(path.join(etsRoot, 'components/KnowledgeWorkspacePage.ets'), 'utf8');
  assert.doesNotMatch(kbSrc, /\.width\(this\.kindLabelWidths\.get\(kind\)\)/);

  const healthTodaySrc = fs.readFileSync(path.join(etsRoot, 'components/HealthToday.ets'), 'utf8');
  assert.doesNotMatch(healthTodaySrc, /\.width\(this\.goalWidth\(this\.goal\(kind\)\)\)/);

  const settingsV2Src = fs.readFileSync(path.join(etsRoot, 'components/SettingsV2View.ets'), 'utf8');
  assert.match(settingsV2Src, /section\.group\.assistantScoped && section\.group\.id === this\.firstScopedGroupId\(\)/);
  assert.match(settingsV2Src, /case 'general': return Colors\.needsWash;/);
  assert.match(settingsV2Src, /case 'appearance': return Colors\.aiWash;/);

  const approvalCardSrc = fs.readFileSync(path.join(etsRoot, 'components/AssistantApprovalCard.ets'), 'utf8');
  assert.doesNotMatch(approvalCardSrc, /\$r\('sys\.color\.comp_background_tertiary'\)/);

  const topStripSrc = fs.readFileSync(path.join(etsRoot, 'components/ComposerTopStrip.ets'), 'utf8');
  assert.match(topStripSrc, /if \(this\.relayKey\) \{\s+this\.relayAction\(\)/);

  const phoneStyleSrc = fs.readFileSync(path.join(etsRoot, 'design/PhoneStyle.ets'), 'utf8');
  assert.match(phoneStyleSrc, /static cardBorder\(dark: boolean\): ResourceColor \{[\s\S]*return Colors\.styleEdge \|\| \(dark \? Colors\.divider : Colors\.hairlineGlass\);\s*\}/);

  const overviewSrc = fs.readFileSync(path.join(etsRoot, 'components/OverviewPage.ets'), 'utf8');
  assert.match(overviewSrc, /\.scrollBar\(BarState\.Off\)\s*\.backgroundColor\(Colors\.grouped\)/);
  assert.doesNotMatch(overviewSrc, /Colors\.sheetCard/);
  assert.doesNotMatch(overviewSrc, /books_vertical_fill/);

  const resourcesSrc = fs.readFileSync(path.join(etsRoot, 'components/ResourcesPage.ets'), 'utf8');
  assert.match(resourcesSrc, /\.backgroundColor\(Colors\.grouped\)/);
  assert.match(resourcesSrc, /this\.resources\.section === 'usage' \? Colors\.selection : Colors\.surface/);
  assert.match(resourcesSrc, /this\.env\.dark \? Colors\.sheetCard : Colors\.surface/);

  const darkPalette = JSON.parse(fs.readFileSync(path.join(etsRoot, '../resources/dark/element/color.json'), 'utf8'));
  assert.equal(darkPalette.color.find((c) => c.name === 'persona_canvas')?.value, '#000000');

  const transcriptSrc = fs.readFileSync(path.join(etsRoot, 'components/ConversationTranscriptList.ets'), 'utf8');
  assert.doesNotMatch(transcriptSrc, /dockOnly:\s*true/);

  const adapterSrc = fs.readFileSync(path.join(etsRoot, 'core/AgentListAdapter.ts'), 'utf8');
  assert.match(adapterSrc, /const rowDigests: string\[\] = new Array<string>\(rowRawJson\.length\)/);

  const indexSrc = fs.readFileSync(path.join(etsRoot, 'pages/Index.ets'), 'utf8');
  const compactPlacesBody = indexSrc.slice(indexSrc.indexOf('@Builder compactPlaces()'), indexSrc.indexOf('private compactHeaderUsesCanvas()'));
  assert.match(compactPlacesBody, /Stack\(\{\s*alignContent:\s*Alignment\.Center\s*\}\)/);
  assert.doesNotMatch(compactPlacesBody, /this\.quickPaletteButton\(/);
  assert.match(indexSrc, /id\('shell\.quick\.palette'\)/);

  const sheetHostsSrc = fs.readFileSync(path.join(etsRoot, 'pages/IndexSheetHosts.ets'), 'utf8');
  assert.match(sheetHostsSrc, /if \(kind === 'overview'\) return \$r\('sys\.symbol\.sun_max'\);/);
  assert.match(sheetHostsSrc, /if \(kind === 'knowledge'\) return \$r\('sys\.symbol\.book'\);/);

  const subagentCardsSrc = fs.readFileSync(path.join(etsRoot, 'components/WorkflowSubagentCards.ets'), 'utf8');
  assert.match(subagentCardsSrc, /plainPreview\(this\.card\.lastText\)/);
  assert.match(subagentCardsSrc, /readableCardTitle\(/);
});

test('Batch B (waves 126-131): readable subagent titles, top scrim, dual tab fades, grouped identity, code canvas & tray gutters', async () => {
  const { isOpaqueSlugTitle, readableCardTitle } = await import('../entry/src/main/ets/core/AgentRowPreview.ts');
  assert.equal(isOpaqueSlugTitle('agk-eaejlps9jlcfwrck8to9pm-uebaifer372ov-p-5dxu'), true);
  assert.equal(isOpaqueSlugTitle('550e8400-e29b-41d4-a716-446655440000'), true);
  assert.equal(isOpaqueSlugTitle('Fix Bazel cache'), false);
  assert.equal(isOpaqueSlugTitle('cargo-ohos#6'), false);
  assert.equal(isOpaqueSlugTitle('fix-oauth-refresh-v2'), false);
  assert.equal(isOpaqueSlugTitle('feat-wave126-tab-fade'), false);
  assert.equal(isOpaqueSlugTitle('release-2026-12-patch'), false);
  assert.equal(isOpaqueSlugTitle('CVE-2026-12345-audit'), false);
  const promoted = readableCardTitle(
    'agk-eaejlps9jlcfwrck8to9pm-uebaifer372ov-p-5dxu',
    '**已交付**可复制的离线验收工具。',
    'Subagent task'
  );
  assert.equal(promoted.title, '已交付可复制的离线验收工具。');
  assert.equal(promoted.usedPreview, true);
  const emptyFallback = readableCardTitle('agk-eaejlps9jlcfwrck8to9pm-uebaifer372ov-p-5dxu', '```', 'Subagent task');
  assert.equal(emptyFallback.title, 'Subagent task');
  assert.equal(emptyFallback.usedPreview, false);
  const human = readableCardTitle('Workflow Prompt Generator', 'Details', 'Subagent task');
  assert.equal(human.title, 'Workflow Prompt Generator');
  assert.equal(human.usedPreview, false);

  const tabsSrc = fs.readFileSync(path.join(etsRoot, 'components/SessionSpaceTabs.ets'), 'utf8');
  assert.match(tabsSrc, /canFadeLeading/);
  assert.match(tabsSrc, /colors:\s*\[\[Colors\.canvas,\s*0\],\s*\[Colors\.canvasFogStart,\s*1\]\]/);

  const transcriptSrc = fs.readFileSync(path.join(etsRoot, 'components/ConversationTranscriptList.ets'), 'utf8');
  assert.match(transcriptSrc, /\.position\(\{\s*x:\s*0,\s*y:\s*0\s*\}\)/);

  const codeSrc = fs.readFileSync(path.join(etsRoot, 'components/ConversationCode.ets'), 'utf8');
  assert.match(codeSrc, /\.backgroundColor\(Colors\.codeCanvas\)/);
  assert.match(codeSrc, /\.scrollBar\(BarState\.Off\)/);

  const gaugeSrc = fs.readFileSync(path.join(etsRoot, 'components/ContextUsageGauge.ets'), 'utf8');
  assert.match(gaugeSrc, /\.backgroundColor\(Colors\.divider\)/);

  const approvalSrc = fs.readFileSync(path.join(etsRoot, 'components/AssistantApprovalCard.ets'), 'utf8');
  assert.match(approvalSrc, /reviewVerdictGlyph\(/);
  assert.match(approvalSrc, /reviewVerdictWash\(/);

  const traySrc = fs.readFileSync(path.join(etsRoot, 'components/AssistantTrayPanel.ets'), 'utf8');
  assert.match(traySrc, /\.padding\(\{\s*left:\s*Tokens\.page,\s*right:\s*Tokens\.page,\s*top:\s*8,\s*bottom:\s*8\s*\}\)/);
});

test('Batch C (waves 132-137): subtasks footer row, neutral source pills, digest urgency tints, resources clearance & dark segmented tracks', () => {
  const familySrc = fs.readFileSync(path.join(etsRoot, 'components/AgentFamilyLine.ets'), 'utf8');
  assert.doesNotMatch(familySrc, /maxWidth:\s*'36%'/);
  assert.match(familySrc, /this\.content\(false\)/);

  const placeSrc = fs.readFileSync(path.join(etsRoot, 'components/ProjectAgentPlaceLine.ets'), 'utf8');
  assert.match(placeSrc, /isOpaqueSlugTitle\(/);
  assert.doesNotMatch(placeSrc, /Colors\.aiWash/);

  const navHostSrc = fs.readFileSync(path.join(etsRoot, 'components/ShellNavigationHost.ets'), 'utf8');
  assert.match(navHostSrc, /\.stroke\(Colors\.phoneDrawerSurface\)/);

  const overviewSrc = fs.readFileSync(path.join(etsRoot, 'components/OverviewPage.ets'), 'utf8');
  assert.match(overviewSrc, /digestUrgencyLevel\(/);
  assert.match(overviewSrc, /Colors\.dangerWash/);
  assert.match(overviewSrc, /Colors\.workingWash/);

  const resourcesSrc = fs.readFileSync(path.join(etsRoot, 'components/ResourcesPage.ets'), 'utf8');
  assert.match(resourcesSrc, /top:\s*28/);
  assert.match(resourcesSrc, /stateEffect:\s*false/);

  const usageSrc = fs.readFileSync(path.join(etsRoot, 'components/TokenUsageSheet.ets'), 'utf8');
  assert.match(usageSrc, /Colors\.pairSegmentActive/);
  assert.match(usageSrc, /Colors\.pairSegmentTrack/);

  const darkPalette = JSON.parse(fs.readFileSync(path.join(etsRoot, '../resources/dark/element/color.json'), 'utf8'));
  assert.equal(darkPalette.color.find((c) => c.name === 'persona_pair_segment_active')?.value, '#63636A');
  assert.equal(darkPalette.color.find((c) => c.name === 'persona_phone_drawer_surface_transparent')?.value, '#00171717');

  const allChatsSrc = fs.readFileSync(path.join(etsRoot, 'components/PhoneAllChats.ets'), 'utf8');
  assert.match(allChatsSrc, /\.scrollBar\(BarState\.Off\)/);
});

test('Batch D (waves 138-143): inbox/health bottom scrims, todo dark contrast, knowledge trash moved & P0 crimson, schedule ellipsis & tag fades', () => {
  const inboxSrc = fs.readFileSync(path.join(etsRoot, 'components/InboxWorkspacePage.ets'), 'utf8');
  assert.match(inboxSrc, /inbox\.bottom\.scrim/);
  assert.match(inboxSrc, /inbox\.detail\.actions/);
  assert.match(inboxSrc, /\.contentEndOffset\(this\.workspace\.selecting \? 132 : 28\)/);

  const filterPalette = JSON.parse(fs.readFileSync(path.join(etsRoot, '../resources/dark/element/phone_filter_colors.json'), 'utf8'));
  assert.equal(filterPalette.color.find((c) => c.name === 'phone_filter_fill')?.value, '#223B58');

  const darkPalette = JSON.parse(fs.readFileSync(path.join(etsRoot, '../resources/dark/element/color.json'), 'utf8'));
  assert.equal(darkPalette.color.find((c) => c.name === 'persona_health_water_wash')?.value, '#44719BFF');
  assert.equal(darkPalette.color.find((c) => c.name === 'persona_health_protein_wash')?.value, '#44F6B650');

  const kbSrc = fs.readFileSync(path.join(etsRoot, 'components/KnowledgeWorkspacePage.ets'), 'utf8');
  assert.match(kbSrc, /EdgeFadeScroller\(\{\s*fadeColor:\s*Colors\.grouped,\s*fadeEdgeVp:\s*32,\s*identity:\s*'knowledge\.kinds'\s*\}\)/);
  assert.match(kbSrc, /this\.entry\.priority === 'P0' && tone === 'attention' \? Colors\.danger/);
  assert.match(kbSrc, /\.contentEndOffset\(36\)/);

  const schedTagsSrc = fs.readFileSync(path.join(etsRoot, 'components/ScheduleTags.ets'), 'utf8');
  assert.match(schedTagsSrc, /EdgeFadeScroller\(\{\s*fadeColor:\s*Colors\.grouped,\s*fadeEdgeVp:\s*28,\s*identity:\s*'schedule\.tags\.scroll'\s*\}\)/);

  const healthSrc = fs.readFileSync(path.join(etsRoot, 'components/HealthWorkspacePage.ets'), 'utf8');
  assert.match(healthSrc, /health\.composer\.scrim/);
  assert.match(healthSrc, /SymbolGlyph\(Symbols\.expand\)/);
});

test('Batch E (waves 144-150): iOS settings chrome & borderless icons, pairing row header, foldable 1.35x fontScale hardening', () => {
  const phoneStyleSrc = fs.readFileSync(path.join(etsRoot, 'design/PhoneStyle.ets'), 'utf8');
  assert.match(phoneStyleSrc, /@Param elevated: boolean = false/);
  assert.match(phoneStyleSrc, /this\.elevated \? Colors\.sheetControl/);

  const settingsV2Src = fs.readFileSync(path.join(etsRoot, 'components/SettingsV2View.ets'), 'utf8');
  assert.match(settingsV2Src, /\.backgroundColor\(Colors\.action\)/);
  assert.match(settingsV2Src, /Colors\.styleID === 'beautiful' \? categoryWash\(cat\.id\) : Color\.Transparent/);
  assert.match(settingsV2Src, /\.contentEndOffset\(36\)/);

  const pairFormSrc = fs.readFileSync(path.join(etsRoot, 'components/PhonePairingForm.ets'), 'utf8');
  assert.match(pairFormSrc, /@Builder\s+header\(\) \{\s*Row\(\{ space: Tokens\.spaceS \}\)/);
  assert.match(pairFormSrc, /\.scrollBar\(BarState\.Off\)/);

  const foldSrc = fs.readFileSync(path.join(etsRoot, 'components/FoldInspectorPanel.ets'), 'utf8');
  assert.match(foldSrc, /this\.showShortcutHints && !this\.isCompactPane && this\.env\.fontScale < 1\.3/);

  const paletteSrc = fs.readFileSync(path.join(etsRoot, 'components/QuickCommandSheet.ets'), 'utf8');
  assert.match(paletteSrc, /quick\.palette\.hint/);
});
