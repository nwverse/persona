// @vitest-environment jsdom
// "Show badge in navigation" while it is saved (#53043): navigation and the switch draw the owner's choice at once, and
// the hub's list decides once it was read after the answer. Answers, events and lists travel apart, so each order they
// can arrive in is played here.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "./extension-ui-slots";

const hub = vi.hoisted(() => ({ listeners: new Map<string, ((m: Record<string, unknown>) => void)[]>() }));
const STATE = vi.hoisted(() => ({ features: [] as string[], conn: "connecting", version: "1" }));
vi.mock("./store", async (original) => {
  const real = await original<typeof import("./store")>();
  return {
    ...real,
    getState: () => ({ ...real.getState(), ...STATE }),
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T => select({ ...real.getState(), ...STATE } as ReturnType<typeof real.getState>),
    onHubEvent: (type: string, l: (m: Record<string, unknown>) => void) => {
      hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
      return () => {};
    },
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

/** The hub's list: calendar's two pages and a card, and another extension's page. */
const list = (calendarOff: boolean, text = "12"): UIPlace[] => [
  { extension: "calendar", id: "agenda", title: "Agenda", placement: "nav_page", badge: { text }, ...(calendarOff && { badge_off: true }) },
  { extension: "calendar", id: "invites", title: "Invites", placement: "nav_page", badge: { text: "2" }, ...(calendarOff && { badge_off: true }) },
  { extension: "calendar", id: "today", title: "Today", placement: "overview_card" },
  { extension: "tracker", id: "open", title: "Open items", placement: "nav_page", badge: { text: "4" } },
];
const ON = "agenda 12, invites 2, open 4";
const OFF = "agenda, invites, open 4";

interface Read { manager: string | null; answer: (places: UIPlace[]) => Promise<void>; fail: () => Promise<void> }
let reads: Read[];
let host: HTMLDivElement;
let root: Root;
let slots: typeof import("./extension-slots");
let feed: typeof import("./feed-cache");
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const emit = (type: string, msg: Record<string, unknown> = {}) => act(() => hub.listeners.get(type)?.forEach((l) => l({ type, manager: "m-1", ...msg })));
/** An event about calendar's Agenda as a hub with the preference sends it: the badge and the preference, always both. */
const agendaEvent = (text: string, badge_off: boolean, manager = "m-1") => emit("extension_ui", { extension: "calendar", id: "agenda", badge: { text }, badge_off, manager });

function Nav({ manager }: { manager: string }) {
  const pages = slots.useExtensionSlot("nav_page", manager);
  const on = slots.useNavBadge("calendar", manager);
  const text = pages.map((u) => [u.id, u.badge_off ? "" : u.badge?.text].filter(Boolean).join(" ")).join(", ");
  return <p data-manager={manager} data-switch={String(on)}>{text}</p>;
}
const nav = (manager = "m-1") => host.querySelector(`[data-manager="${manager}"]`)!.textContent;
/** What the switch on the extension's page shows; "undefined" leaves it to the page's details. */
const shownSwitch = (manager = "m-1") => host.querySelector(`[data-manager="${manager}"]`)!.getAttribute("data-switch");
const kept = (manager = "m-1") => JSON.parse(localStorage.getItem(feed.scopedKey(feed.feedCacheScope(), `ext-places:${manager}`)!) ?? "null") as UIPlace[] | null;
const choose = (on: boolean, manager = "m-1") => {
  let settle!: (saved: boolean) => void;
  act(() => { settle = slots.chooseNavBadge(manager, "calendar", on); });
  return async (saved: boolean) => {
    act(() => settle(saved));
    await flush();
  };
};
const last = () => reads.filter((r) => r.manager === "m-1").at(-1)!;

beforeEach(async () => {
  localStorage.clear();
  localStorage.setItem("persona.token", "jd_example_browser_credential");
  reads = [];
  hub.listeners.clear();
  STATE.features = ["extension_ui_slots", "extensions"];
  STATE.conn = "online";
  vi.stubGlobal("fetch", vi.fn((_: string, init?: RequestInit) => new Promise((resolve) => {
    const settle = async (answer: unknown) => { resolve(answer); await flush(); };
    reads.push({
      manager: new Headers(init?.headers).get("X-Persona-Manager"),
      answer: (places) => settle({ ok: true, status: 200, text: async () => JSON.stringify({ ui: places }), headers: new Headers() }),
      fail: () => settle({ ok: false, status: 500, text: async () => JSON.stringify({ code: "internal", error: "no answer" }), headers: new Headers() }),
    });
  })));
  host = document.createElement("div");
  document.body.append(host);
  vi.resetModules();
  feed = await import("./feed-cache");
  slots = await import("./extension-slots");
  root = createRoot(host);
  act(() => root.render(<><Nav manager="m-1" /><Nav manager="m-2" /></>));
  await reads.find((r) => r.manager === "m-1")!.answer(list(false));
  await reads.find((r) => r.manager === "m-2")!.answer(list(false));
  reads = [];
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("a choice that the hub takes", () => {
  it("is drawn at once on all of the extension's pages and stays until the list read after the answer is in", async () => {
    const settle = choose(false);
    expect(nav()).toBe(OFF);
    expect(shownSwitch()).toBe("false");
    expect(reads).toEqual([]);

    await settle(true);
    expect(reads.length).toBe(1);
    expect(last().manager).toBe("m-1");
    expect(nav()).toBe(OFF);

    await last().answer(list(true, "15"));
    expect(nav()).toBe(OFF);
    expect(shownSwitch()).toBe("false");
    // the badge behind it stayed up to date, so turning it on shows the latest value
    choose(true);
    expect(nav()).toBe("agenda 15, invites 2, open 4");
  });

  it("gives way to another device's newer change that arrived before the delayed answer", async () => {
    const settle = choose(false);
    agendaEvent("13", false);
    expect(nav()).toBe(OFF);
    await settle(true);
    expect(nav()).toBe(OFF);
    await last().answer(list(false, "13"));
    expect(nav()).toBe("agenda 13, invites 2, open 4");
    expect(shownSwitch()).toBe("true");
    // and nothing of the older answer is left to come back
    agendaEvent("14", false);
    expect(nav()).toBe("agenda 14, invites 2, open 4");
  });

  it("does not mark an installation that replaced the extension under the same id meanwhile", async () => {
    const settle = choose(false);
    emit("assistant_pages");
    await last().answer(list(false, "1"));
    expect(nav()).toBe(OFF);
    await settle(true);
    await last().answer(list(false, "1"));
    expect(nav()).toBe("agenda 1, invites 2, open 4");
    expect(shownSwitch()).toBe("true");
  });

  it("waits for a read that started after the answer, not for one already under way", async () => {
    emit("assistant_pages");
    const earlier = last();
    const settle = choose(false);
    await settle(true);
    expect(reads.length).toBe(2);
    await earlier.answer(list(false));
    expect(shownSwitch()).toBe("false");
    await last().answer(list(true));
    expect(nav()).toBe(OFF);
    expect(shownSwitch()).toBe("false");
  });

  it("replays the events that arrive during that read, for the badge and for all of the extension's pages", async () => {
    const settle = choose(false);
    await settle(true);
    agendaEvent("16", false);
    expect(nav()).toBe(OFF);
    await last().answer(list(true));
    expect(nav()).toBe("agenda 16, invites 2, open 4");
    expect(shownSwitch()).toBe("true");
  });

  it("keeps the rows and pages in place: nothing is retired and no list is dropped for it", async () => {
    const settle = choose(false);
    await settle(true);
    expect(nav()).toBe(OFF);
    expect(slots.knownPlace("calendar", "agenda", "m-1")).toBeDefined();
    expect(kept()?.length).toBe(4);
  });
});

describe("when the list cannot be read after the answer", () => {
  const savedWithoutList = async () => {
    const settle = choose(false);
    await settle(true);
    await last().fail();
    expect(nav()).toBe(OFF);
  };

  it("keeps the choice until the next event that says the extension's preference", async () => {
    await savedWithoutList();
    // neither an older hub's event nor another extension's says it
    emit("extension_ui", { extension: "calendar", id: "agenda", badge: { text: "13" } });
    emit("extension_ui", { extension: "tracker", id: "open", badge: { text: "4" }, badge_off: false });
    expect(nav()).toBe(OFF);
    agendaEvent("14", false);
    expect(nav()).toBe("agenda 14, invites 2, open 4");
  });

  it("keeps it until the next list", async () => {
    await savedWithoutList();
    emit("assistant_pages");
    expect(shownSwitch()).toBe("false");
    await last().answer(list(false));
    expect(nav()).toBe(ON);
  });

  it("takes an event that arrived while that read was failing", async () => {
    const settle = choose(false);
    await settle(true);
    agendaEvent("14", false);
    expect(nav()).toBe(OFF);
    await last().fail();
    expect(nav()).toBe("agenda 14, invites 2, open 4");
  });
});

describe("a choice that is not saved", () => {
  it("puts back what the hub's list says", async () => {
    const settle = choose(false);
    expect(nav()).toBe(OFF);
    await settle(false);
    expect(nav()).toBe(ON);
    expect(shownSwitch()).toBe("true");
    expect(reads).toEqual([]);
  });

  it("shows what another device set meanwhile, not the value before the tap", async () => {
    const settle = choose(false);
    agendaEvent("13", true);
    await settle(false);
    expect(nav()).toBe(OFF);
    expect(shownSwitch()).toBe("false");
  });
});

describe("two failures in a row", () => {
  it("show what the hub took before the second: its choice comes back until an event or a list settles it", async () => {
    await choose(false)(true);
    await last().fail();
    const settle = choose(true);
    expect(nav()).toBe(ON);
    await settle(false);
    expect(nav()).toBe(OFF);
    expect(shownSwitch()).toBe("false");
    agendaEvent("13", false);
    expect(nav()).toBe("agenda 13, invites 2, open 4");
  });
});

describe("while it is being saved", () => {
  it("is not flipped by events that repeat the old value, which cost no new list and no write", async () => {
    const settle = choose(false);
    const written = vi.spyOn(Storage.prototype, "setItem");
    const place = slots.knownPlace("calendar", "agenda", "m-1");
    for (let i = 0; i < 3; i++) agendaEvent("12", false);
    expect(written).not.toHaveBeenCalled();
    expect(slots.knownPlace("calendar", "agenda", "m-1")).toBe(place);
    expect(nav()).toBe(OFF);
    agendaEvent("13", false);
    expect(nav()).toBe(OFF);
    written.mockRestore();
    await settle(true);
    await last().answer(list(true, "13"));
    expect(nav()).toBe(OFF);
  });

  it("is not flipped by a list read, whether it started before or during the save", async () => {
    emit("assistant_pages");
    const settle = choose(false);
    await last().answer(list(false));
    expect(nav()).toBe(OFF);
    emit("assistant_pages");
    await last().answer(list(false));
    expect(nav()).toBe(OFF);
    await settle(false);
    expect(nav()).toBe(ON);
  });

  it("outlives a dropped connection, and the switch does not show the older value while the list is read again", async () => {
    const settle = choose(false);
    act(() => void window.dispatchEvent(new Event("offline")));
    expect(nav()).toBe("");
    expect(shownSwitch()).toBe("false");
    act(() => void window.dispatchEvent(new Event("online")));
    await last().answer(list(false));
    expect(nav()).toBe(OFF);
    await settle(false);
    act(() => void window.dispatchEvent(new Event("offline")));
    expect(shownSwitch()).toBe("true");
  });

  it("is never kept for the next page load: only what the hub said is", async () => {
    const settle = choose(false);
    agendaEvent("13", false);
    expect(kept()?.map((u) => [u.id, u.badge?.text, u.badge_off])).toEqual([["agenda", "13", undefined], ["invites", "2", undefined], ["today", undefined, undefined], ["open", "4", undefined]]);
    await settle(true);
    expect(kept()?.some((u) => u.badge_off)).toBe(false);
    await last().answer(list(true, "13"));
    expect(kept()?.filter((u) => u.badge_off).map((u) => u.id)).toEqual(["agenda", "invites"]);
  });

  it.each([["fails", false], ["is taken", true]])("is not ended by an earlier save that %s late", async (_, taken) => {
    // the page can be closed and opened again during a save, so two can be under way; the hub's list says on throughout
    const earlier = choose(true);
    const later = choose(false);
    await earlier(taken);
    if (taken) await last().answer(list(false));
    expect(nav()).toBe(OFF);
    expect(shownSwitch()).toBe("false");
    await later(false);
    expect(nav()).toBe(ON);
  });
});

describe("whose choice it is", () => {
  it("is one assistant's: the same extension of another assistant keeps its own", async () => {
    const settle = choose(false);
    expect(nav("m-2")).toBe(ON);
    expect(shownSwitch("m-2")).toBe("true");
    await settle(true);
    expect(reads.map((r) => r.manager)).toEqual(["m-1"]);
    await last().answer(list(true));
    agendaEvent("20", true, "m-2");
    agendaEvent("21", false, "m-2");
    expect(nav()).toBe(OFF);
    expect(nav("m-2")).toBe("agenda 21, invites 2, open 4");
  });

  it("ends with the sign-in: an answer to the earlier one's save neither reads nor draws anything", async () => {
    const settle = choose(false);
    act(() => {
      localStorage.setItem("persona.token", "jd_other_account");
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token" }));
    });
    await flush();
    const asked = reads.filter((r) => r.manager === "m-1");
    expect(asked.length).toBe(1);
    await asked[0].answer(list(false));
    expect(nav()).toBe(ON);
    await settle(true);
    expect(reads.filter((r) => r.manager === "m-1").length).toBe(1);
    expect(nav()).toBe(ON);
    expect(shownSwitch()).toBe("true");
  });
});

describe("in safe mode, where no extension is drawn and no list is read", () => {
  it("ends with the answer, which the page's details hold, and leaves the kept list alone", async () => {
    act(() => root.unmount());
    vi.doMock("./settings/safe-ui", () => ({ safeUiPage: true }));
    vi.resetModules();
    slots = await import("./extension-slots");
    root = createRoot(host);
    act(() => root.render(<Nav manager="m-1" />));
    const before = kept();
    const settle = choose(false);
    expect(shownSwitch()).toBe("false");
    await settle(true);
    vi.doUnmock("./settings/safe-ui");
    expect(shownSwitch()).toBe("undefined");
    expect(reads).toEqual([]);
    expect(kept()).toEqual(before);
  });
});

describe("the preference in the hub's list", () => {
  it("stays off over ordinary badge events and a page reload", async () => {
    agendaEvent("13", true);
    emit("extension_ui", { extension: "calendar", id: "invites", badge: { text: "9" } });
    expect(nav()).toBe(OFF);
    expect(kept()?.filter((u) => u.badge_off).map((u) => u.id)).toEqual(["agenda", "invites"]);

    act(() => root.unmount());
    hub.listeners.clear();
    vi.resetModules();
    slots = await import("./extension-slots");
    root = createRoot(host);
    act(() => root.render(<Nav manager="m-1" />));
    expect(nav()).toBe(OFF);
  });

  it("is an extension page's alone: its card is left as it is", () => {
    const card = slots.knownPlace("calendar", "today", "m-1");
    agendaEvent("12", true);
    expect(nav()).toBe(OFF);
    expect(slots.knownPlace("calendar", "today", "m-1")).toBe(card);
  });
});
