// Where the app opens (#9071, #50254, docs/web/web.md "Start page"): New chat (`/persona/new`), unless the user chose
// Main chat (`persona`) or another page in Settings › General › Start page. Hub synchronization for `/api/v1/navigation`
// (start page, sidebar page arrangement, sidebar visibility, and Overview cards) lives in lib/navigation-sync.ts and is
// loaded lazily on the first hub event or local edit so cold first paint pays zero bytes for reconciliation logic.
import { useEffect } from "react";
import { ApiError } from "./api";
import { stripBase } from "./base";
import { hasSlots, useExtensionPlacesLoaded } from "./extension-slots";
import { onDefaultManager, useChosenManager } from "./manager-choice";
import { NAV_PAGES } from "./persona-nav";
import { onSidebarPrefsSaved, type SidebarEdit } from "./sidebar-pages";
import { hasSidebarVisibility, hasSidebarVisibilityV2 } from "./sidebar-display";
import { navigate, parse, type Route } from "./router";
import { enabledNavItems } from "../core/module-host";
import { onHubEvent, useStore } from "./store";

const KEY = "persona.startPage";
export const savedStartPage = () => localStorage.getItem(KEY) ?? "";

const listeners = new Set<() => void>();
const changed = () => listeners.forEach((l) => l());
let current = "";
try {
  current = savedStartPage();
} catch {
  // storage off: default start page (New chat)
}

/** The choice as this browser has it: "" (or "persona-new") for New chat, "persona" for the main chat, else a page's
 *  key as the sidebar names it (lib/persona-nav.ts, `p:<extension>/<page>` for an extension's). */
export const startPage = () => current;

/** Keeps `key` here: the hub's answer or push, or the choice itself where the hub can't keep it. */
export function keepStartPage(key: string) {
  current = key;
  try {
    if (key) localStorage.setItem(KEY, key);
    else localStorage.removeItem(KEY);
  } catch {
    // storage off: this page only
  }
  changed();
}

// Whether the hub keeps the choice: null until its answer, false for a hub (or a manager) without the route.
let synced: boolean | null = null;
export const startPageSynced = () => synced;

/** Says the hub keeps the choice (true), resets to unknown (null), or answered `e` (false for a 404 / 405). */
export function noteStartPageSynced(e?: unknown) {
  const was = synced;
  if (e === null) synced = null;
  else if (!e) synced = true;
  else if (e instanceof ApiError && (e.status === 404 || e.status === 405)) synced = false;
  if (synced !== was) changed();
}

export const LEGACY_HEALTH_START_KEY = "health";
export const HEALTH_EXTENSION_START_KEY = "p:health/home";

/** The route a page's key opens; New chat for "" / "persona-new", null for the main chat ("persona") and for a key this
 *  version does not know. */
export function startRoute(key: string): Route | null {
  if (!key || key === "persona-new") return { name: "persona-new" };
  if (key === "persona") return null;
  if (key.startsWith("p:")) {
    const at = key.indexOf("/");
    return at > 2 && at < key.length - 1 ? { name: "extension", extension: key.slice(2, at), ui: key.slice(at + 1) } : null;
  }
  if (key !== "settings" && (NAV_PAGES as readonly string[]).includes(key)) return { name: key } as Route;
  // a feature module's page while the module is there (core/module-host.ts)
  const page = enabledNavItems().find((m) => m.key === key);
  if (page) return parse(page.path);
  // Migrate retired built-in "health" start page choice to the standalone extensions/health nav_page (#41609).
  if (key === LEGACY_HEALTH_START_KEY) return startRoute(HEALTH_EXTENSION_START_KEY);
  return null;
}

// The start page this load opened on and its address, until it is known whether the page is there (useStartPageCheck).
let opened: { key: string; path: string } | null = null;

/** At load, before the first paint (App): an opening at the root address goes to the start page instead. */
export function openStartPage() {
  const to = startRoute(current);
  if (!to || stripBase(location.pathname) !== "/" || location.search || location.hash) return;
  const entry = performance.getEntriesByType?.("navigation")[0] as PerformanceNavigationTiming | undefined;
  if (entry && entry.type !== "navigate") return; // a reload or Back / Forward stays on the page it was on
  navigate(to, true);
  opened = !current || current === "persona-new" ? null : { key: current, path: location.pathname };
}

/** Whether the start page `key` is gone, `listed` saying whether the sidebar lists it now: undefined while that can't be
 *  told from the extension list, workflow board setting, or Starred index. Built-in New chat and Main chat are never gone. */
export function startPageGone(key: string, listed: boolean, known: { extensions: boolean; board: boolean; starred: boolean; published?: boolean }): boolean | undefined {
  if (listed || !key || key === "persona-new" || key === "persona") return false;
  if (key === "starred") return known.starred || undefined;
  if (key === "published") return (known.published ?? true) || undefined;
  return (key.startsWith("p:") || key === LEGACY_HEALTH_START_KEY ? known.extensions : key !== "workspace-board" || known.board) ? true : undefined;
}

export const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

/** Whether the hub has answered extension places for `manager` (defaulting to the currently shown assistant). */
export function useExtensionPagesKnown(manager?: string): boolean {
  const picked = useChosenManager();
  return useExtensionPlacesLoaded(manager ?? picked ?? undefined);
}

/** In the sidebar's pages (useNavPages, always drawn): once it can be told whether the page this load opened on is there,
 *  one that is not opens New chat (the default start page) in its place, unless the user has gone elsewhere since. */
export function useStartPageCheck(listed: (key: string) => boolean, boardKnown: boolean, starredKnown: boolean, manager?: string, publishedKnown = true) {
  const online = useStore((s) => s.conn === "online");
  const slots = useStore((s) => hasSlots(s.features));
  const extensionsLoaded = useExtensionPagesKnown(manager);
  useEffect(() => {
    if (!online || !opened) return;
    const gone = startPageGone(opened.key, listed(opened.key), { extensions: extensionsLoaded || !slots, board: boardKnown, starred: starredKnown, published: publishedKnown });
    if (gone === undefined) return;
    if (gone && location.pathname === opened.path) navigate({ name: "persona-new" }, true);
    opened = null;
  });
}

export { hasSidebarVisibility, hasSidebarVisibilityV2 };

// Shared fence state updated by lib/navigation-sync.ts once loaded; read by lib/sidebar-visibility-write.ts.
let fenceHelloScope: string | null | undefined;
let fenceHelloOverview = 0;
let fenceOmissionVersion = 0;
let fenceEnabledVersion = 0;

export function updateSidebarVisibilitySyncState(state: {
  helloScope: string | null | undefined;
  helloOverview: number;
  omissionVersion: number;
  enabledVersion: number;
}) {
  fenceHelloScope = state.helloScope;
  fenceHelloOverview = state.helloOverview;
  fenceOmissionVersion = state.omissionVersion;
  fenceEnabledVersion = state.enabledVersion;
}

/** Internal hello/version fence shared with lib/sidebar-visibility-write.ts (loaded only with Settings/Workbench). */
export const sidebarVisibilitySync = {
  ready: (scope: string | null) => fenceHelloScope === scope,
  hello: () => fenceHelloOverview,
  nextOmission: () => (navSyncMod ? navSyncMod.bumpOmissionVersion() : ++fenceOmissionVersion),
  omission: () => fenceOmissionVersion,
  nextEnabled: () => (navSyncMod ? navSyncMod.bumpEnabledVersion() : ++fenceEnabledVersion),
  enabled: () => fenceEnabledVersion,
};

// Lazy bridge to lib/navigation-sync.ts: preserves exact event order while keeping hub reconciliation and
// overview-cards.ts off the first-screen bundle.
type NavSyncMod = typeof import("./navigation-sync");
type QueuedNavEvent =
  | { kind: "hello"; msg: Record<string, unknown> }
  | { kind: "default_manager"; was: { id: string | null } }
  | { kind: "features_changed"; msg: Record<string, unknown> }
  | { kind: "navigation"; msg: Record<string, unknown> }
  | { kind: "sidebar_saved"; edit: SidebarEdit }
  | { kind: "overview_saved" };

let navSyncMod: NavSyncMod | null = null;
let navSyncLoading: Promise<NavSyncMod> | null = null;
const navSyncQueue: QueuedNavEvent[] = [];

/** Test helper: attach an already-imported navigation-sync module synchronously before firing mocked hub events. */
export function primeNavigationSync(mod: NavSyncMod) {
  navSyncMod = mod;
}

function dispatchNavEvent(mod: NavSyncMod, ev: QueuedNavEvent) {
  switch (ev.kind) {
    case "hello": mod.handleHello(ev.msg); break;
    case "default_manager": mod.handleDefaultManager(ev.was); break;
    case "features_changed": mod.handleFeaturesChanged(ev.msg); break;
    case "navigation": mod.handleNavigationPush(ev.msg); break;
    case "sidebar_saved": mod.handleSidebarPrefsSaved(ev.edit); break;
    case "overview_saved": mod.handleOverviewSaved(); break;
  }
}

function enqueueNavEvent(ev: QueuedNavEvent) {
  if (navSyncMod) {
    dispatchNavEvent(navSyncMod, ev);
    return;
  }
  navSyncQueue.push(ev);
  if (!navSyncLoading) {
    navSyncLoading = import("./navigation-sync").then(
      (mod) => {
        navSyncMod = mod;
        const pending = navSyncQueue.splice(0, navSyncQueue.length);
        for (const item of pending) dispatchNavEvent(mod, item);
        return mod;
      },
      (err) => {
        navSyncLoading = null;
        throw err;
      },
    );
    void navSyncLoading.catch(() => {});
  }
}

/** Called by lib/overview-cards.ts when the user saves Overview prefs so start-page.ts does not statically import overview-cards.ts. */
export function notifyOverviewSaved() {
  enqueueNavEvent({ kind: "overview_saved" });
}

onSidebarPrefsSaved((_pages, edit) => {
  enqueueNavEvent({ kind: "sidebar_saved", edit });
});

onHubEvent("hello", (msg) => {
  enqueueNavEvent({ kind: "hello", msg });
});

onDefaultManager((was) => {
  enqueueNavEvent({ kind: "default_manager", was });
});

onHubEvent("features_changed", (msg) => {
  enqueueNavEvent({ kind: "features_changed", msg });
});

onHubEvent("navigation", (msg) => {
  enqueueNavEvent({ kind: "navigation", msg });
});
