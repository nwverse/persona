import { describe, expect, it } from "vitest";
import { RECENT_DEFAULT } from "./sidebar-recent";
import {
  releasedBackgroundActivitySpec,
  releasedComposerActionsSpec,
  releasedComposerDraftToolsSpec,
  releasedComposerSavedPromptsSpec,
  releasedComposerStatusBarSpec,
  releasedComposerTrailingSpec,
  releasedConversationChromeSpec,
  releasedConversationHeaderSpec,
  releasedMessageFooterSpec,
  releasedMessageMoreSpec,
  releasedMessageProcessBlocksSpec,
  releasedSidebarAgentsSpec,
  releasedSidebarConversationsSpec,
  releasedSidebarFooterSpec,
  releasedSidebarHeaderSpec,
  type MessageMoreMount,
} from "./ui-placements-released";
import { WEB_UI_PLACEMENTS_RELEASED, type UIPlacementReleasedRegion } from "./ui-placements-released.gen";
import type { ReleasedRegionSpec } from "./ui-placements-resolve";
import type { UIPlacementVisibility } from "./ui-placements-wire";
import { releasedAgentsHistorySpec } from "../views/agents/agents-history-placements";
import {
  CONVERSATION_HEADER_REGION,
  conversationHeaderPlacementBinding,
  resolveConversationHeaderPlacements,
  type PlacementID as ConversationHeaderEntryID,
} from "../views/chat/conversation-header-placements";
import {
  attachmentsMenuPlacementBinding,
  headerActionsPlacementBinding,
  headerOverflowPlacementBinding,
} from "../views/chat/fixed-chat-placements";
import { releasedSelectionToolbarSpec } from "../views/chat/selection-toolbar-placements";
import { releasedMobileTabBarSpec } from "../views/phone-tab-bar-placements";
import { releasedSidebarConversationMenuSpec } from "../views/sidebar-conversation-menu-placements";
import { releasedSidebarHoverCardSpec } from "../views/sidebar-hover-card-placements";

const SCOPES = ["web:regular", "web:compact"] as const;
const MESSAGE_MORE_MOUNTS: readonly MessageMoreMount[] = ["desktop", "context", "side"];

function generatedRegion(regionId: string, scope: (typeof SCOPES)[number]): UIPlacementReleasedRegion {
  const byScope = WEB_UI_PLACEMENTS_RELEASED[regionId];
  expect(byScope, `missing region ${regionId} in ui-placements-released.gen.ts`).toBeDefined();
  const region = byScope?.[scope];
  expect(region, `missing scope ${scope} for ${regionId} in ui-placements-released.gen.ts`).toBeDefined();
  return region!;
}

function assertSpecMatchesGenerated(
  spec: ReleasedRegionSpec<string>,
  scope: (typeof SCOPES)[number],
  options?: { expectedGeneratedLimit?: number },
): void {
  const gen = generatedRegion(spec.regionId, scope);
  expect(spec.countRule).toBe(gen.count_rule);
  if (options?.expectedGeneratedLimit !== undefined) {
    expect(spec.limit).toBeUndefined();
    expect(gen.limit).toBe(options.expectedGeneratedLimit);
  } else {
    expect(spec.limit).toBe(gen.limit);
  }
  expect(spec.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility }))).toEqual(
    gen.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility })),
  );
}

function fixedBindingToReleasedSpec(binding: {
  readonly region: string;
  readonly shipped: "pinned" | "more";
  readonly entries: Readonly<Record<string, "hidden" | { readonly key: string; readonly defaultVisibility: "hidden"; readonly shipped?: "pinned" | "more" }>>;
}): ReleasedRegionSpec<string> {
  return {
    regionId: binding.region,
    countRule: "none",
    entries: Object.entries(binding.entries).map(([id, entry]) => ({
      id,
      visibility: typeof entry === "string" ? binding.shipped : (entry.shipped ?? binding.shipped),
    })),
  };
}

describe("Web hand-written released specs vs ui-placements-released.gen.ts", () => {
  const simpleRegions: ReadonlyArray<{
    name: string;
    build: () => ReleasedRegionSpec<string>;
    expectedGeneratedLimit?: number;
  }> = [
    { name: "core/conversation.header-actions", build: () => fixedBindingToReleasedSpec(headerActionsPlacementBinding) },
    { name: "core/conversation.header-overflow", build: () => fixedBindingToReleasedSpec(headerOverflowPlacementBinding) },
    { name: "core/conversation.chrome", build: releasedConversationChromeSpec },
    { name: "core/composer.actions", build: releasedComposerActionsSpec },
    { name: "core/composer.attachments-menu", build: () => fixedBindingToReleasedSpec(attachmentsMenuPlacementBinding) },
    { name: "core/composer.status-bar", build: releasedComposerStatusBarSpec },
    { name: "core/composer.draft-tools", build: releasedComposerDraftToolsSpec },
    { name: "core/composer.trailing-actions", build: releasedComposerTrailingSpec },
    { name: "core/message.footer", build: releasedMessageFooterSpec },
    { name: "core/message.selection-toolbar", build: releasedSelectionToolbarSpec },
    { name: "core/navigation.mobile-tab-bar", build: releasedMobileTabBarSpec },
    { name: "core/agents.history-actions", build: releasedAgentsHistorySpec },
    { name: "core/navigation.sidebar-header", build: releasedSidebarHeaderSpec },
    {
      name: "core/navigation.sidebar-conversations",
      build: releasedSidebarConversationsSpec,
      // Known intentional difference: catalog sets default limit 5; hand-written spec omits limit and falls back to RECENT_DEFAULT.
      expectedGeneratedLimit: RECENT_DEFAULT,
    },
    { name: "core/navigation.sidebar-agents", build: releasedSidebarAgentsSpec },
    { name: "core/navigation.sidebar-footer", build: releasedSidebarFooterSpec },
    { name: "core/navigation.sidebar-conversation-menu", build: releasedSidebarConversationMenuSpec },
    { name: "core/navigation.sidebar-hover-card", build: releasedSidebarHoverCardSpec },
  ];

  for (const item of simpleRegions) {
    it.each(SCOPES)(`matches generated catalog for ${item.name} (%s)`, (scope) => {
      const spec = item.build();
      expect(spec.regionId).toBe(item.name);
      assertSpecMatchesGenerated(spec, scope, {
        expectedGeneratedLimit: item.expectedGeneratedLimit,
      });
    });
  }

  it.each(SCOPES)("matches generated catalog for core/message.more across desktop/context/side mounts (%s)", (scope) => {
    const gen = generatedRegion("core/message.more", scope);
    for (const mount of MESSAGE_MORE_MOUNTS) {
      const spec = releasedMessageMoreSpec(mount);
      expect(spec.regionId).toBe("core/message.more");
      expect(spec.countRule).toBe(gen.count_rule);
      expect(spec.limit).toBe(gen.limit);
      expect(spec.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility }))).toEqual(
        gen.entries.map((entry) => ({
          id: entry.id,
          visibility: entry.mounts?.[mount]?.visibility ?? entry.visibility,
        })),
      );
    }
  });

  it.each(SCOPES)("matches generated catalog for core/message.process-blocks (%s)", (scope) => {
    const gen = generatedRegion("core/message.process-blocks", scope);
    const bgSpec = releasedBackgroundActivitySpec();
    const blocksSpec = releasedMessageProcessBlocksSpec();
    expect(bgSpec.regionId).toBe("core/message.process-blocks");
    expect(blocksSpec.regionId).toBe("core/message.process-blocks");
    expect(bgSpec.countRule).toBe(gen.count_rule);
    expect(blocksSpec.countRule).toBe(gen.count_rule);
    expect(bgSpec.limit).toBe(gen.limit);
    expect(blocksSpec.limit).toBe(gen.limit);
    const combined = [...bgSpec.entries, ...blocksSpec.entries];
    expect(combined.map((entry) => ({ id: entry.id, visibility: entry.visibility }))).toEqual(
      gen.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility })),
    );
  });

  it.each([
    { scope: "web:regular" as const, formFactor: "regular" as const, logicalWidth: 1024 },
    { scope: "web:compact" as const, formFactor: "compact" as const, logicalWidth: 390 },
  ])("matches generated catalog for core/conversation.header via real call site (%s)", ({ scope, formFactor, logicalWidth }) => {
    const gen = generatedRegion(CONVERSATION_HEADER_REGION, scope);
    const specMeta = releasedConversationHeaderSpec([], () => "more", formFactor);
    expect(specMeta.regionId).toBe(gen.region_id);
    expect(specMeta.countRule).toBe(gen.count_rule);
    expect(specMeta.limit).toBe(gen.limit);

    const allHeaderIds = Object.keys(conversationHeaderPlacementBinding.entries) as ConversationHeaderEntryID[];
    const offered = allHeaderIds.map((id) => ({ id, onSelect: () => {} }));
    const resolved = resolveConversationHeaderPlacements(logicalWidth, offered, undefined);

    const expectedPinned = gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id);
    const expectedMore = gen.entries.filter((e) => e.visibility === "more").map((e) => e.id);
    const expectedHidden = gen.entries.filter((e) => e.visibility === "hidden").map((e) => e.id);

    expect(resolved.toolbar.map((a) => a.key)).toEqual(expectedPinned);
    expect(resolved.overflow.map((a) => a.key)).toEqual(expectedMore);
    expect([...resolved.hiddenIds]).toEqual(expectedHidden);

    const visibilityById = new Map<string, UIPlacementVisibility>();
    for (const action of resolved.toolbar) visibilityById.set(action.key, "pinned");
    for (const action of resolved.overflow) visibilityById.set(action.key, "more");
    for (const id of resolved.hiddenIds) visibilityById.set(id, "hidden");
    expect(visibilityById.size).toBe(gen.entries.length);
    for (const entry of gen.entries) {
      expect(visibilityById.get(entry.id)).toBe(entry.visibility);
    }

    // Verify overflow countRule behavior at the real call site (spills past limit into overflow).
    const limited = resolveConversationHeaderPlacements(logicalWidth, offered, {
      compact: { entries: [], limit: 1 },
      regular: { entries: [], limit: 1 },
    });
    expect(limited.toolbar.map((a) => a.key)).toEqual(expectedPinned.slice(0, 1));
    expect(limited.overflow.map((a) => a.key)).toEqual([...expectedPinned.slice(1), ...expectedMore]);

    // Verify full interleaved canonical order: pinning any non-pinned entry places it at the catalog's exact relative slot.
    for (const entry of gen.entries) {
      if (entry.visibility === "pinned") continue;
      const singlePinned = resolveConversationHeaderPlacements(logicalWidth, offered, {
        compact: { entries: [{ id: entry.id as ConversationHeaderEntryID, visibility: "pinned" }] },
        regular: { entries: [{ id: entry.id as ConversationHeaderEntryID, visibility: "pinned" }] },
      });
      const expectedWithEntryPinned = gen.entries
        .filter((e) => e.visibility === "pinned" || e.id === entry.id)
        .map((e) => e.id);
      expect(singlePinned.toolbar.map((a) => a.key)).toEqual(expectedWithEntryPinned);
    }
  });

  it("skips dynamic region core/composer.saved-prompts which is absent from the static catalog", () => {
    const spec = releasedComposerSavedPromptsSpec();
    expect(spec.regionId).toBe("core/composer.saved-prompts");
    expect(spec.allowDynamicIds).toBe(true);
    expect(WEB_UI_PLACEMENTS_RELEASED[spec.regionId]).toBeUndefined();
  });
});
