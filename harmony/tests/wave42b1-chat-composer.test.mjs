import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks } from 'node:module';

const TESTS_DIR = dirname(fileURLToPath(import.meta.url));
const HARMONY_ROOT = join(TESTS_DIR, '..');
const ETS_ROOT = join(HARMONY_ROOT, 'entry/src/main/ets');
const RES_ROOT = join(HARMONY_ROOT, 'entry/src/main/resources');

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const replyFileSplit = await import('../entry/src/main/ets/core/ReplyFileSplit.ts');
const markdownMod = await import('../entry/src/main/ets/core/Markdown.ts');
const composerIdentityMod = await import('../entry/src/main/ets/core/ComposerIdentity.ts');
const assistantSwitchLogic = await import('../entry/src/main/ets/core/AssistantModelSwitchLogic.ts');
const talkCapsuleMod = await import('../entry/src/main/ets/core/TalkCapsuleState.ts');
const sideChatMod = await import('../entry/src/main/ets/core/SideChat.ts');
const sentQuotesMod = await import('../entry/src/main/ets/core/SentQuotes.ts');

function readEts(relPath) {
  return readFileSync(join(ETS_ROOT, relPath), 'utf8');
}

function readResJson(locale, file) {
  return JSON.parse(readFileSync(join(RES_ROOT, locale, 'element', file), 'utf8'));
}

// ============================================================================
// 1. #25672 — Reply pictures as thumbnails & fold other files
// ============================================================================

test('#25672 ReplyFileSplit separates up to 8 pictures, demotes failed or unsupported thumbs, and folds 2+ files', () => {
  assert.equal(replyFileSplit.MOST_REPLY_PICTURES, 8);
  assert.equal(replyFileSplit.isReplyPicturePath('/tmp/home.png'), true);
  assert.equal(replyFileSplit.isReplyPicturePath('/w/shot.JPEG'), true);
  assert.equal(replyFileSplit.isReplyPicturePath('~/docs/report.pdf'), false);

  const mixed = replyFileSplit.splitReplyFiles([
    '/w/home.png', '/w/demo.mp4', '/w/shot.JPG', '/w/run.csv', '/w/home.png'
  ]);
  assert.deepEqual(mixed.pictures, ['/w/home.png', '/w/shot.JPG']);
  assert.deepEqual(mixed.files, ['/w/demo.mp4', '/w/run.csv']);
  assert.equal(mixed.count, 2);
  assert.equal(mixed.folds, true);
  assert.equal(replyFileSplit.showsReplyFiles(mixed, false), false);
  assert.equal(replyFileSplit.showsReplyFiles(mixed, true), true);

  // One non-picture file stays inline without folding
  const oneFile = replyFileSplit.splitReplyFiles(['/w/pic.webp', '/w/notes.pdf']);
  assert.equal(oneFile.folds, false);
  assert.equal(replyFileSplit.showsReplyFiles(oneFile, false), true);

  // Max 8 pictures; 9th+ falls into files row
  const tenPics = Array.from({ length: 10 }, (_, i) => `/w/img${i}.png`);
  const capped = replyFileSplit.splitReplyFiles(tenPics);
  assert.equal(capped.pictures.length, 8);
  assert.deepEqual(capped.files, ['/w/img8.png', '/w/img9.png']);
  assert.equal(capped.folds, true);

  // Failed thumb falls back gracefully to file capsule
  const failed = replyFileSplit.splitReplyFiles(['/w/ok.png', '/w/broken.png'], new Set(['/w/broken.png']), true);
  assert.deepEqual(failed.pictures, ['/w/ok.png']);
  assert.deepEqual(failed.files, ['/w/broken.png']);

  // Hub without file_thumb feature demotes all pictures to file capsules
  const noThumbFeature = replyFileSplit.splitReplyFiles(['/w/a.png', '/w/b.jpg'], new Set(), false);
  assert.deepEqual(noThumbFeature.pictures, []);
  assert.deepEqual(noThumbFeature.files, ['/w/a.png', '/w/b.jpg']);
  assert.equal(noThumbFeature.folds, true);

  // Thumbnail URL builder
  assert.equal(
    replyFileSplit.replyFileThumbPath('box 1', '/tmp/a b.png', '/w', 256),
    '/api/v1/machines/box%201/file/thumb?path=%2Ftmp%2Fa%20b.png&cwd=%2Fw&size=256'
  );
});

test('#25672 Markdown extracts reply picture paths and ReplyFileRows + Conversation wire thumbnails cleanly', () => {
  const extracted = markdownMod.extractAssistantReplyFiles(
    'See /tmp/pic1.png and `/Users/a/pic2.jpg` plus ~/docs/summary.pdf and /w/data.csv'
  );
  assert.deepEqual(extracted, ['/tmp/pic1.png', '/Users/a/pic2.jpg', '~/docs/summary.pdf', '/w/data.csv']);

  const rowsSrc = readEts('components/ReplyFileRows.ets');
  const convSrc = readEts('components/Conversation.ets');
  assert.match(rowsSrc, /Tokens\.avatarChoice/);
  assert.match(rowsSrc, /Tokens\.radiusControl/);
  assert.match(rowsSrc, /Colors\.control/);
  assert.match(rowsSrc, /FlexWrap\.Wrap/);
  assert.match(rowsSrc, /DisclosureChevron/);
  assert.match(rowsSrc, /project_copy_path/);
  assert.doesNotMatch(rowsSrc, /\/file\/download/);
  assert.match(convSrc, /ReplyFileRows\(/);
  assert.match(convSrc, /chat_reply_files_count/);
});

// ============================================================================
// 2. #25896 — Reply link readability & cached todo title resolution
// ============================================================================

test('#25896 Markdown parses entity links and resolves bare cached to-do titles without network calls', () => {
  const taskRoute = markdownMod.parseMarkdownEntityRoute('/todos/todo_42?manager=mgr1');
  assert.deepEqual(taskRoute, {
    kind: 'task',
    id: 'todo_42',
    manager: 'mgr1',
    openAddress: 'persona://task/todo_42'
  });

  assert.equal(markdownMod.parseMarkdownEntityRoute('/s/box1/sess9')?.kind, 'agent');
  assert.equal(markdownMod.parseMarkdownEntityRoute('/persona/conv_7')?.kind, 'conversation');
  assert.equal(markdownMod.parseMarkdownEntityRoute('/docs/guide')?.kind, 'doc');
  // Local file paths with extensions must stay files, not doc routes
  assert.equal(markdownMod.parseMarkdownEntityRoute('/docs/report.pdf'), undefined);

  const inline = markdownMod.parseInlineMarkdown('Open [todo_42](/todos/todo_42) now');
  assert.ok(inline.some((node) => node.kind === 'link' && node.url === '/todos/todo_42'));

  const todos = [
    { id: 'todo_42', title: 'Ship Harmony parity', manager: 'mgr1' },
    { id: 'todo_99', title: 'Other workspace task', manager: 'mgr2' }
  ];
  const mdInput = [
    'See [todo_42](/todos/todo_42), [custom title](/todos/todo_42), and [`todo_42`](/todos/todo_42).',
    'Wrong manager: [todo_99](/todos/todo_99).',
    '```',
    '[todo_42](/todos/todo_42)',
    '```'
  ].join('\n');
  const resolved = markdownMod.resolveReplyMarkdownLinks(mdInput, todos, 'mgr1');
  assert.ok(resolved.includes('[Ship Harmony parity](/todos/todo_42)'));
  assert.ok(resolved.includes('[custom title](/todos/todo_42)'));
  assert.ok(resolved.includes('[`todo_42`](/todos/todo_42)'));
  assert.ok(resolved.includes('[todo_99](/todos/todo_99)'));
  assert.ok(resolved.includes('```\n[todo_42](/todos/todo_42)\n```'));

  const entities = markdownMod.extractReplyEntityLinks(
    'Check [Ship Harmony parity](/todos/todo_42) and [`my_symbol`](https://example.com)',
    todos,
    'mgr1'
  );
  assert.equal(entities.length, 2);
  assert.equal(entities[0].kind, 'task');
  assert.equal(entities[0].label, 'Ship Harmony parity');
  assert.equal(entities[1].isCodeLabel, true);

  const assistantMsgSrc = readEts('components/AssistantMessage.ets');
  assert.match(assistantMsgSrc, /resolveReplyMarkdownLinks/);
  assert.match(assistantMsgSrc, /extractReplyEntityLinks/);
  assert.match(assistantMsgSrc, /Colors\.reference/);
  assert.match(assistantMsgSrc, /Colors\.aiWash/);
  assert.match(assistantMsgSrc, /model\.todos/);
});

// ============================================================================
// 3. #25815, #25881, #25856 — Requested model precedence & Assistant picker
// ============================================================================

test('#25815 sessionDisplayModel respects model > requested_model (including "") > optimistic > undefined', () => {
  assert.equal(
    composerIdentityMod.sessionDisplayModel({ model: 'claude-sonnet-4-9', requested_model: 'relay/ark/kuka-t' }, 'opus'),
    'claude-sonnet-4-9'
  );
  assert.equal(
    composerIdentityMod.sessionDisplayModel({ requested_model: 'relay/ark/kuka-t' }, 'opus'),
    'relay/ark/kuka-t'
  );
  // Empty string requested_model is authoritative launcher default, NOT replaced by optimistic model
  assert.equal(
    composerIdentityMod.sessionDisplayModel({ requested_model: '' }, 'claude-opus-5-5'),
    ''
  );
  // Absent requested_model lets optimistic displayModel fill in
  assert.equal(
    composerIdentityMod.sessionDisplayModel({ agent: 'claude' }, 'claude-opus-5-5'),
    'claude-opus-5-5'
  );
  // Neither present -> undefined (never claims catalog default)
  assert.equal(composerIdentityMod.sessionDisplayModel({ agent: 'claude' }), undefined);

  assert.equal(
    composerIdentityMod.shouldSkipPreTranscriptModelPick({ requested_model: 'relay/ark/kuka-t' }, 'relay/ark/kuka-t'),
    true
  );
  assert.equal(
    composerIdentityMod.shouldSkipPreTranscriptModelPick({ requested_model: '' }, 'default'),
    false
  );
});

test('#25881 & #25856 Assistant conversation detection and supervised running launcher/route exemption', () => {
  assert.equal(assistantSwitchLogic.isAssistantSession(true, false), true);
  assert.equal(assistantSwitchLogic.isAssistantSession(false, true), true);
  assert.equal(assistantSwitchLogic.isAssistantSession(false, false), false);
  assert.equal(assistantSwitchLogic.isAssistantConversation(false, false, true), true);
  assert.equal(assistantSwitchLogic.isAssistantConversation(true, false, false), true);
  assert.equal(assistantSwitchLogic.isAssistantConversation(false, false, false), false);

  assert.equal(assistantSwitchLogic.routeSupervisionPolicy('claude'), true);
  assert.equal(assistantSwitchLogic.routeSupervisionPolicy('Codex'), true);
  assert.equal(assistantSwitchLogic.routeSupervisionPolicy('agy'), false);
  assert.equal(assistantSwitchLogic.routeSupervisionPolicy(''), false);

  const nonAttestingRunning = {
    name: 'agy',
    label: 'Agy',
    runtimeAgent: 'agy',
    source: 'extension',
    assistant: true,
    supervisionPolicy: false,
    unavailableReason: '',
    model: '',
    efforts: [],
    serviceTiers: []
  };
  const nonAttestingOther = { ...nonAttestingRunning, name: 'other-ext' };
  const attestedRoute = { ...nonAttestingRunning, name: 'execution:gw:claude', runtimeAgent: 'claude' };
  const unattestedRoute = { ...nonAttestingRunning, name: 'execution:gw:agy', runtimeAgent: 'agy' };

  assert.equal(assistantSwitchLogic.isLauncherPickableUnderSupervision(nonAttestingRunning, 'agy', true), true);
  assert.equal(assistantSwitchLogic.isLauncherPickableUnderSupervision(nonAttestingOther, 'agy', true), false);
  assert.equal(assistantSwitchLogic.isLauncherPickableUnderSupervision(attestedRoute, 'claude', true), true);
  assert.equal(assistantSwitchLogic.isLauncherPickableUnderSupervision(unattestedRoute, 'claude', true), false);

  const convSrc = readEts('components/Conversation.ets');
  const switchModelSrc = readEts('models/AssistantModelSwitch.ets');
  const clientModelSrc = readEts('models/ClientModel.ets');
  assert.match(convSrc, /isAssistantConversationRow\(/);
  assert.match(convSrc, /optimisticLaunchDisplayModel\(/);
  assert.match(switchModelSrc, /isLauncherPickableUnderSupervision\(/);
  assert.match(clientModelSrc, /optimisticLaunchDisplayModel\(/);
});

// ============================================================================
// 4. #25990 — Immediate preparing placeholder for composer images
// ============================================================================

test('#25990 ChatAttachments, AttachmentStrip, and Conversation wire preparing placeholders and send guard', () => {
  const attachmentsSrc = readEts('models/ChatAttachments.ets');
  const stripSrc = readEts('components/AttachmentStrip.ets');
  const convSrc = readEts('components/Conversation.ets');

  assert.match(attachmentsSrc, /export const ATTACHMENT_STATUS_PREPARING:\s*string\s*=\s*'preparing'/);
  assert.match(attachmentsSrc, /hasPreparing\(\):\s*boolean/);
  assert.match(attachmentsSrc, /registerPreparingPlaceholder\(/);
  assert.match(attachmentsSrc, /consumePreparingCancelled\(/);
  assert.match(attachmentsSrc, /mergeWithRemainingPreparing\(/);

  assert.match(stripSrc, /ATTACHMENT_STATUS_PREPARING/);
  assert.match(stripSrc, /preparingTile\(/);
  assert.match(stripSrc, /hitTestBehavior\(HitTestMode\.None\)/);
  assert.match(stripSrc, /attachment_cancel/);
  assert.match(stripSrc, /attachment_preparing/);

  assert.match(convSrc, /!this\.attachments\.hasPreparing\(\)/);
  assert.match(convSrc, /chat_preparing_images/);
});

// ============================================================================
// 5. #25814 — Collapsed voice hold hint & ComposerFieldPress state machine
// ============================================================================

test('#25814 ComposerFieldPress distinguishes tap vs 220ms hold, slop drift, origin reset, and cancel', () => {
  assert.equal(talkCapsuleMod.TALK_TAP_SLOP, 16);
  assert.equal(talkCapsuleMod.TALK_FIELD_HOLD_DELAY_MS, 220);

  const fp = new talkCapsuleMod.ComposerFieldPress();
  assert.equal(fp.pressedLook, false);

  // Quick tap inside slop -> tap
  fp.begin(100, 500);
  assert.equal(fp.pressedLook, true);
  assert.equal(fp.move(108, 506), false);
  assert.deepEqual(fp.up(108, 506), { kind: 'tap', dx: 8, dy: 6 });
  assert.equal(fp.pressedLook, false);

  // Drift out of slop before hold -> spent, does not focus or hold
  fp.begin(100, 500);
  assert.equal(fp.move(130, 500), true);
  assert.equal(fp.stage, 'spent');
  assert.equal(fp.pressedLook, false);
  assert.equal(fp.hold(130, 500), false);
  assert.deepEqual(fp.up(130, 500), { kind: 'none', dx: 0, dy: 0 });

  // Hold past delay resets drag origin to hold start
  fp.begin(100, 500);
  fp.move(105, 505);
  assert.equal(fp.hold(105, 505), true);
  assert.equal(fp.stage, 'holding');
  assert.equal(fp.pressedLook, false);
  fp.move(165, 425);
  assert.deepEqual(fp.up(165, 425), { kind: 'release', dx: 60, dy: -80 });

  // Cancel while holding -> abandon; while pressed -> none
  fp.begin(50, 50);
  assert.deepEqual(fp.cancel(), { kind: 'none', dx: 0, dy: 0 });
  fp.begin(50, 50);
  assert.equal(fp.hold(50, 50), true);
  assert.deepEqual(fp.cancel(), { kind: 'abandon', dx: 0, dy: 0 });

  const capsuleSrc = readEts('components/ComposerTalkCapsule.ets');
  const convSrc = readEts('components/Conversation.ets');
  assert.match(capsuleSrc, /export struct ComposerHoldHint/);
  assert.match(capsuleSrc, /talk_hold_to_transcribe/);
  assert.match(capsuleSrc, /talk_hold_to_add_note/);
  assert.match(capsuleSrc, /export class CollapsedFieldHoldController/);
  assert.match(convSrc, /ComposerHoldHint\(/);
  assert.match(convSrc, /chat\.composer\.hold_catcher/);
});

// ============================================================================
// 6. #25701, #25802, #25719, #25702 — Side questions, closeable tabs & pointer focus
// ============================================================================

test('#25701, #25802, #25719 SideChat pure helpers handle /btw, tabs, promotion, quotes, and pointer focus', () => {
  assert.equal(sideChatMod.btwQuestion('/btw Why?\nExplain briefly.'), 'Why?\nExplain briefly.');
  assert.equal(sideChatMod.btwQuestion('/btw'), '');
  for (const invalid of ['/btween no', 'quote /btw why', '/compact']) {
    assert.equal(sideChatMod.btwQuestion(invalid), undefined);
  }

  assert.equal(
    sideChatMod.promoteSideQuestionPath(true, 'm1', 'conv_side'),
    '/api/v1/assistant/conversations/conv_side/aside/promote'
  );
  assert.deepEqual(sideChatMod.promoteSideQuestionBody(true), {});
  assert.equal(
    sideChatMod.promoteSideQuestionPath(false, 'm1', 'sess_side'),
    '/api/v1/sessions/m1/sess_side/fork'
  );
  assert.deepEqual(sideChatMod.promoteSideQuestionBody(false), { promote_side: true });

  // Tabs book: multiple draft tabs retain independent quotes/questions, close returns neighbor & preserves drafts
  const book = new sideChatMod.SideQuestionTabBook();
  const q1 = {
    text: 'selected passage',
    from: 'Example chat',
    sourceUrl: '/s/box/parent?at=reply%230',
    sourceLabel: 'Example chat'
  };
  book.openNewDraftTab('acct1', 'box', 'parent', 'parent', 'draft:1', q1, 'First question');
  book.openNewDraftTab('acct1', 'box', 'parent', 'parent', 'draft:2');
  assert.equal(book.tabsFor('acct1', 'box', 'parent').length, 2);
  assert.equal(book.draftState('draft:1')?.quotes.length, 1);
  assert.equal(book.draftState('draft:1')?.question, 'First question');

  const formatted = sideChatMod.formatSideQuestionPrompt('Why?', [q1]);
  assert.ok(formatted.includes('> [Example chat](/s/box/parent?at=reply%230)'));
  assert.ok(formatted.includes('> selected passage'));
  assert.ok(formatted.includes('Why?'));

  // SentQuotes parses source links inside side quotes cleanly
  const split = sentQuotesMod.splitSentQuotes(formatted);
  assert.equal(split.hasQuotes, true);
  assert.equal(split.quotes[0].source?.url, '/s/box/parent?at=reply%230');
  assert.equal(split.quotes[0].quoted, 'selected passage');
  assert.equal(split.rest, 'Why?');

  book.replaceDraftTab('acct1', 'box', 'parent', 'draft:1', 'saved_side_1');
  const afterClose = book.closeTab('acct1', 'box', 'parent', 'saved_side_1');
  assert.equal(afterClose, 'draft:2');
  assert.equal(book.tabsFor('acct1', 'box', 'parent').some((t) => t.id === 'saved_side_1'), false);
  // Closing a draft tab still keeps it in draftsFor until explicitly sent
  book.closeTab('acct1', 'box', 'parent', 'draft:2');
  assert.equal(book.draftsFor('acct1', 'box', 'parent').some((t) => t.id === 'draft:2'), true);

  // Pointer focus switches dynamically between touch and mouse
  assert.equal(sideChatMod.pointerAllowsFocusRestore('touch', true), false);
  assert.equal(sideChatMod.pointerAllowsFocusRestore('pen', true), false);
  assert.equal(sideChatMod.pointerAllowsFocusRestore('mouse', false), true);
  assert.equal(sideChatMod.pointerAllowsFocusRestore('unknown', false), false);
});

// ============================================================================
// 7. Harmony structural, line-budget, hex-literal, key-safety & 4-locale checks
// ============================================================================

test('Wave 42B1 honors Conversation.ets line budget, zero hex literals, no JSON.stringify keys, and 4-locale parity', () => {
  const convLines = readEts('components/Conversation.ets').split('\n').length - 1;
  assert.ok(convLines <= 7045, `Conversation.ets has ${convLines} lines (must be <= 7045)`);

  const checkedUiFiles = [
    'components/ReplyFileRows.ets',
    'components/SideQuestionTabs.ets',
    'components/AssistantMessage.ets',
    'components/AttachmentStrip.ets',
    'components/ComposerTalkCapsule.ets',
    'components/Conversation.ets'
  ];
  for (const rel of checkedUiFiles) {
    const src = readEts(rel);
    assert.equal(/#[0-9a-fA-F]{6,8}\b/.test(src), false, `Found hex color literal in ${rel}`);
    assert.equal(/\.key\([^)]*JSON\.stringify/.test(src), false, `Found JSON.stringify in .key() in ${rel}`);
    assert.equal(/ForEach\([^)]*JSON\.stringify/.test(src), false, `Found JSON.stringify in ForEach() in ${rel}`);
  }

  const baseEntries = readResJson('base', 'wave42b1_chat_composer.json').string;
  const baseKeys = baseEntries.map((entry) => entry.name).sort();
  assert.equal(new Set(baseKeys).size, baseKeys.length, 'Duplicate keys in base wave42b1_chat_composer.json');

  const stringJsonKeys = new Set(readResJson('base', 'string.json').string.map((entry) => entry.name));
  for (const key of baseKeys) {
    assert.equal(stringJsonKeys.has(key), false, `Key ${key} collides with base string.json`);
  }

  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const entries = readResJson(locale, 'wave42b1_chat_composer.json').string;
    const keys = entries.map((entry) => entry.name).sort();
    assert.deepEqual(keys, baseKeys, `Key mismatch in ${locale}/element/wave42b1_chat_composer.json`);
    for (const entry of entries) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `Empty translation ${entry.name} in ${locale}`);
    }
  }
});
