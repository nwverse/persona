// @vitest-environment jsdom
// The Collab group's seat picker searches the hub for the Agents the page does not hold (#39431): the page's matches at
// once, the hub's after them, and an Agent picked from the hub's finds stays picked when the search changes.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { initI18n, t } from "../../i18n";
import { refreshAgentSessions, resetAgents, type AgentSession } from "../../lib/agents";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { CollabGroupModal, seatCandidates } from "./CollabGroupModal";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (load) => ({ ...await load<typeof import("../../lib/api")>(), api: (path: string, init?: RequestInit) => api(path, init) }));
vi.mock("react-dom", async (original) => ({ ...(await original<typeof import("react-dom")>()), createPortal: (children: React.ReactNode) => children }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const agent = (sid: string, title: string, minutesAgo: number): Session =>
  ({ machine_id: "mac", session_id: sid, title, cwd: `/code/${sid}`, status: "idle", state: "idle", updated_at: new Date(Date.now() - minutesAgo * 60_000).toISOString() }) as Session;
const near = agent("near", "Release checklist", 5);
const older = agent("older", "Release notes draft", 60 * 30);
const key = (s: Session) => JSON.stringify([s.machine_id, s.session_id]);
const page = (rows: Session[]) => ({ sessions: rows, search_hits: Object.fromEntries(rows.map((s) => [key(s), { score: 85 }])), has_more: false, revision: "r1", total: rows.length });

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
  await initI18n("en");
  api.mockReset();
  api.mockImplementation(async (path: string) => {
    const url = new URL(path, "http://hub.invalid");
    if (url.pathname === "/sessions" && url.searchParams.has("search")) return page([near, older]);
    return new Promise(() => {});
  });
  Object.assign(state, {
    loaded: true,
    features: ["sessions_list", "sessions_search"],
    machines: [{ id: "mac", name: "Work Mac", online: true }],
    sessions: {},
    sessionSummaries: [near],
    assistant: { machine_id: "hub", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  resetAgents();
  vi.useRealTimers();
  await initI18n("zh-Hans");
});

const settle = async (ms = 300) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const candidates = () => [...document.querySelectorAll<HTMLElement>("[data-collab-candidate]")].map((el) => el.dataset.collabCandidate);
async function type(q: string) {
  const field = document.querySelector<HTMLInputElement>('input[type="search"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, q);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("the Collab group's seat picker and the hub's search", () => {
  it("lists the page's match at once and the hub's after it, and keeps a picked find when the search changes", async () => {
    act(() => root.render(<CollabGroupModal open onClose={() => {}} onCreated={() => {}} />));
    await type("release");
    expect(candidates()).toEqual(["coding:mac/near"]);
    await settle();
    expect(candidates()).toEqual(["coding:mac/near", "coding:mac/older"]);
    await act(async () => document.querySelector<HTMLInputElement>('[data-collab-candidate="coding:mac/older"] input')!.click());
    expect(document.body.textContent).toContain(t("messages.collab_selected", { count: 1 }));
    await type("");
    expect(candidates()).toContain("coding:mac/older");
    expect(document.querySelector<HTMLInputElement>('[data-collab-candidate="coding:mac/older"] input')!.checked).toBe(true);
  });

  it("omits a bot.home coding candidate when personal Agents already list that sendable bot (#42034)", () => {
    const botHome: Session = {
      ...agent("home-1", "Release home", 2),
      bot: { id: "bot_1", name: "Release bot", home: true },
    };
    const plain = agent("work-1", "Fix build", 3);
    const sendableBot = {
      id: "bot_1:endpoint",
      source: "bot_1",
      sessionKey: "endpoint",
      provider: "bot",
      title: "Release bot",
      canSend: true,
      unreadCount: 0,
      rankTimeMs: Date.now(),
      bot: { machineId: "mac", sessionId: "home-1", status: "idle" as const },
    };

    const withBot = seatCandidates([], { mac: [botHome, plain] }, [sendableBot]);
    expect(withBot.map((c) => c.key)).toEqual(["coding:mac/work-1", "ensemble:bot_1:endpoint"]);

    const offlineBot = seatCandidates([], { mac: [botHome, plain] }, [{ ...sendableBot, canSend: false }]);
    expect(offlineBot.map((c) => c.key)).toEqual(["coding:mac/home-1", "coding:mac/work-1"]);
  });

  it("retains the initial bot.home coding candidate (including slash ids) without duplicating its ensemble seat (#42034)", () => {
    const botHome1: Session = {
      ...agent("home/1", "Release home", 2),
      bot: { id: "bot_1", name: "Release bot", home: true },
    };
    const botHome2: Session = {
      ...agent("home-2", "Review home", 3),
      bot: { id: "bot_2", name: "Review bot", home: true },
    };
    const sendableBot1: AgentSession = {
      id: "bot_1:endpoint",
      source: "bot_1",
      sessionKey: "endpoint",
      provider: "bot",
      title: "Release bot",
      canSend: true,
      unreadCount: 0,
      rankTimeMs: Date.now(),
      bot: { machineId: "mac", sessionId: "home/1", status: "idle" },
    };
    const sendableBot2: AgentSession = {
      id: "bot_2:endpoint",
      source: "bot_2",
      sessionKey: "endpoint",
      provider: "bot",
      title: "Review bot",
      canSend: true,
      unreadCount: 0,
      rankTimeMs: Date.now(),
      bot: { machineId: "mac", sessionId: "home-2", status: "idle" },
    };

    const kept = seatCandidates([], { mac: [botHome1, botHome2] }, [sendableBot1, sendableBot2], [], "coding:mac/home/1");
    expect(kept.map((c) => c.key)).toEqual(["coding:mac/home/1", "ensemble:bot_2:endpoint"]);
  });

  it("keeps the initial bot.home coding member valid and creatable as coding_a2a when personal bots are loaded (#42034)", async () => {
    const botHome: Session = {
      ...agent("home-1", "Release home", 2),
      bot: { id: "bot_1", name: "Release bot", home: true },
    };
    const sendableBot: AgentSession = {
      id: "bot_1:endpoint",
      source: "bot_1",
      sessionKey: "endpoint",
      provider: "bot",
      title: "Release bot",
      canSend: true,
      unreadCount: 0,
      rankTimeMs: Date.now(),
      bot: { machineId: "mac", sessionId: "home-1", status: "idle" },
    };
    const createdBodies: unknown[] = [];
    api.mockImplementation(async (path: string, init?: RequestInit & { json?: unknown }) => {
      const url = new URL(path, "http://hub.invalid");
      if (url.pathname === "/agents/sessions") return { sessions: [sendableBot] };
      if (url.pathname === "/agents") return { sources: [{ source: "bot_1", enabled: true }] };
      if (url.pathname === "/collab/groups" && init?.method === "POST") {
        createdBodies.push(init.json);
        return { group: { id: "grp_bot_home" } };
      }
      if (url.pathname === "/sessions" && url.searchParams.has("search")) return page([botHome]);
      return new Promise(() => {});
    });
    Object.assign(state, { sessions: { mac: [botHome] }, sessionSummaries: [] });

    // Preload personal agents (the case where personal bots are already in memory before the modal opens).
    await act(async () => { await refreshAgentSessions(); });
    const onCreated = vi.fn();
    act(() => root.render(<CollabGroupModal open initialMemberKey="coding:mac/home-1" onClose={() => {}} onCreated={onCreated} />));

    // Initial member stays valid (no unavailable alert), appears once in the picker as coding:mac/home-1, and allows chair role.
    expect(candidates()).toEqual(["coding:mac/home-1"]);
    expect(document.body.textContent).not.toContain(t("messages.collab_member_unavailable"));
    const roleSelect = document.querySelector<HTMLSelectElement>('[data-collab-selected="coding:mac/home-1"] select')!;
    expect(roleSelect.disabled).toBe(false);
    expect(roleSelect.querySelector<HTMLOptionElement>('option[value="architect"]')!.disabled).toBe(false);

    // Entering a group name enables Create and sends the same coding_a2a member payload as before #42082.
    const nameInput = document.querySelector<HTMLInputElement>(`input[placeholder="${t("messages.collab_group_name_placeholder")}"]`)!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(nameInput, "Release desk");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const createBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("messages.collab_create"))!;
    expect(createBtn.disabled).toBe(false);
    await act(async () => createBtn.click());
    expect(onCreated).toHaveBeenCalledWith("grp_bot_home");
    expect(createdBodies).toEqual([{
      name: "Release desk",
      topic: undefined,
      members: [{
        participant_id: "member1",
        display_name: "Release home",
        role: "member",
        kind: "coding_agent",
        binding: { endpoint_kind: "coding_a2a", agent_ref: { machine: "mac", session: "home-1" } },
      }],
    }]);
  });

  it("keeps the initial bot.home coding member and its assigned chair role when personal bots load after open (#42034)", async () => {
    const botHome: Session = {
      ...agent("home-1", "Release home", 2),
      bot: { id: "bot_1", name: "Release bot", home: true },
    };
    const sendableBot: AgentSession = {
      id: "bot_1:endpoint",
      source: "bot_1",
      sessionKey: "endpoint",
      provider: "bot",
      title: "Release bot",
      canSend: true,
      unreadCount: 0,
      rankTimeMs: Date.now(),
      bot: { machineId: "mac", sessionId: "home-1", status: "idle" },
    };
    let resolveSessions!: (value: { sessions: AgentSession[] }) => void;
    api.mockImplementation((path: string) => {
      const url = new URL(path, "http://hub.invalid");
      if (url.pathname === "/agents/sessions") return new Promise((r) => { resolveSessions = r; });
      if (url.pathname === "/agents") return Promise.resolve({ sources: [{ source: "bot_1", enabled: true }] });
      return new Promise(() => {});
    });
    Object.assign(state, { sessions: { mac: [botHome] }, sessionSummaries: [] });

    // Open before personal agents have loaded, then assign the chair (architect) seat.
    act(() => root.render(<CollabGroupModal open initialMemberKey="coding:mac/home-1" onClose={() => {}} onCreated={() => {}} />));
    const roleSelect = document.querySelector<HTMLSelectElement>('[data-collab-selected="coding:mac/home-1"] select')!;
    await act(async () => {
      roleSelect.value = "architect";
      roleSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(roleSelect.value).toBe("architect");

    // Personal bots finish loading: the initial coding seat stays valid, keeps architect, and never turns stale.
    await act(async () => {
      resolveSessions({ sessions: [sendableBot] });
      await Promise.resolve();
    });
    expect(candidates()).toEqual(["coding:mac/home-1"]);
    expect(document.body.textContent).not.toContain(t("messages.collab_member_unavailable"));
    expect(document.querySelector<HTMLSelectElement>('[data-collab-selected="coding:mac/home-1"] select')!.value).toBe("architect");
  });
});
