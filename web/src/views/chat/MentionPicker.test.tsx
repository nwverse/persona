// @vitest-environment jsdom
// Composer @ mention picker (#29907): compact popover bounds, shared iOS/web ranking & filtering,
// hidden finished/archived sessions until matched, localized overflow hint, all close paths,
// keyboard navigation with focus retention, touch/desktop row layout, and ARIA combobox/live-region wiring.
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
import { stateName } from "../../lib/state-labels";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Machine, Session } from "../../lib/types";
import { Composer, type Outgoing } from "./Composer";
import type { MentionSource } from "./ComposerPanel";
import { changeComposerField, composerField, composerFieldText } from "./composer-test-field";

const MOCK_SKILLS = [
  { id: "sk-1", name: "review-pr", description: "Inspect pull request diffs for regressions", source: "project · .agents/skills" },
  { id: "sk-2", name: "write-tests", description: "Add targeted regression tests", source: "project · .agents/skills" },
  { id: "sk-3", name: "perf-audit", description: "Check bundle size and render timings", source: "user · ~/.skills" },
  { id: "sk-4", name: "release-notes", description: "Draft concise changelog entries", source: "user · ~/.skills" },
  { id: "sk-5", name: "db-check", description: "Verify migration safety", source: "user · ~/.skills" },
  { id: "sk-6", name: "a11y-scan", description: "Audit ARIA roles and keyboard traps", source: "user · ~/.skills" },
];

const api = vi.fn(async (path: string): Promise<unknown> => {
  if (path === "/workspaces") return { workspaces: [] };
  if (path.includes("/skills")) return { catalog_version: 1, complete: true, skills: MOCK_SKILLS };
  if (path.startsWith("/machines/")) return { path: "/workspace/app", entries: [{ name: "src", dir: true }, { name: "README.md", dir: false }] };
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
  it("ranks bound needs_you then bound working then recent, returns lead sessions, hides finished/archived, and counts remaining", () => {
    const { selfKey, sessions, todos } = buildLargeFixture();
    const res = rankMentionSessions(sessions, "", { except: selfKey, todos, machineName });

    // 42 non-assistant mentionable sessions: 32 active + 10 finished/archived
    expect(res.total).toBe(42);
    expect(res.sessions).toHaveLength(EMPTY_SESSION_LIMIT);
    expect(res.remaining).toBe(42 - EMPTY_SESSION_LIMIT);

    // Lead sessions: bound needs_you then bound working (newest first within tier)
    expect(res.lead.map((s) => s.session_id)).toEqual([
      "bound-needs-2",
      "bound-needs-1",
      "bound-work-2",
      "bound-work-1",
    ]);
    // First four match lead; remaining slots: most recent active unbound sessions
    expect(res.sessions.slice(0, 4).map((s) => s.session_id)).toEqual(res.lead.map((s) => s.session_id));
    expect(res.sessions.slice(4).map((s) => s.session_id)).toEqual(["recent-01", "recent-02", "recent-03", "recent-04"]);
    // None of the finished/archived sessions appear on empty query
    for (const s of res.sessions) {
      expect(isMentionSessionFinished(s, new Set(["t-closed"]))).toBe(false);
    }
  });

  it("filters case-, width-, and accent-insensitively by title, machine name/id, and slot/agent/task name", () => {
    const { selfKey, sessions, todos } = buildLargeFixture();
    const extra: Session[] = [
      ...sessions,
      makeSession("cafe-task", { machine_id: "studio", title: "Café menu redesign", updated_at: agoIso(3) }),
      makeSession("kana-task", { machine_id: "laptop", title: "カタカナ設定を整理", updated_at: agoIso(3) }),
      makeSession("voiced-kana", { machine_id: "laptop", title: "ガジェット同期", updated_at: agoIso(3) }),
    ];

    // Full-width uppercase, diacritics, and half-width / dakuten kana folding (matching iOS MentionRows.folded)
    expect(foldSearch("ＡＰＰＲＯＶＥ")).toBe("approve");
    expect(foldSearch("Café")).toBe("cafe");
    expect(foldSearch("résumé")).toBe("resume");
    expect(foldSearch("ｶﾀｶﾅ")).toBe(foldSearch("カタカナ"));
    expect(foldSearch("ｶﾞ")).toBe(foldSearch("カ"));
    expect(foldSearch("한글")).toBe("한글");

    const byTitle = rankMentionSessions(extra, "ＡＰＰＲＯＶＥ", { except: selfKey, todos, machineName });
    expect(byTitle.sessions.map((s) => s.session_id)).toEqual(["bound-needs-1"]);

    const byAccent = rankMentionSessions(extra, "cafe", { except: selfKey, todos, machineName });
    expect(byAccent.sessions.map((s) => s.session_id)).toEqual(["cafe-task"]);

    const byHalfWidthKana = rankMentionSessions(extra, "ｶﾀｶﾅ", { except: selfKey, todos, machineName });
    expect(byHalfWidthKana.sessions.map((s) => s.session_id)).toEqual(["kana-task"]);

    const byDakutenFold = rankMentionSessions(extra, "カシェット", { except: selfKey, todos, machineName });
    expect(byDakutenFold.sessions.map((s) => s.session_id)).toEqual(["voiced-kana"]);

    // Machine display name ("Build Server", full-width) and machine ID ("builder")
    const byMachineName = rankMentionSessions(extra, "Ｂｕｉｌｄ　Ｓｅｒｖｅｒ", { except: selfKey, todos, machineName });
    expect(byMachineName.sessions.length).toBeGreaterThan(0);
    expect(byMachineName.sessions[0].session_id).toBe("bound-needs-2"); // bound needs_you first among builder matches
    expect(byMachineName.sessions.every((s) => s.machine_id === "builder")).toBe(true);

    const byMachineId = rankMentionSessions(extra, "LAPTOP", { except: selfKey, todos, machineName });
    expect(byMachineId.sessions.length).toBeGreaterThan(0);
    expect(byMachineId.sessions[0].session_id).toBe("bound-work-1");
    expect(byMachineId.sessions.every((s) => s.machine_id === "laptop")).toBe(true);

    // Slot name & agent_name
    expect(rankMentionSessions(extra, "release-gate", { except: selfKey, todos, machineName }).sessions.map((s) => s.session_id)).toEqual(["bound-needs-1"]);
    expect(rankMentionSessions(extra, "worker-12", { except: selfKey, todos, machineName }).sessions.map((s) => s.session_id)).toEqual(["recent-12"]);
  });

  it("restricts the prefix boost to titles rather than machine names (N7, iOS parity)", () => {
    const list: Session[] = [
      makeSession("on-builder", { machine_id: "builder", title: "Audit nightly tests", updated_at: agoIso(1) }),
      makeSession("title-prefix", { machine_id: "studio", title: "Build release tarball", updated_at: agoIso(30) }),
    ];
    const ranked = rankMentionSessions(list, "build", { machineName });
    expect(ranked.sessions.map((s) => s.session_id)).toEqual(["title-prefix", "on-builder"]);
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

  it("formats sessionDetail as computer · folder when a machine name is known (S1, iOS parity), falling back to runtime · folder", () => {
    const s = makeSession("s1", { machine_id: "builder", cwd: "/code/api", agent: "codex" });
    expect(sessionDetail(s)).toBe("Codex · api");
    expect(sessionDetail(s, machineName)).toBe("Build Server · api");
    expect(sessionDetail(makeSession("s2", { machine_id: "builder", cwd: "/", agent: "codex" }), machineName)).toBe("Build Server · Codex");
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
    vi.useRealTimers();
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
  const plusPanel = () => host.querySelector<HTMLElement>('[data-composer-panel="plus"]');
  const listbox = () => host.querySelector<HTMLElement>('[data-composer-panel="at"] [role="listbox"]');
  const options = () => [...host.querySelectorAll<HTMLButtonElement>('[data-composer-panel="at"] [role="option"]')];
  const sessionOptions = () => options().filter((o) => !o.hasAttribute("data-panel-action") && !o.textContent?.includes("review-pr"));
  const moreHint = () => host.querySelector<HTMLElement>("[data-picker-more-hint]");
  const liveRegion = () => host.querySelector<HTMLElement>("[data-mention-live]");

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
    ["en", (n: number) => `${n} more — type to filter`, (n: number) => `${n} more — keep typing to narrow`],
    ["zh-Hans", (n: number) => `还有 ${n} 个，输入筛选`, (n: number) => `还有 ${n} 个，继续输入缩小范围`],
    ["ja", (n: number) => `ほか ${n} 件、入力して絞り込み`, (n: number) => `ほか ${n} 件、さらに絞り込むには続けて入力`],
  ] as const)("puts bound active Agents first ahead of actions/skills/files, keeps compact bounds, and localizes hints in %s", async (lang, expectedEmptyHint, expectedFilteredHint) => {
    await initI18n(lang);
    const sourceWithSkillsAndFiles: MentionSource = {
      self: "studio/main-chat",
      cwd: "/workspace/app",
      files: () => ["/workspace/app/index.ts"],
      workspaces: true,
      skills: { manager: "mgr", session: "main-chat", launcher: "claude", environment: "default" },
    };
    renderComposer({ mention: sourceWithSkillsAndFiles, planMode: { on: false, toggle: vi.fn() } });
    await type("@");
    await vi.waitFor(() => {
      expect(options().some((o) => o.textContent?.includes("review-pr"))).toBe(true);
    });

    expect(panel()).not.toBeNull();
    // Bounded compact height class (<= 40% of viewport / room above composer) and internal scroll
    const card = panel()!.firstElementChild as HTMLElement;
    expect(card.className).toContain("calc(var(--picker-room,670px)*0.4)");
    expect(card.className).toContain("calc(var(--kb-h)*0.4)");
    expect(listbox()!.className).toContain("overflow-y-auto");

    // B2: Bound needs_you & bound working sessions appear at the VERY TOP (indices 0..3), BEFORE actions, skills, and files!
    const allTexts = options().map((o) => o.textContent ?? "");
    expect(allTexts[0]).toContain("Confirm migration rollback");
    expect(allTexts[0]).toContain("Build Server · bound-needs-2");
    expect(allTexts[1]).toContain("Approve release checklist");
    expect(allTexts[2]).toContain("Audit cache benchmarks");
    expect(allTexts[3]).toContain("Fix popover overflow");
    // Actions, skills, and files follow the lead bound sessions
    const addIndex = options().findIndex((o) => o.getAttribute("data-panel-action") === "attach");
    const skillIndex = allTexts.findIndex((txt) => txt.includes("review-pr"));
    const fileIndex = allTexts.findIndex((txt) => txt.includes("index.ts"));
    expect(addIndex).toBe(4);
    expect(skillIndex).toBeGreaterThan(addIndex);
    expect(fileIndex).toBeGreaterThan(skillIndex);
    expect(allTexts.join("|")).not.toContain("Archived legacy sync");
    expect(allTexts.join("|")).not.toContain("Done metrics export");

    // S1: Row uses touch 2-line stacking inside h-11 and fine-pointer 40% meta cap
    const firstRow = options()[0];
    expect(firstRow.className).toContain("[@media(pointer:coarse)]:h-11");
    expect(firstRow.innerHTML).toContain("[@media(pointer:coarse)]:flex-col");
    expect(firstRow.innerHTML).toContain("max-w-[min(240px,40%)]");

    // S4: Session option aria-label speaks title, localized state, and secondary label
    expect(firstRow.getAttribute("aria-label")).toBe(`Confirm migration rollback, ${stateName("needs_you")}, Build Server · bound-needs-2`);
    expect(options()[2].getAttribute("aria-label")).toBe(`Audit cache benchmarks, ${stateName("working")}, Studio Desktop · bound-work-2`);

    // B1: Even with 6 skills loaded, NO hidden 8rem detail card is reserved in @ mode while a non-skill row is active
    expect(panel()!.querySelector("[data-picker-detail]")).toBeNull();
    expect(panel()!.innerHTML).not.toContain("height: 8rem");
    expect(panel()!.innerHTML).not.toContain("visibility: hidden");

    // Non-selectable plain-text overflow hint counts omitted sessions only (N6) and has no role="status" (S4)
    expect(moreHint()?.textContent).toBe(expectedEmptyHint(42 - EMPTY_SESSION_LIMIT));
    expect(moreHint()?.getAttribute("role")).toBeNull();

    // When filtering matches more than FILTER_SESSION_LIMIT (20 of 32 "alpha" matches), footer uses keep-typing wording
    await type("@alpha");
    expect(moreHint()?.textContent).toBe(expectedFilteredHint(32 - FILTER_SESSION_LIMIT));
  });

  it("B1: renders skill detail in @ mode only when a skill row is focused on phone width, keeping a shrinking detail card and listbox floor", async () => {
    const origWidth = window.innerWidth;
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 390 });
    try {
      const sourceWithSkills: MentionSource = {
        self: "studio/main-chat",
        files: () => [],
        skills: { manager: "mgr", session: "main-chat", launcher: "claude", environment: "default" },
      };
      renderComposer({ mention: sourceWithSkills });
      await type("@");
      await vi.waitFor(() => {
        expect(options().some((o) => o.textContent?.includes("review-pr"))).toBe(true);
      });

      // Active row 0 is a bound Agent -> zero detail card rendered (no hidden 8rem reservation)
      expect(panel()!.querySelector("[data-picker-detail]")).toBeNull();
      expect(listbox()!.className).toContain("min-h-0");

      // Move to the first skill row -> inside detail card renders without fixed 8rem height, shrinks, and listbox gets floor
      const skillIndex = options().findIndex((o) => o.textContent?.includes("review-pr"));
      expect(skillIndex).toBeGreaterThan(0);
      for (let i = 0; i < skillIndex; i++) press("ArrowDown");

      const detail = panel()!.querySelector<HTMLElement>("[data-picker-detail]");
      expect(detail).not.toBeNull();
      expect(detail!.textContent).toContain("Inspect pull request diffs");
      expect(detail!.className).toContain("shrink");
      expect(detail!.className).not.toContain("shrink-0");
      expect(detail!.style.height).toBe("");
      expect(listbox()!.className).toContain("min-h-[4.5rem]");
    } finally {
      Object.defineProperty(window, "innerWidth", { configurable: true, value: origWidth });
    }
  });

  it("S5: keeps the + panel unchanged (3 sessions, Add actions first, no overflow hint footer)", async () => {
    renderComposer();
    await act(async () => {
      host.querySelector<HTMLButtonElement>("button[data-composer-plus]")!.click();
      await vi.dynamicImportSettled();
    });
    await act(async () => {});

    expect(plusPanel()).not.toBeNull();
    const plusOpts = [...plusPanel()!.querySelectorAll<HTMLButtonElement>('[role="option"]')];
    expect(plusOpts[0].getAttribute("data-panel-action")).toBe("attach");
    const plusSessions = plusOpts.filter((o) => !o.hasAttribute("data-panel-action"));
    expect(plusSessions).toHaveLength(3);
    expect(plusPanel()!.querySelector("[data-picker-more-hint]")).toBeNull();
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

  it("wires combobox/listbox/group/option ARIA on both textarea and InlineMentionInput (M17), tabIndex=-1, keyboard selection, and debounced live announcements (S4)", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    renderComposer();

    // Closed combobox exposes role="combobox", aria-expanded="false", and persistent empty polite live region
    const initialInput = box();
    expect(initialInput.getAttribute("role")).toBe("combobox");
    expect(initialInput.getAttribute("aria-haspopup")).toBe("listbox");
    expect(initialInput.getAttribute("aria-autocomplete")).toBe("list");
    expect(initialInput.getAttribute("aria-expanded")).toBe("false");
    expect(initialInput.getAttribute("aria-controls")).toBeNull();
    expect(liveRegion()).not.toBeNull();
    expect(liveRegion()!.getAttribute("aria-live")).toBe("polite");
    expect(liveRegion()!.getAttribute("aria-atomic")).toBe("true");
    expect(liveRegion()!.textContent).toBe("");

    await type("@");
    const list = listbox()!;
    const input = box();
    expect(list.id).toBeTruthy();
    expect(input.getAttribute("aria-controls")).toBe(list.id);
    expect(input.getAttribute("aria-expanded")).toBe("true");

    // N4: Groups wrap sections with role="group" + aria-labelledby, options have tabIndex=-1
    const groups = [...list.querySelectorAll<HTMLElement>('[role="group"]')];
    expect(groups.length).toBeGreaterThan(0);
    for (const grp of groups) {
      const labelId = grp.getAttribute("aria-labelledby");
      expect(labelId).toBeTruthy();
      expect(grp.querySelector(`[id="${labelId}"][data-picker-group]`)).not.toBeNull();
    }
    const opts = options();
    expect(opts.length).toBeGreaterThan(2);
    expect(opts.every((o) => o.tabIndex === -1)).toBe(true);
    expect(input.getAttribute("aria-activedescendant")).toBe(opts[0].id);
    expect(opts[0].getAttribute("aria-selected")).toBe("true");

    // S4: Live region announces immediately once on open
    const openedAnnouncement = liveRegion()!.textContent;
    expect(openedAnnouncement).toBe(t("chat-composerpanel.announce_shown_more", { shown: opts.length, more: 42 - EMPTY_SESSION_LIMIT }));

    // ArrowDown / ArrowUp move highlight & aria-activedescendant without changing live region
    press("ArrowDown");
    expect(input.getAttribute("aria-activedescendant")).toBe(opts[1].id);
    expect(opts[1].getAttribute("aria-selected")).toBe("true");
    expect(opts[0].getAttribute("aria-selected")).toBe("false");
    expect(liveRegion()!.textContent).toBe(openedAnnouncement);

    press("ArrowUp");
    expect(input.getAttribute("aria-activedescendant")).toBe(opts[0].id);

    // Debounced live region waits for typing pause before updating count
    await type("@app");
    expect(liveRegion()!.textContent).toBe(openedAnnouncement);
    await type("@approve");
    expect(liveRegion()!.textContent).toBe(openedAnnouncement);
    act(() => { vi.advanceTimersByTime(320); });
    expect(liveRegion()!.textContent).toBe(t("chat-composerpanel.announce_shown", { shown: 1 }));

    // Select via Tab: inserts inline chip (swapping to InlineMentionInput), closes popover, clears live region, keeps focus
    const activeBeforeTab = options()[0];
    expect(box().getAttribute("aria-activedescendant")).toBe(activeBeforeTab.id);
    press("Tab");
    expect(panel()).toBeNull();
    expect(composerFieldText(host)).toBe("Approve release checklist ");
    expect(document.activeElement).toBe(box());
    expect(box().getAttribute("aria-expanded")).toBe("false");
    expect(box().getAttribute("aria-activedescendant")).toBeNull();
    expect(box().getAttribute("aria-controls")).toBeNull();
    expect(liveRegion()!.textContent).toBe("");

    // M17: InlineMentionInput (contenteditable div) forwards combobox ARIA + aria-activedescendant
    expect(box()).toBeInstanceOf(HTMLDivElement);
    expect(box().getAttribute("contenteditable")).toBe("true");
    await type("@confirm", { append: true });
    expect(box().getAttribute("role")).toBe("combobox");
    expect(box().getAttribute("aria-expanded")).toBe("true");
    expect(box().getAttribute("aria-controls")).toBe(listbox()!.id);
    expect(box().getAttribute("aria-activedescendant")).toBe(options()[0].id);

    // Select via Enter: keeps focus in InlineMentionInput and clears ARIA active state
    press("Enter");
    expect(panel()).toBeNull();
    expect(composerFieldText(host)).toBe("Approve release checklist Confirm migration rollback ");
    expect(document.activeElement).toBe(box());
    expect(box().getAttribute("aria-expanded")).toBe("false");
    expect(box().getAttribute("aria-activedescendant")).toBeNull();
  });

  it("closes on every required path: outside click/tap, Esc, deleting @, sending, blurring (including panel blur M15/M16), and switching conversation (kills M3/M4/M5)", async () => {
    const windowEsc = vi.fn();
    window.addEventListener("keydown", windowEsc);
    const onSend = vi.fn(async (_m: Outgoing) => true);
    const onFocusChange = vi.fn();
    renderComposer({ onSend, onFocusChange });

    // 1. Click/tap outside (even on a non-focusable node that does not blur textarea)
    await type("@");
    expect(panel()).not.toBeNull();
    const outside = document.createElement("div");
    document.body.append(outside);
    act(() => void outside.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" })));
    expect(panel()).toBeNull();
    outside.remove();

    // 2. Esc closes from composer (and from inside panel, N8), stops propagation to window, and keeps focus in composer
    await type("@appr");
    expect(panel()).not.toBeNull();
    press("Escape");
    expect(panel()).toBeNull();
    expect(windowEsc).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(box());

    await type("@ap");
    expect(panel()).not.toBeNull();
    act(() => {
      panel()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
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
    renderComposer({ onSend: pendingSend, onFocusChange });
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

    // 5a. Blurring the composer outside closes
    await type("@");
    expect(panel()).not.toBeNull();
    act(() => box().blur());
    expect(panel()).toBeNull();

    // 5b. M16 + M15 + N5: Focus moving from composer into an @ panel option keeps panel open;
    // blurring out of the @ panel closes it AND notifies onFocusChange(false)
    const outsideBtn = document.createElement("button");
    document.body.append(outsideBtn);
    try {
      await type("@");
      expect(panel()).not.toBeNull();
      onFocusChange.mockClear();
      const firstOpt = options()[0];
      act(() => {
        box().dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: firstOpt }));
        firstOpt.focus();
      });
      // M16: composer onBlur early return keeps panel open when focus enters @ panel
      expect(panel()).not.toBeNull();
      expect(onFocusChange).not.toHaveBeenCalledWith(false);

      // M15 + N5: focus leaving the @ panel to outside closes it and notifies onFocusChange(false)
      act(() => {
        firstOpt.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: outsideBtn }));
        outsideBtn.focus();
      });
      expect(panel()).toBeNull();
      expect(onFocusChange).toHaveBeenCalledWith(false);
    } finally {
      outsideBtn.remove();
    }

    // 6. Switching conversation closes immediately (M4: shownKey gate prevents rendering new source with old draft)
    // and stays closed even when caret moves to the end of a stored draft ending in "@" (M3/M5)
    await type("hi @");
    expect(panel()).not.toBeNull();
    localStorage.setItem("draft:studio/other-chat", "ping @");
    const otherFiles = vi.fn(() => []);
    renderComposer({
      draftKey: "studio/other-chat",
      mention: { self: "studio/other-chat", files: otherFiles },
      onSend,
      onFocusChange,
    });
    // M4: MentionPanel must not mount for the new conversation during the switch render
    expect(otherFiles).not.toHaveBeenCalled();
    expect(panel()).toBeNull();

    // M3/M5: Moving the caret to the end of "ping @" in the switched conversation keeps the panel dismissed
    const switchedField = box() as HTMLTextAreaElement;
    expect(switchedField.value).toBe("ping @");
    act(() => {
      switchedField.focus();
      switchedField.setSelectionRange(switchedField.value.length, switchedField.value.length);
      switchedField.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      switchedField.dispatchEvent(new Event("select", { bubbles: true }));
    });
    expect(panel()).toBeNull();
  });

  it("caps --picker-room strictly below the pane's [data-chat-header] (N2)", async () => {
    const unrelatedHeader = document.createElement("header");
    const chatHeader = document.createElement("header");
    chatHeader.setAttribute("data-chat-header", "");
    document.body.prepend(unrelatedHeader);
    host.prepend(chatHeader);
    const paneWrapper = document.createElement("div");
    host.append(paneWrapper);
    const paneRoot = createRoot(paneWrapper);

    const origRect = Element.prototype.getBoundingClientRect;
    const origOffsetParent = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetParent");
    Object.defineProperty(HTMLElement.prototype, "offsetParent", {
      configurable: true,
      get() { return this.parentElement; },
    });
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === unrelatedHeader) return new DOMRect(0, 0, 390, 200);
      if (this === chatHeader) return new DOMRect(0, 0, 390, 56);
      if (this.parentElement === paneWrapper) return new DOMRect(16, 700, 358, 96);
      return origRect.call(this);
    });
    try {
      act(() =>
        paneRoot.render(
          <Composer draftKey="studio/main-chat" placeholder="" machineId="studio" mention={SOURCE} onSend={async () => true} />,
        ),
      );
      await act(async () => {
        changeComposerField(composerField(paneWrapper), "@");
        await vi.dynamicImportSettled();
      });
      await act(async () => {});
      const card = paneWrapper.querySelector<HTMLElement>('[data-composer-panel="at"]')!.firstElementChild as HTMLElement;
      const room = parseFloat(card.style.getPropertyValue("--picker-room"));
      // Uses pane's [data-chat-header] bottom 56 (not unrelatedHeader bottom 200): 700 - EDGE(8) - 56 - EDGE(8) = 628
      expect(room).toBe(628);
    } finally {
      act(() => paneRoot.unmount());
      paneWrapper.remove();
      chatHeader.remove();
      unrelatedHeader.remove();
      if (origOffsetParent) Object.defineProperty(HTMLElement.prototype, "offsetParent", origOffsetParent);
      else delete (HTMLElement.prototype as { offsetParent?: unknown }).offsetParent;
      vi.restoreAllMocks();
    }
  });
});
