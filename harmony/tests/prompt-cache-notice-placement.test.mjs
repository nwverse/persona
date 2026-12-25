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
  CONVERSATION_CHROME_REGION,
  PROMPT_CACHE_NOTICE_PLACEMENT_ID,
  showPromptCacheNotice,
} = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const {
  secondaryPlacementLayout,
  secondaryPlacementSections,
} = await import('../entry/src/main/ets/core/SecondaryPlacements.ts');
const { ShellPlacements } = await import('../entry/src/main/ets/core/ShellHosts.ts');

const REGION = 'core/conversation.chrome';
const ENTRY = 'core/conversation.prompt-cache-notice';
const OWNER = { kind: 'hub_public', hub_scope: 'example-hub', manager_id: 'carrier' };

function makeRead(overrides = [], baseline = undefined) {
  const defaultBaseline = [{
    scope: 'global',
    region_id: REGION,
    entries: [{ id: ENTRY, visibility: 'hidden', binding: { hosts: ['web', 'harmony'] } }],
  }];
  return {
    layout: {
      owner: OWNER,
      revision: 'rev-1',
      baseline: baseline === undefined ? defaultBaseline : baseline,
      overrides,
    },
    recommendation: {
      digest: 'catalog-1',
      baseline: defaultBaseline,
    },
  };
}

test('core/conversation.prompt-cache-notice defaults to hidden across cold start, default layout, old hub, and web-only bindings', () => {
  assert.equal(CONVERSATION_CHROME_REGION, REGION);
  assert.equal(PROMPT_CACHE_NOTICE_PLACEMENT_ID, ENTRY);

  const emptyOldHub = {
    layout: { owner: OWNER, revision: 'rev-old', baseline: [], overrides: [] },
    recommendation: { digest: 'old', baseline: [] },
  };
  const webOnlyPinned = makeRead([], [{
    scope: 'global',
    region_id: REGION,
    entries: [{ id: ENTRY, visibility: 'pinned', binding: { hosts: ['web'] } }],
  }]);

  for (const form of ['compact', 'regular']) {
    for (const snapshot of [undefined, makeRead(), emptyOldHub, webOnlyPinned]) {
      assert.equal(showPromptCacheNotice(snapshot, form), false, `expected hidden on ${form}`);
      assert.equal(new ShellPlacements(snapshot, form).showPromptCacheNotice, false, `expected ShellPlacements hidden on ${form}`);
    }
  }
});

test('core/conversation.prompt-cache-notice shows only when explicitly projected pinned for HarmonyOS in the active form factor', () => {
  for (const activeForm of ['compact', 'regular']) {
    const pinnedRead = makeRead([{
      scope: `harmony:${activeForm}`,
      region_id: REGION,
      entries: [{ id: ENTRY, visibility: 'pinned' }],
    }]);
    for (const form of ['compact', 'regular']) {
      assert.equal(showPromptCacheNotice(pinnedRead, form), form === activeForm);
      assert.equal(new ShellPlacements(pinnedRead, form).showPromptCacheNotice, form === activeForm);
    }

    const moreRead = makeRead([{
      scope: `harmony:${activeForm}`,
      region_id: REGION,
      entries: [{ id: ENTRY, visibility: 'more' }],
    }]);
    assert.equal(showPromptCacheNotice(moreRead, activeForm), false);

    const hiddenRead = makeRead([{
      scope: `harmony:${activeForm}`,
      region_id: REGION,
      entries: [{ id: ENTRY, visibility: 'hidden' }],
    }]);
    assert.equal(showPromptCacheNotice(hiddenRead, activeForm), false);
  }
});

test('SecondaryPlacements registers core/conversation.chrome -> core/conversation.prompt-cache-notice hidden by default with 4-locale copy', () => {
  assert.deepEqual(secondaryPlacementSections('chat'), ['conversationChrome']);
  for (const form of ['compact', 'regular']) {
    assert.equal(
      secondaryPlacementLayout(undefined, form, 'conversationChrome').visibility.get(ENTRY),
      'hidden',
    );
  }
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const entries = JSON.parse(readFileSync(
      new URL(`../entry/src/main/resources/${locale}/element/secondary_placements.json`, import.meta.url),
      'utf8',
    )).string;
    const names = new Set(entries.map(item => item.name));
    assert.equal(names.has('conversation_layout_chat_chrome'), true, `${locale} missing conversation_layout_chat_chrome`);
    assert.equal(names.has('conversation_layout_prompt_cache_notice'), true, `${locale} missing conversation_layout_prompt_cache_notice`);
  }
});

test('Conversation.ets gates PromptCacheExpiryBanner on shellPlacements.showPromptCacheNotice', () => {
  const convSrc = readFileSync(
    new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url),
    'utf8',
  );
  assert.match(convSrc, /if\s*\(!this\.model\.demo\s*&&\s*this\.shellPlacements\.showPromptCacheNotice\)\s*PromptCacheExpiryBanner\(/);
});
