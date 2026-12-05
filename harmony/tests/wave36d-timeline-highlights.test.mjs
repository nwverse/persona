import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

import {
  applyStarSeqOverlay,
  classifyHighlightTier,
  classifyItemsTimelineHighlights,
  countHighlightCategories,
  findAdjacentImportantIndex,
  fitHighlightEdgeScrubIndices,
  hapticTierForHighlight,
  hasHighlightStarOverlay,
  HIGHLIGHT_TIER_STYLE,
  highlightGeometryForTurn,
  mergeHighlightMarks,
  normalizeHighlightMarks,
  normalizeHighlightOrigin,
  overlayLocalHighlights,
  parseUserInputIndex,
  parseUserInputPosition,
  parseUserInputPreviews,
  primaryHighlightMark,
  timelineHighlightsIndexPath,
  timelineHighlightsPreviewPath,
  turnMatchesHighlightFilter,
  validUserInputIndex
} from '../entry/src/main/ets/core/TimelineHighlights.ts';
import {
  buildTimelineHighlightsTogglePayload,
  isTimelineHighlightsSupported,
  LAB_ID_TIMELINE_HIGHLIGHTS,
  resolveTimelineHighlightsEnabled
} from '../entry/src/main/ets/core/LabsSettings.ts';

const readText = (relFromRepo) => readFileSync(new URL('../../' + relFromRepo, import.meta.url), 'utf8');

test('1. Replays EVERY case in spec/fixtures/timeline-highlights/cases.json (100% match)', () => {
  const doc = JSON.parse(readText('spec/fixtures/timeline-highlights/cases.json'));
  assert.ok(Array.isArray(doc.cases) && doc.cases.length >= 6);

  for (const tc of doc.cases) {
    const idx = {
      history: 'h-fixture',
      total: tc.expected.inputs.length,
      inputs: tc.expected.inputs
    };
    assert.equal(validUserInputIndex(idx), true, `validUserInputIndex(${tc.name})`);
    const parsedIdx = parseUserInputIndex(idx);
    assert.ok(parsedIdx, `parseUserInputIndex(${tc.name})`);
    assert.deepEqual(parsedIdx.inputs, tc.expected.inputs, `parsed fixture inputs(${tc.name})`);

    const classified = classifyItemsTimelineHighlights(
      tc.input.items,
      tc.input.pending_tool_use_ids,
      tc.input.starred_item_ids
    );
    assert.deepEqual(classified, tc.expected.inputs, `classifyItemsTimelineHighlights(${tc.name})`);
  }
});

test('2. Replays EVERY case in spec/fixtures/timeline-highlights/star-seq-cases.json (100% match)', () => {
  const doc = JSON.parse(readText('spec/fixtures/timeline-highlights/star-seq-cases.json'));
  assert.ok(Array.isArray(doc.cases) && doc.cases.length >= 3);

  for (const tc of doc.cases) {
    const out = applyStarSeqOverlay(tc.input.inputs, tc.input.stars);
    assert.deepEqual(out, tc.expected.inputs, `applyStarSeqOverlay(${tc.name})`);
  }
});

test('3. Parses UserInputPosition/Index/Previews with unknown future fields and normalizes marks & origins', () => {
  const pos = parseUserInputPosition({
    id: 'u1#0',
    seq: 7,
    preview: 'Confirm rollout',
    answer: 'Rolled out safely.',
    attachments: 2,
    marks: ['conclusion', 'delivered', 'error', 'interrupted', 'future_mark_v9', 'needs_you', 'starred', 'decision'],
    origin: 'scheduled_task',
    changed_files: 3,
    future_field: { nested: true }
  });
  assert.deepEqual(pos, {
    id: 'u1#0',
    seq: 7,
    preview: 'Confirm rollout',
    answer: 'Rolled out safely.',
    attachments: 2,
    marks: ['needs_you', 'starred', 'decision', 'conclusion'],
    origin: 'scheduled_task',
    changed_files: 3
  });

  assert.equal(primaryHighlightMark(['conclusion', 'decision', 'starred']), 'starred');
  assert.equal(primaryHighlightMark(['error', 'interrupted', 'delivered']), null);
  assert.equal(classifyHighlightTier(['needs_you', 'starred']), 'p0');
  assert.equal(classifyHighlightTier(['starred']), 'p1');
  assert.equal(classifyHighlightTier(['decision']), 'p1');
  assert.equal(classifyHighlightTier(['conclusion']), 'p2');
  assert.equal(classifyHighlightTier([]), 'normal');

  assert.equal(hasHighlightStarOverlay(['needs_you', 'starred']), true);
  assert.equal(hasHighlightStarOverlay(['starred', 'decision']), false);
  assert.equal(hasHighlightStarOverlay(['decision', 'conclusion']), false);

  assert.equal(normalizeHighlightOrigin('supervision'), 'supervision');
  assert.equal(normalizeHighlightOrigin('scheduled_task'), 'scheduled');
  assert.equal(normalizeHighlightOrigin('conversation'), 'relay');
  assert.equal(normalizeHighlightOrigin('extension'), 'extension');
  assert.equal(normalizeHighlightOrigin('system'), 'system');
  assert.equal(normalizeHighlightOrigin('unknown_origin'), null);

  assert.deepEqual(
    mergeHighlightMarks(['conclusion'], ['needs_you', 'starred'], ['conclusion']),
    ['needs_you', 'starred']
  );
  assert.equal(mergeHighlightMarks(['starred'], undefined, ['starred']), undefined);

  const previews = parseUserInputPreviews({
    history: 'h42',
    inputs: [{ id: 'u1#0', seq: 1, preview: 'Hello', answer: 'World', unknown_v2: 123 }]
  });
  assert.ok(previews);
  assert.equal(previews.history, 'h42');
  assert.equal(previews.inputs.length, 1);

  assert.equal(
    timelineHighlightsIndexPath('mac-1', 'sess/1', true),
    '/api/v1/sessions/mac-1/sess%2F1/items?user_inputs=1&meta_only=1&highlights=1&include_before_clear=1'
  );
  assert.equal(
    timelineHighlightsPreviewPath('mac-1', 'sess-1', [{ seq: 12, id: 'sup#0' }, { seq: 15, id: 'u2#0' }], 'h 1'),
    '/api/v1/sessions/mac-1/sess-1/items?preview=12%3Asup%230&preview=15%3Au2%230&highlights=1&history=h%201'
  );
});

test('4. Local optimistic overlays handle starred refs, positional fingerprints, star.seq, and non-folded interactions', () => {
  const turns = [
    { id: 'u1#0', seq: 1, lineId: 'line-1', marks: undefined },
    { id: 'u2#0', seq: 5, lineId: 'line-2', marks: ['starred', 'conclusion'] },
    { id: 'u3#0', seq: 10, lineId: undefined, marks: undefined }
  ];
  const lines = [
    { lineId: 'line-1', itemIds: ['u1#0', 'a1#0'] },
    { lineId: 'line-2', itemIds: ['u2#0', 'line6#0', 't2#0'] }
  ];
  const items = [
    { id: 'u1#0', seq: 1 },
    { id: 'a1#0', seq: 2 },
    { id: 'line6#0', seq: 6, source_fingerprint: '0123456789abcdef0123456789abcdef' },
    { id: 't2#0', seq: 7, tool_use_id: 'call_live' }
  ];
  const starredEntries = [
    { itemId: 'a1#0', id: 'st-1' },
    { itemId: 'line6#0', proof: 'wrongfingerprint0000000000000000', id: 'st-bad' },
    { itemId: 'u2#0', pending: 'remove', id: 'st-2' },
    { itemId: 'a3#0', pending: 'add', seq: 12 }
  ];
  const interactions = [
    { machine_id: 'm1', session_id: 's1', kind: 'question', tool_use_id: 'call_live' },
    { machine_id: 'm1', session_id: 's1', kind: 'permission', folded_under: 'main' },
    { machine_id: 'm1', session_id: 's1', kind: 'question', delegating: true },
    { machine_id: 'm1', session_id: 's1', kind: 'question', mirror_of: 'ix-other' }
  ];

  const out = overlayLocalHighlights(turns, lines, items, 'm1', 's1', starredEntries, interactions);
  assert.deepEqual(out[0].marks, ['starred']);
  assert.deepEqual(out[1].marks, ['needs_you', 'conclusion']);
  assert.deepEqual(out[2].marks, ['starred']);

  // Delegating/folded/mirrored interactions alone never mark needs_you
  const nonOwner = overlayLocalHighlights(
    [{ id: 'u1#0', seq: 1, lineId: 'line-1' }],
    lines,
    items,
    'm1',
    's1',
    [],
    interactions.slice(1)
  );
  assert.equal(nonOwner[0].marks, undefined);
});

test('5. Category counts, filtering, 4-way geometry, differentiated haptics, and slot allocation', () => {
  const turns = [
    { id: 't0', seq: 1 },
    { id: 't1', seq: 2, marks: ['needs_you', 'starred'], origin: 'supervision' },
    { id: 't2', seq: 3, marks: ['decision'] },
    { id: 't3', seq: 4, marks: ['conclusion'] },
    { id: 't4', seq: 5, marks: ['decision', 'conclusion'] },
    { id: 't5', seq: 6, marks: ['error', 'delivered'] }
  ];
  assert.deepEqual(countHighlightCategories(turns), {
    all: 6,
    important: 4,
    needs_you: 1,
    starred: 1,
    decision: 2,
    conclusion: 2
  });
  assert.equal(turns.filter((t) => turnMatchesHighlightFilter(t, 'decision')).length, 2);
  assert.equal(turns.filter((t) => turnMatchesHighlightFilter(t, 'important')).length, 4);
  assert.equal(turns.filter((t) => turnMatchesHighlightFilter(t, 'all')).length, 6);

  const p0Sup = highlightGeometryForTurn(turns[1], false, false);
  assert.deepEqual(p0Sup, {
    primary: 'needs_you',
    tier: 'p0',
    shape: 'diamond',
    width: 13,
    height: 3,
    opacity: 1,
    dashed: true,
    starOverlay: true
  });
  const dec = highlightGeometryForTurn(turns[2], false, false);
  assert.deepEqual(dec, {
    primary: 'decision',
    tier: 'p1',
    shape: 'diamond-open',
    width: 14,
    height: 2.5,
    opacity: 1,
    dashed: false,
    starOverlay: false
  });
  const plain = highlightGeometryForTurn(turns[0], false, false);
  assert.deepEqual(plain, {
    primary: null,
    tier: 'normal',
    shape: null,
    width: 9,
    height: 2,
    opacity: 0.65,
    dashed: false,
    starOverlay: false
  });

  assert.equal(hapticTierForHighlight(['needs_you']), 'impactMedium');
  assert.equal(hapticTierForHighlight(['starred']), 'impactLight');
  assert.equal(hapticTierForHighlight(['decision']), 'impactLight');
  assert.equal(hapticTierForHighlight(['conclusion']), 'selection');
  assert.equal(hapticTierForHighlight([]), 'tick');

  // Important-preserving slot allocation on > capacity turns
  const many = Array.from({ length: 150 }, (_, i) => ({
    id: 'u' + i,
    seq: i + 1,
    marks: i === 5 || i === 42 || i === 99 ? ['decision'] : undefined
  }));
  const kept = fitHighlightEdgeScrubIndices(many, 400, 24, 40, 25);
  assert.ok(kept.includes(5));
  assert.ok(kept.includes(25));
  assert.ok(kept.includes(42));
  assert.ok(kept.includes(99));
  assert.ok(kept.includes(149));
  assert.ok(kept.length <= 35);

  assert.equal(findAdjacentImportantIndex(turns, 0, 1), 1);
  assert.equal(findAdjacentImportantIndex(turns, 1, 1, 'decision'), 2);
  assert.equal(findAdjacentImportantIndex(turns, 4, -1, 'conclusion'), 3);
});

test('6. LabsSettings timeline_highlights defaults false, uses expected_timeline_highlights, and DemoRepository enforces locks', async () => {
  assert.equal(LAB_ID_TIMELINE_HIGHLIGHTS, 'timeline_highlights');
  assert.equal(isTimelineHighlightsSupported(undefined), false);
  assert.equal(isTimelineHighlightsSupported({ todos_v2: true }), false);
  assert.equal(isTimelineHighlightsSupported({ timeline_highlights: false }), true);
  assert.equal(resolveTimelineHighlightsEnabled(undefined), false);
  assert.equal(resolveTimelineHighlightsEnabled({ todos_v2: true }), false);
  assert.equal(resolveTimelineHighlightsEnabled({ timeline_highlights: true }), true);
  assert.deepEqual(buildTimelineHighlightsTogglePayload(true, false), {
    timeline_highlights: true,
    expected_timeline_highlights: false
  });

  // Verify DemoRepository integration via pure TS strip-friendly import or source checks
  const demoSrc = readText('harmony/entry/src/main/ets/models/DemoRepository.ets');
  assert.match(demoSrc, /private timelineHighlightsFlag:\s*boolean\s*=\s*false/);
  assert.match(demoSrc, /expected_timeline_highlights/);
  assert.match(demoSrc, /query\['user_inputs'\] === '1'/);
  assert.match(demoSrc, /allowMultiPreview/);
});

test('7. Switch-off invariant, 4-Morph & design-system compliance, and 4-locale timeline_highlights.json parity', () => {
  const convSrc = readText('harmony/entry/src/main/ets/components/Conversation.ets');
  const hlStoreSrc = readText('harmony/entry/src/main/ets/models/TimelineHighlightsStore.ets');
  const indexSrc = readText('harmony/entry/src/main/ets/pages/Index.ets');
  const scrubSrc = readText('harmony/entry/src/main/ets/components/ChatEdgeScrubOverlay.ets');
  const sheetSrc = readText('harmony/entry/src/main/ets/components/ImportantTurnsSheet.ets');
  const labsPageSrc = readText('harmony/entry/src/main/ets/components/LabsSettingsPage.ets');
  const clientModelSrc = readText('harmony/entry/src/main/ets/models/ClientModel.ets');

  // Switch-off invariant: zero highlights=1 / user_inputs=1 when timelineHighlights !== true, uniform scrub preserved, menu hidden
  assert.match(hlStoreSrc, /if \(!active \|\| !model\.connected \|\| !model\.isChat\(\) \|\| model\.timelineHighlights !== true\) \{\s*this\.reset\(\);\s*return;\s*\}/);
  assert.match(hlStoreSrc, /if \(!active \|\| !model\.connected \|\| !model\.isChat\(\) \|\| model\.timelineHighlights !== true\) return;/);
  assert.match(convSrc, /if \(this\.model\.timelineHighlights === true\) return this\.highlightsStore\.toEdgeScrubMarks\(this\.highlightTurns\);/);
  assert.match(indexSrc, /if \(owner\.isChat\(\) && owner\.timelineHighlights\) \{\s*sheets\.push\(\{[\s\S]*?identity:\s*'chat\.actions\.important_turns'/);
  assert.match(scrubSrc, /if \(this\.timelineHighlightsEnabled\)/);

  // Assistant Labs wiring & optimistic locking
  assert.match(clientModelSrc, /@Trace timelineHighlights:\s*boolean\s*=\s*false/);
  assert.match(clientModelSrc, /payload\['expected_timeline_highlights'\]\s*=\s*expected/);
  assert.match(clientModelSrc, /else if \(type === 'timeline_highlights'\)/);
  assert.match(labsPageSrc, /\.id\('settings\.labs\.timeline_highlights'\)/);
  assert.match(labsPageSrc, /\.id\('settings\.labs\.timeline_highlights\.unsupported'\)/);

  // Zero hardcoded hex literals & zero JSON.stringify ForEach keys in new/edited UI files
  for (const [label, src] of [
    ['ImportantTurnsSheet.ets', sheetSrc],
    ['ChatEdgeScrubOverlay.ets', scrubSrc],
    ['LabsSettingsPage.ets', labsPageSrc]
  ]) {
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${label} must have zero hex literals`);
  }
  assert.match(sheetSrc, /PersonaSheetHeader\(/);
  assert.match(sheetSrc, /closeIdentity:\s*'important\.turns\.close'/);
  assert.match(sheetSrc, /Flex\(\{\s*wrap:\s*FlexWrap\.Wrap/);
  assert.match(sheetSrc, /alignContent:\s*FlexAlign\.Center/);
  assert.match(sheetSrc, /Tokens\.controlBar/);
  assert.match(sheetSrc, /\.cachedCount\(5\)/);
  assert.match(sheetSrc, /\.accessibilityText\(/);

  // 4-locale timeline_highlights.json parity & placeholder checks
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const tables = {};
  for (const loc of locales) {
    const json = JSON.parse(readText(`harmony/entry/src/main/resources/${loc}/element/timeline_highlights.json`));
    assert.ok(Array.isArray(json.string) && json.string.length >= 25);
    const map = new Map();
    for (const entry of json.string) {
      assert.ok(entry.name && entry.value && entry.value.trim().length > 0);
      assert.equal(map.has(entry.name), false, `${loc} duplicate key ${entry.name}`);
      map.set(entry.name, entry.value);
    }
    tables[loc] = map;
  }
  const baseKeys = Array.from(tables.base.keys()).sort();
  for (const loc of ['en_US', 'zh_CN', 'ja_JP']) {
    assert.deepEqual(Array.from(tables[loc].keys()).sort(), baseKeys, `${loc} keys match base`);
    for (const key of baseKeys) {
      const ph = (s) => (s.match(/\{[a-zA-Z0-9_]+\}/g) || []).sort();
      assert.deepEqual(ph(tables[loc].get(key)), ph(tables.base.get(key)), `${loc}.${key} placeholders`);
    }
  }
  for (const [k, v] of tables.zh_CN.entries()) {
    assert.equal(/[\u3040-\u30ff]/.test(v), false, `zh_CN.${k} must not contain kana`);
  }
});
