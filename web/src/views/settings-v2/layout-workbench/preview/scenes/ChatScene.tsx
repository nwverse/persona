// Pure Chat 1:1 preview scene for InterfaceLayoutPreview (lazy-loaded scene module).
// Mounts only pure presentational components (ChatHeaderActions, ModelPill, TurnUsageDetails, IconButton, Menu, Pill)
// with zero network, storage, or timer side effects.
import { t } from "../../../../../i18n";
import type { TurnCost, UsageSummary } from "../../../../../lib/turn-cost";
import type { UIPlacementVisibility } from "../../../../../lib/ui-placements-wire";
import { IconButton, Menu, Pill, cx, useMenu, type MenuItem } from "../../../../../ui/atoms";
import { Icon } from "../../../../../ui/icons";
import { ChatHeaderActions } from "../../../../chat/ChatHeaderActions";
import { CONVERSATION_TASKS, resolveChatHeaderPlacement } from "../../../../chat/conversation-header-placements";
import { ModelPill } from "../../../../chat/ModelPill";
import { TurnUsageDetails } from "../../../../chat/TurnUsageDetails";
import {
  createPickItem,
  entryOf,
  isEntryShown,
  makeMenuItems,
  PreviewZone,
  visibleForBar,
  type PreviewSceneCommonProps,
} from "../previewShared";

const SAMPLE_USAGE_SUMMARY: UsageSummary = {
  models: [
    {
      model: "claude-sonnet-4-5",
      in: 14200,
      out: 2150,
      cache_read: 48600,
      cache_write: 3200,
      cache_write_1h: 0,
    },
  ],
};

const SAMPLE_TURN_COST: TurnCost = {
  total: 0.042,
  models: [{ model: "claude-sonnet-4-5", cost: 0.042 }],
};

const PRIMARY_TRAY_IDS = new Set([
  "core/conversation.task-tray-needs",
  "core/conversation.task-tray-running",
  "core/conversation.task-tray-verify",
  "core/conversation.task-tray-finished",
]);

function trayCapsuleMeta(id: string): { dot: string; count: string } {
  switch (id) {
    case "core/conversation.task-tray-needs":
      return { dot: "uil-preview-dot-needs", count: "2" };
    case "core/conversation.task-tray-running":
      return { dot: "uil-preview-dot-working", count: "3" };
    case "core/conversation.task-tray-verify":
      return { dot: "uil-preview-dot-warn", count: "1" };
    case "core/conversation.task-tray-finished":
      return { dot: "uil-preview-dot-done", count: "4" };
    case "core/conversation.task-tray-summary":
      return { dot: "uil-preview-dot-accent", count: "1" };
    default:
      return { dot: "uil-preview-dot-muted", count: "1" };
  }
}

export interface ChatSceneProps extends PreviewSceneCommonProps {
  chatLogicalWidth: number;
  pinnedSavedPrompts?: readonly { id: string; name: string }[];
}

export function ChatScene({
  formFactor,
  chatLogicalWidth,
  regionsById,
  activeRegionId,
  focusedItemId,
  showHidden,
  pinnedSavedPrompts,
  onSelectZone,
  onSelectItem,
}: ChatSceneProps) {
  const headerMoreMenu = useMenu();
  const replyMoreMenu = useMenu();
  const composerPlusMenu = useMenu();

  const chatHeaderRegion = regionsById.get("core/conversation.header")!;
  const chatChromeRegion = regionsById.get("core/conversation.chrome")!;
  const chatTaskTrayRegion = regionsById.get("core/conversation.task-tray")!;
  const messageProcessBlocksRegion = regionsById.get("core/message.process-blocks")!;
  const messageFooterRegion = regionsById.get("core/message.footer")!;
  const selectionRegion = regionsById.get("core/message.selection-toolbar")!;
  const interactionRegion = regionsById.get("core/conversation.interactive-cards")!;
  const composerRegion = regionsById.get("core/composer.actions")!;
  const composerStatusBarRegion = regionsById.get("core/composer.status-bar")!;
  const overlayRegion = regionsById.get("core/conversation.overlay")!;

  const pickItem = createPickItem(onSelectItem);
  const shown = (entry: ReturnType<typeof entryOf>) => isEntryShown(entry, showHidden);

  // Resolve the live migrated `core/conversation.tasks` entry through the exact production helper
  // `resolveChatHeaderPlacement` + `<ChatHeaderActions />` (#28913).
  const tasksEntry = chatHeaderRegion.items.find((entry) => entry.item.id === CONVERSATION_TASKS);
  const tasksVisibility: UIPlacementVisibility = tasksEntry?.visibility ?? (formFactor === "compact" ? "more" : "pinned");
  const tasksProjected = {
    compact: formFactor === "compact" ? tasksVisibility : ("more" as UIPlacementVisibility),
    regular: formFactor === "regular" ? tasksVisibility : ("pinned" as UIPlacementVisibility),
  };
  const resolvedTasks = resolveChatHeaderPlacement(
    chatLogicalWidth,
    tasksVisibility === "hidden" && !showHidden
      ? undefined
      : {
          id: CONVERSATION_TASKS,
          checked: focusedItemId === CONVERSATION_TASKS,
          onSelect: () => {
            const anchor = document.querySelector<HTMLElement>(`[data-ui-placement="${CONVERSATION_TASKS}"]`) ?? headerMoreMenu.anchor;
            onSelectItem("core/conversation.header", CONVERSATION_TASKS, anchor);
          },
        },
    tasksVisibility === "hidden" && showHidden
      ? { compact: "pinned", regular: "pinned" }
      : tasksProjected,
  );

  // Other header controls follow the same logical width threshold (< 640px folds secondary controls into ⋯).
  const otherHeaderItems = chatHeaderRegion.items.filter((entry) => entry.item.id !== CONVERSATION_TASKS);
  const headerSplit = visibleForBar(
    otherHeaderItems,
    showHidden,
    chatHeaderRegion.limit !== undefined && chatHeaderRegion.limit > 0
      ? Math.max(0, chatHeaderRegion.limit - (resolvedTasks.toolbar ? 1 : 0))
      : chatHeaderRegion.limit === 0
        ? 0
        : undefined,
  );
  const compactHeader = resolvedTasks.compact;
  const exposedOtherHeader = compactHeader ? [] : headerSplit.exposed;
  const overflowOtherHeader = compactHeader ? [...headerSplit.exposed, ...headerSplit.overflow] : headerSplit.overflow;

  const headerOverflowMenuItems: MenuItem[] = [
    ...resolvedTasks.overflow.map((action) => ({
      key: action.key,
      label: action.label,
      icon: action.icon,
      checked: action.checked,
      onSelect: () => onSelectItem("core/conversation.header", action.key, headerMoreMenu.anchor),
    })),
    ...makeMenuItems("core/conversation.header", overflowOtherHeader, onSelectItem, headerMoreMenu.anchor),
  ];

  const exposedHeaderIds = [
    ...(resolvedTasks.toolbar ? [resolvedTasks.toolbar.key] : []),
    ...exposedOtherHeader.map((e) => e.item.id),
  ];
  const overflowHeaderIds = headerOverflowMenuItems.map((m) => m.key);

  const headerCompactStyle = chatHeaderRegion.variant === "compact";
  const headerStatusStyle = chatHeaderRegion.variant === "status";

  const replySplit = visibleForBar(messageFooterRegion.items, showHidden);
  const replyLabeled = messageFooterRegion.variant === "labeled";
  const replyMoreItems = makeMenuItems("core/message.footer", replySplit.overflow, onSelectItem, replyMoreMenu.anchor);

  const selectionVisible = selectionRegion.items.filter((e) => e.visibility !== "hidden" || showHidden);

  const composerPinned = composerRegion.items.filter(
    (e) =>
      e.item.id !== "protected/composer.send" &&
      e.item.id !== "core/composer.open-attachments" &&
      e.item.id !== "core/composer.model" &&
      e.item.id !== "core/composer.permission-mode" &&
      e.item.id !== "core/composer.context-meter" &&
      (e.visibility === "pinned" || (showHidden && e.visibility === "hidden")),
  );
  const composerModel = composerRegion.items.find((e) => e.item.id === "core/composer.model");
  const composerAttach = composerRegion.items.find((e) => e.item.id === "core/composer.open-attachments");
  const composerPermission = composerRegion.items.find((e) => e.item.id === "core/composer.permission-mode");
  const composerContextMeter = composerRegion.items.find((e) => e.item.id === "core/composer.context-meter");
  const composerMenuEntries = composerRegion.items.filter(
    (e) => e.visibility === "more" || (showHidden && e.visibility === "hidden" && e.item.defaultVisibility === "more"),
  );
  const composerPlusItems = makeMenuItems("core/composer.actions", composerMenuEntries, onSelectItem, composerPlusMenu.anchor);

  const chromeNavRail = entryOf(chatChromeRegion, "core/conversation.nav-rail");
  const chromeRelationBar = entryOf(chatChromeRegion, "core/conversation.relation-bar");
  const chromeTopicsBar = entryOf(chatChromeRegion, "core/conversation.topics-bar");
  const chromePinnedAnchor = entryOf(chatChromeRegion, "core/conversation.pinned-anchor-bar");
  const chromeGoalBar = entryOf(chatChromeRegion, "core/conversation.goal-bar");
  const chromeRunningBar = entryOf(chatChromeRegion, "core/conversation.running-status-bar");
  const chromeQueueStrip = entryOf(chatChromeRegion, "core/conversation.queue-strip");
  const topChromeShown = shown(chromeRelationBar) || shown(chromeTopicsBar) || shown(chromePinnedAnchor);
  const dockChromeShown = shown(chromeGoalBar) || shown(chromeRunningBar) || shown(chromeQueueStrip);

  const taskTrayBarEntry = entryOf(chatTaskTrayRegion, "core/conversation.task-tray-bar");
  const taskTrayExpanded = activeRegionId === "core/conversation.task-tray" || showHidden;
  const taskTrayCapsules = shown(taskTrayBarEntry)
    ? chatTaskTrayRegion.items.filter(
        (e) =>
          e.item.id !== "core/conversation.task-tray-bar" &&
          shown(e) &&
          (taskTrayExpanded || PRIMARY_TRAY_IDS.has(e.item.id) || focusedItemId === e.item.id),
      )
    : [];

  const visibleProcessBlocks = messageProcessBlocksRegion.items.filter(
    (e) => e.item.visibilityLocked || e.visibility !== "hidden" || showHidden,
  );

  const visibleStatusBarEntries = composerStatusBarRegion.items.filter((e) => shown(e));
  const showStatusContextMeter = Boolean(
    composerContextMeter &&
      (composerContextMeter.visibility === "pinned" || (showHidden && composerContextMeter.visibility === "hidden")),
  );
  const showStatusBarRow = visibleStatusBarEntries.length > 0 || showStatusContextMeter;

  return (
    <div className="uil-real-main-col">
      {/* Chat Header Preview (Real ChatHeaderActions + Logical Width) */}
      <PreviewZone
        regionId="core/conversation.header"
        activeRegionId={activeRegionId}
        focusedItemId={focusedItemId}
        onSelectZone={onSelectZone}
      >
        <div
          className={cx(
            "flex shrink-0 items-center justify-between gap-2 border-b border-line bg-page px-4",
            headerCompactStyle ? "h-10" : "h-12",
          )}
          data-testid="uil-preview-chat-header"
          data-logical-width={String(chatLogicalWidth)}
          data-header-exposed-ids={exposedHeaderIds.join(",")}
          data-header-overflow-ids={overflowHeaderIds.join(",")}
        >
          <div className="flex min-w-0 flex-1 items-center gap-2">
            {formFactor === "compact" && (
              <div
                data-ui-placement="protected/header.back"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/header.back" ? "true" : undefined}
                onClick={pickItem("core/conversation.header", "protected/header.back")}
              >
                <IconButton icon="sidebar" label={t("settings-ui-layout.item_header_back")} onClick={() => {}} />
              </div>
            )}
            <span className="truncate text-meta font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</span>
            {headerStatusStyle && (
              <Pill tone="accent">{t("settings-ui-layout.ribbon_header_status")}</Pill>
            )}
          </div>

          <div className="flex shrink-0 items-center gap-1">
            {resolvedTasks.toolbar && (
              <div
                data-ui-placement={CONVERSATION_TASKS}
                data-ui-focused={focusedItemId === CONVERSATION_TASKS ? "true" : undefined}
                data-ui-ghost={showHidden && tasksVisibility === "hidden" ? "true" : undefined}
              >
                <ChatHeaderActions action={resolvedTasks.toolbar} />
              </div>
            )}
            {exposedOtherHeader.map((entry) => (
              <div
                key={entry.item.id}
                data-ui-placement={entry.item.id}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.header", entry.item.id)}
              >
                <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
              </div>
            ))}
            <div
              data-ui-placement="protected/header.more"
              data-ui-protected="true"
              data-ui-focused={focusedItemId === "protected/header.more" ? "true" : undefined}
            >
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                active={Boolean(headerMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/conversation.header", null);
                  headerMoreMenu.open(e);
                }}
              />
            </div>
            {headerMoreMenu.anchor && headerOverflowMenuItems.length > 0 && (
              <Menu
                anchor={headerMoreMenu.anchor}
                onClose={headerMoreMenu.close}
                align="right"
                width={216}
                items={headerOverflowMenuItems}
              />
            )}
          </div>
        </div>
      </PreviewZone>

      {topChromeShown && (
        <PreviewZone
          regionId="core/conversation.chrome"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="uil-chat-top-chrome"
        >
          <div className="uil-chat-chrome-row" data-testid="uil-preview-chat-chrome-top">
            {shown(chromeRelationBar) && (
              <button
                type="button"
                className="uil-chat-chrome-chip"
                data-ui-placement="core/conversation.relation-bar"
                data-ui-focused={focusedItemId === "core/conversation.relation-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromeRelationBar?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.relation-bar")}
              >
                <Icon name="branch" size={11} className="shrink-0 text-ink-3" />
                <span className="truncate">{t("settings-ui-layout.sample_relation_bar")}</span>
              </button>
            )}
            {shown(chromeTopicsBar) && (
              <button
                type="button"
                className="uil-chat-chrome-chip"
                data-ui-placement="core/conversation.topics-bar"
                data-ui-focused={focusedItemId === "core/conversation.topics-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromeTopicsBar?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.topics-bar")}
              >
                <Icon name="tag" size={11} className="shrink-0 text-ink-3" />
                <span className="truncate">{t("settings-ui-layout.sample_topics_bar")}</span>
              </button>
            )}
            {shown(chromePinnedAnchor) && (
              <button
                type="button"
                className="uil-chat-chrome-chip"
                data-ui-placement="core/conversation.pinned-anchor-bar"
                data-ui-focused={focusedItemId === "core/conversation.pinned-anchor-bar" ? "true" : undefined}
                data-ui-ghost={showHidden && chromePinnedAnchor?.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/conversation.chrome", "core/conversation.pinned-anchor-bar")}
              >
                <Icon name="pin" size={11} className="shrink-0 text-ink-3" />
                <span className="truncate">{t("settings-ui-layout.sample_pinned_anchor")}</span>
              </button>
            )}
          </div>
        </PreviewZone>
      )}

      <div className="uil-real-chat-stage">
        <div className="uil-real-chat-body">
          <div className="uil-real-user-row">
            <div className="uil-real-user-bubble">{t("settings-ui-layout.sample_user_msg")}</div>
          </div>

          <div className="uil-real-assistant-block">
            {/* Message Process Blocks (live projected vertical order; answer-body non-hideable) */}
            <PreviewZone
              regionId="core/message.process-blocks"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="uil-process-blocks-zone"
            >
              <div
                className="uil-process-blocks-stack"
                data-testid="uil-preview-process-blocks"
                data-process-block-order={visibleProcessBlocks.map((e) => e.item.id).join(",")}
              >
                {visibleProcessBlocks.map((entry) => {
                  const id = entry.item.id;
                  const ghost = !entry.item.visibilityLocked && showHidden && entry.visibility === "hidden";
                  const focused = focusedItemId === id;
                  if (id === "core/message.thinking-block") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-strip"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="light" size={12} className="shrink-0 text-ink-3" />
                        <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_thinking_block")}</span>
                        <Icon name="chevronRight" size={11} className="shrink-0 text-ink-3" />
                      </button>
                    );
                  }
                  if (id === "core/message.work-steps") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-strip"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="tool" size={12} className="shrink-0 text-ink-3" />
                        <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_work_steps")}</span>
                        <Icon name="chevronRight" size={11} className="shrink-0 text-ink-3" />
                      </button>
                    );
                  }
                  if (id === "core/message.answer-body") {
                    return (
                      <div
                        key={id}
                        className="uil-process-answer"
                        data-ui-placement={id}
                        data-ui-protected="true"
                        data-ui-focused={focused ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <div className="flex flex-col gap-1.5 text-meta leading-relaxed text-ink">
                          <p className="m-0">{t("settings-ui-layout.sample_assistant_lead")}</p>
                          <ul className="m-0 flex flex-col gap-1 pl-4">
                            <li>{t("settings-ui-layout.sample_assistant_bullet_1")}</li>
                            <li>{t("settings-ui-layout.sample_assistant_bullet_2")}</li>
                          </ul>
                        </div>
                      </div>
                    );
                  }
                  if (id === "core/message.turn-sources") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-meta-pill"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="web" size={12} className="shrink-0 text-ink-3" />
                        <span className="truncate">{t("settings-ui-layout.sample_turn_sources")}</span>
                      </button>
                    );
                  }
                  if (id === "core/message.turn-changes") {
                    return (
                      <button
                        key={id}
                        type="button"
                        className="uil-process-meta-pill"
                        data-ui-placement={id}
                        data-ui-focused={focused ? "true" : undefined}
                        data-ui-ghost={ghost ? "true" : undefined}
                        onClick={pickItem("core/message.process-blocks", id)}
                      >
                        <Icon name="file" size={12} className="shrink-0 text-ink-3" />
                        <span className="truncate">{t("settings-ui-layout.sample_turn_changes")}</span>
                      </button>
                    );
                  }
                  return null;
                })}
              </div>
            </PreviewZone>

            {/* Approval & Action Cards (host-protected surface) */}
            <PreviewZone
              regionId="core/conversation.interactive-cards"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="flex flex-col gap-2"
            >
              <div
                className={cx(
                  "flex items-center gap-2 rounded-control border border-line bg-inset px-3 text-label text-ink-2",
                  interactionRegion.variant === "compact" ? "py-1.5" : "py-2",
                )}
                data-ui-placement="protected/interaction.steps"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/interaction.steps" ? "true" : undefined}
                onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.steps")}
              >
                <Icon name="tool" size={13} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate">{t("settings-ui-layout.sample_action_step")}</span>
                <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
              </div>

              <div
                className={cx(
                  "flex flex-col gap-2 rounded-card border border-line bg-surface shadow-card",
                  interactionRegion.variant === "compact" ? "px-3 py-2" : "px-3.5 py-3",
                )}
                data-ui-placement="protected/interaction.approve"
                data-ui-protected="true"
                data-ui-focused={focusedItemId === "protected/interaction.approve" ? "true" : undefined}
                onClick={pickItem("core/conversation.interactive-cards", "protected/interaction.approve")}
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 text-label font-medium text-ink">
                    <Icon name="shield" size={13} className="text-accent-ink" />
                    <span>{t("settings-ui-layout.sample_approval_title")}</span>
                  </div>
                  <span className="text-submeta text-ink-3">{t("settings-ui-layout.protected_short")}</span>
                </div>
                <code className="rounded-control bg-field px-2 py-1 font-mono text-submeta text-ink-2">
                  npm run build
                </code>
                <div className="flex items-center gap-2">
                  <span className="rounded-control bg-accent px-2.5 py-1 text-submeta font-medium text-surface">
                    {t("settings-ui-layout.sample_approve_btn")}
                  </span>
                  <span className="rounded-control border border-line bg-field px-2.5 py-1 text-submeta font-medium text-ink-2">
                    {t("settings-ui-layout.sample_deny_btn")}
                  </span>
                </div>
              </div>
            </PreviewZone>

            {/* Message Footer Bar */}
            <PreviewZone
              regionId="core/message.footer"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="flex flex-wrap items-center gap-1 py-0.5"
            >
              {replySplit.exposed.map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className="uil-preview-action-btn"
                  data-ui-placement={entry.item.id}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  aria-label={t(entry.item.titleKey)}
                  onClick={pickItem("core/message.footer", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={13} />
                  {replyLabeled && <span>{t(entry.item.titleKey)}</span>}
                </button>
              ))}
              {replyMoreItems.length > 0 && (
                <>
                  <IconButton
                    icon="more"
                    label={t("settings-ui-layout.item_header_more")}
                    size={24}
                    iconSize={13}
                    active={Boolean(replyMoreMenu.anchor)}
                    onClick={(e) => {
                      e.stopPropagation();
                      onSelectZone("core/message.footer", null);
                      replyMoreMenu.open(e);
                    }}
                  />
                  {replyMoreMenu.anchor && (
                    <Menu
                      anchor={replyMoreMenu.anchor}
                      onClose={replyMoreMenu.close}
                      width={196}
                      items={replyMoreItems}
                    />
                  )}
                </>
              )}
            </PreviewZone>

            {/* Usage Card Overlay (shown when Usage Card region is active) */}
            {activeRegionId === "core/conversation.overlay" && (
              <PreviewZone
                regionId="core/conversation.overlay"
                activeRegionId={activeRegionId}
                focusedItemId={focusedItemId}
                onSelectZone={onSelectZone}
                className="uil-real-usage-card"
              >
                {overlayRegion.variant !== "default" && (
                  <div className="mb-2 flex items-center gap-1.5 text-submeta text-accent-ink">
                    <Icon name="sparkles" size={12} />
                    <span>
                      {t(
                        overlayRegion.variant === "breakdown"
                          ? "settings-ui-layout.ribbon_usage_breakdown"
                          : "settings-ui-layout.ribbon_usage_compact",
                      )}
                    </span>
                  </div>
                )}
                <TurnUsageDetails
                  usage={SAMPLE_USAGE_SUMMARY}
                  cost={SAMPLE_TURN_COST}
                  ms={2400}
                  ttftMs={320}
                  estimate
                />
              </PreviewZone>
            )}

            {/* Selection Floating Bar */}
            <PreviewZone
              regionId="core/message.selection-toolbar"
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className={cx(
                "inline-flex w-fit flex-wrap items-center gap-1 rounded-card border border-line bg-surface shadow-card",
                selectionRegion.variant === "compact" ? "px-2 py-1" : "px-2.5 py-1.5",
              )}
            >
              {selectionVisible.map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className="uil-preview-action-btn"
                  data-ui-placement={entry.item.id}
                  data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/message.selection-toolbar", entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={13} />
                  <span>{t(entry.item.titleKey)}</span>
                </button>
              ))}
            </PreviewZone>
          </div>
        </div>

        {/* Right-side vertical message navigation rail (ChatNavRail 1:1) */}
        {shown(chromeNavRail) && (
          <PreviewZone
            regionId="core/conversation.chrome"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="uil-chat-nav-rail-zone"
          >
            <button
              type="button"
              className="uil-chat-nav-rail"
              data-testid="uil-preview-nav-rail"
              data-ui-placement="core/conversation.nav-rail"
              data-ui-focused={focusedItemId === "core/conversation.nav-rail" ? "true" : undefined}
              data-ui-ghost={showHidden && chromeNavRail?.visibility === "hidden" ? "true" : undefined}
              aria-label={t("settings-ui-layout.item_chrome_nav_rail")}
              title={t("settings-ui-layout.item_chrome_nav_rail")}
              onClick={pickItem("core/conversation.chrome", "core/conversation.nav-rail")}
            >
              <span className="uil-nav-rail-tick" />
              <span className="uil-nav-rail-tick uil-nav-rail-tick-short" />
              <span className="uil-nav-rail-tick uil-nav-rail-tick-active" />
              <span className="uil-nav-rail-tick uil-nav-rail-tick-short" />
              <span className="uil-nav-rail-tick" />
            </button>
          </PreviewZone>
        )}
      </div>

      {/* Pure Side-Effect-Free Composer Dock */}
      <div className="uil-real-composer-dock">
        {dockChromeShown && (
          <PreviewZone
            regionId="core/conversation.chrome"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1.5"
          >
            <div className="uil-chat-chrome-dock-row" data-testid="uil-preview-chat-chrome-dock">
              {shown(chromeRunningBar) && (
                <button
                  type="button"
                  className="uil-chat-chrome-chip"
                  data-ui-placement="core/conversation.running-status-bar"
                  data-ui-focused={focusedItemId === "core/conversation.running-status-bar" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeRunningBar?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.running-status-bar")}
                >
                  <Icon name="sparkles" size={11} className="shrink-0 text-accent-ink" />
                  <span className="truncate">{t("settings-ui-layout.sample_running_status")}</span>
                </button>
              )}
              {shown(chromeGoalBar) && (
                <button
                  type="button"
                  className="uil-chat-chrome-chip"
                  data-ui-placement="core/conversation.goal-bar"
                  data-ui-focused={focusedItemId === "core/conversation.goal-bar" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeGoalBar?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.goal-bar")}
                >
                  <Icon name="target" size={11} className="shrink-0 text-ink-3" />
                  <span className="truncate">{t("settings-ui-layout.sample_goal_bar")}</span>
                </button>
              )}
              {shown(chromeQueueStrip) && (
                <button
                  type="button"
                  className="uil-chat-chrome-chip"
                  data-ui-placement="core/conversation.queue-strip"
                  data-ui-focused={focusedItemId === "core/conversation.queue-strip" ? "true" : undefined}
                  data-ui-ghost={showHidden && chromeQueueStrip?.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/conversation.chrome", "core/conversation.queue-strip")}
                >
                  <Icon name="clock" size={11} className="shrink-0 text-ink-3" />
                  <span className="truncate">{t("settings-ui-layout.sample_queue_strip")}</span>
                </button>
              )}
            </div>
          </PreviewZone>
        )}

        {/* Composer-top Assistant Task Tray (Needs you / In progress / To verify / Finished…) */}
        {shown(taskTrayBarEntry) && taskTrayCapsules.length > 0 && (
          <PreviewZone
            regionId="core/conversation.task-tray"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mb-1.5"
          >
            <div
              className="uil-preview-task-tray"
              data-testid="uil-preview-task-tray"
              data-ui-ghost={showHidden && taskTrayBarEntry?.visibility === "hidden" ? "true" : undefined}
              data-tray-capsule-order={taskTrayCapsules.map((e) => e.item.id).join(",")}
            >
              {taskTrayCapsules.map((entry) => {
                const meta = trayCapsuleMeta(entry.item.id);
                return (
                  <button
                    key={entry.item.id}
                    type="button"
                    className="uil-preview-tray-capsule"
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/conversation.task-tray", entry.item.id)}
                  >
                    <span className={cx("uil-preview-dot", meta.dot)} aria-hidden="true" />
                    <span>{t(entry.item.titleKey)}</span>
                    <span className="uil-preview-tray-count">{meta.count}</span>
                  </button>
                );
              })}
            </div>
          </PreviewZone>
        )}

        <PreviewZone
          regionId="core/composer.actions"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
        >
          {composerRegion.variant === "quick-bar" && (
            <div className="mb-1.5 flex items-center gap-1.5 px-1 text-submeta text-accent-ink">
              <Icon name="sparkles" size={12} />
              <span>{t("settings-ui-layout.ribbon_composer_tools")}</span>
            </div>
          )}
          <div
            className={cx(
              "flex flex-col gap-2 border border-line bg-surface px-3 py-2.5 shadow-card",
              composerRegion.variant === "pill" ? "rounded-full px-4 py-2" : "rounded-card",
            )}
          >
            {composerRegion.variant !== "pill" && (
              <div className="text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</div>
            )}
            {pinnedSavedPrompts && pinnedSavedPrompts.length > 0 && (
              <div
                className="uil-preview-prompt-strip"
                data-testid="uil-preview-saved-prompts"
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/composer.saved-prompts", e.currentTarget);
                }}
              >
                {pinnedSavedPrompts.map((prompt) => (
                  <span
                    key={prompt.id}
                    className="uil-preview-prompt-chip"
                    data-ui-placement={prompt.id}
                  >
                    <Icon name="spark" size={11} stroke={2} className="shrink-0 text-ink-3" />
                    <span className="truncate">{prompt.name}</span>
                  </span>
                ))}
              </div>
            )}
            <div className="flex items-center justify-between gap-2">
              <div className="flex min-w-0 items-center gap-1">
                {composerAttach && (composerAttach.visibility !== "hidden" || showHidden) && (
                  <div
                    data-ui-placement={composerAttach.item.id}
                    data-ui-focused={focusedItemId === composerAttach.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && composerAttach.visibility === "hidden" ? "true" : undefined}
                  >
                    <IconButton
                      icon="plus"
                      label={t(composerAttach.item.titleKey)}
                      active={Boolean(composerPlusMenu.anchor)}
                      onClick={(e) => {
                        e.stopPropagation();
                        onSelectZone("core/composer.actions", null);
                        composerPlusMenu.open(e);
                      }}
                    />
                  </div>
                )}
                {composerPermission &&
                  (composerPermission.visibility === "pinned" || (showHidden && composerPermission.visibility === "hidden")) && (
                    <button
                      type="button"
                      className="uil-preview-perm-chip"
                      data-testid="uil-preview-permission-picker"
                      data-ui-placement={composerPermission.item.id}
                      data-ui-focused={focusedItemId === composerPermission.item.id ? "true" : undefined}
                      data-ui-ghost={showHidden && composerPermission.visibility === "hidden" ? "true" : undefined}
                      onClick={pickItem("core/composer.actions", composerPermission.item.id)}
                    >
                      <Icon name="shield" size={12} stroke={2} className="shrink-0" />
                      <span className="truncate">{t("settings-ui-layout.sample_permission_default")}</span>
                      <Icon name="chevron" size={11} stroke={2} className="shrink-0 text-ink-3" />
                    </button>
                  )}
                {composerPlusMenu.anchor && composerPlusItems.length > 0 && (
                  <Menu
                    anchor={composerPlusMenu.anchor}
                    onClose={composerPlusMenu.close}
                    width={212}
                    items={composerPlusItems}
                  />
                )}
                {composerRegion.variant === "pill" && (
                  <span className="truncate text-label text-ink-3">{t("settings-ui-layout.sample_composer_placeholder")}</span>
                )}
              </div>

              <div className="flex min-w-0 shrink items-center gap-1">
                {composerModel && (composerModel.visibility !== "hidden" || showHidden) && (
                  <div
                    className={cx("min-w-0", formFactor === "compact" && "max-w-44 overflow-hidden")}
                    data-ui-placement={composerModel.item.id}
                    data-ui-focused={focusedItemId === composerModel.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && composerModel.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/composer.actions", composerModel.item.id)}
                  >
                    <ModelPill
                      current={{
                        engine: "claude",
                        provider: "anthropic",
                        model: formFactor === "compact" ? "Sonnet 4.5" : "Claude Sonnet 4.5",
                        effort: "high",
                        launcherName: formFactor === "compact" ? undefined : "Anthropic",
                      }}
                      onOpen={() => {}}
                    />
                  </div>
                )}
                {composerPinned.map((entry) => (
                  <div
                    key={entry.item.id}
                    data-ui-placement={entry.item.id}
                    data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                    data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                    onClick={pickItem("core/composer.actions", entry.item.id)}
                  >
                    <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} onClick={() => {}} />
                  </div>
                ))}
                <div
                  data-ui-placement="protected/composer.send"
                  data-ui-protected="true"
                  data-ui-focused={focusedItemId === "protected/composer.send" ? "true" : undefined}
                  onClick={pickItem("core/composer.actions", "protected/composer.send")}
                >
                  <span className="inline-flex size-7 items-center justify-center rounded-full bg-ink text-surface">
                    <Icon name="up" size={14} stroke={2.2} />
                  </span>
                </div>
              </div>
            </div>
          </div>
        </PreviewZone>

        {/* Bottom AgentStatusLine (source · workspace · context meter · inline quota) */}
        {showStatusBarRow && (
          <PreviewZone
            regionId="core/composer.status-bar"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="mt-1"
          >
            <div className="uil-preview-status-bar" data-testid="uil-preview-composer-status-bar">
              {visibleStatusBarEntries.map((entry) => {
                const id = entry.item.id;
                const ghost = showHidden && entry.visibility === "hidden";
                if (id === "core/composer.status-source") {
                  return (
                    <button
                      key={id}
                      type="button"
                      className="uil-preview-status-item"
                      data-ui-placement={id}
                      data-ui-focused={focusedItemId === id ? "true" : undefined}
                      data-ui-ghost={ghost ? "true" : undefined}
                      onClick={pickItem("core/composer.status-bar", id)}
                    >
                      <span>{t("settings-ui-layout.sample_status_source")}</span>
                    </button>
                  );
                }
                if (id === "core/composer.status-workspace") {
                  return (
                    <button
                      key={id}
                      type="button"
                      className="uil-preview-status-item"
                      data-ui-placement={id}
                      data-ui-focused={focusedItemId === id ? "true" : undefined}
                      data-ui-ghost={ghost ? "true" : undefined}
                      onClick={pickItem("core/composer.status-bar", id)}
                    >
                      <Icon name="git" size={11} className="shrink-0" />
                      <span className="truncate">persona · main</span>
                    </button>
                  );
                }
                if (id === "core/composer.status-quota") {
                  return (
                    <button
                      key={id}
                      type="button"
                      className="uil-preview-status-item tabular-nums"
                      data-ui-placement={id}
                      data-ui-focused={focusedItemId === id ? "true" : undefined}
                      data-ui-ghost={ghost ? "true" : undefined}
                      onClick={pickItem("core/composer.status-bar", id)}
                    >
                      <span>5h 18%</span>
                    </button>
                  );
                }
                return null;
              })}
              {showStatusContextMeter && composerContextMeter && (
                <button
                  type="button"
                  className="uil-preview-status-item tabular-nums"
                  data-ui-placement={composerContextMeter.item.id}
                  data-ui-focused={focusedItemId === composerContextMeter.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && composerContextMeter.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem("core/composer.actions", composerContextMeter.item.id)}
                >
                  <span className="uil-preview-ctx-bar" aria-hidden="true">
                    <span className="uil-preview-ctx-fill" />
                  </span>
                  <span>{t("settings-ui-layout.sample_status_context")}</span>
                </button>
              )}
            </div>
          </PreviewZone>
        )}
      </div>
    </div>
  );
}
