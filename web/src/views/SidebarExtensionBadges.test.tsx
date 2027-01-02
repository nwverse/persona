// @vitest-environment jsdom
// "Show badge in navigation" (#53043): with it off for an extension, navigation neither draws nor says its number or
// dot, its page stays where it was and still opens, and every other badge stays. The checks read the whole markup,
// because a number left in a tooltip or a spoken name still counts.
import { act, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => {
  const state = { narrow: false, places: [] as import("../lib/extension-ui").UIPlace[] };
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((query: string) => ({
    get matches() { return query === "(max-width: 1023px)" && state.narrow; },
    media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  return state;
});
vi.mock("../lib/extension-slots", async (original) => ({
  ...(await original<typeof import("../lib/extension-slots")>()),
  useExtensionSlot: (placement: string) => env.places.filter((p) => p.placement === placement),
}));
import shared from "../../../spec/fixtures/navigation/extension-badges.json";
import { applyBadge, placeOf, placesOf, type BadgeEvent, type UIPlace } from "../lib/extension-ui-slots";
import { setSidebarCollapsed } from "../lib/layout";
import { extensionNavKey } from "../lib/persona-nav";
import { href } from "../lib/router";
import { resetLocalEnabledNavPages, restoreLocalEnabledNavPages } from "../lib/sidebar-display";
import { addPageGroup } from "../lib/sidebar-page-more";
import { resetSidebarPrefs, setPageGroup, setPageShown } from "../lib/sidebar-pages";
import { reset } from "../lib/store";
import { loadSidebarParts } from "../test/sidebar-parts";
import { pageRoute } from "./extensions/ExtensionSlots";
import { Sidebar, SidebarRail } from "./shell/navigation/Sidebar";
import { SidebarDerived } from "./shell/navigation/SidebarDerived";
import { buildSidebarPages, morePagesLabel, pageLabel } from "./SidebarParts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Case {
  name: string;
  input: { places: UIPlace[]; events?: BadgeEvent[] };
  expected: { entries: Record<string, string> };
}

describe("the shared cases (spec/fixtures/navigation/extension-badges.json)", () => {
  it.each((shared.cases as unknown as Case[]).map((c) => [c.name, c] as const))("%s", (_, { input, expected }) => {
    const places = (input.events ?? []).reduce(applyBadge, input.places.map(placeOf));
    const pages = buildSidebarPages({
      modules: [], extensionPages: placesOf(places, "nav_page"), colored: false, split: false, todosSupported: false,
      messagesHome: false, stars: null, board: null, artifactsEnabled: null,
    }).filter((p) => p.k.startsWith("p:"));
    expect(Object.fromEntries(pages.map((p) => [p.k.slice(2), p.badge ?? ""]))).toEqual(expected.entries);
    const spoken = pages.map((p) => [p.label, expected.entries[p.k.slice(2)]].filter(Boolean).join(" "));
    expect(pages.map(pageLabel)).toEqual(spoken);
    expect(pages.map((p) => p.title)).toEqual(pages.map((p) => [p.label, expected.entries[p.k.slice(2)]].filter(Boolean).join(" · ")));
    // folded under More, they are heard only when something shows
    expect(morePagesLabel(pages).split("，").slice(1)).toEqual(spoken.filter((label, i) => label !== pages[i].label));
  });
});

const CALENDAR = extensionNavKey("calendar", "agenda");
const TRACKER = extensionNavKey("tracker", "open");
const NOTES = extensionNavKey("notes", "home");
// "731" and "New" are in no class name, style or other text of the sidebar
const places = (calendarOff: boolean): UIPlace[] => [
  { extension: "calendar", extension_name: "Calendar", id: "agenda", title: "Agenda", placement: "nav_page", icon: "calendar", badge: { text: "731", tone: "danger" }, ...(calendarOff && { badge_off: true }) },
  { extension: "tracker", extension_name: "Tracker", id: "open", title: "Open items", placement: "nav_page", icon: "list", badge: { text: "842" } },
  { extension: "notes", extension_name: "Notes", id: "home", title: "Notes", placement: "nav_page", icon: "doc", badge: { text: "New" } },
];

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const draw = async (view: () => ReactElement, calendarOff: boolean) => {
  env.places = places(calendarOff);
  act(() => root.render(view()));
  await flush();
};
const row = (extension: string, id: string) => host.querySelector<HTMLAnchorElement>(`a[href="${href(pageRoute(extension, id))}"]`)!;
const agenda = () => row("calendar", "agenda");
const moreButton = () => host.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"][aria-label^="更多"]')!;
const menu = () => document.body.querySelector<HTMLElement>('[role="menu"]')!;
const menuRow = (label: string) => [...menu().querySelectorAll<HTMLElement>('[role="menuitem"]')].find((r) => r.textContent?.includes(label))!;
const openMore = async () => {
  act(() => moreButton().click());
  await flush();
};
/** Presses the page and says where the app went. */
const opened = async (el: HTMLElement) => {
  history.replaceState(null, "", "/");
  act(() => el.click());
  await flush();
  return location.pathname;
};
const AGENDA = href(pageRoute("calendar", "agenda"));
const noop = () => {};

beforeAll(loadSidebarParts, 60_000);

beforeEach(() => {
  localStorage.clear();
  resetSidebarPrefs();
  // Inbox keeps the list's own pages company; the extensions' pages start under More
  restoreLocalEnabledNavPages(["inbox", CALENDAR, TRACKER, NOTES]);
  setPageShown("inbox", true);
  setSidebarCollapsed(false);
  env.narrow = false;
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetSidebarPrefs();
  resetLocalEnabledNavPages();
  vi.unstubAllGlobals();
});

describe.each([
  ["the sidebar", Sidebar],
  ["the derived sidebar", SidebarDerived],
])("%s", (_, View) => {
  const sidebar = () => <View route={{ name: "inbox" }} onSearch={noop} onNewAgent={noop} />;

  it.each([["wide", false], ["in a phone's drawer", true]])("leaves the number out of the page's own row, %s", async (_, narrow) => {
    env.narrow = narrow;
    for (const key of [CALENDAR, TRACKER, NOTES]) setPageShown(key, true);
    await draw(sidebar, false);
    expect(agenda().textContent).toContain("731");
    expect(agenda().title).toBe("Agenda · Calendar · 731");

    await draw(sidebar, true);
    expect(host.innerHTML).not.toContain("731");
    expect(agenda().textContent?.trim()).toBe("Agenda");
    expect(agenda().title).toBe("Agenda · Calendar");
    expect(row("tracker", "open").textContent).toContain("842");
    expect(row("notes", "home").textContent).toContain("New");
    expect(await opened(agenda())).toBe(AGENDA);
  });

  it("leaves it out of More and of a group the user made, folded and open", async () => {
    const work = addPageGroup([""], "Work");
    for (const id of ["more", work]) {
      if (id === work) setPageGroup(CALENDAR, work);
      await draw(sidebar, true);
      const group = host.querySelector<HTMLElement>(`[data-page-group="${id}"]`)!;
      const heading = group.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
      if (heading.getAttribute("aria-expanded") === "true") act(() => heading.click());
      await flush();
      expect(heading.getAttribute("aria-expanded")).toBe("false");
      expect(host.innerHTML).not.toContain("731");

      act(() => heading.click());
      await flush();
      expect(group.contains(agenda())).toBe(true);
      expect(host.innerHTML).not.toContain("731");
      expect(row("tracker", "open").textContent).toContain("842");
      await draw(sidebar, false);
      expect(agenda().textContent).toContain("731");
    }
    await draw(sidebar, true);
    expect(await opened(agenda())).toBe(AGENDA);
  });

  it("leaves it out of a phone's More: the dot, the spoken name and the menu", async () => {
    env.narrow = true;
    setPageShown(TRACKER, true);
    setPageShown(NOTES, true);
    await draw(sidebar, false);
    expect(moreButton().getAttribute("aria-label")).toContain("Agenda 731");
    expect(moreButton().querySelector(".rounded-full")).not.toBeNull();

    await draw(sidebar, true);
    expect(moreButton().getAttribute("aria-label")).not.toContain("Agenda");
    expect(moreButton().querySelector(".rounded-full")).toBeNull();
    await openMore();
    expect(menuRow("Agenda")).toBeDefined();
    expect(document.body.innerHTML).not.toContain("731");
    expect(await opened(menuRow("Agenda"))).toBe(AGENDA);
  });
});

describe("the icon rail", () => {
  const rail = () => <SidebarRail route={{ name: "inbox" }} onSearch={noop} onNewAgent={noop} />;
  const dot = (el: HTMLElement) => el.querySelector("span[aria-hidden].rounded-full");

  it("leaves the dot, the spoken name and the tooltip out of the page's icon", async () => {
    for (const key of [CALENDAR, TRACKER, NOTES]) setPageShown(key, true);
    await draw(rail, false);
    expect(agenda().getAttribute("aria-label")).toBe("Agenda 731");
    expect(dot(agenda())).not.toBeNull();

    await draw(rail, true);
    expect(agenda().getAttribute("aria-label")).toBe("Agenda");
    expect(dot(agenda())).toBeNull();
    act(() => void agenda().dispatchEvent(new PointerEvent("pointerover", { bubbles: true, pointerType: "mouse" })));
    act(() => agenda().focus());
    await flush();
    expect(document.body.innerHTML).not.toContain("731");
    expect(row("tracker", "open").getAttribute("aria-label")).toBe("Open items 842");
    expect(dot(row("notes", "home"))).not.toBeNull();
    expect(await opened(agenda())).toBe(AGENDA);
  });

  it("leaves it out of More, whose dot another extension's badge still lights", async () => {
    setPageShown(NOTES, true);
    setPageShown(TRACKER, true);
    await draw(rail, false);
    expect(moreButton().getAttribute("aria-label")).toContain("Agenda 731");
    expect(dot(moreButton())).not.toBeNull();

    await draw(rail, true);
    expect(moreButton().getAttribute("aria-label")).not.toContain("Agenda");
    expect(dot(moreButton())).toBeNull();
    await openMore();
    expect(menuRow("Agenda")).toBeDefined();
    expect(document.body.innerHTML).not.toContain("731");
    expect(await opened(menuRow("Agenda"))).toBe(AGENDA);

    setPageShown(TRACKER, false);
    await draw(rail, true);
    expect(moreButton().getAttribute("aria-label")).toContain("Open items 842");
    expect(moreButton().getAttribute("aria-label")).not.toContain("Agenda");
    expect(dot(moreButton())).not.toBeNull();
  });
});
