// @vitest-environment jsdom
// What the pinned Agents' section does while the hub's layout, which can hide the Agents section, is not read (#52237):
// nothing is drawn, and a locate waits only for a layout that is on its way.
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, onTestFinished, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof IntersectionObserver;
});
import { credentialOwner, setToken } from "../lib/api";
import { READ_TIMEOUT_MS } from "../lib/early-contract";
import { setLook } from "../lib/looks";
import { botRowKey, clearSidebarLocate, locateInSidebar, sidebarLocateTarget } from "../lib/sidebar-api";
import { SidebarLocateContext, useSidebarLocate, useSidebarLocateContext, type LocateAvailability } from "../lib/sidebar-locate";
import { getState, reset, type Conn } from "../lib/store";
import type { Session } from "../lib/types";
import { publicStore, type PublicPlacementReadOnlyReason, type PublicPlacements } from "../lib/ui-placements-client";
import { SidebarPinnedAgents } from "./SidebarPinnedAgents";
import { SidebarPinnedAgentsSlot } from "./SidebarPinnedAgentsSlot";

const hub = vi.hoisted(() => ({ layout: undefined as PublicPlacements | undefined, readOnly: undefined as PublicPlacementReadOnlyReason | undefined }));
vi.mock("../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => hub.layout,
  usePublicUIPlacementsReadOnly: () => hub.readOnly,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const READ = {} as PublicPlacements;
const LAYOUTS = ["ui_placements_v1"];
const build: Session = { machine_id: "m1", session_id: "build", title: "Build watcher", cwd: "/work", status: "working", state: "working", updated_at: "2026-12-06T09:00:00Z" };

let host: HTMLDivElement;
let root: Root;
let answers: LocateAvailability[];
let request: { id: number; key: string; session: { machineId: string; sessionId: string } } | null;
/** What ends a locate (lib/sidebar-locate.ts). */
const report = (_id: number, status: LocateAvailability) => { if (status === "missing" || status === "hidden-by-filter") answers.push(status); };
const section = () => host.querySelector("[data-sidebar-pinned-agents]");

/** The section with what is known of the layout, and the connection so. */
function draw(known: Partial<typeof hub>, { conn = "online", features = [] as string[] }: { conn?: Conn; features?: string[] } = {}) {
  Object.assign(hub, { layout: undefined, readOnly: undefined }, known);
  Object.assign(getState(), { conn, features });
  act(() => root.render(
    <SidebarLocateContext.Provider value={{ request, report }}>
      <SidebarPinnedAgents shown onOpen={() => {}} onSeen={() => {}} reg={() => () => {}} hover={() => {}} activeKey="" go={() => () => {}} />
    </SidebarLocateContext.Provider>,
  ));
}
const locate = () => { request = { id: 7, key: "s:m1/build", session: { machineId: "m1", sessionId: "build" } }; };

beforeEach(() => {
  localStorage.clear();
  reset();
  Object.assign(getState(), { loaded: true, machines: [{ id: "m1", name: "Computer", online: true }], sessions: { m1: [build] }, pins: { spaces: [], sessions: ["m1/build"] } });
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  publicStore.bare = "";
  answers = [];
  request = null;
  host = document.createElement("div");
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  reset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it.each(["not_ready", "owner_unavailable"] as const)("waits for the layout of a hub that has one (%s)", (readOnly) => {
  draw({ readOnly }, { features: LAYOUTS });
  expect(section()).toBeNull();
  draw({ layout: READ }, { features: LAYOUTS });
  expect(section()).not.toBeNull();
});

it("goes by the layout read before while the hub's is read-only", () => {
  draw({ layout: READ, readOnly: "owner_unavailable" });
  expect(section()).not.toBeNull();
});

it("stays over a lost connection to a hub without layouts, and waits once online to one that has them", () => {
  draw({ readOnly: "unsupported" });
  expect(section()).not.toBeNull();
  publicStore.bare = credentialOwner();
  draw({ readOnly: "not_ready" }, { conn: "offline" });
  expect(section()).not.toBeNull();
  draw({ readOnly: "not_ready" }); // online again, a moment before the hub is known to have none still
  expect(section()).not.toBeNull();
  draw({ readOnly: "not_ready" }, { features: LAYOUTS });
  expect(section()).toBeNull();
});

it("waits when the hub comes back with a layout it cannot give", () => {
  publicStore.bare = credentialOwner();
  draw({ readOnly: "not_ready" }, { conn: "offline" });
  draw({ readOnly: "owner_unavailable" });
  expect(section()).toBeNull();
});

it("waits after another sign-in takes over while the connection is lost", () => {
  publicStore.bare = credentialOwner();
  draw({ readOnly: "not_ready" }, { conn: "offline" });
  expect(section()).not.toBeNull();
  act(() => setToken("another-sign-in"));
  expect(section()).toBeNull();
});

it("keeps a locate while the layout is read, and answers it with the row", () => {
  locate();
  draw({ readOnly: "not_ready" }, { features: LAYOUTS });
  expect(answers).toEqual([]);
  draw({ layout: READ }, { features: LAYOUTS });
  expect(section()).not.toBeNull();
  expect(answers).toEqual([]);
});

it.each([["archived", { archived: true }, "missing"], ["not running in the running-only look", { status: "offline", state: "offline" }, "hidden-by-filter"]] as const)("does not say before the page's first read is in that a pinned Agent is %s", (_how, state, answer) => {
  setLook("agents_view", "active");
  onTestFinished(() => setLook("agents_view", "full"));
  Object.assign(getState(), { loaded: false, sessions: { m1: [{ ...build, ...state }] } });
  locate();
  draw({ layout: READ }, { features: LAYOUTS });
  expect(answers).toEqual([]);
  Object.assign(getState(), { loaded: true });
  draw({ layout: READ }, { features: LAYOUTS });
  expect(answers).toEqual([answer]);
});

it.each([
  ["cannot give its layout", { readOnly: "owner_unavailable" }, { features: LAYOUTS }],
  ["is out of reach", { readOnly: "not_ready" }, { conn: "offline", features: LAYOUTS }],
] as const)("ends a locate at once when the hub %s", (_why, known, link) => {
  locate();
  draw(known, { ...link, features: [...link.features] });
  expect(answers).toEqual(["missing"]);
});

/** The sidebar's own locate (lib/sidebar-locate.ts) over the slot, in a column where every Agent has a Bots row too. */
let column: ReturnType<typeof useSidebarLocate>;
function Bots() {
  const { registerFallback } = useSidebarLocateContext();
  useEffect(() => registerFallback?.(() => true), [registerFallback]);
  return null;
}
function Column() {
  column = useSidebarLocate({ active: true, activeKey: "" });
  return (
    <SidebarLocateContext.Provider value={column.contextValue}>
      <Bots /><SidebarPinnedAgentsSlot shown reg={() => () => {}} hover={() => {}} activeKey="" go={() => () => {}} />
    </SidebarLocateContext.Provider>
  );
}
const looking = () => column.request?.key;

it.each([["pinned but archived", "build"], ["not pinned", "loose"]])("lets a locate go on to the Bots row of an Agent that is %s", async (_state, sid) => {
  Object.assign(hub, { layout: READ, readOnly: undefined });
  Object.assign(getState(), { conn: "online", features: LAYOUTS, sessions: { m1: [{ ...build, archived: true }, { ...build, session_id: "loose" }] } });
  act(() => root.render(<Column />));
  await act(async () => { await vi.dynamicImportSettled(); });
  const target = sidebarLocateTarget({ mid: "m1", sid });
  act(() => void locateInSidebar(target));
  await act(async () => { await Promise.resolve(); });
  expect(looking()).toBe(botRowKey(target.key));
  clearSidebarLocate();
});

it("stops counting a locate's wait once its row is there, and only while it is", async () => {
  Object.assign(hub, { layout: undefined, readOnly: "not_ready" });
  Object.assign(getState(), { conn: "online", features: LAYOUTS, sessions: { m1: [build, { ...build, session_id: "docs" }] }, pins: { spaces: [], sessions: ["m1/build", "m1/docs"] } });
  const settle = async () => { act(() => root.render(<Column />)); await act(async () => { await vi.dynamicImportSettled(); }); };
  await settle();
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const pass = (ms: number) => act(() => void vi.advanceTimersByTime(ms));
  const first = sidebarLocateTarget({ mid: "m1", sid: "build" }), second = sidebarLocateTarget({ mid: "m1", sid: "docs" });
  act(() => void locateInSidebar(first));
  pass(READ_TIMEOUT_MS - 116);
  Object.assign(hub, { layout: READ, readOnly: undefined });
  await settle();
  expect(section()).not.toBeNull();
  pass(READ_TIMEOUT_MS); // still scrolling to it
  expect(looking()).toBe(first.key);

  // without its row, as when the layout is to be read again, it waits again
  Object.assign(hub, { layout: undefined, readOnly: "not_ready" });
  await settle();
  pass(READ_TIMEOUT_MS - 1);
  expect(looking()).toBe(first.key);
  pass(1);
  expect(looking()).toBe(botRowKey(first.key));

  // and so does another locate
  act(() => { column.markRevealed(column.request!.id); void locateInSidebar(second); });
  pass(READ_TIMEOUT_MS - 1);
  expect(looking()).toBe(second.key);
  pass(1);
  expect(looking()).toBe(botRowKey(second.key));

  // a row that leaves before it is scrolled to ends its locate at once
  Object.assign(hub, { layout: READ, readOnly: undefined });
  await settle();
  act(() => { column.markRevealed(column.request!.id); void locateInSidebar(first); });
  expect(looking()).toBe(first.key);
  Object.assign(getState(), { sessions: { m1: [{ ...build, archived: true }] } });
  await settle();
  expect(looking()).toBe(botRowKey(first.key));
  clearSidebarLocate();
});
