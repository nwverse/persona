import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/EngineSwitch.ts') && specifier === './WireCompatibility') {
      return { url: new URL('./WireCompatibility.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ModelFallback.ts') && specifier === './EngineSwitch') {
      return { url: new URL('./EngineSwitch.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function readResource(locale, file) {
  return JSON.parse(readFileSync(resolve(resRoot, locale, 'element', file), 'utf8'));
}

const pinnedModel = await import('../entry/src/main/ets/core/PinnedProgressModel.ts');
const diagnostics = await import('../entry/src/main/ets/core/ChatDiagnostics.ts');
const pictureLayout = await import('../entry/src/main/ets/core/MessagePictureLayout.ts');
const disclosureModel = await import('../entry/src/main/ets/core/DisclosureModel.ts');
const pastePrompt = await import('../entry/src/main/ets/core/ComposerPastePrompt.ts');
const engineSwitch = await import('../entry/src/main/ets/core/EngineSwitch.ts');
const modelFallback = await import('../entry/src/main/ets/core/ModelFallback.ts');
const markdownCore = await import('../entry/src/main/ets/core/Markdown.ts');
const htmlCardCore = await import('../entry/src/main/ets/core/AssistantHTMLCard.ts');

test('1. Pinned Progress Card & Carryover: pin uniqueness, counts, needs_look, task ordering, and handover tasks', () => {
  const counts = pinnedModel.parsePinnedViewCounts([
    { label: 'Your call', count: 2, color: 'accent' },
    { label: 'No reply', count: 1, color: 'caution' },
    { label: 'Ignored zero', count: 0, color: 'muted' },
    { label: 'Done', count: 4, color: 'positive' },
    { label: 'To sort', count: 3, color: 'accent' },
    { label: 'Overflow ignored', count: 9, color: 'muted' }
  ]);
  assert.deepEqual(counts, [
    { label: 'Your call', count: 2, color: 'accent' },
    { label: 'No reply', count: 1, color: 'caution' },
    { label: 'Done', count: 4, color: 'positive' },
    { label: 'To sort', count: 3, color: 'accent' }
  ]);

  const unorderedSections = [
    { id: 'done', title: 'Done', items: [{ id: 'd1' }] },
    { id: 'in_progress', title: 'In progress', items: [{ id: 'w1' }] },
    { id: 'needs_you', title: 'Your call', items: [{ id: 'n1' }] }
  ];
  const ordered = pinnedModel.orderTaskViewSections(unorderedSections);
  assert.deepEqual(ordered.map((s) => s.id), ['needs_you', 'in_progress', 'done']);

  const firstViews = pinnedModel.mergePinnedAwareViews({}, {
    'view_progress_1': {
      id: 'view_progress_1',
      conversation: 'conv-main',
      version: 1,
      pin: 'top',
      needs_look: true,
      title: 'While you were away',
      status: 'Updated 18:38',
      counts: [{ label: 'Your call', count: 1, color: 'accent' }],
      sections: unorderedSections
    }
  }, 'conv-main');

  const top1 = pinnedModel.selectPinnedTopView(firstViews, 'conv-main');
  assert.ok(top1);
  assert.equal(top1.id, 'view_progress_1');
  assert.equal(top1.needsLook, true);
  assert.deepEqual(top1.sections.map((s) => s.id), ['needs_you', 'in_progress', 'done']);

  // Newer view taking pin='top' clears pin from previous top card.
  const secondViews = pinnedModel.mergePinnedAwareViews(firstViews, {
    'view_progress_2': {
      id: 'view_progress_2',
      conversation: 'conv-main',
      version: 1,
      pin: 'top',
      needs_look: false,
      title: 'While you were away',
      status: 'Updated 19:00',
      counts: [{ label: 'Done', count: 2, color: 'positive' }],
      sections: []
    }
  }, 'conv-main');
  assert.equal(secondViews['view_progress_1'].pin, undefined);
  const top2 = pinnedModel.selectPinnedTopView(secondViews, 'conv-main');
  assert.equal(top2?.id, 'view_progress_2');
  assert.equal(top2?.needsLook, false);
  assert.equal(pinnedModel.selectPinnedTopView(secondViews, 'conv-main', ['view_progress_2']), null);

  // Carryover 'task' items marked reason='handover' are recognized & projected cleanly.
  const handoverItem = {
    id: 'feed-carry-1',
    kind: 'task',
    ref: 'todo-42',
    reason: 'handover',
    body: { title: 'Fix login redirect', wake: 'active', reason: 'handover' }
  };
  assert.equal(pinnedModel.isHandoverTaskFeedItem(handoverItem), true);
  assert.equal(pinnedModel.isHandoverTaskFeedItem({ id: 'feed-normal', kind: 'task', ref: 'todo-99' }), false);

  const summary = pinnedModel.projectCarryoverTask(handoverItem, [
    {
      id: 'todo-42',
      title: 'Fix login redirect flow',
      needs_you: true,
      agents: [{ machine_id: 'mac-1', session_id: 'sess-7', title: 'Auth Worker' }]
    }
  ]);
  assert.equal(summary.title, 'Fix login redirect flow');
  assert.equal(summary.status, 'needs_you');
  assert.equal(summary.machineId, 'mac-1');
  assert.equal(summary.sessionId, 'sess-7');

  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /isHandoverTaskFeedItem\(item\)/);
  assert.match(convSrc, /PinnedProgressCard\(/);
  const feedSrc = readEts('models/AssistantFeed.ets');
  assert.match(feedSrc, /markPinnedCardOpened\(/);
  assert.match(feedSrc, /pinnedTopView\(/);
  const cardsSrc = readEts('components/AssistantCards.ets');
  assert.match(cardsSrc, /taskCarryover\(/);
});

test('2. One Reply Cost Card: multi-model shares, catalog list pricing, cache hit ring metrics, low-cache tip, Persona vs Agent', () => {
  // Existing flat format remains backwards-compatible
  const flat = diagnostics.parseReplyTokenUsage({ in: 1200, out: 350, cache_read: 4800, cache_write: 400 });
  assert.ok(flat);
  assert.equal(flat.total, 6750);
  assert.equal(flat.hitRatePercent, 75);
  assert.equal(flat.compactLabel, '6.75K tok · 350 out · 75% cache');

  // Multi-model array with duplicate subagent report IDs + catalog prices
  const multi = diagnostics.parseReplyTokenUsage({
    duration_ms: 4250,
    entries: [
      { id: 'sub-1', model: 'anthropic/claude-opus-4-5-20251101', in: 10000, out: 1500, cache_read: 50000, cache_write: 2000 },
      { id: 'sub-1', model: 'anthropic/claude-opus-4-5-20251101', in: 12000, out: 1500, cache_read: 50000, cache_write: 2000 },
      { model: 'claude-haiku-4-5', in: 8000, out: 500, cache_read: 2000, cache_write: 0 }
    ]
  });
  assert.ok(multi);
  assert.equal(multi.models.length, 2);
  assert.equal(multi.input, 20000);
  assert.equal(multi.lowCache, false);

  const prices = diagnostics.parseCatalogPricesResponse({
    models: [
      { id: 'claude-opus-4-5', price: { input: 5, output: 25, cache_read: 0.5, cache_write: 6.25 } },
      { id: 'claude-haiku-4-5', price: { input: 1, output: 5, cache_read: 0.1, cache_write: 1.25 } }
    ]
  });
  const personaVm = diagnostics.buildReplyCostViewModel(multi, {
    isPersonaReply: true,
    durationMs: 4250,
    catalogPrices: prices
  });
  assert.equal(personaVm.isEstimate, true);
  assert.equal(personaVm.modelCosts.length, 2);
  assert.ok(personaVm.totalCostLabel && personaVm.totalCostLabel.startsWith('$'));
  assert.equal(personaVm.durationLabel, '4s');
  assert.equal(personaVm.segments.length, 4);

  const agentVm = diagnostics.buildReplyCostViewModel(multi, {
    isPersonaReply: false,
    catalogPrices: prices
  });
  assert.equal(agentVm.isEstimate, false);
  assert.equal(agentVm.totalCostLabel, personaVm.totalCostLabel);

  const mockT = (k) => k === 'reply_cost_approx_footer' ? '≈ {amount}' : k === 'reply_cost_worth_footer' ? 'Worth {amount}' : k;
  assert.match(diagnostics.replyUsageFooterLabel(multi, true, mockT, prices), /^≈ \$/);
  assert.match(diagnostics.replyUsageFooterLabel(multi, false, mockT, prices), /^Worth \$/);

  // Low-cache warning triggers above 50,000 prompt tokens and < 20% cache hits (non-first round)
  const missedCache = diagnostics.parseReplyTokenUsage({
    models: [{ model: 'claude-sonnet-4-5', in: 55000, out: 1000, cache_read: 5000, cache_write: 0 }]
  });
  assert.equal(missedCache?.lowCache, true);
  const firstRoundMissed = diagnostics.parseReplyTokenUsage({
    first: true,
    models: [{ model: 'claude-sonnet-4-5', in: 55000, out: 1000, cache_read: 5000, cache_write: 0 }]
  });
  assert.equal(firstRoundMissed?.lowCache, false);

  // Unpriced model reports null totalCostLabel (shows usage only)
  const noPriceVm = diagnostics.buildReplyCostViewModel(missedCache, { isPersonaReply: true });
  assert.equal(noPriceVm.totalCostLabel, null);

  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /ReplyCostSheet\(/);
  assert.match(convSrc, /openReplyCost\(message\)/);
  assert.match(convSrc, /\.bindSheet\(\$\$this\.replyCostSheetOpen/);
});

test('3. Grouped Message Pictures Block: 1 aspect-preserving <=240vp, fuller-row grids 2..9, 3vp seams, +N past 9', () => {
  assert.deepEqual(pictureLayout.pictureGridRows(0), []);
  assert.deepEqual(pictureLayout.pictureGridRows(1), [1]);
  assert.deepEqual(pictureLayout.pictureGridRows(2), [2]);
  assert.deepEqual(pictureLayout.pictureGridRows(3), [3]);
  assert.deepEqual(pictureLayout.pictureGridRows(4), [2, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(5), [3, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(6), [3, 3]);
  assert.deepEqual(pictureLayout.pictureGridRows(7), [3, 2, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(8), [3, 3, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(9), [3, 3, 3]);
  assert.deepEqual(pictureLayout.pictureGridRows(14), [3, 3, 3]);

  assert.deepEqual(pictureLayout.lonePictureSize(undefined), { width: 200, height: 200 });
  assert.deepEqual(pictureLayout.lonePictureSize(4), { width: 240, height: 120 }); // clamped to 2:1
  assert.deepEqual(pictureLayout.lonePictureSize(0.2), { width: 120, height: 240 }); // clamped to 1:2

  const five = pictureLayout.computeMessagePictureBlock(5, 1.5, 400);
  assert.equal(five.tiles.length, 5);
  assert.equal(five.more, 0);
  assert.equal(five.tiles[1].x - (five.tiles[0].x + five.tiles[0].width), 3);

  const twelve = pictureLayout.computeMessagePictureBlock(12, 1, 400);
  assert.equal(twelve.tiles.length, 9);
  assert.equal(twelve.more, 4); // 9th tile stands for #9, #10, #11, #12 -> +4

  const blockSrc = readEts('components/MessagePictureBlock.ets');
  const convSrc = readEts('components/Conversation.ets');
  assert.match(blockSrc, /computeMessagePictureBlock/);
  assert.match(convSrc, /MessagePictureBlock\(/);
});

test('4. Unified Disclosure Fold: leading chevron before label, preset wording, and component adoption', () => {
  const en = Object.fromEntries(readResource('base', 'wave38a_chat_polish.json').string.map((e) => [e.name, e.value]));
  const t = (k) => en[k] || k;

  assert.equal(disclosureModel.disclosureLabel({ kind: 'full', open: false }, t), 'Show Full Text');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'full', open: true }, t), 'Show Less');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: false, count: 6, unit: 'items' }, t), 'Show All 6 Items');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: false, count: 12, unit: 'lines' }, t), 'Show All 12 Lines');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: false, count: 5, unit: 'files' }, t), 'Show All 5 Files');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: true, count: 5, unit: 'files' }, t), 'Show Less');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'details', open: false }, t), 'Details');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'details', open: true }, t), 'Hide');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'raw', open: false }, t), 'Original');
  assert.equal(disclosureModel.disclosureChevronAngle(false), 0);
  assert.equal(disclosureModel.disclosureChevronAngle(true), 90);

  const discSrc = readEts('components/Disclosure.ets');
  assert.ok(discSrc.indexOf('DisclosureChevron(') < discSrc.indexOf('Text(this.resolvedLabel())'), 'chevron must precede label');
  assert.match(discSrc, /\.constraintSize\(\{ minHeight: Tokens\.touch/);
  assert.match(discSrc, /\.accessibilityText\(/);

  assert.match(readEts('components/AgentFamilyLine.ets'), /Disclosure\(/);
  assert.match(readEts('components/WorkStepsCard.ets'), /Disclosure\(/);
  assert.match(readEts('components/PhoneBackgroundActivity.ets'), /Disclosure\(/);
  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /DisclosureChevron\(/);
  assert.match(convSrc, /Disclosure\(/);
});

test('5. Inline Composer Paste Prompt & Upstream Refusal Fallback Card + ModelChangeDivider merge', () => {
  // Inline paste prompt activates only when focused, empty draft, and unconsumed
  assert.deepEqual(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: '',
      changeCount: 7,
      consumedChangeCount: 6,
      detectedKind: 'image',
      supportsImagePaste: true
    }),
    { kind: 'image', changeCount: 7, labelKey: 'composer_paste_image' }
  );
  assert.deepEqual(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: '',
      changeCount: 7,
      consumedChangeCount: 6,
      detectedKind: 'text',
      supportsImagePaste: true
    }),
    { kind: 'text', changeCount: 7, labelKey: 'composer_paste_clipboard' }
  );
  assert.equal(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: 'hello',
      changeCount: 7,
      consumedChangeCount: 6,
      detectedKind: 'text',
      supportsImagePaste: true
    }),
    null
  );
  assert.equal(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: '',
      changeCount: 7,
      consumedChangeCount: 7,
      detectedKind: 'image',
      supportsImagePaste: true
    }),
    null
  );
  assert.equal(pastePrompt.inferInlinePasteKindFromMimeTypes(['app/pixelmap']), 'image');
  assert.equal(pastePrompt.inferInlinePasteKindFromMimeTypes(['text/plain']), 'text');

  // Refusal merging on ModelChangeDivider
  const marks = engineSwitch.markModelChanges([
    { id: 'u1', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 0 },
    { id: 'a1', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-opus-4-5', replySeq: 1 },
    { id: 'u2', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 2 },
    { id: 'a2', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-sonnet-4-5', replySeq: 3 },
    {
      id: 'n1',
      role: 'system',
      startsExchange: false,
      inFoldedRound: false,
      isSupervisionOrRecap: false,
      isUserNoticeOrImages: false,
      replyModel: '',
      replySeq: 4,
      refusalFallback: {
        originalModel: 'claude-opus-4-5',
        fallbackModel: 'claude-sonnet-4-5',
        category: 'quota_exhausted',
        subtype: 'model_refusal_fallback'
      }
    }
  ]);
  assert.equal(marks.length, 1);
  assert.equal(marks[0].hasRefusal, true);
  assert.equal(marks[0].refusalCategory, 'quota_exhausted');
  assert.equal(marks[0].mergedNoticeLineId, 'n1');

  // Standalone refusal when no matching exchange divider preceded it suppresses duplicate divider on next reply
  const standalone = engineSwitch.markModelChanges([
    {
      id: 'n-only',
      role: 'system',
      startsExchange: false,
      inFoldedRound: false,
      isSupervisionOrRecap: false,
      isUserNoticeOrImages: false,
      replyModel: '',
      replySeq: 1,
      refusalFallback: {
        originalModel: 'claude-opus-4-5',
        fallbackModel: 'claude-sonnet-4-5',
        category: 'safeguards_refusal',
        subtype: 'model_refusal_fallback'
      }
    },
    { id: 'u-next', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 2 },
    { id: 'a-next', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-sonnet-4-5', replySeq: 3 }
  ]);
  assert.equal(standalone.length, 1);
  assert.equal(standalone[0].hasRefusal, true);
  assert.equal(standalone[0].mergedNoticeLineId, 'n-only');

  const fbView = modelFallback.parseModelFallbackView({
    model_fallback: {
      subtype: 'model_refusal_fallback',
      original_model: 'claude-opus-4-5',
      fallback_model: 'claude-sonnet-4-5',
      category: 'rate_limited',
      explanation: 'Rate limit exceeded'
    },
    model_restore: { state: 'next_start', to: 'claude-opus-4-5' },
    turn_error: '429 rate limited'
  });
  assert.ok(fbView);
  assert.equal(fbView.originalLabel, 'Opus 4.5');
  assert.equal(fbView.fallbackLabel, 'Sonnet 4.5');
  assert.equal(fbView.pending, true);
  assert.equal(fbView.causeKey, 'model_fallback_cause_rate_limited');
  assert.equal(modelFallback.restoreModelPath('mac-1', 'sess/a'), '/api/v1/sessions/mac-1/sess%2Fa/restore-model');
  assert.equal(modelFallback.restoreModelErrorKey('restore_busy'), 'model_fallback_err_busy');

  const overlaySrc = readEts('components/ShellOverlayHost.ets');
  assert.match(overlaySrc, /!this\.clipboardOffer\.inlineComposerFocused/);
  const fallbackSlotSrc = readEts('components/ConversationFallbackSlot.ets');
  assert.match(fallbackSlotSrc, /ModelFallbackCard\(/);
  const pasteSlotSrc = readEts('components/ConversationComposerPasteSlot.ets');
  assert.match(pasteSlotSrc, /chat\.composer\.paste_image/);
  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /ConversationFallbackSlot\(/);
  assert.match(convSrc, /ConversationComposerPasteSlot\(/);
});

test('6. Shortened Verified Inline File Links: filename + line/range + minimal disambiguating parent folders', () => {
  const uniqueMap = markdownCore.shortenFilePathLabels(['/repo/src/utils/format.ts']);
  assert.equal(uniqueMap.get('/repo/src/utils/format.ts'), 'format.ts');

  const collidingMap = markdownCore.shortenFilePathLabels([
    '/repo/src/auth/login.ts',
    '/repo/src/pages/login.ts',
    '/repo/apps/web/auth/login.ts',
    'C:\\work\\a\\config.json',
    'C:\\work\\b\\config.json'
  ]);
  assert.equal(collidingMap.get('/repo/src/auth/login.ts'), 'src/auth/login.ts');
  assert.equal(collidingMap.get('/repo/src/pages/login.ts'), 'pages/login.ts');
  assert.equal(collidingMap.get('/repo/apps/web/auth/login.ts'), 'web/auth/login.ts');
  assert.equal(collidingMap.get('C:\\work\\a\\config.json'), 'a\\config.json');
  assert.equal(collidingMap.get('C:\\work\\b\\config.json'), 'b\\config.json');

  const mdText = 'Check [src/auth/login.ts:42](src/auth/login.ts:42), [src/pages/login.ts#L12-L20](src/pages/login.ts#L12-L20), and [authored link](src/utils/helper.ts).';
  const blocks = markdownCore.parseMarkdown(mdText);
  const shortMap = markdownCore.collectMessageShortFileLabels(blocks, '/repo', false);
  const inlines = blocks[0].inlines.filter((n) => n.kind === 'file');
  assert.equal(inlines.length, 3);
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[0], shortMap, '/repo', false), 'auth/login.ts:42');
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[1], shortMap, '/repo', false), 'pages/login.ts#L12-L20');
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[2], shortMap, '/repo', false), 'authored link');

  // Streaming replies preserve full original labels until settled
  const streamMap = markdownCore.collectMessageShortFileLabels(blocks, '/repo', true);
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[0], streamMap, '/repo', true), 'src/auth/login.ts:42');
  // Unverified links outside workspace root keep full text
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[0], shortMap, '', false), 'src/auth/login.ts:42');

  const mdSrc = readEts('components/MarkdownText.ets');
  assert.match(mdSrc, /collectMessageShortFileLabels/);
  assert.match(mdSrc, /displayFileLabel\(/);
});

test('7. Seamless Tier-1 Bare HTML Wrapper: omits outer card chrome cleanly and keeps HTML_SANDBOX_VERIFIED = false', () => {
  assert.equal(htmlCardCore.HTML_SANDBOX_VERIFIED, false);

  const singleHtmlView = {
    sections: [{ id: 's1', items: [{ type: 'html', html: '<div>chart</div>' }] }]
  };
  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: singleHtmlView,
    intelligentUIV1: true,
    density: 'auto',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false,
    valid: true,
    complete: true
  }), true);

  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: singleHtmlView,
    intelligentUIV1: false,
    density: 'auto',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false
  }), false);

  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: singleHtmlView,
    intelligentUIV1: true,
    density: 'text_only',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false
  }), false);

  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: { sections: [{ id: 's1', items: [{ type: 'html', html: '<p/>' }, { type: 'text', text: 'note' }] }] },
    intelligentUIV1: true,
    density: 'auto',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false
  }), false);

  const viewCardSrc = readEts('components/AssistantViewCard.ets');
  assert.match(viewCardSrc, /usesBareHTMLSurface/);
  assert.match(viewCardSrc, /\.backgroundColor\(Colors\.v35Card\)/);
  assert.match(viewCardSrc, /\.borderRadius\(Tokens\.radiusSheetCard\)/);
  assert.doesNotMatch(viewCardSrc, /\.border\(|\.shadow\(/);
});

test('8. 4-locale wave38a_chat_polish.json parity, zero collisions, zero hex literals, zero chained bindSheet', () => {
  const baseEntries = readResource('base', 'wave38a_chat_polish.json').string;
  const baseKeys = baseEntries.map((e) => e.name);
  assert.ok(baseKeys.length >= 60);
  const placeholders = (text) => Array.from(text.matchAll(/\{[a-zA-Z0-9_]+\}/g)).map((m) => m[0]).sort();

  for (const locale of LOCALES) {
    const entries = readResource(locale, 'wave38a_chat_polish.json').string;
    assert.deepEqual(entries.map((e) => e.name), baseKeys, `key set mismatch for ${locale}`);
    const byName = new Map(entries.map((e) => [e.name, e.value]));
    for (const baseEntry of baseEntries) {
      const val = byName.get(baseEntry.name);
      assert.ok(typeof val === 'string' && val.trim().length > 0, `${locale}.${baseEntry.name} must be non-empty`);
      assert.deepEqual(placeholders(val), placeholders(baseEntry.value), `placeholder parity for ${locale}.${baseEntry.name}`);
      if (locale === 'zh_CN') {
        assert.equal(/[\u3040-\u309f\u30a0-\u30ff]/.test(val), false, `zh_CN.${baseEntry.name} must not contain Japanese kana`);
      }
    }
  }

  // Zero key collisions with all existing element JSON files
  const otherKeys = new Set();
  for (const name of readdirSync(resolve(resRoot, 'base/element'))) {
    if (name === 'wave38a_chat_polish.json' || name === 'color.json' || name === 'float.json' || !name.endsWith('.json')) continue;
    const data = readResource('base', name);
    for (const item of data.string || []) {
      otherKeys.add(item.name);
    }
  }
  const collisions = baseKeys.filter((k) => otherKeys.has(k));
  assert.deepEqual(collisions, [], `Duplicate string keys across element JSONs: ${collisions.join(', ')}`);

  // Design-system hygiene checks across all modified/added Wave 38A UI & core files
  const checkedFiles = [
    'components/Disclosure.ets',
    'components/PinnedProgressCard.ets',
    'components/ReplyCostSheet.ets',
    'components/MessagePictureBlock.ets',
    'components/ModelFallbackCard.ets',
    'components/AgentFamilyLine.ets',
    'components/WorkStepsCard.ets',
    'components/PhoneBackgroundActivity.ets',
    'components/ModelChangeDivider.ets',
    'components/AssistantViewCard.ets',
    'core/DisclosureModel.ts',
    'core/PinnedProgressModel.ts',
    'core/MessagePictureLayout.ts',
    'core/ComposerPastePrompt.ts',
    'core/ModelFallback.ts'
  ];
  for (const rel of checkedFiles) {
    const src = readEts(rel);
    if (rel.endsWith('.ets')) {
      assert.equal(/#[0-9a-fA-F]{6,8}\b/.test(src), false, `No hardcoded hex literals in ${rel}`);
      assert.equal(/,\s*\([^)]*\)\s*=>\s*String\(index\)\s*\)/.test(src), false, `No bare String(index) ForEach key in ${rel}`);
    }
  }
});
