// Settings › Appearance › "Show in sidebar & More": which pages the sidebar and its More list show at all (#27527, #44362).
// Built-in pages (including the sidebar Settings row) start unchecked (hidden by default) until explicitly opted in;
// Settings remains reachable via the assistant switcher menu, ⌘,/⌘K, and the mobile tab bar. Extension pages start shown
// until unchecked. Reset to defaults restores all built-in pages hidden and all extension pages shown, with Undo.
// A hidden page stays reachable from search and its link. Where shown pages sit (list or More, order, groups) is
// "Sidebar pages", just above.
import { useState } from "react";
import { t } from "../../i18n";
import { feedCacheScope } from "../../lib/feed-cache";
import {
  isProtectedNavPage,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
  restoreHiddenNavPages,
  restoreLocalEnabledNavPages,
  setLocalEnabledNavPage,
  toggleNavPageHidden,
} from "../../lib/sidebar-display";
import { isBuiltInSidebarPage, isSidebarPageVisible, setPageShown, sidebarPageEnabled, useSidebarPrefs } from "../../lib/sidebar-pages";
import { patchSidebarEnabled, patchSidebarVisibility, putSidebarVisibility } from "../../lib/start-page";
import { Button, cx, toast } from "../../ui/atoms";
import { CheckMark } from "../../ui/CheckMark";
import { useNavPages, type NavPage } from "../SidebarParts";
import { NavPageIcon } from "../extensions/NavPageIcon";
import { Group } from "./SettingsParts";

function PageCheck({ page, shown, pending, onToggle }: { page: NavPage; shown: boolean; pending: boolean; onToggle: () => void }) {
  const required = isProtectedNavPage(page.k);
  return (
    <button
      type="button"
      role="checkbox"
      aria-checked={shown}
      disabled={required || pending}
      data-nav-visibility={page.k}
      onClick={onToggle}
      className={cx(
        "flex min-h-11 w-full items-center gap-3 px-3 py-2 text-left transition-colors",
        required ? "cursor-default" : "hover:bg-hover",
      )}
    >
      <CheckMark on={shown} className={required ? "opacity-60" : undefined} />
      <span aria-hidden className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
        <NavPageIcon icon={page.icon} navIconUrl={page.navIconUrl} manager={page.manager} size={14} templateSize={15} />
      </span>
      <span className="min-w-0 flex-1 break-words text-meta text-ink">{page.label}</span>
      {required && <span className="shrink-0 text-submeta text-ink-3">{t("sidebar-display.required")}</span>}
    </button>
  );
}

export function SidebarNavVisibilityGroup() {
  const { all, hiddenNavPages: hidden, enabledBuiltInPages: enabledBuiltIns, syncedVisibility, syncedVisibilityV2 } = useNavPages();
  const [pending, setPending] = useState(false);
  const scope = feedCacheScope();
  const prefs = useSidebarPrefs();
  const builtIn = all.filter((p) => isBuiltInSidebarPage(p.k));
  const extensions = all.filter((p) => !isBuiltInSidebarPage(p.k));

  const saveOmit = async (keys: string[], hide: boolean) => {
    setPending(true);
    try {
      for (const key of keys) {
        const result = scope === feedCacheScope() && await patchSidebarVisibility(hide ? "omit_page" : "restore_page", key);
        if (result !== "saved") {
          toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      return true;
    } catch {
      toast(t("sidebar-display.save_failed"), "error");
      return false;
    } finally {
      setPending(false);
    }
  };

  const saveEnabled = async (keys: string[], enable: boolean) => {
    setPending(true);
    try {
      for (const key of keys) {
        const result = scope === feedCacheScope() && await patchSidebarEnabled(enable ? "enable_page" : "disable_page", key);
        if (result !== "saved") {
          toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      return true;
    } catch {
      toast(t("sidebar-display.save_failed"), "error");
      return false;
    } finally {
      setPending(false);
    }
  };

  const renderPage = (page: NavPage) => {
    const builtInPage = isBuiltInSidebarPage(page.k);
    const eligible = sidebarPageEnabled(page, prefs);
    const shown = eligible && isSidebarPageVisible(page.k, enabledBuiltIns, hidden);
    const toggle = async () => {
      if (builtInPage) {
        const nextShown = !shown;
        if (syncedVisibilityV2) {
          if (!await saveEnabled([page.k], nextShown) || scope !== feedCacheScope()) return;
          if (nextShown && hidden.has(page.k) && syncedVisibility) {
            if (!await saveOmit([page.k], false) || scope !== feedCacheScope()) return;
          }
        } else {
          setLocalEnabledNavPage(page.k, nextShown);
          if (nextShown && hidden.has(page.k)) {
            if (syncedVisibility) {
              if (!await saveOmit([page.k], false) || scope !== feedCacheScope()) return;
            } else {
              toggleNavPageHidden(page.k, true);
            }
          }
        }
        // When explicitly enabling a built-in page that has no placement choice yet, show it directly in the sidebar list.
        if (nextShown && !prefs.shown.includes(page.k) && !prefs.hidden.includes(page.k) && prefs.assign?.[page.k] === undefined) {
          setPageShown(page.k, true);
        }
        return;
      }
      if (eligible || hidden.has(page.k)) {
        if (syncedVisibility) {
          if (!await saveOmit([page.k], shown) || scope !== feedCacheScope()) return;
        } else toggleNavPageHidden(page.k, !shown);
      }
      if (!eligible) setPageShown(page.k, true);
    };
    return <PageCheck key={page.k} page={page} shown={shown} pending={pending} onToggle={toggle} />;
  };

  const extensionOmitted = [...hidden].filter((k) => !isBuiltInSidebarPage(k));
  const hasCustomVisibility = enabledBuiltIns.size > 0 || extensionOmitted.length > 0;

  const reset = async () => {
    const beforeEnabled = [...enabledBuiltIns];
    const beforeHidden = [...hidden];
    if (syncedVisibilityV2 || syncedVisibility) {
      setPending(true);
      try {
        const change: { sidebar_enabled?: string[]; sidebar_omitted?: string[] } = {};
        if (syncedVisibilityV2 && beforeEnabled.length > 0) change.sidebar_enabled = [];
        if (syncedVisibility && beforeHidden.length > 0) change.sidebar_omitted = [];
        if (Object.keys(change).length > 0) {
          const result = scope === feedCacheScope() && await putSidebarVisibility(change);
          if (result !== "saved") {
            toast(t("sidebar-display.save_failed"), "error");
            return;
          }
        }
      } catch {
        toast(t("sidebar-display.save_failed"), "error");
        return;
      } finally {
        setPending(false);
      }
    }
    if (!syncedVisibilityV2) resetLocalEnabledNavPages();
    if (!syncedVisibility) resetHiddenNavPages();
    toast(t("sidebar-display.nav_reset_done"), "info", {
      label: t("sidebar-display.undo"),
      run: () => {
        if (syncedVisibilityV2 || syncedVisibility) {
          const restore: { sidebar_enabled?: string[]; sidebar_omitted?: string[] } = {};
          if (syncedVisibilityV2 && beforeEnabled.length > 0) restore.sidebar_enabled = beforeEnabled;
          if (syncedVisibility && beforeHidden.length > 0) restore.sidebar_omitted = beforeHidden;
          if (Object.keys(restore).length > 0) void putSidebarVisibility(restore);
        }
        if (!syncedVisibilityV2) restoreLocalEnabledNavPages(beforeEnabled);
        if (!syncedVisibility) restoreHiddenNavPages(beforeHidden);
      },
    });
  };

  return (
    <Group
      anchor="sidebar-visibility"
      title={t("sidebar-display.nav_header")}
      right={hasCustomVisibility ? <Button tone="quiet" disabled={pending} onClick={reset} className="-mb-1 h-6 px-2 text-submeta">{t("sidebar-display.reset")}</Button> : undefined}
    >
      {builtIn.map(renderPage)}
      {extensions.length > 0 && (
        <div className="flex min-h-11 items-center bg-inset px-3 py-1.5">
          <h3 className="min-w-0 flex-1 break-words text-meta font-medium text-ink-2">{t("sidebar-display.extensions_group")}</h3>
        </div>
      )}
      {extensions.map(renderPage)}
    </Group>
  );
}
