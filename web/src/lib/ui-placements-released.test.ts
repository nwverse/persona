import { describe, expect, it } from "vitest";
import { RECENT_DEFAULT } from "./sidebar-recent";
import type { PublicPlacements } from "./ui-placements-client";
import type { UIPlacementFormFactor } from "./ui-placements-projection";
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
import type {
  PlacementsWithResolved,
  ReleasedRegionSpec,
  ResolvedUIPlacementRegion,
} from "./ui-placements-resolve";
import {
  uIPlacementManagerID,
  uIPlacementRevision,
  type UIPlacementCountRule,
  type UIPlacementVisibility,
} from "./ui-placements-wire";
import { projectAgentRowMenu } from "../views/agents/agent-row-menu-placements";
import { projectAgentsDirectory } from "../views/agents/agents-directory-placements";
import { projectAgentsHistory, releasedAgentsHistorySpec } from "../views/agents/agents-history-placements";
import { projectAgentsLaunchBar } from "../views/agents/agents-launch-bar-placements";
import { projectConversationTaskTray } from "../views/assistant/conversation-task-tray-placements";
import { projectRoutinesAttention } from "../views/assistant/routines-attention-placements";
import { projectSchedulesAutomationToolbar, projectUsageTaskOutcomesRow } from "../views/assistant/schedules-automation-placements";
import { projectTaskOutcomes } from "../views/assistant/task-outcomes-placements";
import { projectAgyAccountPlacements } from "../views/chat/agy-account-placements";
import { projectBackgroundActivity } from "../views/chat/background-activity-placements";
import { projectCheckpointFork } from "../views/chat/checkpoint-fork-placements";
import { projectCompactWindow } from "../views/chat/compact-window-placements";
import { resolveComposerLayout, type ComposerScene } from "../views/chat/composer-layout/resolve";
import { projectConversationChrome } from "../views/chat/conversation-chrome-placements";
import {
  CONVERSATION_HEADER_REGION,
  conversationHeaderPlacementBinding,
  projectConversationHeaderPlacements,
  projectConversationTasks,
  resolveConversationHeaderPlacements,
  type PlacementID as ConversationHeaderEntryID,
} from "../views/chat/conversation-header-placements";
import {
  attachmentsMenuPlacementBinding,
  fixedChatKeys,
  headerActionsPlacementBinding,
  headerOverflowPlacementBinding,
} from "../views/chat/fixed-chat-placements";
import {
  messageMorePlacementBinding,
  messageMoreVisibility,
  resolveMessageFooterPlacements,
} from "../views/chat/message-footer-placements";
import {
  projectBackgroundActivityFolded,
  projectMessageProcessBlocks,
} from "../views/chat/message-process-blocks-placements";
import { projectRewind } from "../views/chat/rewind-placements";
import {
  releasedSelectionToolbarSpec,
  resolveSelectionToolbarPlacements,
} from "../views/chat/selection-toolbar-placements";
import { projectHealthStarter } from "../views/health-starter-placements";
import { projectInboxDetailToolbar } from "../views/inbox/inbox-detail-toolbar-placements";
import { projectInboxListToolbar } from "../views/inbox/inbox-list-toolbar-placements";
import { projectWebPreviewToolbar } from "../views/link/web-preview-toolbar-placements";
import { projectDevicesActions } from "../views/machines/devices-actions-placements";
import { projectOnlineMeetings } from "../views/meetings/online-meetings-placements";
import { projectMessagesWorkspaceToolbar } from "../views/messages/messages-workspace-placements";
import { projectOverviewHeader } from "../views/overview-header-placements";
import { projectMobileTabBar, releasedMobileTabBarSpec } from "../views/phone-tab-bar-placements";
import { projectFileBrowserToolbar, projectTouchedOnlyPlacement } from "../views/session/files/file-browser-toolbar-placements";
import { projectFilePreviewToolbar } from "../views/session/files/file-preview-toolbar-placements";
import { projectWorkspaceTabs } from "../views/session/files/workspace-tabs-placements";
import { projectMeetingAutoJoin } from "../views/settings/integrations/meeting-auto-join-placements";
import {
  releasedSidebarConversationMenuSpec,
  resolveSidebarConversationMenuPlacements,
} from "../views/sidebar-conversation-menu-placements";
import {
  projectSidebarHoverCard,
  releasedSidebarHoverCardSpec,
} from "../views/sidebar-hover-card-placements";
import {
  projectSidebarAgents,
  projectSidebarConversations,
  projectSidebarFooter,
  projectSidebarHeader,
} from "../views/sidebar-placements";
import { projectSpacesActions } from "../views/spaces/spaces-actions-placements";
import { projectTasksBoardToolbar } from "../views/tasks/tasks-board-toolbar-placements";
import { projectTasksDetailToolbar } from "../views/tasks/tasks-detail-toolbar-placements";
import { projectTasksDirectionOkr } from "../views/tasks/tasks-direction-okr-placements";
import { projectTerminalActions } from "../views/terminal/terminal-actions-placements";
import { projectUsagePopover } from "../views/usage-popover-placements";
import { projectWorkspaceBoard } from "../views/workspace-board/workspace-board-placements";
import { projectWorkspaceNewTab } from "../views/workspace-new-tab-placements";
import { projectWorktreeActions } from "../views/worktree-actions-placements";

const SCOPES = ["web:regular", "web:compact"] as const;
type WebScope = (typeof SCOPES)[number];
const FORM_FACTORS: ReadonlyArray<{ scope: WebScope; formFactor: UIPlacementFormFactor }> = [
  { scope: "web:regular", formFactor: "regular" },
  { scope: "web:compact", formFactor: "compact" },
];
const MESSAGE_MORE_MOUNTS: readonly MessageMoreMount[] = ["desktop", "context", "side"];

const COVERED_REGIONS = new Set<string>();
const SKIPPED_CATALOG_REGIONS: Readonly<Record<string, string>> = {};

function generatedRegion(regionId: string, scope: WebScope): UIPlacementReleasedRegion {
  const byScope = WEB_UI_PLACEMENTS_RELEASED[regionId];
  expect(byScope, `missing region ${regionId} in ui-placements-released.gen.ts`).toBeDefined();
  const region = byScope?.[scope];
  expect(region, `missing scope ${scope} for ${regionId} in ui-placements-released.gen.ts`).toBeDefined();
  return region!;
}

function makeAllPinnedLimitPlacements(regionId: string, scope: WebScope, ids: readonly string[], limit: number): PublicPlacements {
  const entries = ids.map((id) => ({
    id,
    visibility: "pinned" as UIPlacementVisibility,
    binding: { hosts: ["web" as const] },
  }));
  const bucket = {
    scope,
    region_id: regionId,
    limit,
    entries,
  };
  return {
    layout: {
      version: 1,
      baseline: [bucket],
      overrides: [],
    },
    recommendation: {
      version: 1,
      baseline: [bucket],
    },
    effective: [bucket],
  } as unknown as PublicPlacements;
}

function assertSpecMatchesGenerated(
  spec: ReleasedRegionSpec<string>,
  scope: WebScope,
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

describe("Web hand-written released specs vs ui-placements-released.gen.ts (21 shared-resolver regions)", () => {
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
    COVERED_REGIONS.add(item.name);
    it.each(SCOPES)(`matches generated catalog for ${item.name} (%s)`, (scope) => {
      const spec = item.build();
      expect(spec.regionId).toBe(item.name);
      assertSpecMatchesGenerated(spec, scope, {
        expectedGeneratedLimit: item.expectedGeneratedLimit,
      });
    });
  }

  COVERED_REGIONS.add("core/message.more");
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

  COVERED_REGIONS.add("core/message.process-blocks");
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

  COVERED_REGIONS.add(CONVERSATION_HEADER_REGION);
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

    const limited = resolveConversationHeaderPlacements(logicalWidth, offered, {
      compact: { entries: [], limit: 1 },
      regular: { entries: [], limit: 1 },
    });
    expect(limited.toolbar.map((a) => a.key)).toEqual(expectedPinned.slice(0, 1));
    expect(limited.overflow.map((a) => a.key)).toEqual([...expectedPinned.slice(1), ...expectedMore]);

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

describe("Web secondary placement projectors (placements = undefined) vs ui-placements-released.gen.ts (33 regions)", () => {
  function checkSecondary(
    regionId: string,
    verify: (params: {
      scope: WebScope;
      formFactor: UIPlacementFormFactor;
      gen: UIPlacementReleasedRegion;
      limitProbe: PublicPlacements;
    }) => void,
  ): void {
    COVERED_REGIONS.add(regionId);
    it.each(FORM_FACTORS)(`matches generated catalog for ${regionId} ($scope)`, ({ scope, formFactor }) => {
      const gen = generatedRegion(regionId, scope);
      expect(gen.limit).toBeUndefined();
      const limitProbe = makeAllPinnedLimitPlacements(regionId, scope, gen.entries.map((e) => e.id), 0);
      verify({ scope, formFactor, gen, limitProbe });
    });
  }

  function assertBooleanVisibility(
    gen: UIPlacementReleasedRegion,
    actualShown: Readonly<Record<string, boolean>>,
  ): void {
    const expected = Object.fromEntries(gen.entries.map((e) => [e.id, e.visibility !== "hidden"]));
    expect(actualShown).toEqual(expected);
  }

  function assertTriStateVisibility(
    gen: UIPlacementReleasedRegion,
    actual: Readonly<Record<string, UIPlacementVisibility>>,
  ): void {
    const expected = Object.fromEntries(gen.entries.map((e) => [e.id, e.visibility]));
    expect(actual).toEqual(expected);
  }

  function assertObservedCountRule(expected: UIPlacementCountRule, observed: UIPlacementCountRule): void {
    expect(observed).toBe(expected);
  }

  // 1. core/conversation.checkpoint-fork
  checkSecondary("core/conversation.checkpoint-fork", ({ formFactor, gen, limitProbe }) => {
    const res = projectCheckpointFork(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.checkpoint-fork-adopt": res.showAdopt,
      "core/conversation.checkpoint-fork-discard": res.showDiscard,
    });
    const lim = projectCheckpointFork(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showAdopt && lim.showDiscard ? "none" : "truncate");
  });

  // 2. core/conversation.rewind
  checkSecondary("core/conversation.rewind", ({ formFactor, gen, limitProbe }) => {
    const res = projectRewind(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/conversation.rewind-turn": res.showTurn });
    const lim = projectRewind(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showTurn ? "none" : "truncate");
  });

  // 3. core/conversation.compact-window
  checkSecondary("core/conversation.compact-window", ({ formFactor, gen, limitProbe }) => {
    const res = projectCompactWindow(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.compact-window-override": res.override,
      "core/conversation.compact-window-apply-global": res.applyGlobal,
    });
    const lim = projectCompactWindow(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.override && lim.applyGlobal ? "none" : "truncate");
  });

  // 4. core/conversation.background-drawer
  checkSecondary("core/conversation.background-drawer", ({ formFactor, gen, limitProbe }) => {
    const res = projectBackgroundActivity(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/conversation.background-mark-seen": res.showMarkSeen,
      "core/conversation.background-open-routines": res.showOpenRoutines,
    });
    const lim = projectBackgroundActivity(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showMarkSeen && lim.showOpenRoutines ? "none" : "truncate");
  });

  // 5. core/model.agy-accounts
  checkSecondary("core/model.agy-accounts", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgyAccountPlacements(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/model.agy-manage-accounts": res.showManageAccounts });
    const lim = projectAgyAccountPlacements(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showManageAccounts ? "none" : "truncate");
  });

  // 6. core/conversation.task-tray
  checkSecondary("core/conversation.task-tray", ({ formFactor, gen, limitProbe }) => {
    const res = projectConversationTaskTray(undefined, formFactor);
    const capsuleIds = res.capsuleOrder.map((k) => `core/conversation.task-tray-${k}`);
    assertBooleanVisibility(gen, {
      "core/conversation.task-tray-bar": res.showBar,
      ...Object.fromEntries(
        gen.entries
          .filter((e) => e.id !== "core/conversation.task-tray-bar")
          .map((e) => [e.id, capsuleIds.includes(e.id)]),
      ),
    });
    expect(capsuleIds).toEqual(
      gen.entries.filter((e) => e.id !== "core/conversation.task-tray-bar" && e.visibility !== "hidden").map((e) => e.id),
    );
    const lim = projectConversationTaskTray(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.capsuleOrder.length === 0 ? "truncate" : "none");
  });

  // 7. core/files.preview-toolbar
  checkSecondary("core/files.preview-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectFilePreviewToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const headerSet = new Set([
      "core/files.view-mode",
      "core/files.edit",
      "core/files.review-comments",
      "core/files.publish-review",
      "core/files.preview-reload",
      "core/files.preview-history",
    ]);
    expect(res.pinned).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "more").map((e) => e.id));
    const lim = projectFilePreviewToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length > 0 ? "overflow" : "none");
  });

  // 8. core/usage.popover
  checkSecondary("core/usage.popover", ({ formFactor, gen, limitProbe }) => {
    const res = projectUsagePopover(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/usage.refresh": res.showRefresh,
      "core/usage.view-toggle": res.showViewToggle,
      "core/usage.scale-toggle": res.showScaleToggle,
      "core/usage.pinned-bar": res.showPinnedBar,
      "core/usage.reset-timeline": res.showResetTimeline,
      "core/usage.unconnected": res.showUnconnected,
    });
    const headerIds = new Set(["core/usage.refresh", "core/usage.view-toggle", "core/usage.scale-toggle"]);
    expect(res.headerActionOrder).toEqual(
      gen.entries.filter((e) => headerIds.has(e.id) && e.visibility !== "hidden").map((e) => e.id),
    );
    const lim = projectUsagePopover(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.headerActionOrder.length === 3 ? "none" : "truncate");
  });

  // 9. core/usage.task-outcomes
  checkSecondary("core/usage.task-outcomes", ({ formFactor, gen, limitProbe }) => {
    const res = projectTaskOutcomes(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/usage.task-outcomes.filter-all": res.filterAllVisible,
      "core/usage.task-outcomes.filter-upgraded": res.filterUpgradedVisible,
      "core/usage.task-outcomes.filter-unknown": res.filterUnknownVisible,
      "core/usage.task-outcomes.filter-open": res.filterOpenVisible,
      "core/usage.task-outcomes.nature-filter": res.natureVisible,
      "core/usage.task-outcomes.type-filter": res.typeFilterVisible,
      "core/usage.task-outcomes.open-detail": res.openDetailVisible,
    });
    const lim = projectTaskOutcomes(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.filterAllVisible && lim.openDetailVisible ? "none" : "truncate");
  });

  // 10. core/shell.side-workspace
  checkSecondary("core/shell.side-workspace", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorkspaceNewTab(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/shell.side-workspace-new-tab": res.newTab });
    const lim = projectWorkspaceNewTab(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.newTab ? "none" : "truncate");
  });

  // 11. core/inbox.list-toolbar
  checkSecondary("core/inbox.list-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectInboxListToolbar(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/inbox.filters": res.showFilters,
      "core/inbox.search": res.showSearch,
      "core/inbox.folders": res.showFolders,
      "core/inbox.source-scopes": res.showSourceScopes,
      "core/inbox.history": res.showHistory,
      "core/inbox.history-refresh": res.showHistoryRefresh,
      "core/inbox.selection-actions": res.showSelectionActions,
    });
    expect(res.visible).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    const listSet = new Set(["core/inbox.filters", "core/inbox.search", "core/inbox.folders"]);
    expect(res.listOrder).toEqual(gen.entries.filter((e) => listSet.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    const lim = projectInboxListToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.visible.length === 0 ? "truncate" : "none");
  });

  // 12. core/agents.directory-actions
  checkSecondary("core/agents.directory-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgentsDirectory(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const toolbarSet = new Set([
      "core/agents.directory-terminal-history",
      "core/agents.directory-new-agent",
      "core/agents.directory-new-terminal",
      "core/agents.directory-shell",
    ]);
    expect(res.toolbarOrder).toEqual(
      gen.entries.filter((e) => toolbarSet.has(e.id) && e.visibility === "pinned").map((e) => e.id),
    );
    const lim = projectAgentsDirectory(limitProbe, formFactor);
    const allMore = gen.entries.every((e) => lim.visibility[e.id as keyof typeof lim.visibility] === "more");
    assertObservedCountRule(gen.count_rule, allMore ? "overflow" : "none");
  });

  // 13. core/agents.row-menu
  checkSecondary("core/agents.row-menu", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgentRowMenu(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectAgentRowMenu(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 14. core/agents.worktree-actions
  checkSecondary("core/agents.worktree-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorktreeActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectWorktreeActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 15. core/agents.workspace-board-toolbar
  checkSecondary("core/agents.workspace-board-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorkspaceBoard(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const cardSet = new Set([
      "core/agents.board-move",
      "core/agents.board-pin",
      "core/agents.board-rename",
      "core/agents.board-reorder",
    ]);
    expect(res.cardMenuOrder).toEqual(
      gen.entries.filter((e) => cardSet.has(e.id) && e.visibility !== "hidden").map((e) => e.id),
    );
    const lim = projectWorkspaceBoard(limitProbe, formFactor);
    const allMore = gen.entries.every((e) => lim.visibility[e.id as keyof typeof lim.visibility] === "more");
    assertObservedCountRule(gen.count_rule, allMore ? "overflow" : "none");
  });

  // 16. core/agents.launch-bar
  checkSecondary("core/agents.launch-bar", ({ formFactor, gen, limitProbe }) => {
    const res = projectAgentsLaunchBar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectAgentsLaunchBar(limitProbe, formFactor);
    const allMore = gen.entries.every((e) => lim.visibility[e.id as keyof typeof lim.visibility] === "more");
    assertObservedCountRule(gen.count_rule, allMore ? "overflow" : "none");
  });

  // 17. core/files.browser-toolbar
  checkSecondary("core/files.browser-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectFileBrowserToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    expect(projectTouchedOnlyPlacement(undefined, formFactor).shown).toBe(
      gen.entries.find((e) => e.id === "core/files.touched-only")?.visibility !== "hidden",
    );
    const lim = projectFileBrowserToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 18. core/files.workspace-tabs
  checkSecondary("core/files.workspace-tabs", ({ formFactor, gen, limitProbe }) => {
    const res = projectWorkspaceTabs(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectWorkspaceTabs(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 19. core/terminal.history-and-pane-actions
  checkSecondary("core/terminal.history-and-pane-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectTerminalActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.order).toEqual(gen.entries.map((e) => e.id));
    const lim = projectTerminalActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 20. core/inbox.detail-toolbar
  checkSecondary("core/inbox.detail-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectInboxDetailToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const headerSet = new Set([
      "core/inbox.link-task",
      "core/inbox.create-todo",
      "core/inbox.open-source",
      "core/inbox.hand-off",
    ]);
    expect(res.pinnedHeader).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    expect(res.moreHeader).toEqual(gen.entries.filter((e) => headerSet.has(e.id) && e.visibility === "more").map((e) => e.id));
    const lim = projectInboxDetailToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinnedHeader.length === 0 && lim.moreHeader.length === 4 ? "overflow" : "none");
  });

  // 21. core/overview.header
  checkSecondary("core/overview.header", ({ formFactor, gen, limitProbe }) => {
    const res = projectOverviewHeader(undefined, formFactor);
    assertBooleanVisibility(gen, { "core/overview.follow-all": res.showFollowAll });
    const lim = projectOverviewHeader(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showFollowAll ? "none" : "truncate");
  });

  // 22. core/tasks.board-toolbar
  checkSecondary("core/tasks.board-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectTasksBoardToolbar(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/tasks.board-find": res.showBoardFind,
      "core/tasks.open-detail": res.showOpenDetail,
    });
    expect(res.visible).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    const lim = projectTasksBoardToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.visible.length === 0 ? "truncate" : "none");
  });

  // 23. core/tasks.direction-okr
  checkSecondary("core/tasks.direction-okr", ({ formFactor, gen, limitProbe }) => {
    const res = projectTasksDirectionOkr(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "module/task-workspace/direction-okr": res.shown,
      "module/task-workspace/direction-okr-collection": res.collectionShown,
    });
    const lim = projectTasksDirectionOkr(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.shown && lim.collectionShown ? "none" : "truncate");
  });

  // 24. core/tasks.detail-toolbar
  checkSecondary("core/tasks.detail-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectTasksDetailToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    const nonHeader = new Set([
      "core/tasks.open-deliverables",
      "core/tasks.watch-info",
      "core/tasks.story-diagram",
      ...gen.entries.map((e) => e.id).filter((id) => id.startsWith("core/tasks.story-")),
    ]);
    expect(res.pinnedHeader).toEqual(gen.entries.filter((e) => !nonHeader.has(e.id) && e.visibility === "pinned").map((e) => e.id));
    expect(res.moreHeader).toEqual(gen.entries.filter((e) => !nonHeader.has(e.id) && e.visibility === "more").map((e) => e.id));
    const lim = projectTasksDetailToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinnedHeader.length === 0 && lim.moreHeader.length > 0 ? "overflow" : "none");
  });

  // 25. core/schedules.automation-toolbar
  checkSecondary("core/schedules.automation-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectSchedulesAutomationToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    expect(projectUsageTaskOutcomesRow(undefined, formFactor).usageTaskOutcomesRowVisible).toBe(
      gen.entries.find((e) => e.id === "core/schedules.usage-task-outcomes")?.visibility === "pinned",
    );
    const lim = projectSchedulesAutomationToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 26. core/schedules.attention
  checkSecondary("core/schedules.attention", ({ formFactor, gen, limitProbe }) => {
    const res = projectRoutinesAttention(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "core/schedules.attention-open-chat": res.showOpenChat,
      "core/schedules.attention-discuss-main": res.showDiscussMain,
      "core/schedules.attention-mark-handled": res.showMarkHandled,
      "core/schedules.attention-mark-seen": res.showMarkSeen,
      "core/schedules.attention-toggle-quiet": res.showToggleQuiet,
    });
    const lim = projectRoutinesAttention(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.showOpenChat && lim.showToggleQuiet ? "none" : "truncate");
  });

  // 27. core/devices.actions
  checkSecondary("core/devices.actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectDevicesActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectDevicesActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 28. core/projects.spaces-actions
  checkSecondary("core/projects.spaces-actions", ({ formFactor, gen, limitProbe }) => {
    const res = projectSpacesActions(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.activeOrder).toEqual(gen.entries.filter((e) => e.visibility !== "hidden").map((e) => e.id));
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectSpacesActions(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 29. core/messages.workspace-toolbar
  checkSecondary("core/messages.workspace-toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectMessagesWorkspaceToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectMessagesWorkspaceToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });

  // 30. core/settings.meeting-auto-join
  checkSecondary("core/settings.meeting-auto-join", ({ formFactor, gen, limitProbe }) => {
    const res = projectMeetingAutoJoin(undefined, formFactor);
    assertBooleanVisibility(gen, { "module/lark/meeting-auto-join": res.shown });
    const lim = projectMeetingAutoJoin(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.shown ? "none" : "truncate");
  });

  // 31. core/media.online-meetings
  checkSecondary("core/media.online-meetings", ({ formFactor, gen, limitProbe }) => {
    const res = projectOnlineMeetings(undefined, formFactor);
    assertBooleanVisibility(gen, { "module/recording/online-meetings": res.shown });
    const lim = projectOnlineMeetings(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.shown ? "none" : "truncate");
  });

  // 32. core/media.health-starter
  checkSecondary("core/media.health-starter", ({ formFactor, gen, limitProbe }) => {
    const res = projectHealthStarter(undefined, formFactor);
    assertBooleanVisibility(gen, {
      "module/health/starter-prompts": res.prompts,
      "module/health/starter-retry": res.retry,
    });
    const lim = projectHealthStarter(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.prompts && lim.retry ? "none" : "truncate");
  });

  // 33. core/web-and-document-preview.toolbar
  checkSecondary("core/web-and-document-preview.toolbar", ({ formFactor, gen, limitProbe }) => {
    const res = projectWebPreviewToolbar(undefined, formFactor);
    assertTriStateVisibility(gen, res.visibility);
    expect(res.pinned).toEqual(gen.entries.filter((e) => e.visibility === "pinned").map((e) => e.id));
    expect(res.more).toEqual(gen.entries.filter((e) => e.visibility === "more").map((e) => e.id));
    const lim = projectWebPreviewToolbar(limitProbe, formFactor);
    assertObservedCountRule(gen.count_rule, lim.pinned.length === 0 && lim.more.length === gen.entries.length ? "overflow" : "none");
  });
});

describe("All-released server resolved vs placements = undefined across all 54 regions × regular/compact", () => {
  const RESOLVED_COVERED_REGIONS = new Set<string>();

  function makeAllReleasedResolvedSnapshot(scope: WebScope): PlacementsWithResolved {
    const resolved: ResolvedUIPlacementRegion[] = [];
    for (const [regionId, byScope] of Object.entries(WEB_UI_PLACEMENTS_RELEASED)) {
      const gen = byScope[scope];
      if (!gen) continue;
      const hasMounts = gen.entries.some((e) => e.mounts !== undefined);
      if (hasMounts) {
        const mountNames = new Set<string>();
        for (const e of gen.entries) {
          if (e.mounts) {
            for (const m of Object.keys(e.mounts)) mountNames.add(m);
          }
        }
        for (const mount of mountNames) {
          resolved.push({
            scope: gen.scope,
            region_id: regionId,
            mount,
            count_rule: gen.count_rule,
            ...(gen.limit !== undefined ? { limit: gen.limit } : {}),
            ...(gen.variant !== undefined ? { variant: gen.variant } : {}),
            entries: gen.entries.map((e) => ({
              id: e.id,
              visibility: e.mounts?.[mount]?.visibility ?? e.visibility,
              ...(e.slot !== undefined ? { slot: e.slot } : {}),
              ...(e.variant !== undefined ? { variant: e.variant } : {}),
              source: "released" as const,
            })),
          });
        }
      } else {
        resolved.push({
          scope: gen.scope,
          region_id: regionId,
          count_rule: gen.count_rule,
          ...(gen.limit !== undefined ? { limit: gen.limit } : {}),
          ...(gen.variant !== undefined ? { variant: gen.variant } : {}),
          entries: gen.entries.map((e) => ({
            id: e.id,
            visibility: e.visibility,
            ...(e.slot !== undefined ? { slot: e.slot } : {}),
            ...(e.variant !== undefined ? { variant: e.variant } : {}),
            source: "released" as const,
          })),
        });
      }
    }
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "default", manager_id: uIPlacementManagerID("assistant") },
        revision: uIPlacementRevision("rev-all-released"),
        baseline: [],
        overrides: [],
      },
      recommendation: {
        digest: "rec-all-released",
        baseline: [],
      },
      effective: [],
      resolved,
    };
  }

  function checkAllReleased(
    regionIds: string | readonly string[],
    verify: (params: {
      scope: WebScope;
      formFactor: UIPlacementFormFactor;
      snapshot: PlacementsWithResolved;
    }) => void,
  ): void {
    const ids = typeof regionIds === "string" ? [regionIds] : regionIds;
    for (const id of ids) RESOLVED_COVERED_REGIONS.add(id);
    const label = ids.join(" + ");
    it.each(FORM_FACTORS)(`all-released resolved matches no-layout-edits for ${label} ($scope)`, ({ scope, formFactor }) => {
      verify({ scope, formFactor, snapshot: makeAllReleasedResolvedSnapshot(scope) });
    });
  }

  // 21 shared-resolver regions
  checkAllReleased(CONVERSATION_HEADER_REGION, ({ formFactor, snapshot }) => {
    const logicalWidth = formFactor === "compact" ? 390 : 1024;
    const allHeaderIds = Object.keys(conversationHeaderPlacementBinding.entries) as ConversationHeaderEntryID[];
    const offered = allHeaderIds.map((id) => ({ id, onSelect: () => {} }));
    const projected = projectConversationHeaderPlacements(
      snapshot.layout,
      snapshot.recommendation,
      snapshot.effective,
      snapshot.resolved,
    );
    const fromResolved = resolveConversationHeaderPlacements(logicalWidth, offered, projected);
    const fromUndef = resolveConversationHeaderPlacements(logicalWidth, offered, undefined);
    expect(fromResolved.toolbar.map((a) => ({ key: a.key, variant: a.variant }))).toEqual(
      fromUndef.toolbar.map((a) => ({ key: a.key, variant: a.variant })),
    );
    expect(fromResolved.overflow.map((a) => a.key)).toEqual(fromUndef.overflow.map((a) => a.key));
    expect([...fromResolved.overflowIds]).toEqual([...fromUndef.overflowIds]);
    expect([...fromResolved.hiddenIds]).toEqual([...fromUndef.hiddenIds]);
    expect(
      projectConversationTasks(snapshot.layout, snapshot.recommendation, snapshot.effective, snapshot.resolved)[formFactor],
    ).toBe(
      projectConversationTasks(snapshot.layout, snapshot.recommendation, undefined, undefined)[formFactor],
    );
  });

  checkAllReleased("core/conversation.header-actions", ({ formFactor, snapshot }) => {
    expect(fixedChatKeys([], headerActionsPlacementBinding, snapshot.resolved, formFactor)).toEqual(
      fixedChatKeys([], headerActionsPlacementBinding, undefined, formFactor),
    );
  });

  checkAllReleased("core/conversation.header-overflow", ({ formFactor, snapshot }) => {
    expect(fixedChatKeys([], headerOverflowPlacementBinding, snapshot.resolved, formFactor)).toEqual(
      fixedChatKeys([], headerOverflowPlacementBinding, undefined, formFactor),
    );
  });

  checkAllReleased("core/conversation.chrome", ({ formFactor, snapshot }) => {
    expect(projectConversationChrome(snapshot, formFactor)).toEqual(projectConversationChrome(undefined, formFactor));
  });

  checkAllReleased(
    [
      "core/composer.actions",
      "core/composer.status-bar",
      "core/composer.draft-tools",
      "core/composer.trailing-actions",
      "core/composer.attachments-menu",
    ],
    ({ formFactor, snapshot }) => {
      const scenes: readonly ComposerScene[] = ["agent", "assistant", "standalone"];
      for (const scene of scenes) {
        const fromResolved = resolveComposerLayout(snapshot, formFactor, scene);
        const fromUndef = resolveComposerLayout(undefined, formFactor, scene);
        expect(fromResolved, `composer scene=${scene}`).toEqual(fromUndef);
      }
    },
  );

  checkAllReleased(["core/message.footer", "core/message.more"], ({ formFactor, snapshot }) => {
    const fromResolved = resolveMessageFooterPlacements(snapshot, formFactor);
    const fromUndef = resolveMessageFooterPlacements(undefined, formFactor);
    expect({
      visibility: fromResolved.visibility,
      order: fromResolved.order,
      pinned: fromResolved.pinned,
      more: fromResolved.more,
      turnUsageVariant: fromResolved.turnUsageVariant,
    }).toEqual({
      visibility: fromUndef.visibility,
      order: fromUndef.order,
      pinned: fromUndef.pinned,
      more: fromUndef.more,
      turnUsageVariant: fromUndef.turnUsageVariant,
    });
    const moreIds = Object.keys(messageMorePlacementBinding.entries) as Array<keyof typeof messageMorePlacementBinding.entries>;
    for (const mount of MESSAGE_MORE_MOUNTS) {
      for (const id of moreIds) {
        expect(messageMoreVisibility(fromResolved, id, mount), `mount=${mount} id=${id}`).toBe(
          messageMoreVisibility(fromUndef, id, mount),
        );
      }
    }
  });

  checkAllReleased("core/message.process-blocks", ({ formFactor, snapshot }) => {
    expect(projectMessageProcessBlocks(snapshot, formFactor)).toEqual(projectMessageProcessBlocks(undefined, formFactor));
    expect(projectBackgroundActivityFolded(snapshot, formFactor)).toEqual(projectBackgroundActivityFolded(undefined, formFactor));
  });

  checkAllReleased("core/message.selection-toolbar", ({ formFactor, snapshot }) => {
    expect(resolveSelectionToolbarPlacements(snapshot, formFactor)).toEqual(resolveSelectionToolbarPlacements(undefined, formFactor));
  });

  checkAllReleased("core/navigation.mobile-tab-bar", ({ snapshot }) => {
    for (const hasExternal of [false, true]) {
      for (const legacyMessagesHome of [false, true]) {
        expect(
          projectMobileTabBar(snapshot, { hasExternal, legacyMessagesHome }),
          `hasExternal=${hasExternal} legacyMessagesHome=${legacyMessagesHome}`,
        ).toEqual(projectMobileTabBar(undefined, { hasExternal, legacyMessagesHome }));
      }
    }
  });

  checkAllReleased("core/agents.history-actions", ({ formFactor, snapshot }) => {
    expect(projectAgentsHistory(snapshot, formFactor)).toEqual(projectAgentsHistory(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-header", ({ formFactor, snapshot }) => {
    expect(projectSidebarHeader(snapshot, formFactor)).toEqual(projectSidebarHeader(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-conversations", ({ formFactor, snapshot }) => {
    expect(projectSidebarConversations(snapshot, formFactor)).toEqual(projectSidebarConversations(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-agents", ({ formFactor, snapshot }) => {
    expect(projectSidebarAgents(snapshot, formFactor)).toEqual(projectSidebarAgents(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-footer", ({ formFactor, snapshot }) => {
    expect(projectSidebarFooter(snapshot, formFactor)).toEqual(projectSidebarFooter(undefined, formFactor));
  });

  checkAllReleased("core/navigation.sidebar-conversation-menu", ({ formFactor, snapshot }) => {
    const fromResolved = resolveSidebarConversationMenuPlacements(snapshot, formFactor);
    const fromUndef = resolveSidebarConversationMenuPlacements(undefined, formFactor);
    expect({
      showNewSegment: fromResolved.showNewSegment,
      showProject: fromResolved.showProject,
      isDefault: fromResolved.isDefault,
      visibility: fromResolved.visibility,
      order: fromResolved.order,
      pinned: fromResolved.pinned,
      more: fromResolved.more,
    }).toEqual({
      showNewSegment: fromUndef.showNewSegment,
      showProject: fromUndef.showProject,
      isDefault: fromUndef.isDefault,
      visibility: fromUndef.visibility,
      order: fromUndef.order,
      pinned: fromUndef.pinned,
      more: fromUndef.more,
    });
  });

  checkAllReleased("core/navigation.sidebar-hover-card", ({ formFactor, snapshot }) => {
    expect(projectSidebarHoverCard(snapshot, formFactor)).toEqual(projectSidebarHoverCard(undefined, formFactor));
  });

  // 33 secondary regions
  const secondaryChecks: ReadonlyArray<[string, (p: PublicPlacements | undefined, f: UIPlacementFormFactor) => unknown]> = [
    ["core/conversation.checkpoint-fork", projectCheckpointFork],
    ["core/conversation.rewind", projectRewind],
    ["core/conversation.compact-window", projectCompactWindow],
    ["core/conversation.background-drawer", projectBackgroundActivity],
    ["core/model.agy-accounts", projectAgyAccountPlacements],
    ["core/conversation.task-tray", projectConversationTaskTray],
    ["core/files.preview-toolbar", projectFilePreviewToolbar],
    ["core/usage.popover", projectUsagePopover],
    ["core/usage.task-outcomes", projectTaskOutcomes],
    ["core/shell.side-workspace", projectWorkspaceNewTab],
    ["core/inbox.list-toolbar", projectInboxListToolbar],
    ["core/agents.directory-actions", projectAgentsDirectory],
    ["core/agents.row-menu", projectAgentRowMenu],
    ["core/agents.worktree-actions", projectWorktreeActions],
    ["core/agents.workspace-board-toolbar", projectWorkspaceBoard],
    ["core/agents.launch-bar", projectAgentsLaunchBar],
    ["core/files.browser-toolbar", projectFileBrowserToolbar],
    ["core/files.workspace-tabs", projectWorkspaceTabs],
    ["core/terminal.history-and-pane-actions", projectTerminalActions],
    ["core/inbox.detail-toolbar", projectInboxDetailToolbar],
    ["core/overview.header", projectOverviewHeader],
    ["core/tasks.board-toolbar", projectTasksBoardToolbar],
    ["core/tasks.direction-okr", projectTasksDirectionOkr],
    ["core/tasks.detail-toolbar", projectTasksDetailToolbar],
    ["core/schedules.automation-toolbar", projectSchedulesAutomationToolbar],
    ["core/schedules.attention", projectRoutinesAttention],
    ["core/devices.actions", projectDevicesActions],
    ["core/projects.spaces-actions", projectSpacesActions],
    ["core/messages.workspace-toolbar", projectMessagesWorkspaceToolbar],
    ["core/settings.meeting-auto-join", projectMeetingAutoJoin],
    ["core/media.online-meetings", projectOnlineMeetings],
    ["core/media.health-starter", projectHealthStarter],
    ["core/web-and-document-preview.toolbar", projectWebPreviewToolbar],
  ];

  for (const [regionId, projector] of secondaryChecks) {
    checkAllReleased(regionId, ({ formFactor, snapshot }) => {
      expect(projector(snapshot, formFactor)).toEqual(projector(undefined, formFactor));
    });
  }

  it("covers every region in WEB_UI_PLACEMENTS_RELEASED for all-released resolved parity", () => {
    const catalogRegions = Object.keys(WEB_UI_PLACEMENTS_RELEASED).sort();
    const uncovered = catalogRegions.filter((id) => !RESOLVED_COVERED_REGIONS.has(id));
    expect(uncovered).toEqual([]);
    expect(RESOLVED_COVERED_REGIONS.size).toBe(catalogRegions.length);
  });
});

describe("Catalog coverage guard", () => {
  it("covers or explicitly skips every region in WEB_UI_PLACEMENTS_RELEASED", () => {
    const catalogRegions = Object.keys(WEB_UI_PLACEMENTS_RELEASED).sort();
    const uncovered = catalogRegions.filter(
      (id) => !COVERED_REGIONS.has(id) && !(id in SKIPPED_CATALOG_REGIONS),
    );
    expect(uncovered).toEqual([]);
    expect(COVERED_REGIONS.size + Object.keys(SKIPPED_CATALOG_REGIONS).length).toBe(catalogRegions.length);
  });
});
