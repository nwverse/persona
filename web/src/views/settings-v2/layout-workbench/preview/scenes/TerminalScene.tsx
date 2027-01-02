// Pure Terminal preview scene for InterfaceLayoutPreview (lazy-loaded on scene selection).
// Composes real TerminalPaneHeaderBar & ShellTabPillAtom shared with ShellTabs / TerminalPanel.
import { useRef, type MouseEvent } from "react";
import { t } from "../../../../../i18n";
import { IconButton, Menu, useMenu } from "../../../../../ui/atoms";
import {
  TERMINAL_CLOSE_TAB,
  TERMINAL_RENAME_TAB,
} from "../../../../terminal/terminal-actions-placements";
import { ShellTabPillAtom, TerminalPaneHeaderBar } from "../../../../terminal/TerminalAtoms";
import {
  createPickItem,
  makeMenuItems,
  PreviewZone,
  visibleForBar,
  type PreviewSceneCommonProps,
} from "../previewShared";

const SAMPLE_ACTIVE_TAB = "zsh · workspace";

// Tab-level actions drawn in the terminal tab's own menu (`ShellTabs`), never in the toolbar's More menu.
const TERMINAL_TAB_ACTION_IDS = new Set<string>([TERMINAL_RENAME_TAB, TERMINAL_CLOSE_TAB]);

export function TerminalScene({
  regionsById,
  activeRegionId,
  focusedItemId,
  showHidden,
  onSelectZone,
  onSelectItem,
}: PreviewSceneCommonProps) {
  const terminalMoreMenu = useMenu();
  const activeTabRef = useRef<HTMLDivElement>(null);
  const terminalRegion = regionsById.get("core/terminal.history-and-pane-actions")!;
  const pickItem = createPickItem(onSelectItem);

  const terminalSplit = visibleForBar(
    terminalRegion.items.filter((entry) => !TERMINAL_TAB_ACTION_IDS.has(entry.item.id)),
    showHidden,
    terminalRegion.limit,
  );
  const terminalToolbarMoreItems = makeMenuItems(
    "core/terminal.history-and-pane-actions",
    terminalSplit.overflow,
    onSelectItem,
    terminalMoreMenu.anchor,
  );
  const tabMenuItems = makeMenuItems(
    "core/terminal.history-and-pane-actions",
    terminalRegion.items.filter(
      (entry) => TERMINAL_TAB_ACTION_IDS.has(entry.item.id) && (entry.visibility !== "hidden" || showHidden),
    ),
    onSelectItem,
    terminalMoreMenu.anchor,
  );
  const tabMenuOpen = Boolean(terminalMoreMenu.anchor && activeTabRef.current?.contains(terminalMoreMenu.anchor));
  const terminalMoreItems = tabMenuOpen ? tabMenuItems : terminalToolbarMoreItems;
  const toggleExpanded = (e: MouseEvent<HTMLElement>) => {
    e.stopPropagation();
    onSelectZone("core/terminal.history-and-pane-actions", null);
    terminalMoreMenu.openAt(tabMenuOpen ? null : e.currentTarget);
  };

  return (
    <div className="uil-real-main-col" data-testid="uil-preview-terminal">
      <TerminalPaneHeaderBar
        compact={terminalRegion.variant === "compact"}
        leading={
          <nav aria-label={t("lib-terminals.my_terminals")} className="flex min-w-0 items-center gap-1 overflow-x-auto">
            <div
              ref={activeTabRef}
              className="inline-flex shrink-0 items-center"
              onContextMenu={
                tabMenuItems.length > 0
                  ? (e) => {
                      e.preventDefault();
                      onSelectZone("core/terminal.history-and-pane-actions", null);
                      terminalMoreMenu.openAt(e.currentTarget);
                    }
                  : undefined
              }
            >
              <ShellTabPillAtom
                number={1}
                label={SAMPLE_ACTIVE_TAB}
                active
                trailing={
                  tabMenuItems.length > 0 ? (
                    <IconButton
                      icon="more"
                      label={t("terminal-shellpage.tab_actions", { name: SAMPLE_ACTIVE_TAB })}
                      size={20}
                      iconSize={12}
                      className="mr-1"
                      active={tabMenuOpen}
                      onClick={toggleExpanded}
                    />
                  ) : undefined
                }
              />
            </div>
            <ShellTabPillAtom number={2} label="dev-server" />
          </nav>
        }
        trailing={
          <PreviewZone
            regionId="core/terminal.history-and-pane-actions"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
            className="inline-flex shrink-0 flex-nowrap items-center gap-0.5"
          >
            {terminalSplit.exposed.map((entry) => (
              <div
                key={entry.item.id}
                data-ui-placement={entry.item.id}
                data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                onClick={pickItem("core/terminal.history-and-pane-actions", entry.item.id)}
              >
                <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={26} iconSize={13} onClick={() => {}} />
              </div>
            ))}
            {terminalMoreItems.length > 0 && (
              <>
                {terminalToolbarMoreItems.length > 0 && (
                  <IconButton
                    icon="more"
                    label={t("settings-ui-layout.item_header_more")}
                    size={26}
                    iconSize={13}
                    active={Boolean(terminalMoreMenu.anchor && !tabMenuOpen)}
                    onClick={(e) => {
                      e.stopPropagation();
                      onSelectZone("core/terminal.history-and-pane-actions", null);
                      terminalMoreMenu.open(e);
                    }}
                  />
                )}
                {terminalMoreMenu.anchor && (
                  <Menu
                    anchor={terminalMoreMenu.anchor}
                    onClose={terminalMoreMenu.close}
                    align={tabMenuOpen ? "left" : "right"}
                    width={196}
                    items={terminalMoreItems}
                  />
                )}
              </>
            )}
          </PreviewZone>
        }
      />
      <div className="flex min-h-0 flex-1 flex-col gap-2 bg-inset p-4 font-mono text-label text-ink-2">
        <div className="text-ink">$ git status -sb</div>
        <div>## main...origin/main</div>
        <div>{t("settings-ui-layout.sample_action_step")}</div>
      </div>
    </div>
  );
}
