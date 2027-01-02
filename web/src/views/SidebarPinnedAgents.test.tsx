// @vitest-environment jsdom
// The pinned Agents on their own while the Agents section is hidden by default (#52237), in both sidebars: when the
// section shows, which Agents it lists, and that the whole Agents section, when it is asked for, takes its place.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

const width = vi.hoisted(() => ({ narrow: false }));
const bots = vi.hoisted(() => ({ homes: new Set<string>() as ReadonlySet<string> }));
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("../lib/viewport", async (original) => ({
  ...(await original<typeof import("../lib/viewport")>()),
  useMedia: (query: string) => query !== "(display-mode: standalone)" && width.narrow,
}));
vi.mock("./agents/bot-homes", async (original) => ({
  ...(await original<typeof import("./agents/bot-homes")>()),
  useSidebarBotHomes: () => bots.homes,
}));

import { t } from "../i18n";
import { filterAgentList, resetAgentListFilters } from "../lib/agent-list-filters";
import { seedAgentsDisplay } from "../lib/agents-display";
import { setToken } from "../lib/api";
import { READ_TIMEOUT_MS } from "../lib/early-contract";
import { endPlacementDrag, startPlacementDrag } from "../lib/conversation-placement";
import { writeSidebarDerivedNav } from "../lib/labs";
import { setLook } from "../lib/looks";
import { GRACE_MS } from "../lib/reconnect";
import type { Route } from "../lib/router";
import { clearSidebarLocate, getPendingSidebarLocate, locateInSidebar, sidebarLocateTarget } from "../lib/sidebar-api";
import { setAlwaysShowSidebarAgents } from "../lib/sidebar-agents-visibility";
import { connect, getState, reset } from "../lib/store";
import type { Session } from "../lib/types";
import * as placements from "../lib/ui-placements-client";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";
import { placedEntries } from "../test/placed-entries";
import * as atoms from "../ui/atoms";
import { SESSION_LIST_METRICS } from "../ui/list-metrics";
import { Sidebar, SidebarRail } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static latest: FakeSocket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (ev: { data: string }) => void;
  onclose?: (ev: { code: number; reason: string }) => void;
  constructor() { FakeSocket.latest = this; }
  send() {}
  close() { this.readyState = 3; }
  push(msg: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}

const SECTION = "core/navigation.sidebar-agents-section";
/** The features of a hub with layouts. */
const LAYOUTS = ["ui_placements_v1", "ui_placements_entry_presentation_v1"];
const chats: Route = { name: "persona" };
const noop = () => {};
const agent = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "m1", session_id, title, cwd: "/work", status: "working", state: "working", updated_at: "2026-12-06T09:00:00Z", ...extra,
});
const build = agent("build", "Build watcher");
const docs = agent("docs", "Write the docs", { status: "idle", state: "idle" });
const loose = agent("loose", "Unpinned helper");
/** An id with a slash in it gives its row a key that is not written like its pin. */
const team = agent("team/s-b", "Team helper", { machine_id: "m2" });
const dispatched = agent("task", "Dispatched task", { started_by_persona: true });

let host: HTMLDivElement;
let root: Root;
let listed: Session[];
let pinned: string[];
let savedPins: unknown[];
/** What the hub answers for its layout. */
let layout: Promise<Response>;
/** When the hub answers for its pins. */
let pinsRead: Promise<void>;
/** Each test's hub is another one: a layout read from the last is not known for it. */
let hubs = 0;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

/** A layout with the user's own choice for the Agents section in Interface Layout. */
function choice(visibility: UIPlacementVisibility) {
  const placed = placedEntries({ [SECTION]: visibility });
  return { ...placed, layout: { ...placed.layout, owner: { ...placed.layout.owner, hub_scope: `hub-${hubs}` }, overrides: placed.effective! } };
}
function layOut(visibility: UIPlacementVisibility) {
  vi.spyOn(placements, "usePublicUIPlacements").mockReturnValue(choice(visibility));
}

/** A hub without layouts, or, with `features`, one whose layout is read after its hello. */
async function hub(sessions: Session[], pins: string[], features: string[] = []) {
  listed = sessions;
  pinned = pins;
  const answers: Record<string, unknown> = {
    "/api/v1/machines": { machines: [{ id: "m1", name: "Computer", online: true }] },
    "/api/v1/agents/display-settings": { show_botmux: false, configured: true, show_filter: false },
    "/api/v1/assistant": { machine_id: "m1", main: "main", name: "Assistant", conversations: [] },
    "/api/v1/todos": { todos: [] },
    "/api/v1/interactions": { interactions: [] },
  };
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const { pathname } = new URL(input, "http://hub.example.com");
    if (pathname === "/api/v1/sessions") return Response.json({ sessions: listed, has_more: false, remove: [], revision: "r1", total: listed.length });
    if (pathname === "/api/v1/navigation/placements") return layout;
    if (pathname !== "/api/v1/pins") return Response.json(answers[pathname] ?? {});
    if (init?.method !== "PUT") return pinsRead.then(() => Response.json({ spaces: [], sessions: pinned }));
    savedPins.push(JSON.parse(String(init.body)));
    return Response.json(savedPins.at(-1));
  }));
  act(() => connect());
  await hello(features);
}

/** What the hub says of itself: on a new connection, or, `features_changed`, on this one. */
async function hello(features: string[], type = "hello") {
  act(() => {
    if (type === "hello") FakeSocket.latest.onopen?.();
    FakeSocket.latest.push({ type, features, ...(features.length && { ui_placements_owner: choice("hidden").layout.owner }) });
  });
  await flush();
}

/** The hub's next answer for its layout, given when the test says. */
function laterLayout() {
  let give!: (r: Response) => void;
  layout = new Promise((resolve) => { give = resolve; });
  return async (answer: object) => {
    await act(async () => give(Response.json(answer)));
    await flush();
    expect(placements.publicPlacementsSnapshot()).toBeDefined();
  };
}

/** The connection is lost for long enough that the page says so. */
async function lose() {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  const close = () => act(() => { FakeSocket.latest.close(); FakeSocket.latest.onclose?.({ code: 1006, reason: "" }); });
  close();
  for (let waited = 0; waited <= GRACE_MS; waited += 500) {
    await act(async () => { await vi.advanceTimersByTimeAsync(500); });
    if (FakeSocket.latest.readyState === FakeSocket.OPEN) close();
  }
  await flush();
  expect(getState().conn).not.toBe("online");
}

/** The page's own next connection, to a hub with these features. */
async function reconnect(features: string[]) {
  for (let waited = 0; waited < 60_000 && FakeSocket.latest.readyState !== FakeSocket.OPEN; waited += 500) {
    await act(async () => { await vi.advanceTimersByTimeAsync(500); });
  }
  await hello(features);
  expect(getState().conn).toBe("online");
}

/** Whether the section was drawn, or taken away, at any moment since. */
function watchSection() {
  const was = { drawn: false, removed: false };
  const has = (nodes: NodeList) => [...nodes].some((n) => n instanceof Element && (n.matches("[data-sidebar-pinned-agents]") || n.querySelector("[data-sidebar-pinned-agents]")));
  const observer = new MutationObserver((records) => {
    for (const { addedNodes, removedNodes } of records) { was.drawn ||= has(addedNodes); was.removed ||= has(removedNodes); }
  });
  observer.observe(host, { childList: true, subtree: true });
  onTestFinished(() => observer.disconnect());
  return was;
}

async function push(sessions: Session[]) {
  listed = sessions;
  act(() => FakeSocket.latest.push({ type: "sessions", machine_id: "m1", sessions }));
  await flush();
}

/** These Agents pinned from now on, by another device. */
async function repin(pins: string[]) {
  pinned = pins;
  act(() => FakeSocket.latest.push({ type: "pins" }));
  await flush();
}

/** `active`: whether the phone's drawer, when the sidebar is one, is open. */
async function draw(route: Route = chats, active = true) {
  act(() => root.render(<Sidebar active={active} route={route} onSearch={noop} onNewAgent={noop} />));
  await flush();
}

/** "Locate current conversation in sidebar" for this Agent, and whether it is still looked for. */
const locate = (sid: string, mid = "m1") => act(() => void locateInSidebar(sidebarLocateTarget({ mid, sid })));
const locating = () => getPendingSidebarLocate() !== null;
const list = () => host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
const saysFiltered = () => vi.mocked(atoms.toast).mock.calls.some(([text]) => text === t("sidebar.locate_hidden_by_filter"));

/** Lays the sidebar out 500 px tall with this Agent's row 2,000 px down it; `moving`: still not in view when scrolled to,
 *  as while the groups above it open, so the scroll takes its whole time to settle. */
function farDown(sid: string, mid = "m1", moving = false) {
  const style = document.createElement("style");
  style.textContent = "[data-sidebar-scroller] { overflow-y: auto; }";
  document.head.append(style);
  onTestFinished(() => style.remove());
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(32);
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    return this.matches(`a[href="/s/${mid}/${encodeURIComponent(sid)}"]`) ? new DOMRect(0, 2000 - (moving ? 0 : list().scrollTop), 280, 32) : new DOMRect(0, 0, 280, 500);
  });
}
/** The row is scrolled to, and the locate done. */
const located = () => vi.waitFor(async () => { await flush(); expect(list().scrollTop).toBeGreaterThan(1000); expect(locating()).toBe(false); }, { timeout: 3000 });
/** Time passes, on faked timers. */
const pass = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
/** The same once the scroll has had its time, on faked timers. */
async function settled() {
  for (let waited = 0; waited < 1000 && locating(); waited += 50) await pass(50);
  expect(locating()).toBe(false);
}

const section = () => host.querySelector<HTMLElement>("[data-sidebar-pinned-agents]");
const agentLinks = (within: ParentNode | null = section()) => [...(within?.querySelectorAll('a[href^="/s/"]') ?? [])].map((a) => a.getAttribute("href"));
const moreOf = (title: string) => [...section()!.querySelectorAll<HTMLElement>("a")].find((a) => a.textContent?.includes(title))!.parentElement!.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!;
const menuItem = (label: string) => [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((i) => i.textContent?.includes(label));

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  clearSidebarLocate();
  reset();
  seedAgentsDisplay({ show_botmux: false, configured: true, show_filter: false });
  width.narrow = false;
  bots.homes = new Set();
  savedPins = [];
  pinsRead = Promise.resolve();
  hubs++;
  vi.spyOn(atoms, "toast");
  vi.stubGlobal("WebSocket", FakeSocket);
  history.replaceState(null, "", "/persona");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => { root.unmount(); endPlacementDrag(); setAlwaysShowSidebarAgents(false); });
  host.remove();
  setLook("sidebar_view", "full");
  setLook("agents_view", "full");
  resetAgentListFilters();
  reset();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe.each([["the sidebar", false], ["the derived sidebar", true]])("pinned Agents in %s", (_name, derived) => {
  beforeEach(() => { writeSidebarDerivedNav(derived); });

  it("draws nothing without a pinned Agent", async () => {
    await hub([build, loose, dispatched], []);
    await draw();
    expect(section()).toBeNull();
    expect(agentLinks(host)).toEqual([]);
  });

  it("lists only the pinned Agents, in pin order, under a heading", async () => {
    await hub([build, docs, loose, dispatched], ["m1/docs", "m1/build"]);
    await draw();
    expect(agentLinks()).toEqual(["/s/m1/docs", "/s/m1/build"]);
    expect(agentLinks(host)).toEqual(["/s/m1/docs", "/s/m1/build"]);
    expect(section()!.textContent).toContain(t("agentspage.pinned_title"));
    expect(section()!.querySelectorAll("a")).toHaveLength(2);
    expect(host.querySelector("[data-sidebar-agents]")).toBeNull();
  });

  it("marks the open Agent's row", async () => {
    await hub([build, docs], ["m1/docs", "m1/build"]);
    await draw({ name: "session", mid: "m1", sid: "build" });
    expect(section()!.querySelector('a[aria-current="page"]')?.getAttribute("href")).toBe("/s/m1/build");
  });

  it("follows an Agent's state", async () => {
    await hub([docs], ["m1/docs"]);
    await draw();
    const working = () => section()!.querySelector('a[href="/s/m1/docs"] [data-state="working"]');
    expect(working()).toBeNull();
    await push([{ ...docs, status: "working", state: "working" }]);
    await vi.waitFor(async () => { await flush(); expect(working()).not.toBeNull(); });
  });

  it("leaves out pinned Agents the Agents list does not show, and the section with the last of them", async () => {
    const pins = ["m1/gone", "m1/archived", "m1/hidden", "m1/folder", "m1/task", "m1/snoozed", "m1/bot", "m1/botmux"];
    const unseen = [
      agent("archived", "Archived", { archived: true }),
      agent("hidden", "Hidden", { session_hidden: true }),
      agent("folder", "Hidden folder", { hidden_by_directory: true }),
      { ...dispatched, hidden_in_agents: true },
      agent("snoozed", "Snoozed", { snoozed_until: new Date(Date.now() + 3_600_000).toISOString() }),
      agent("bot", "Bot home", { bot: { id: "b", name: "Bot", home: true } }),
      agent("botmux", "Bot topic", { pane_id: "botmux:topic" }),
    ];
    bots.homes = new Set(["s:m1/bot"]);
    await hub([...unseen, loose], pins);
    await draw();
    expect(agentLinks(host)).toEqual([]);
    expect(section()).toBeNull();
    expect(host.textContent).not.toContain(t("agentspage.pinned_title"));

    await push([...unseen, loose, agent("gone", "Back again")]);
    await vi.waitFor(async () => { await flush(); expect(agentLinks()).toEqual(["/s/m1/gone"]); });
  });

  it("brings a snoozed Agent back when its snooze runs out", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    await hub([agent("nap", "Napping", { snoozed_until: new Date(Date.now() + 20_000).toISOString() })], ["m1/nap"]);
    await draw();
    expect(section()).toBeNull();
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(agentLinks()).toEqual(["/s/m1/nap"]);
  });

  it("leaves out pinned Agents that are not running only in the running-only look", async () => {
    const running = agent("run", "Running", { pane_id: "herdr:p1" });
    const stopped = agent("off", "Stopped", { pane_id: "herdr:p2", status: "offline", state: "offline" });
    const paneless = agent("app", "No terminal");
    await hub([running, stopped, paneless], ["m1/off", "m1/app", "m1/run"]);
    await draw();
    expect(agentLinks()).toEqual(["/s/m1/off", "/s/m1/app", "/s/m1/run"]);
    act(() => setLook("agents_view", "active"));
    await flush();
    expect(agentLinks()).toEqual(["/s/m1/run"]);
  });

  it("does not take the Agents list's filters, which nothing in the sidebar could clear", async () => {
    localStorage.setItem("persona.agentFilter", "unread");
    await hub([build, docs], ["m1/docs", "m1/build"]);
    await draw();
    act(() => filterAgentList("nothing is called this"));
    await flush();
    expect(agentLinks()).toEqual(["/s/m1/docs", "/s/m1/build"]);
  });

  it("goes at once when the last pinned Agent is unpinned from its menu", async () => {
    await hub([build, loose], ["m1/build"]);
    await draw();
    act(() => moreOf("Build watcher").click());
    await flush();
    act(() => menuItem(t("agentmenus.unpin"))!.click());
    expect(section()).toBeNull();
    await flush();
    expect(savedPins).toEqual([{ spaces: [], sessions: [] }]);
    expect(section()).toBeNull();
  });

  it("closes an unpinned Agent's menu and moves the focus to the next row", async () => {
    vi.spyOn(Element.prototype, "getClientRects").mockReturnValue([{}] as unknown as DOMRectList);
    await hub([build, docs], ["m1/docs", "m1/build"]);
    await draw();
    const row = section()!.querySelector<HTMLElement>('a[href="/s/m1/docs"]')!;
    row.focus();
    act(() => void row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 })));
    await flush();
    expect(menuItem(t("agentmenus.unpin"))).toBeTruthy();
    await repin(["m1/build"]);
    expect(document.querySelector('[role="menu"]')).toBeNull();
    expect(agentLinks()).toEqual(["/s/m1/build"]);
    expect(document.activeElement?.getAttribute("href")).toBe("/s/m1/build");
  });

  it("keeps a name being typed when the last pin goes, then gives the focus back to the sidebar", async () => {
    vi.spyOn(Element.prototype, "getClientRects").mockReturnValue([{}] as unknown as DOMRectList);
    await hub([build], ["m1/build"]);
    await draw();
    const more = moreOf("Build watcher");
    more.focus();
    act(() => more.click());
    await flush();
    act(() => menuItem(t("agentmenus.rename"))!.click());
    await flush();
    const field = () => document.querySelector<HTMLInputElement>('[role="dialog"] input');
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field(), "A new na");
      field()!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await repin([]);
    expect(section()).toBeNull();
    expect(field()?.value).toBe("A new na");
    act(() => void field()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    await flush();
    expect(field()).toBeNull();
    expect(document.activeElement).not.toBe(document.body);
    expect(host.contains(document.activeElement)).toBe(true);
  });

  it("draws many pinned Agents a part at a time, the open one and the focused one among them", async () => {
    const many = Array.from({ length: 400 }, (_, i) => agent(`a${i}`, `Agent ${i}`));
    const bound = SESSION_LIST_METRICS.windowHead + 4 * SESSION_LIST_METRICS.windowPart;
    await hub(many, many.map((s) => `m1/${s.session_id}`));
    await draw({ name: "session", mid: "m1", sid: "a200" });
    expect(agentLinks().length).toBeLessThanOrEqual(bound);
    const open = section()!.querySelector<HTMLElement>('a[href="/s/m1/a200"]')!;
    expect(open.getAttribute("aria-current")).toBe("page");
    open.focus();
    await repin(many.slice(1).map((s) => `m1/${s.session_id}`));
    await draw();
    expect(document.activeElement).toBe(open);
    expect(agentLinks().length).toBeLessThanOrEqual(bound);
  });

  it("never shows before the hub's layout, which hides the Agents section, is in", async () => {
    const answer = laterLayout();
    const was = watchSection();
    await hub([build], ["m1/build"], LAYOUTS);
    await draw();
    expect(section()).toBeNull();
    await answer(choice("hidden"));
    expect(section()).toBeNull();
    expect(was.drawn).toBe(false);
  });

  it("shows once the hub's layout is in and leaves the Agents section alone", async () => {
    const answer = laterLayout();
    await hub([build], ["m1/build"], LAYOUTS);
    await draw();
    expect(section()).toBeNull();
    await answer({ ...choice("pinned"), effective: [], layout: { ...choice("pinned").layout, overrides: [] } });
    expect(agentLinks()).toEqual(["/s/m1/build"]);
  });

  it.each([
    ["the hub's layout is read in another form", () => hello([...LAYOUTS, "ui_placements_resolved_v1"], "features_changed")],
    ["the layout becomes another hub's", () => { hubs++; return hello(LAYOUTS, "features_changed"); }],
    ["another sign-in takes over", async () => { act(() => setToken("another-sign-in")); await flush(); act(() => connect()); await hello(LAYOUTS); }],
  ])("waits again, the pins unchanged, when %s", async (_change, change) => {
    const first = laterLayout();
    const was = watchSection();
    await hub([build], ["m1/build"], LAYOUTS);
    await draw();
    await first(choice("hidden"));
    const second = laterLayout();
    await change();
    expect(getState().pins.sessions).toEqual(["m1/build"]);
    expect(placements.publicPlacementsSnapshot()).toBeUndefined();
    expect(placements.publicPlacementsReadOnly()).toBe("not_ready");
    expect(section()).toBeNull();
    await second(choice("hidden"));
    expect(section()).toBeNull();
    expect(was.drawn).toBe(false);
  });

  it("stays over a lost connection to a hub without layouts", async () => {
    await hub([build], ["m1/build"]);
    await draw();
    expect(section()).not.toBeNull();
    const was = watchSection();
    await lose();
    expect(placements.publicPlacementsReadOnly()).toBe("not_ready");
    expect(agentLinks()).toEqual(["/s/m1/build"]);
    await reconnect([]);
    expect(placements.publicPlacementsReadOnly()).toBe("unsupported");
    expect(agentLinks()).toEqual(["/s/m1/build"]);
    expect(was).toEqual({ drawn: false, removed: false });
  });

  it("waits for the layout of a hub that had none before the connection was lost", async () => {
    await hub([build], ["m1/build"]);
    await draw();
    await lose();
    expect(section()).not.toBeNull();
    const answer = laterLayout();
    const was = watchSection();
    await reconnect(LAYOUTS);
    expect(placements.publicPlacementsSnapshot()).toBeUndefined();
    expect(section()).toBeNull();
    await answer(choice("hidden"));
    expect(section()).toBeNull();
    expect(was.drawn).toBe(false);
  });

  it.each([["open before", true], ["not opened yet", false]])("shows in a drawer %s when the connection to a hub without layouts is lost", async (_opened, opened) => {
    width.narrow = true;
    farDown("build");
    await hub([docs, build], ["m1/docs", "m1/build"]);
    await draw(chats, opened);
    await draw(chats, false);
    expect(section()).toBeNull();
    await lose();
    await draw();
    expect(agentLinks()).toEqual(["/s/m1/docs", "/s/m1/build"]);
    locate("build");
    await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
    expect(list().scrollTop).toBeGreaterThan(1000);
    expect(locating()).toBe(false);
    // the hub comes back with layouts, and its own hides the Agents
    const answer = laterLayout();
    const was = watchSection();
    await reconnect(LAYOUTS);
    expect(section()).toBeNull();
    await answer(choice("hidden"));
    expect(section()).toBeNull();
    expect(was.drawn).toBe(false);
  });

  it("waits in a drawer opened offline when the hub had layouts by the time it was lost again", async () => {
    width.narrow = true;
    await hub([build], ["m1/build"]);
    await draw();
    await draw(chats, false);
    await lose();
    laterLayout();
    await reconnect(LAYOUTS);
    await lose();
    const was = watchSection();
    await draw();
    expect(section()).toBeNull();
    expect(was.drawn).toBe(false);
  });

  it.each([["pinned", ["m1/docs", "m1/build"]], ["not pinned", ["m1/docs"]], ["not pinned, as no Agent is", []]])("keeps a locate until the pins are first read: the Agent is %s", async (_how, pins) => {
    farDown("build");
    let give!: () => void;
    pinsRead = new Promise((resolve) => { give = resolve; });
    await hub([docs, build], pins);
    await push([docs, build]);
    await draw();
    expect(getState()).toMatchObject({ loaded: false, pins: { sessions: [] } });
    locate("build");
    await flush();
    expect(locating()).toBe(true);
    give();
    await flush();
    expect(getState().loaded).toBe(true);
    if (pins.includes("m1/build")) await located();
    else expect(list().scrollTop).toBe(0);
    expect(locating()).toBe(false);
    expect(saysFiltered()).toBe(false);
  });

  it.each([["pinned", ["m1/docs", "m2/team/s-b"]], ["not pinned", ["m1/docs", "m2/s-b"]]])("keeps a locate of an Agent whose id has a slash until the pins are first read: it is %s", async (_how, pins) => {
    farDown("team/s-b", "m2", true);
    let give!: () => void;
    pinsRead = new Promise((resolve) => { give = resolve; });
    await hub([docs, team], pins);
    act(() => FakeSocket.latest.push({ type: "sessions", machine_id: "m2", sessions: [team] }));
    await push([docs]);
    listed = [docs, team];
    await draw();
    expect(getState().loaded).toBe(false);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    locate("team/s-b", "m2");
    await flush();
    expect(locating()).toBe(true);
    give();
    await flush();
    expect(getState().loaded).toBe(true);
    const there = pins.includes("m2/team/s-b");
    expect(agentLinks().includes("/s/m2/team%2Fs-b")).toBe(there);
    expect(list().scrollTop > 1000).toBe(there);
    expect(locating()).toBe(there);
    await settled();
  });

  it("ends a locate at once for an Agent that is not pinned and whose id has a slash", async () => {
    await hub([docs, team], ["m1/docs"]);
    await draw();
    locate("team/s-b", "m2");
    expect(locating()).toBe(false);
  });

  it("lets the scroll to a row that came just in time finish after the wait would be over", async () => {
    farDown("build", "m1", true);
    const answer = laterLayout();
    await hub([build, docs], ["m1/docs", "m1/build"], LAYOUTS);
    await draw();
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    locate("build");
    await pass(READ_TIMEOUT_MS - 100);
    expect(locating()).toBe(true);
    await answer({ ...choice("pinned"), effective: [], layout: { ...choice("pinned").layout, overrides: [] } });
    expect(list().scrollTop).toBeGreaterThan(1000);
    await pass(200);
    expect(locating()).toBe(true); // the scroll settles 350 ms after it starts
    await settled();
    expect(agentLinks()).toContain("/s/m1/build");
  });

  it.each([["", "build", "m1"], [" whose id has a slash", "team/s-b", "m2"]])("scrolls to a located Agent%s once the hub's layout lets the section show", async (_id, sid, mid) => {
    farDown(sid, mid);
    const answer = laterLayout();
    await hub([build, docs, team], ["m1/docs", `${mid}/${sid}`], LAYOUTS);
    await draw();
    locate(sid, mid);
    await flush();
    expect(locating()).toBe(true);
    await answer({ ...choice("pinned"), effective: [], layout: { ...choice("pinned").layout, overrides: [] } });
    await located();
    expect(saysFiltered()).toBe(false);
  });

  it("scrolls to a located Agent far down many pins, which a long list had not drawn", async () => {
    farDown("a200");
    const many = Array.from({ length: 400 }, (_, i) => agent(`a${i}`, `Agent ${i}`));
    await hub(many, many.map((s) => `m1/${s.session_id}`));
    await draw();
    expect(agentLinks()).not.toContain("/s/m1/a200");
    locate("a200");
    await located();
  });

  it.each([["a hidden bot's topic", "full", "topic"], ["a stopped one in the running-only look", "running", "off"]])("says that what the list is set to show hides %s", async (_what, look, sid) => {
    const topic = agent("topic", "Bot topic", { pane_id: "botmux:topic" });
    const stopped = agent("off", "Stopped", { pane_id: "herdr:p2", status: "offline", state: "offline" });
    if (look === "running") act(() => setLook("agents_view", "active"));
    await hub([build, topic, stopped], ["m1/build", "m1/topic", "m1/off"]);
    await draw();
    locate(sid);
    await flush();
    expect(locating()).toBe(false);
    expect(saysFiltered()).toBe(true);
  });

  it.each([
    ["archived", { archived: true }],
    ["hidden", { session_hidden: true }],
    ["in a hidden folder", { hidden_by_directory: true }],
    ["left out of the Agents list", { hidden_in_agents: true }],
    ["snoozed", { snoozed_until: new Date(Date.now() + 3_600_000).toISOString() }],
    ["gone", null],
  ])("ends a locate quietly when the pinned Agent is %s", async (_how, state) => {
    await hub([docs, ...(state ? [{ ...build, ...state }] : [])], ["m1/docs", "m1/build"]);
    await draw();
    locate("build");
    await flush();
    expect(locating()).toBe(false);
    expect(saysFiltered()).toBe(false);
  });

  it("ends a locate at once for an Agent that is not pinned", async () => {
    await hub([build, loose], ["m1/build"]);
    await draw();
    locate("loose");
    expect(locating()).toBe(false);
  });

  it("ends a locate when the Agent is unpinned, or its section hidden, before it shows", async () => {
    const answer = laterLayout();
    await hub([build, docs], ["m1/docs", "m1/build"], LAYOUTS);
    await draw();
    locate("build");
    await flush();
    expect(locating()).toBe(true);
    await repin(["m1/docs"]);
    expect(locating()).toBe(false);
    locate("docs");
    await flush();
    expect(locating()).toBe(true);
    await answer(choice("hidden"));
    expect(locating()).toBe(false);
    expect(section()).toBeNull();
  });

  it("stays out when Interface Layout hides the Agents section", async () => {
    layOut("hidden");
    await hub([build], ["m1/build"]);
    await draw();
    expect(section()).toBeNull();
    act(() => setAlwaysShowSidebarAgents(true));
    await flush();
    expect(section()).toBeNull();
    expect(agentLinks(host)).toEqual([]);
  });

  it("gives way to the whole Agents section, whatever asks for it", async () => {
    await hub([build, loose], ["m1/build"]);
    await draw();
    expect(section()).not.toBeNull();

    act(() => setAlwaysShowSidebarAgents(true));
    await flush();
    expect(section()).toBeNull();
    act(() => setAlwaysShowSidebarAgents(false));
    await flush();
    expect(section()).not.toBeNull();

    act(() => startPlacementDrag({ sid: "chat", mid: "m1", from: "chats", title: "Chat" }));
    await flush();
    expect(section()).toBeNull();
    act(() => endPlacementDrag());
    await flush();
    expect(section()).not.toBeNull();

    act(() => setLook("sidebar_view", "agents"));
    await flush();
    expect(section()).toBeNull();
  });

  it("gives way to an Agents section pinned in Interface Layout", async () => {
    layOut("pinned");
    await hub([build, loose], ["m1/build"]);
    await draw();
    expect(section()).toBeNull();
  });

  it("is in the phone's drawer, except over the Agents page it would repeat", async () => {
    width.narrow = true;
    await hub([build, loose], ["m1/build"]);
    await draw();
    expect(agentLinks()).toEqual(["/s/m1/build"]);
    await draw({ name: "agent-list" });
    expect(section()).toBeNull();
  });
});

it("draws the pinned Agent once in the whole Agents section", async () => {
  writeSidebarDerivedNav(false);
  setAlwaysShowSidebarAgents(true);
  await hub([build, loose], ["m1/build"]);
  await draw();
  expect(section()).toBeNull();
  expect(host.querySelector("[data-sidebar-agents]")).not.toBeNull();
  expect(agentLinks(host).filter((to) => to === "/s/m1/build")).toHaveLength(1);
});

it("leaves the rail as it was", async () => {
  await hub([build], ["m1/build"]);
  act(() => root.render(<SidebarRail route={chats} onSearch={noop} onNewAgent={noop} />));
  await flush();
  expect(section()).toBeNull();
  expect(agentLinks(host)).toEqual([]);
});
