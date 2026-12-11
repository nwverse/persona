// @vitest-environment jsdom
// Composer @ mention picker (#29907): compact popover bounds, shared iOS/web ranking & filtering,
// hidden finished/archived sessions until matched, localized overflow hint, all close paths,
// keyboard navigation with focus retention, and listbox/option/aria-activedescendant wiring.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import {
  EMPTY_SESSION_LIMIT,
  FILTER_SESSION_LIMIT,
  foldSearch,
  isMentionSessionFinished,
  rankMentionSessions,
  sessionDetail,
} from "../../lib/mentions-panel";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Machine, Session } from "../../lib/types";
import { Composer, type Outgoing } from "./Composer";
import type { MentionSource } from "./ComposerPanel";
import { changeComposerField, composerField, composerFieldText } from "./composer-test-field";

const api = vi.fn(async (path: string): Promise<unknown> => {
  if (path === "/workspaces") return { workspaces: [] };
  throw new Error(`unexpected ${path}`);
});
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => api(path),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const BASE_TIME = Date.parse("2026-12-11T19:00:00Z");
const agoIso = (minutes: number) => new Date(BASE_TIME - minutes * 60_000).toISOString();

const MACHINES: Machine[] = [
  { id: "studio", name: "Studio Desktop", online: true, os: "darwin" },
  { id: "laptop", name: "Work Laptop", online: true, os: "darwin" },
  { id: "builder", name: "Build Server", online: true, os: "linux" },
];

const machineName = (id: string) => MACHINES.find((m) => m.id === id)?.name ?? "";

const makeSession = (id: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "studio",
  session_id: id,
  title: `Task ${id}`,
  cwd: `/workspace/${id}`,
  agent: "claude",
  status: "idle",
  state: "idle",
  updated_at: agoIso(20),
  ...extra,
});

const makeTodo = (id: string, extra: Partial<Todo> = {}): Todo => ({
  id,
  title: `Todo ${id}`,
  created_at: agoIso(120),
  updated_at: agoIso(30),
  ...extra,
});

function buildLargeFixture() {
  const selfKey = "studio/main-chat";
  const sessions: Session[] = [
    // Self conversation (assistant) — always excluded
    makeSession("main-chat", { assistant: true, title: "Persona", updated_at: agoIso(1) }),
    // Bound to main-chat & needs owner (older timestamps than recent idle ones)
    makeSession("bound-needs-1", {
      machine_id: "studio",
      title: "Approve release checklist",
      state: "needs_you",
      status: "needs_you",
      updated_at: agoIso(60),
      todo: { id: "t-needs-1", title: "Release checklist" },
      slot_name: "release-gate",
    }),
    makeSession("bound-needs-2", {
      machine_id: "builder",
      title: "Confirm migration rollback",
      state: "needs_you",
      status: "needs_you",
      updated_at: agoIso(50),
      todo: { id: "t-needs-2", title: "DB migration" },
      slot_name: "db-migrate",
    }),
    // Bound to main-chat & working (via todo + direct parent_session_id)
    makeSession("bound-work-1", {
      machine_id: "laptop",
      title: "Fix popover overflow",
      state: "working",
      status: "working",
      updated_at: agoIso(45),
      todo: { id: "t-work-1", title: "Popover overflow" },
      slot_name: "popover-fix",
    }),
    makeSession("bound-work-2", {
      machine_id: "studio",
      title: "Audit cache benchmarks",
      state: "working",
      status: "working",
      updated_at: agoIso(40),
      parent_session_id: "main-chat",
      slot_name: "cache-bench",
    }),
    // 28 recent active/idle unbound sessions
    ...Array.from({ length: 28 }, (_, i) => {
      const n = i + 1;
      return makeSession(`recent-${String(n).padStart(2, "0")}`, {
        machine_id: MACHINES[i % MACHINES.length].id,
        title: `Recent alpha job ${String(n).padStart(2, "0")}`,
        agent: i % 2 === 0 ? "claude" : "codex",
        agent_name: `worker-${n}`,
        updated_at: agoIso(2 + i),
      });
    }),
    // 10 finished / archived sessions (including very recent timestamps!)
    makeSession("archived-1", {
      machine_id: "builder",
      title: "Archived legacy sync",
      archived: true,
      updated_at: agoIso(1),
    }),
    makeSession("done-status", {
      machine_id: "studio",
      title: "Done metrics export",
      status: "done",
      updated_at: agoIso(1),
    }),
    makeSession("done-work", {
      machine_id: "laptop",
      title: "Finished prototype cleanup",
      work: { phase: "done", line: "All done" },
      updated_at: agoIso(1),
    }),
    makeSession("closed-todo-agent", {
      machine_id: "studio",
      title: "Closed task worker",
      todo: { id: "t-closed", title: "Closed task" },
      updated_at: agoIso(1),
    }),
    makeSession("completed-todo-agent", {
      machine_id: "builder",
      title: "Completed task worker",
      completed_todo: { id: "t-comp", title: "Completed task" },
      updated_at: agoIso(1),
    }),
    makeSession("stopped-offline", {
      machine_id: "laptop",
      title: "Stopped terminal agent",
      status: "offline",
      state: "offline",
      capabilities: { read: true, terminal: true, send: false },
      updated_at: agoIso(1),
    }),
    ...Array.from({ length: 4 }, (_, i) =>
      makeSession(`archived-extra-${i + 1}`, {
        machine_id: "studio",
        title: `Archived alpha archive ${i + 1}`,
        archived: true,
        updated_at: agoIso(1 + i),
      }),
    ),
  ];

  const todos: Todo[] = [
    makeTodo("t-needs-1", {
      origin: "main-chat",
      agents: [{ machine_id: "studio", session_id: "bound-needs-1", linked_at: agoIso(120) }],
    }),
    makeTodo("t-needs-2", {
      supervision: { supervisor: "main-chat" } as Todo["supervision"],
      agents: [{ machine_id: "builder", session_id: "bound-needs-2", linked_at: agoIso(120) }],
    }),
    makeTodo("t-work-1", {
      conversation_id: "main-chat",
      agents: [{ machine_id: "laptop", session_id: "bound-work-1", linked_at: agoIso(120) }],
    }),
    makeTodo("t-closed", {
      origin: "main-chat",
      done_at: agoIso(5),
      agents: [{ machine_id: "studio", session_id: "closed-todo-agent", linked_at: agoIso(120) }],
    }),
  ];

  return { selfKey, sessions, todos };
}

describe("rankMentionSessions (ranking, filtering, limits)", () => {
  it("ranks bound needs_you then bound working then recent, hides finished/archived, and counts remaining", () => {
    const { selfKey, sessions, todos } = buildLargeFixture();
    const res = rankMentionSessions(sessions, "", { except: selfKey, todos, machineName });

    // 42 non-assistant mentionable sessions: 32 active + 10 finished/archived
    expect(res.total).toBe(42);
    expect(res.sessions).toHaveLength(EMPTY_SESSION_LIMIT);
    expect(res.remaining).toBe(42 - EMPTY_SESSION_LIMIT);

    // First two: bound & needs owner (newest first within tier)
    expect(res.sessions.slice(0, 2).map((s) => s.session_id)).toEqual(["bound-needs-2", "bound-needs-1"]);
    // Next two: bound & working (newest first within tier)
    expect(res.sessions.slice(2, 4).map((s) => s.session_id)).toEqual(["bound-work-2", "bound-work-1"]);
    // Remaining slots: most recent active unbound sessions
    expect(res.sessions.slice(4).map((s) => s.session_id)).toEqual(["recent-01", "recent-02", "recent-03", "recent-04"]);
    // None of the finished/archived sessions appear on empty query
    for (const s of res.sessions) {
      expect(isMentionSessionFinished(s, new Set(["t-closed"]))).toBe(false);
    }
  });

  it("filters case- and width-insensitively by title, machine name/id, and slot/agent/task name", () => {
    const { selfKey, sessions, todos } = buildLargeFixture();

    // Full-width uppercase title query
    expect(foldSearch("ＡＰＰＲＯＶＥ")).toBe("approve");
    const byTitle = rankMentionSessions(sessions, "ＡＰＰＲＯＶＥ", { except: selfKey, todos, machineName });
    expect(byTitle.sessions.map((s) => s.session_id)).toEqual(["bound-needs-1"]);

    // Machine display name ("Build Server", full-width) and machine ID ("builder")
    const byMachineName = rankMentionSessions(sessions, "Ｂｕｉｌｄ　Ｓｅｒｖｅｒ", { except: selfKey, todos, machineName });
    expect(byMachineName.sessions.length).toBeGreaterThan(0);
    expect(byMachineName.sessions[0].session_id).toBe("bound-needs-2"); // bound needs_you first among builder matches
    expect(byMachineName.sessions.every((s) => s.machine_id === "builder")).toBe(true);

    const byMachineId = rankMentionSessions(sessions, "LAPTOP", { except: selfKey, todos, machineName });
    expect(byMachineId.sessions.length).toBeGreaterThan(0);
    expect(byMachineId.sessions[0].session_id).toBe("bound-work-1");
    expect(byMachineId.sessions.every((s) => s.machine_id === "laptop")).toBe(true);

    // Slot name & agent_name
    expect(rankMentionSessions(sessions, "release-gate", { except: selfKey, todos, machineName }).sessions.map((s) => s.session_id)).toEqual(["bound-needs-1"]);
    expect(rankMentionSessions(sessions, "worker-12", { except: selfKey, todos, machineName }).sessions.map((s) => s.session_id)).toEqual(["recent-12"]);
  });

  it("reveals finished/archived sessions when filter matches, keeping active matches ahead of finished ones", () => {
    const { selfKey, sessions, todos } = buildLargeFixture();

    const archivedOnly = rankMentionSessions(sessions, "archived", { except: selfKey, todos, machineName });
    expect(archivedOnly.sessions.map((s) => s.session_id)).toContain("archived-1");
    expect(archivedOnly.total).toBe(5);

    const finishedOnly = rankMentionSessions(sessions, "prototype", { except: selfKey, todos, machineName });
    expect(finishedOnly.sessions.map((s) => s.session_id)).toEqual(["done-work"]);

    // Mixed active + archived query ("alpha" matches 28 active + 4 archived = 32 -> capped at FILTER_SESSION_LIMIT = 20)
    const mixed = rankMentionSessions(sessions, "alpha", { except: selfKey, todos, machineName });
    expect(mixed.sessions).toHaveLength(FILTER_SESSION_LIMIT);
    expect(mixed.total).toBe(32);
    expect(mixed.remaining).toBe(32 - FILTER_SESSION_LIMIT);
    // All 20 shown are active (ranked ahead of the 4 archived ones)
    expect(mixed.sessions.every((s) => !s.archived)).toBe(true);
  });

  it("includes human-readable machine name in sessionDetail when resolver provides one", () => {
    const s = makeSession("s1", { machine_id: "builder", cwd: "/code/api", agent: "codex" });
    expect(sessionDetail(s)).toBe("Codex · api");
    expect(sessionDetail(s, machineName)).toBe("Codex · api · Build Server");
  });
});

describe("Composer @ mention picker component behavior", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeAll(() => loadPages());

  beforeEach(async () => {
    await initI18n("en");
    api.mockClear();
    localStorage.clear();
    Element.prototype.scrollIntoView ??= () => {};
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q.includes("fine"),
      media: q,
      addEventListener() {},
      removeEventListener() {},
    }));
    window.dispatchEvent(new PointerEvent("pointerdown", { pointerType: "mouse" }));
    reset();
    const { sessions, todos } = buildLargeFixture();
    applyCompleteSessions(sessions, [], { machines: MACHINES, todos });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    reset();
    vi.unstubAllGlobals();
  });

  const SOURCE: MentionSource = { self: "studio/main-chat", files: () => [], workspaces: true };

  const renderComposer = (props: Partial<React.ComponentProps<typeof Composer>> = {}) =>
    act(() =>
      root.render(
        <Composer
          draftKey="studio/main-chat"
          placeholder=""
          machineId="studio"
          mention={SOURCE}
          onSend={async () => true}
          {...props}
        />,
      ),
    );

  const box = () => composerField(host);
  const panel = () => host.querySelector<HTMLElement>('[data-composer-panel="at"]');
  const listbox = () => host.querySelector<HTMLElement>('[data-composer-panel="at"] [role="listbox"]');
  const options = () => [...host.querySelectorAll<HTMLButtonElement>('[data-composer-panel="at"] [role="option"]')];
  const sessionOptions = () => options().filter((o) => !o.hasAttribute("data-panel-action"));
  const moreHint = () => host.querySelector<HTMLElement>("[data-picker-more-hint]");

  async function type(text: string, optionsArg?: { append?: boolean; caret?: number }) {
    await act(async () => {
      changeComposerField(box(), text, optionsArg);
      await vi.dynamicImportSettled();
    });
    await act(async () => {});
  }

  const press = (k: string, init: KeyboardEventInit = {}) =>
    act(() => void box().dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init })));

  it.each([
    ["en", (n: number) => `${n} more — type to filter`],
    ["zh-Hans", (n: number) => `还有 ${n} 个，输入筛选`],
    ["ja", (n: number) => `ほか ${n} 件、入力して絞り込み`],
  ] as const)("renders ranked sessions, compact max-height classes, and localized overflow hint in %s", async (lang, expectedHint) => {
    await initI18n(lang);
    renderComposer();
    await type("@");

    expect(panel()).not.toBeNull();
    // Bounded compact height class (<= 40% of viewport / room above composer) and internal scroll
    const card = panel()!.firstElementChild as HTMLElement;
    expect(card.className).toContain("calc(var(--picker-room,670px)*0.4)");
    expect(card.className).toContain("calc(var(--kb-h)*0.4)");
    expect(listbox()!.className).toContain("overflow-y-auto");

    // Bound needs_you & bound working sessions appear first, archived/finished hidden
    const texts = sessionOptions().map((o) => o.textContent ?? "");
    expect(texts).toHaveLength(EMPTY_SESSION_LIMIT);
    expect(texts[0]).toContain("Confirm migration rollback");
    expect(texts[0]).toContain("Build Server");
    expect(texts[1]).toContain("Approve release checklist");
    expect(texts[2]).toContain("Audit cache benchmarks");
    expect(texts[3]).toContain("Fix popover overflow");
    expect(texts.join("|")).not.toContain("Archived legacy sync");
    expect(texts.join("|")).not.toContain("Done metrics export");

    // Non-selectable overflow hint row at the end
    expect(moreHint()?.textContent).toBe(expectedHint(42 - EMPTY_SESSION_LIMIT));
    expect(moreHint()?.getAttribute("role")).not.toBe("option");
  });

  it("shows overflow hint instead of empty message when all sessions are finished or archived", async () => {
    reset();
    applyCompleteSessions([
      makeSession("a1", { archived: true, title: "Old archived task" }),
      makeSession("a2", { status: "done", title: "Old finished task" }),
    ], [], { machines: MACHINES });
    renderComposer({ mention: { self: "studio/main-chat", files: () => [] }, machineId: undefined });
    await type("@");
    expect(sessionOptions()).toHaveLength(0);
    expect(moreHint()?.textContent).toBe(t("chat-composerpanel.more_type_to_filter", { count: 2 }));
    await type("@archived");
    expect(sessionOptions().map((o) => o.textContent)).toEqual([expect.stringContaining("Old archived task")]);
    expect(moreHint()).toBeNull();
  });

  it("wires listbox/option roles and updates aria-activedescendant with ArrowDown/ArrowUp, selecting via Enter and Tab while keeping focus", async () => {
    renderComposer();
    await type("@");

    const list = listbox()!;
    const input = box();
    expect(list.id).toBeTruthy();
    expect(input.getAttribute("aria-controls")).toBe(list.id);
    expect(input.getAttribute("aria-expanded")).toBe("true");
    expect(input.getAttribute("aria-haspopup")).toBe("listbox");

    const opts = options();
    expect(opts.length).toBeGreaterThan(2);
    expect(input.getAttribute("aria-activedescendant")).toBe(opts[0].id);
    expect(opts[0].getAttribute("aria-selected")).toBe("true");

    // ArrowDown moves highlight and aria-activedescendant
    press("ArrowDown");
    expect(input.getAttribute("aria-activedescendant")).toBe(opts[1].id);
    expect(opts[1].getAttribute("aria-selected")).toBe("true");
    expect(opts[0].getAttribute("aria-selected")).toBe("false");

    // ArrowUp moves back
    press("ArrowUp");
    expect(input.getAttribute("aria-activedescendant")).toBe(opts[0].id);

    // Filter to a session and select via Tab: inserts chip, closes popover, keeps focus in composer
    await type("@approve");
    expect(sessionOptions()).toHaveLength(1);
    const activeBeforeTab = options()[0];
    expect(box().getAttribute("aria-activedescendant")).toBe(activeBeforeTab.id);
    press("Tab");
    expect(panel()).toBeNull();
    expect(composerFieldText(host)).toBe("Approve release checklist ");
    expect(document.activeElement).toBe(box());
    expect(box().getAttribute("aria-activedescendant")).toBeNull();
    expect(box().getAttribute("aria-controls")).toBeNull();

    // Mention another agent and select via Enter: keeps focus in composer
    await type("@confirm", { append: true });
    expect(sessionOptions()).toHaveLength(1);
    press("Enter");
    expect(panel()).toBeNull();
    expect(composerFieldText(host)).toBe("Approve release checklist Confirm migration rollback ");
    expect(document.activeElement).toBe(box());
  });

  it("closes on every required path: outside click/tap, Esc, deleting @, sending, blurring, and switching conversation", async () => {
    const windowEsc = vi.fn();
    window.addEventListener("keydown", windowEsc);
    const onSend = vi.fn(async (_m: Outgoing) => true);
    renderComposer({ onSend });

    // 1. Click/tap outside (even on a non-focusable node that does not blur textarea)
    await type("@");
    expect(panel()).not.toBeNull();
    const outside = document.createElement("div");
    document.body.append(outside);
    act(() => void outside.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" })));
    expect(panel()).toBeNull();
    outside.remove();

    // 2. Esc closes, stops propagation to window, and keeps focus in composer
    await type("@app");
    expect(panel()).not.toBeNull();
    press("Escape");
    expect(panel()).toBeNull();
    expect(windowEsc).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(box());
    window.removeEventListener("keydown", windowEsc);

    // 3. Deleting the @ closes
    await type("@");
    expect(panel()).not.toBeNull();
    await type("");
    expect(panel()).toBeNull();

    // 4. Sending closes immediately (even while onSend is unresolved or fails)
    let resolveSend!: (ok: boolean) => void;
    const pendingSend = vi.fn(() => new Promise<boolean>((r) => { resolveSend = r; }));
    renderComposer({ onSend: pendingSend });
    await type("Check @");
    expect(panel()).not.toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    });
    expect(panel()).toBeNull();
    expect(pendingSend).toHaveBeenCalledOnce();
    await act(async () => { resolveSend(false); });
    // Restored draft after failed send stays closed
    expect(panel()).toBeNull();

    // 5. Blurring the composer closes
    await type("@");
    expect(panel()).not.toBeNull();
    act(() => box().blur());
    expect(panel()).toBeNull();

    // 6. Switching conversation closes even when the next conversation's draft ends in @
    await type("@");
    expect(panel()).not.toBeNull();
    localStorage.setItem("draft:studio/other-chat", "ping @");
    renderComposer({ draftKey: "studio/other-chat", mention: { ...SOURCE, self: "studio/other-chat" } });
    expect(panel()).toBeNull();
  });

  it("caps --picker-room strictly below the page header", async () => {
    const header = document.createElement("header");
    document.body.prepend(header);
    const origRect = Element.prototype.getBoundingClientRect;
    const origOffsetParent = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetParent");
    Object.defineProperty(HTMLElement.prototype, "offsetParent", {
      configurable: true,
      get() { return this.parentElement; },
    });
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === header) return new DOMRect(0, 0, 390, 56);
      if (this.parentElement === host) return new DOMRect(16, 700, 358, 96);
      return origRect.call(this);
    });
    try {
      renderComposer();
      await type("@");
      const card = panel()!.firstElementChild as HTMLElement;
      const room = parseFloat(card.style.getPropertyValue("--picker-room"));
      // composer top 700 - EDGE(8) - header bottom 56 - EDGE(8) = 628
      expect(room).toBe(628);
    } finally {
      if (origOffsetParent) Object.defineProperty(HTMLElement.prototype, "offsetParent", origOffsetParent);
      else delete (HTMLElement.prototype as { offsetParent?: unknown }).offsetParent;
      vi.restoreAllMocks();
      header.remove();
    }
  });
});
