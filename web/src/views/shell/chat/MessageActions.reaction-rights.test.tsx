// @vitest-environment jsdom
// Whether a message's menu has the quick reactions follows whether the person can react there, also while it is open, and
// a message whose menu is closed is not drawn again for it: a long chat has hundreds.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { ChatActionsContext, type ChatActions } from "../../chat/chat-actions";
import { MessageActions } from "./MessageActions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const hub = vi.hoisted(() => ({ rights: {} as Record<string, boolean>, revision: 1, frames: new Set<(m: Record<string, unknown>) => void>(), drawn: 0 }));
vi.mock("../../../lib/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../../lib/api")>(),
  api: async (path: string) => ({ history: "h1", revision: hub.revision, can_write: Boolean(hub.rights[path.split("/")[2]]), items: [] }),
}));
vi.mock("../../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../lib/store")>();
  return { ...real, onHubEvent: (type: string, f: (m: Record<string, unknown>) => void) => {
    if (type !== "assistant_message_reactions") return real.onHubEvent(type, f);
    hub.frames.add(f);
    return () => hub.frames.delete(f);
  } };
});
vi.mock("../../../lib/labs", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../../lib/labs")>(),
  useDirectionOutlineLab: () => { hub.drawn++; return false; }, // once a drawing of MessageActions
}));
vi.mock("../../../lib/ui-placements-client", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../lib/ui-placements-client")>();
  const wire = await import("../../../lib/ui-placements-wire");
  const layout: import("../../../lib/ui-placements-client").PublicPlacements = {
    layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: wire.uIPlacementManagerID("owner") }, revision: wire.uIPlacementRevision("one"), baseline: [], overrides: [] },
    recommendation: { digest: "test", baseline: [] },
    effective: (["web:regular", "web:compact"] as const).map((scope) => ({
      scope: wire.uIPlacementScope(scope), region_id: wire.uIPlacementRegionID("core/message.footer"),
      entries: ["core/message.copy", "core/message.react"].map((id) => ({ id: wire.uIPlacementID(id), visibility: "more" as const, binding: { hosts: ["web"] } })),
    })),
  };
  return { ...real, usePublicUIPlacements: () => layout };
});

let host: HTMLDivElement;
let root: Root;
const settle = async () => {
  for (let i = 0; i < 4; i++) await act(async () => { await vi.dynamicImportSettled(); await new Promise((r) => setTimeout(r, 5)); });
};
let test = 0;
const chatOn = (mid: string, more: Partial<ChatActions> = {}): ChatActions =>
  ({ draftKey: `${mid}/s`, title: "Assistant", canCompose: true, assistant: true, speaker: "Persona", source: { mid, sid: "s" }, images: () => [], ...more });
async function show(chat: ChatActions) {
  const { mid, sid } = chat.source!;
  act(() => root.render(
    <ChatActionsContext.Provider value={chat}>
      <MessageActions text="Hello" itemId="a1#0" starSource={{ mid, sid, item: "a1#0" }}><p data-body="">Hello</p></MessageActions>
    </ChatActionsContext.Provider>,
  ));
  await settle();
}
async function openMenu() {
  await act(async () => { host.querySelector("[data-body]")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 80, clientY: 80 })); });
  await settle();
}
const menu = () => document.querySelector<HTMLElement>('[role="menu"]');
/** Its quick reactions are there; without them the menu has no empty place for them either. */
const canReact = () => {
  const slot = menu()?.querySelector("[data-menu-top-slot]");
  const form = slot?.querySelector("form");
  expect(Boolean(slot)).toBe(Boolean(form));
  return Boolean(form);
};
/** The hub changes what the person may do in the chat on `mid`, and says so. */
async function allow(mid: string, may: boolean) {
  hub.rights[mid] = may;
  hub.revision++;
  await act(async () => hub.frames.forEach((f) => f({ machine_id: mid, session_id: "s", revision: hub.revision, history: "h1" })));
  await settle();
}

beforeEach(async () => {
  await initI18n("en");
  hub.rights = {};
  test++; // a chat of its own for each case: the reactions are kept by chat
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.querySelectorAll("[data-menu]").forEach((el) => el.remove());
});

describe.each(["open", "closed"])("with the menu %s meanwhile", (kept) => {
  /** The menu as it is now: the one kept open, or one opened for it. */
  async function look() {
    if (kept === "open") { expect(menu()).not.toBeNull(); return canReact(); }
    await openMenu();
    const can = canReact();
    await act(async () => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    await settle();
    expect(menu()).toBeNull();
    return can;
  }
  async function start(chat: ChatActions) {
    await show(chat);
    if (kept === "open") await openMenu();
  }

  it("the reactions go when the hub takes the right away, and come back with it", async () => {
    const mid = `rights-${kept}-${test}`;
    hub.rights[mid] = true;
    await start(chatOn(mid));
    expect(await look()).toBe(true);
    await allow(mid, false);
    expect(await look()).toBe(false);
    await allow(mid, true);
    expect(await look()).toBe(true);
  });

  it("the reactions go while nothing can be sent here (offline, the computer away), and come back", async () => {
    const mid = `away-${kept}-${test}`;
    hub.rights[mid] = true;
    await start(chatOn(mid));
    expect(await look()).toBe(true);
    await show(chatOn(mid, { canCompose: false }));
    expect(await look()).toBe(false);
    await show(chatOn(mid));
    expect(await look()).toBe(true);
  });

  it("the reactions are the ones of the computer the chat is on now", async () => {
    const mine = `mine-${kept}-${test}`, other = `other-${kept}-${test}`;
    hub.rights[mine] = true;
    await start(chatOn(mine));
    expect(await look()).toBe(true);
    await show(chatOn(other));
    expect(await look()).toBe(false);
    await allow(other, true);
    expect(await look()).toBe(true);
  });
});

it("a message is not drawn again when it hears whether the person can react", async () => {
  const mid = `drawn-${test}`;
  hub.rights[mid] = true;
  await show(chatOn(mid));
  const drawn = hub.drawn;
  await allow(mid, false);
  await allow(mid, true);
  expect(hub.drawn).toBe(drawn);
  await openMenu();
  expect(canReact()).toBe(true);
});
