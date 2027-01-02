// @vitest-environment jsdom
// "Show badge in navigation" on an extension's page (#53043): the switch and the sidebar's own entry change together at
// once, follow what the hub's list says after the save, and go back with the page's usual error when it was not saved.
// The real slot store, its list reads and its events are behind both.
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { useExtensionSlot } from "../../lib/extension-slots";
import type { UIPlace } from "../../lib/extension-ui";
import type { HubExtensionDetail } from "../../lib/extensions";
import { resetManagerChoice } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { toast } from "../../ui/atoms";
import { IntegrationDetail } from "../../test/legacy-integration-detail";
import { buildSidebarPages, pageLabel } from "../SidebarParts";

const hub = vi.hoisted(() => ({ listeners: new Map<string, ((m: Record<string, unknown>) => void)[]>() }));
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const state = () => ({ ...real.getState(), features: ["extensions", "extension_ui_slots"] });
  return {
    ...real,
    getState: state,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T => select(state()),
    onHubEvent: (type: string, l: (m: Record<string, unknown>) => void) => {
      hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
      return () => {};
    },
  };
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// a fresh assistant for each case: the slot store and the page's saves are kept per assistant
let manager = "";
let cases = 0;
const roster = (online = true) => ({ default: manager, managers: [{ id: manager, name: "Example", builtin: true, online }, { id: "assistant-other", name: "Other", online: true }] });

const detail = (overrides: Partial<HubExtensionDetail> = {}): HubExtensionDetail => ({
  id: "calendar", name: "Calendar", kind: "assistant", source: "installed", status: "running", version: "1.0.0", enabled: true,
  origin: "market:official/calendar", permissions: [], nav_badge: true, ...overrides,
});
const places = (off: boolean, text = "12"): UIPlace[] => [
  { extension: "calendar", id: "agenda", title: "Agenda", placement: "nav_page", badge: { text }, ...(off && { badge_off: true }) },
  { extension: "tracker", id: "open", title: "Open items", placement: "nav_page", badge: { text: "4" } },
];

const answer = (status: number, body: unknown) => ({ ok: status < 400, status, text: async () => JSON.stringify(body), headers: new Headers() });
interface Request { url: string; method: string; body: unknown; manager: string | null; answer: (status: number, body: unknown) => Promise<void> }
let requests: Request[];
/** What the hub holds: each read answers with it unless `hold` keeps the lists back. */
let server: { detail: HubExtensionDetail; places: UIPlace[] };
let hold: boolean;
let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); });
};
const emit = (type: string, msg: Record<string, unknown> = {}) => act(() => hub.listeners.get(type)?.forEach((l) => l({ type, manager, ...msg })));
const agendaEvent = (text: string, badge_off: boolean) => emit("extension_ui", { extension: "calendar", id: "agenda", badge: { text }, badge_off });

/** The sidebar's extension pages as it names them, from the slot store through the code the sidebar draws from. */
function Nav({ of }: { of: string }) {
  const pages = buildSidebarPages({
    modules: [], extensionPages: useExtensionSlot("nav_page", of), colored: false, split: false, todosSupported: false,
    messagesHome: false, stars: null, board: null, artifactsEnabled: null,
  }).filter((p) => p.k.startsWith("p:"));
  return <p data-nav={of}>{pages.map(pageLabel).join(", ")}</p>;
}
const nav = (of = manager) => host.querySelector(`[data-nav="${of}"]`)!.textContent;
const row = () => host.querySelector<HTMLElement>('[data-settings-row="nav-badge"]');
const control = () => row()!.querySelector<HTMLButtonElement>('[role="switch"]')!;
const isOn = () => control().getAttribute("aria-checked") === "true";
const puts = () => requests.filter((r) => r.method === "PUT");
const lists = (of = manager) => requests.filter((r) => r.url.includes("/-/ui") && r.manager === of);
const tap = async () => {
  act(() => control().click());
  await flush();
};
const open = async ({ page = true, of = manager } = {}) => {
  act(() => root.render(<StrictMode><Nav of={manager} /><Nav of="assistant-other" />{page && <IntegrationDetail target={{ kind: "extension", id: "calendar", manager: of }} />}</StrictMode>));
  await flush();
};

beforeEach(() => {
  manager = `assistant-${++cases}`;
  requests = [];
  hold = false;
  server = { detail: detail(), places: places(false) };
  localStorage.clear();
  vi.mocked(toast).mockReset();
  resetManagerChoice();
  setRoster(roster());
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => new Promise((resolve) => {
    const method = init?.method ?? "GET";
    const send = async (status: number, body: unknown) => { resolve(answer(status, body)); await flush(); };
    requests.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined, manager: new Headers(init?.headers).get("X-Persona-Manager"), answer: send });
    if (url.endsWith("/managers")) resolve(answer(200, roster()));
    else if (url.includes("/-/ui")) { if (!hold) resolve(answer(200, { ui: server.places })); }
    else if (method === "PUT") return;
    else if (url.includes("/calendar/-/")) resolve(answer(200, server.detail));
    else resolve(answer(404, { code: "not_found", error: "not found" }));
  })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setRoster(null);
  resetManagerChoice();
});

describe("where the switch is", () => {
  it("is not shown when the hub says nothing about the preference", async () => {
    server.detail = detail({ nav_badge: undefined });
    await open();
    expect(host.textContent).toContain("Calendar");
    expect(row()).toBeNull();
    expect(host.textContent).not.toContain(t("settings-extensions.nav_badge"));
  });

  it("is one row of the page, with what it does under it and read out with it", async () => {
    await open();
    expect(host.querySelectorAll('[data-settings-row="nav-badge"]').length).toBe(1);
    expect(control().getAttribute("aria-label")).toBe(t("settings-extensions.nav_badge"));
    expect(document.getElementById(control().getAttribute("aria-describedby")!)!.textContent).toBe(t("settings-extensions.nav_badge_hint"));
    expect(isOn()).toBe(true);
    expect(control().disabled).toBe(false);
  });

  it("can be changed for an extension that is set up in hub.json too: the preference is not part of that setup", async () => {
    server.detail = detail({ source: "hub.json", read_only: true });
    await open();
    expect(control().disabled).toBe(false);
  });

  it("is disabled while the assistant is offline", async () => {
    setRoster(roster(false));
    await open();
    expect(control().disabled).toBe(true);
    await tap();
    expect(puts()).toEqual([]);
    expect(isOn()).toBe(true);
  });
});

describe("turning it off and on", () => {
  it("changes the switch and the sidebar at once, sends the choice to the extension's assistant and takes the list's answer", async () => {
    await open();
    expect(nav()).toBe("Agenda 12, Open items 4");
    const read = lists().length;
    await tap();
    expect(isOn()).toBe(false);
    expect(control().disabled).toBe(true);
    expect(nav()).toBe("Agenda, Open items 4");
    expect(puts().map((r) => [new URL(r.url, "http://hub.test").pathname, r.body, r.manager])).toEqual([["/api/v1/extensions/calendar/-/nav-badge", { enabled: false }, manager]]);
    expect(lists().length).toBe(read);

    server = { detail: detail({ nav_badge: false }), places: places(true, "15") };
    await puts()[0].answer(200, server.detail);
    expect(lists().length).toBe(read + 1);
    expect(isOn()).toBe(false);
    expect(control().disabled).toBe(false);
    expect(nav()).toBe("Agenda, Open items 4");

    // on again, with the value the badge has by now
    await tap();
    expect(nav()).toBe("Agenda 15, Open items 4");
    expect(puts()[1].body).toEqual({ enabled: true });
    server = { detail: detail({ nav_badge: true }), places: places(false, "15") };
    await puts()[1].answer(200, server.detail);
    expect(isOn()).toBe(true);
    expect(nav()).toBe("Agenda 15, Open items 4");
    expect(toast).not.toHaveBeenCalled();
  });

  it("puts both back and says so when the hub refuses, either way", async () => {
    await open();
    await tap();
    await puts()[0].answer(500, { code: "internal", error: "Settings could not be written" });
    expect(isOn()).toBe(true);
    expect(control().disabled).toBe(false);
    expect(nav()).toBe("Agenda 12, Open items 4");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(vi.mocked(toast).mock.calls[0][0]).toContain("未能关闭导航角标：");
    expect(vi.mocked(toast).mock.calls[0][1]).toBe("error");

    agendaEvent("12", true);
    expect(isOn()).toBe(false);
    await tap();
    await puts()[1].answer(500, { code: "internal", error: "Settings could not be written" });
    expect(isOn()).toBe(false);
    expect(nav()).toBe("Agenda, Open items 4");
    expect(vi.mocked(toast).mock.calls[1][0]).toContain("未能打开导航角标：");
  });

  it("takes an answer that does not say the preference as not saved", async () => {
    await open();
    await tap();
    await puts()[0].answer(200, detail({ nav_badge: undefined }));
    expect(isOn()).toBe(true);
    expect(nav()).toBe("Agenda 12, Open items 4");
    expect(toast).toHaveBeenCalledWith(t("settings-extensions.nav_badge_off_failed", { error: t("settings-configuration.error_invalid_document") }), "error");
  });
});

describe("when the owner leaves the page during the save, to look at the sidebar", () => {
  const leave = async () => {
    await open();
    await tap();
    await open({ page: false });
    expect(nav()).toBe("Agenda, Open items 4");
  };
  const refuse = () => puts()[0].answer(500, { code: "internal", error: "Settings could not be written" });

  it("still says that it failed, once, as the number comes back", async () => {
    await leave();
    await refuse();
    expect(nav()).toBe("Agenda 12, Open items 4");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(vi.mocked(toast).mock.calls[0][0]).toContain("未能关闭导航角标：");
    expect(vi.mocked(toast).mock.calls[0][1]).toBe("error");
  });

  it("says nothing when it was saved, and the sidebar keeps the choice", async () => {
    await leave();
    server.places = places(true);
    await puts()[0].answer(200, detail({ nav_badge: false }));
    expect(nav()).toBe("Agenda, Open items 4");
    expect(toast).not.toHaveBeenCalled();
  });

  it("says that it failed once when the page was opened again meanwhile, whose switch goes back too", async () => {
    await leave();
    await open();
    expect(isOn()).toBe(false);
    await refuse();
    expect(isOn()).toBe(true);
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("says nothing about it to another sign-in", async () => {
    await leave();
    localStorage.setItem("persona.token", "jd_other_account");
    act(() => { window.dispatchEvent(new StorageEvent("storage", { key: "persona.token" })); });
    await refuse();
    expect(toast).not.toHaveBeenCalled();
  });
});

describe("with another device", () => {
  it("follows its change while the page is open", async () => {
    await open();
    agendaEvent("12", true);
    expect(isOn()).toBe(false);
    expect(nav()).toBe("Agenda, Open items 4");
    agendaEvent("13", false);
    expect(isOn()).toBe(true);
    expect(nav()).toBe("Agenda 13, Open items 4");
  });

  it("does not let a delayed answer put an older value back, in the sidebar or the switch", async () => {
    await open();
    await tap();
    agendaEvent("13", false);
    server.places = places(false, "13");
    hold = true;
    await puts()[0].answer(200, detail({ nav_badge: false }));
    expect(isOn()).toBe(false);
    await lists().at(-1)!.answer(200, { ui: server.places });
    expect(isOn()).toBe(true);
    expect(nav()).toBe("Agenda 13, Open items 4");

    // the details now hold that older answer, and the list is dropped and read again: still not shown
    emit("assistant_pages");
    expect(nav()).toBe("");
    expect(isOn()).toBe(true);
    await lists().at(-1)!.answer(200, { ui: server.places });
    expect(isOn()).toBe(true);
  });

  it("shows its value after a failed save, not the one before the tap", async () => {
    await open();
    await tap();
    agendaEvent("13", true);
    await puts()[0].answer(500, { code: "internal", error: "Settings could not be written" });
    expect(isOn()).toBe(false);
    expect(nav()).toBe("Agenda, Open items 4");
    expect(toast).toHaveBeenCalledTimes(1);
  });
});

describe("whose preference it is", () => {
  it("leaves the same extension of another assistant alone", async () => {
    await open({ of: "assistant-other" });
    await tap();
    expect(puts()[0].manager).toBe("assistant-other");
    expect(nav("assistant-other")).toBe("Agenda, Open items 4");
    expect(nav()).toBe("Agenda 12, Open items 4");
    const read = lists().length;
    server.places = places(true);
    await puts()[0].answer(200, detail({ nav_badge: false }));
    expect(nav("assistant-other")).toBe("Agenda, Open items 4");
    expect(nav()).toBe("Agenda 12, Open items 4");
    expect(lists().length).toBe(read);
  });

  it("is the details' for an extension that is turned off, which the list leaves out", async () => {
    server = { detail: detail({ enabled: false, status: "disabled" }), places: places(false).slice(1) };
    await open();
    expect(isOn()).toBe(true);
    await tap();
    expect(isOn()).toBe(false);
    await puts()[0].answer(200, detail({ enabled: false, status: "disabled", nav_badge: false }));
    expect(isOn()).toBe(false);
    expect(nav()).toBe("Open items 4");
  });
});
