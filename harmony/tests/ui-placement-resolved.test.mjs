import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
});

const {
  applyResolvedCountRule,
  findResolvedRegion,
  mergeReleasedWithEffective,
  resolveRegionWithFallback,
} = await import('../entry/src/main/ets/core/UIPlacementResolve.ts');
const {
  HARMONY_RESOLVED_HOST,
  UI_PLACEMENTS_FEATURE,
  UI_PLACEMENTS_RESOLVED_FEATURE,
  decodePlacementRead,
  decodePlacementResolved,
  publicPlacementAccess,
} = await import('../entry/src/main/ets/core/UIPlacementsLegacyCompat.ts');
const { UIPlacementReads } = await import('../entry/src/main/ets/core/UIPlacementReads.ts');
const {
  BACKGROUND_ACTIVITY_PLACEMENT_ID,
  backgroundActivityPlacementVisibility,
  conversationActionLayout,
  conversationHeaderLayout,
  messageProcessBlocksRegion,
} = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const { secondaryPlacementLayout } = await import('../entry/src/main/ets/core/SecondaryPlacements.ts');

const resolveFixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/ui-placements/resolve.json', import.meta.url), 'utf8'));
const OWNER = { kind: 'hub_public', hub_scope: 'hub-1', manager_id: 'public-owner' };
const PRESENTATION = 'ui_placements_entry_presentation_v1';

test('decodePlacementResolved parses every shared resolve.json fixture case without dropping valid fields', () => {
  for (const testCase of resolveFixture.cases) {
    const decoded = decodePlacementResolved(testCase.expected.resolved);
    assert.deepEqual(decoded, testCase.expected.resolved, testCase.name);
  }
});

test('publicPlacementAccess requests resolved=harmony only alongside view=ui_placements_entry_presentation_v1', async () => {
  const withBoth = publicPlacementAccess({
    hub_id: OWNER.hub_scope,
    ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE, PRESENTATION, UI_PLACEMENTS_RESOLVED_FEATURE],
  }, OWNER.hub_scope);
  assert.equal(withBoth?.view, PRESENTATION);
  assert.equal(withBoth?.resolvedHost, HARMONY_RESOLVED_HOST);

  // Without entry presentation view, resolved=<host> must NOT be negotiated (Contract 2.1).
  const withoutView = publicPlacementAccess({
    hub_id: OWNER.hub_scope,
    ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE, UI_PLACEMENTS_RESOLVED_FEATURE],
  }, OWNER.hub_scope);
  assert.equal(withoutView?.view, '');
  assert.equal(withoutView?.resolvedHost, undefined);

  // Downgrade from resolved-capable Hub to older Hub strips `resolved` and never leaks from cache.
  let current;
  const requests = [];
  const reads = new UIPlacementReads(value => { current = value; });
  const get = async (view, resolvedHost) => {
    requests.push([view, resolvedHost ?? '']);
    return {
      layout: { owner: OWNER, revision: 'r1', baseline: [], overrides: [] },
      recommendation: { digest: 'd1', baseline: [] },
      resolved: [{
        scope: 'harmony:compact',
        region_id: 'core/conversation.header',
        count_rule: 'overflow',
        limit: 1,
        entries: [{ id: 'core/conversation.new-chat', visibility: 'pinned', source: 'released' }],
      }],
    };
  };
  await reads.connect({
    hub_id: OWNER.hub_scope,
    ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE, PRESENTATION, UI_PLACEMENTS_RESOLVED_FEATURE],
  }, OWNER.hub_scope, get);
  assert.equal(current.resolved.length, 1);

  await reads.connect({
    hub_id: OWNER.hub_scope,
    ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE, PRESENTATION],
  }, OWNER.hub_scope, get);
  assert.equal(current.resolved, undefined, 'downgraded connection must not retain resolved');
  assert.deepEqual(requests, [[PRESENTATION, 'harmony'], [PRESENTATION, '']]);
});

test('mergeReleasedWithEffective permutes adopted Harmony entries in place, keeps unadopted released entries, and ignores dormant choices', () => {
  const released = {
    regionId: 'core/conversation.header',
    countRule: 'overflow',
    limit: 2,
    entries: [
      { id: 'core/conversation.new-chat', visibility: 'pinned' },
      { id: 'core/conversation.share', visibility: 'more' },
      { id: 'core/conversation.ask-on-side', visibility: 'more' },
      { id: 'core/conversation.export', visibility: 'more' },
    ],
  };

  // Effective bucket adopts export & new-chat in reversed order, plus a dormant entry without a harmony binding.
  const effective = {
    scope: 'harmony:regular',
    region_id: 'core/conversation.header',
    limit: 1,
    entries: [
      { id: 'core/conversation.export', visibility: 'pinned', binding: { hosts: ['harmony'] } },
      { id: 'core/conversation.new-chat', visibility: 'more', binding: { hosts: ['harmony'] } },
      // Dormant choice: missing harmony host binding -> must not override released visibility or order.
      { id: 'core/conversation.share', visibility: 'hidden', binding: { hosts: ['web'] } },
    ],
  };

  const merged = mergeReleasedWithEffective(
    released,
    'harmony:regular',
    effective,
    new Set(['core/conversation.export']),
  );

  // Adopted entries swap only the slots they occupied (0 and 3); unadopted share(1) and ask-on-side(2) stay put.
  assert.deepEqual(merged.entries.map(e => [e.id, e.visibility, e.source]), [
    ['core/conversation.export', 'pinned', 'override'],
    ['core/conversation.share', 'more', 'released'],
    ['core/conversation.ask-on-side', 'more', 'released'],
    ['core/conversation.new-chat', 'more', 'adopted'],
  ]);
  assert.equal(merged.limit, 1);
  assert.equal(merged.count_rule, 'overflow');
});

test('applyResolvedCountRule handles overflow, truncate, protected_total, content, and none', () => {
  const entries = [
    { id: 'a', visibility: 'pinned', source: 'released' },
    { id: 'b', visibility: 'pinned', source: 'adopted' },
    { id: 'c', visibility: 'pinned', source: 'override' },
    { id: 'd', visibility: 'more', source: 'released' },
    { id: 'e', visibility: 'hidden', source: 'override' },
  ];

  const overflow = applyResolvedCountRule({ scope: 'harmony:compact', region_id: 'r', count_rule: 'overflow', limit: 2, entries }, true);
  assert.deepEqual(overflow.pinned.map(e => e.id), ['a', 'b']);
  assert.deepEqual(overflow.more.map(e => e.id), ['c', 'd']);
  assert.deepEqual(overflow.hidden.map(e => e.id), ['e']);

  const truncate = applyResolvedCountRule({ scope: 'harmony:compact', region_id: 'r', count_rule: 'truncate', limit: 2, entries }, true);
  assert.deepEqual(truncate.pinned.map(e => e.id), ['a', 'b']);
  assert.deepEqual(truncate.more.map(e => e.id), ['d']);

  const protectedTotal = applyResolvedCountRule(
    { scope: 'harmony:compact', region_id: 'r', count_rule: 'protected_total', limit: 4, entries },
    true,
    { protectedCount: 3, currentPageId: 'c' },
  );
  // 4 total - 3 protected = 1 optional slot, promoted to keep active currentPageId 'c'.
  assert.deepEqual(protectedTotal.pinned.map(e => e.id), ['c']);
  assert.deepEqual(protectedTotal.more.map(e => e.id), ['a', 'b', 'd']);

  const none = applyResolvedCountRule({ scope: 'harmony:compact', region_id: 'r', count_rule: 'none', limit: 1, entries }, true);
  assert.deepEqual(none.pinned.map(e => e.id), ['a', 'b', 'c']);

  const content = applyResolvedCountRule({ scope: 'harmony:compact', region_id: 'r', count_rule: 'content', limit: 5, entries }, true);
  assert.deepEqual(content.pinned.map(e => e.id), ['a', 'b', 'c']);
  assert.equal(content.limit, 5);
});

test('Harmony placement consumers prefer server resolved when present and reuse fallback merge when absent', () => {
  const read = decodePlacementRead({
    layout: { owner: OWNER, revision: 'r-resolved', baseline: [], overrides: [] },
    recommendation: { digest: 'd1', baseline: [] },
    resolved: [
      {
        scope: 'harmony:regular',
        region_id: 'core/conversation.header',
        count_rule: 'overflow',
        limit: 1,
        entries: [
          { id: 'core/conversation.export', visibility: 'pinned', source: 'override' },
          { id: 'core/conversation.new-chat', visibility: 'more', source: 'adopted' },
          { id: 'core/conversation.share', visibility: 'hidden', source: 'override' },
        ],
      },
      {
        scope: 'harmony:compact',
        region_id: messageProcessBlocksRegion,
        count_rule: 'none',
        entries: [
          { id: BACKGROUND_ACTIVITY_PLACEMENT_ID, visibility: 'pinned', source: 'override' },
        ],
      },
      {
        scope: 'harmony:compact',
        region_id: 'core/composer.actions',
        count_rule: 'overflow',
        entries: [
          { id: 'core/composer.model', visibility: 'pinned', variant: 'compact', source: 'override' },
          { id: 'core/composer.open-attachments', visibility: 'hidden', source: 'override' },
        ],
      },
      {
        scope: 'harmony:compact',
        region_id: 'core/inbox.list-toolbar',
        count_rule: 'none',
        entries: [
          { id: 'core/inbox.search', visibility: 'hidden', source: 'override' },
          { id: 'core/inbox.filters', visibility: 'pinned', source: 'released' },
        ],
      },
    ],
  }, OWNER);
  read.entryPresentation = true;

  const header = conversationHeaderLayout(read, 'regular');
  assert.equal(header.limit, 1);
  assert.deepEqual(header.pinned, ['core/conversation.export']);
  assert.equal(header.visibility.get('core/conversation.new-chat'), 'more');
  assert.equal(header.visibility.get('core/conversation.share'), 'hidden');

  assert.equal(backgroundActivityPlacementVisibility(read, 'compact'), 'pinned');

  const composer = conversationActionLayout(read, 'compact', 'composer');
  assert.equal(composer.visibility.get('core/composer.open-attachments'), 'hidden');
  assert.equal(composer.edited.has('core/composer.model'), true);
  assert.equal(composer.presentation?.entries?.find(e => e.id === 'core/composer.model')?.variant, 'compact');

  const inbox = secondaryPlacementLayout(read, 'compact', 'inboxList');
  assert.equal(inbox.visibility.get('core/inbox.search'), 'hidden');
  assert.equal(inbox.visibility.get('core/inbox.filters'), 'pinned');

  // When resolved is absent (e.g. legacy Hub or instant preview before post-write GET), resolveRegionWithFallback falls back.
  const withoutResolved = { ...read, resolved: undefined };
  const fallback = resolveRegionWithFallback(withoutResolved, 'harmony:regular', {
    regionId: 'core/conversation.header',
    countRule: 'overflow',
    entries: [{ id: 'core/conversation.new-chat', visibility: 'pinned' }],
  });
  assert.equal(fallback.fromServerResolved, false);
  assert.equal(findResolvedRegion(withoutResolved.resolved, 'harmony:regular', 'core/conversation.header'), undefined);
  assert.equal(fallback.bucket.entries[0].source, 'released');
});
