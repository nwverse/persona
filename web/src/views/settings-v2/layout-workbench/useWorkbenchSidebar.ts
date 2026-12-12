import { useCallback, useMemo, useState } from "react";
import { enabledNavItems, useModuleStates } from "../../../core/module-host";
import { t } from "../../../i18n";
import { useLoadedArtifactsEnabled } from "../../../lib/artifacts-availability";
import { useLoadedExtensionSlot } from "../../../lib/extension-slots";
import { colorOf, type UIColor } from "../../../lib/extension-ui-colors";
import { useChosenManager } from "../../../lib/manager-choice";
import { useMessagesHome } from "../../../lib/messages-home";
import { extensionNavKey, NAV_PAGES } from "../../../lib/persona-nav";
import { parse } from "../../../lib/router";
import { isProtectedNavPage, useHiddenNavPages } from "../../../lib/sidebar-display";
import { BUILTIN_PAGE_COLORS, useSidebarIconMode } from "../../../lib/sidebar-icons";
import {
  addPageGroup,
  arrangeSections,
  movePage,
  removePageGroup,
  renamePageGroup,
  type SidebarPrefs,
} from "../../../lib/sidebar-pages";
import { useLoadedStarredCount, useStarredSetting } from "../../../lib/starred-summary";
import { useStore } from "../../../lib/store";
import { PERSONAL_TODOS_PAGE, useTodosSplitReadOnly } from "../../../lib/todos-split";
import { useLoadedWorkspaceBoardEnabled } from "../../../lib/workspace-board-setting";
import { arrangePageList, MORE_GROUP, movePageIn } from "../../SidebarPageList";
import type { NavPage } from "../../SidebarParts";
import { navIcon, pageRoute } from "../../extensions/ExtensionSlots";

/** Pure, side-effect-free sidebar page catalog aligned 1:1 with `SidebarParts.tsx` `useNavPages()` (zero fetches). */
function usePureSidebarPages(): NavPage[] {
  const moduleStates = useModuleStates();
  const split = useTodosSplitReadOnly();
  const todosSupported = useStore((s) => s.todosSupported);
  const messagesHome = useMessagesHome();
  const starredSupported = useStore((s) => s.features.includes("starred_messages"));
  const starredSetting = useStarredSetting();
  const loadedStars = useLoadedStarredCount(starredSupported);
  const boardEnabled = useLoadedWorkspaceBoardEnabled();
  const artifactsEnabled = useLoadedArtifactsEnabled();
  const slotManager = useChosenManager() ?? undefined;
  const extensionPages = useLoadedExtensionSlot("nav_page", slotManager);
  const colored = useSidebarIconMode() === "colored";
  const hiddenNavPages = useHiddenNavPages();

  return useMemo(() => {
    void moduleStates;
    const tint = (p: NavPage, color: UIColor | undefined): NavPage => (colored && color ? { ...p, color } : p);
    const starredOn = starredSetting && starredSupported;
    const page: Record<(typeof NAV_PAGES)[number], NavPage | false> = {
      home: { k: "home", to: { name: "home" }, icon: "grid", label: t("sidebar.nav_home"), short: t("sidebar.nav_home_short") },
      inbox: { k: "inbox", to: { name: "inbox" }, icon: "inbox", label: t("sidebar.nav_inbox"), short: t("sidebar.nav_inbox_short") },
      messages: messagesHome && { k: "messages", to: { name: "messages", path: [] }, icon: "chat", label: t("sidebar.nav_messages"), short: t("sidebar.nav_messages_short") },
      starred: starredOn && {
        k: "starred",
        to: { name: "starred" },
        icon: "star",
        label: t("starred.title"),
        badge: loadedStars || undefined,
      },
      "workspace-board": boardEnabled === true && { k: "workspace-board", to: { name: "workspace-board" }, icon: "layers", label: t("sidebar.nav_board"), short: t("sidebar.nav_board_short") },
      todos: todosSupported !== false && !split && { k: "todos", to: { name: "todos" }, icon: "todo", label: t("sidebar.nav_todos") },
      tasks: split && { k: "tasks", to: { name: "tasks" }, icon: "target", label: t("sidebar.nav_tasks"), top: true },
      routines: { k: "routines", to: { name: "routines" }, icon: "clock", label: t("sidebar.nav_routines"), short: t("sidebar.nav_routines_short") },
      kb: { k: "kb", to: { name: "kb" }, icon: "book", label: t("sidebar.nav_kb"), short: t("sidebar.nav_kb_short") },
      machines: { k: "machines", to: { name: "machines" }, icon: "machine", label: t("sidebar.nav_machines"), short: t("sidebar.nav_machines_short") },
      "review-center": {
        k: "review-center",
        to: { name: "review-center" },
        icon: "read",
        label: t("review-sharing.nav_title"),
        short: t("review-sharing.nav_title"),
      },
      published: artifactsEnabled === true && { k: "published", to: { name: "published" }, icon: "web", label: t("sidebar.nav_published"), short: t("sidebar.nav_published_short") },
      terminal: false,
      settings: { k: "settings", to: { name: "settings" }, icon: "gear", label: t("sidebar.nav_settings") },
    };

    const modulePages = enabledNavItems()
      .filter((m) => split || m.key !== PERSONAL_TODOS_PAGE)
      .map((m) => ((NAV_PAGES as readonly string[]).includes(m.after) && m.after !== "settings" ? m : { ...m, after: "terminal" }));

    const all = NAV_PAGES.flatMap((k): NavPage[] => [
      ...(k === "settings"
        ? extensionPages.map((u) => {
            const key = extensionNavKey(u.extension, u.id);
            return tint(
              {
                k: key,
                to: pageRoute(u.extension, u.id),
                icon: navIcon(u.icon),
                label: u.title,
                group: u.group,
              },
              colorOf(u.icon_color),
            );
          })
        : []),
      ...(page[k]
        ? [
            tint(
              page[k],
              k === "terminal" || k === "starred" || k === "review-center" || k === "published"
                ? undefined
                : BUILTIN_PAGE_COLORS[k],
            ),
          ]
        : []),
      ...modulePages
        .filter((m) => m.after === k)
        .map((m) =>
          tint(
            {
              k: m.key,
              to: parse(m.path),
              icon: m.icon,
              label: m.label(),
              short: m.short?.(),
              ...(split && m.key === PERSONAL_TODOS_PAGE && { top: true }),
            },
            m.color,
          ),
        ),
    ]);

    return hiddenNavPages.size === 0
      ? all
      : all.filter((p) => !hiddenNavPages.has(p.k) || isProtectedNavPage(p.k));
  }, [
    artifactsEnabled,
    boardEnabled,
    colored,
    extensionPages,
    hiddenNavPages,
    loadedStars,
    messagesHome,
    moduleStates,
    split,
    starredSetting,
    starredSupported,
    todosSupported,
  ]);
}

export function useWorkbenchSidebar(sidebarPrefs: SidebarPrefs, applyLocalEdit: (edit: () => void) => void) {
  // Sidebar navigation group create & rename state
  const [creatingGroup, setCreatingGroup] = useState(false);
  const [newGroupName, setNewGroupName] = useState("");
  const [renamingGroupId, setRenamingGroupId] = useState<string | null>(null);
  const [renameGroupValue, setRenameGroupValue] = useState("");

  // Real sidebar-pages.ts arrangement (zero network fetches, zero double write).
  const purePages = usePureSidebarPages();
  const navArrangement = useMemo(() => {
    const { sections, more, keys } = arrangeSections(purePages, sidebarPrefs);
    return arrangePageList(sections, more, keys);
  }, [purePages, sidebarPrefs]);

  const navGroupOptions = useMemo(
    () => [
      { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false },
      ...navArrangement.groups.map((g) => ({
        id: g.id,
        label: g.title || g.id,
        custom: g.id.startsWith("u:"),
      })),
      { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false },
    ],
    [navArrangement.groups],
  );

  const navPageGroupOf = useCallback(
    (pageKey: string): string => {
      if (navArrangement.more.some((p) => p.k === pageKey)) return MORE_GROUP;
      const grp = navArrangement.groups.find((g) => g.pages.some((p) => p.k === pageKey));
      return grp ? grp.id : "";
    },
    [navArrangement],
  );

  const handlePlaceNavPage = (key: string, place: Parameters<typeof movePageIn>[2]) => {
    applyLocalEdit(() => movePageIn(navArrangement, key, place));
  };

  const handleStepNavPage = (key: string, direction: -1 | 1) => {
    applyLocalEdit(() => movePage(navArrangement.keys, key, direction));
  };

  const handleCreateNavGroup = useCallback(() => {
    const trimmed = newGroupName.trim();
    if (!trimmed) return;
    applyLocalEdit(() => addPageGroup(navArrangement.ids, trimmed));
    setNewGroupName("");
    setCreatingGroup(false);
  }, [navArrangement.ids, newGroupName, applyLocalEdit]);

  const handleCommitRenameGroup = useCallback(
    (groupId: string) => {
      applyLocalEdit(() => renamePageGroup(navArrangement.ids, groupId, renameGroupValue));
      setRenamingGroupId(null);
      setRenameGroupValue("");
    },
    [navArrangement.ids, applyLocalEdit, renameGroupValue],
  );

  const handleDeleteNavGroup = useCallback(
    (groupId: string) => {
      applyLocalEdit(() => removePageGroup(groupId));
    },
    [applyLocalEdit],
  );

  return {
    purePages, navArrangement, navGroupOptions, navPageGroupOf,
    creatingGroup, setCreatingGroup, newGroupName, setNewGroupName,
    renamingGroupId, setRenamingGroupId, renameGroupValue, setRenameGroupValue,
    handlePlaceNavPage, handleStepNavPage, handleCreateNavGroup, handleCommitRenameGroup, handleDeleteNavGroup,
  };
}
