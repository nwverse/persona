// @vitest-environment jsdom
// Overview (/overview) Persona chats section (#20948): surfaces working and unread Persona conversations with status
// marks, titles, plain-text progress/reply previews, and timestamps, ordered working before unread; clicking opens
// /persona or /persona/<session_id> and updates seen state via the existing seen-outbox path; omitted when empty so the
// morning glance layout stays intact; leaves #9713 Agents lists and counts completely untouched.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { t } from "../i18n";
import { applyLeadersEvent, resetDirectionNames } from "../lib/direction-names";
import { chooseManager, resetManagerChoice } from "../lib/manager-choice";
import { resetRoster, setRoster } from "../lib/managers";
import { href, parse } from "../lib/router";
import { listedAgents, stateCounts } from "../lib/sessions";
import { stateName } from "../lib/state-labels";
import { getState, refresh, reset, viewSession } from "../lib/store";
import type { AssistantInfo, Session } from "../lib/types";
import { Home } from "./Home";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });

const BASE_TIME = new Date("2026-12-01T08:42:00Z");

const makeChat = (id: string, over: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id: id,
  title: `Chat ${id}`,
  cwd: "/home",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: "2026-12-01T08:30:00Z",
  ...over,
});

const makeAgent = (id: string, over: Partial<Session> = {}): Session => ({
  machine_id: "mac",
  session_id: id,
  title: `Agent ${id}`,
  cwd: "/code/app",
  status: "idle",
  state: "idle",
  assistant: false,
  updated_at: "2026-12-01T08:30:00Z",
  ...over,
});

let assistantResponse: AssistantInfo;
let sessionsResponse: Session[];
let host: HTMLDivElement;
let root: Root;
const releases: Array<() => void> = [];

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  reset();
  resetRoster();
  resetManagerChoice();
  resetDirectionNames();
  localStorage.clear();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(BASE_TIME);

  assistantResponse = {
    machine_id: "hub",
    main: "main",
    leaders: [],
    conversations: [makeChat("main", { title: "Persona" })],
  };
  sessionsResponse = [];

  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const path = new URL(url, "http://example.com").pathname;
    const data = path === "/api/v1/assistant" ? assistantResponse
      : path === "/api/v1/sessions" ? { sessions: [...assistantResponse.conversations, ...sessionsResponse] }
      : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] }
      : path === "/api/v1/assistant/tasks" ? { tasks: [] }
      : path === "/api/v1/todos" ? { todos: [] }
      : path === "/api/v1/usage/days" ? { usage: { zone: "UTC", days: [] } }
      : path.endsWith("/metrics") ? { metrics: { points: [] } }
      : path === "/api/v1/extensions" ? { extensions: [] }
      : path.startsWith("/api/v1/kb/") ? { items: [] }
      : {};
    return Promise.resolve(new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } }));
  }));

  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  releases.splice(0).forEach((fn) => fn());
  act(() => root.unmount());
  host.remove();
  reset();
  resetRoster();
  resetManagerChoice();
  resetDirectionNames();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function renderHome() {
  await act(() => refresh());
  act(() => root.render(<Home onToggleSidebar={() => {}} />));
  await flush();
}

describe("Home Overview Persona chats section", () => {
  it("renders working chats before unread chats with status marks, plain previews, and routes, and hides archived/read/usage-limit rows", async () => {
    applyLeadersEvent([{ id: "dir-trip", name: "Japan Trip" }]);
    assistantResponse = {
      machine_id: "hub",
      main: "main",
      leaders: ["dir-trip"],
      background_supervisor: "bg-sup",
      conversations: [
        makeChat("main", { state: "working", state_since: "2026-12-01T08:40:00Z", updated_at: "2026-12-01T08:41:00Z", last_text: "**Checking** calendar conflicts" }),
        makeChat("dir-trip", { state: "unread", title: "0501 | plan | Trip", updated_at: "2026-12-01T08:38:00Z", last_text: "### Draft itinerary\nBooked **Kyoto** hotel." }),
        makeChat("chat-recent", { state: "unread", title: "Weekly notes", updated_at: "2026-12-01T08:35:00Z", last_text: "Summary is ready." }),
        makeChat("chat-idle", { state: "idle", title: "Read already", updated_at: "2026-12-01T08:41:30Z" }),
        makeChat("chat-archived", { state: "unread", title: "Archived chat", archived: true, updated_at: "2026-12-01T08:41:30Z" }),
        makeChat("chat-limit", { state: "unread", title: "Rate limited", turn_error: "Usage limit reached", turn_error_kind: "usage_limit", updated_at: "2026-12-01T08:41:30Z" }),
        makeChat("bg-sup", { state: "working", title: "Background supervisor", origin: "task", updated_at: "2026-12-01T08:41:30Z" }),
      ],
    };

    await renderHome();

    const section = host.querySelector("[data-overview-persona-chats]");
    expect(section).not.toBeNull();

    const rows = Array.from(section!.querySelectorAll<HTMLAnchorElement>("a[data-persona-chat]"));
    expect(rows.map((el) => [el.dataset.personaChat, el.dataset.status, el.getAttribute("href")])).toEqual([
      ["main", "working", href({ name: "persona" })],
      ["dir-trip", "unread", "/persona/dir-trip"],
      ["chat-recent", "unread", "/persona/chat-recent"],
    ]);

    // Working row: arc status mark, Main chat label, Working state word, stripped markdown preview
    expect(rows[0].querySelector('[data-shape="arc"][data-state="working"]')).not.toBeNull();
    expect(rows[0].textContent).toContain(t("sidebar.main_chat"));
    expect(rows[0].textContent).toContain(stateName("working"));
    expect(rows[0].textContent).toContain("Checking calendar conflicts");
    expect(rows[0].textContent).not.toContain("**");

    // Pinned direction unread row: glow status mark, direction name, Unread state word, plain markdown preview
    expect(rows[1].querySelector('[data-shape="glow"][data-state="unread"]')).not.toBeNull();
    expect(rows[1].textContent).toContain("Japan Trip");
    expect(rows[1].textContent).toContain(stateName("unread"));
    expect(rows[1].textContent).toContain("Draft itinerary Booked Kyoto hotel.");
    expect(rows[1].textContent).not.toContain("###");
  });

  it("navigates to /persona for main chat and /persona/<id> for other chats, and removes an unread chat once viewed", async () => {
    assistantResponse = {
      machine_id: "hub",
      main: "main",
      leaders: [],
      conversations: [
        makeChat("main", { state: "unread", updated_at: "2026-12-01T08:41:00Z", last_text: "Main reply" }),
        makeChat("c-42", { state: "unread", title: "Design ideas", updated_at: "2026-12-01T08:40:00Z", last_text: "Three options ready" }),
      ],
    };

    await renderHome();

    const chatLink = host.querySelector<HTMLAnchorElement>('a[data-persona-chat="c-42"]')!;
    act(() => {
      chatLink.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    });
    expect(location.pathname).toBe("/persona/c-42");

    // Opening the chat invokes viewSession, which clears the unread mark immediately through the seen outbox.
    act(() => {
      releases.push(viewSession("hub", "c-42"));
    });
    await flush();

    expect(host.querySelector('a[data-persona-chat="c-42"]')).toBeNull();
    expect(host.querySelector('a[data-persona-chat="main"]')).not.toBeNull();

    const mainLink = host.querySelector<HTMLAnchorElement>('a[data-persona-chat="main"]')!;
    act(() => {
      mainLink.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    });
    expect(parse(location.pathname)).toEqual({ name: "persona" });
  });

  it("omits the section when no Persona chat is working or unread without disrupting the morning layout", async () => {
    assistantResponse = {
      machine_id: "hub",
      main: "main",
      leaders: [],
      conversations: [
        makeChat("main", { state: "idle", updated_at: "2026-12-01T08:30:00Z" }),
        makeChat("c-seen", { state: "idle", title: "Already read", updated_at: "2026-12-01T08:25:00Z" }),
      ],
    };

    await renderHome();

    expect(host.querySelector("[data-overview-persona-chats]")).toBeNull();
    // Existing morning story sections stay intact
    expect(host.textContent).toContain(t("overview-morning.yesterday"));
    expect(host.textContent).toContain(t("overview-morning.follow"));
    expect(host.textContent).toContain(t("overview-morning.today"));
  });

  it("scopes to the selected assistant in multi-assistant setups", async () => {
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Personal", online: true, builtin: true },
        { id: "work", name: "Work", online: true },
      ],
    });
    chooseManager("work");

    assistantResponse = {
      machine_id: "hub-work",
      manager: "work",
      main: "work-main",
      leaders: [],
      conversations: [
        makeChat("work-1", { machine_id: "hub-work", manager: "work", state: "working", title: "Sprint review", updated_at: "2026-12-01T08:40:00Z" }),
      ],
    };
    sessionsResponse = [
      makeChat("personal-1", { machine_id: "hub-work", manager: "assistant", state: "working", title: "Personal task", updated_at: "2026-12-01T08:41:00Z" }),
    ];

    await renderHome();

    const rows = Array.from(host.querySelectorAll<HTMLAnchorElement>("a[data-persona-chat]"));
    expect(rows.map((el) => [el.dataset.personaChat, el.getAttribute("href")])).toEqual([
      ["work-1", "/persona/work-1?machine=hub-work&manager=work"],
    ]);
  });

  it("keeps #9713 Agents lists and counts completely unaffected by working and unread Persona chats", async () => {
    const workingChat = makeChat("main", { state: "working", updated_at: "2026-12-01T08:41:00Z" });
    const unreadChat = makeChat("chat-u", { state: "unread", title: "Trip ideas", updated_at: "2026-12-01T08:40:00Z" });
    const codingAgent = makeAgent("agent-1", { state: "working", updated_at: "2026-12-01T08:39:00Z" });

    assistantResponse = {
      machine_id: "hub",
      main: "main",
      leaders: [],
      conversations: [workingChat, unreadChat],
    };
    sessionsResponse = [codingAgent];

    await renderHome();

    // Overview shows both Persona chats
    expect(host.querySelectorAll("a[data-persona-chat]")).toHaveLength(2);

    // Agents list and counts exclude assistant conversations (#9713)
    const allStoreRows = Object.values(getState().sessions).flat();
    const agents = listedAgents(allStoreRows);
    expect(agents.map((a) => a.session_id)).toEqual(["agent-1"]);
    const counts = stateCounts(agents);
    expect(counts.working).toBe(1);
    expect(counts.unread).toBe(0);
  });
});
