// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { defineModule, moduleFeature } from "../../core/module-flags";
import { connectModuleHub, MODULES_FEATURE, registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches } from "../../core/module-switch";
import { clearTaskCache } from "../../features/tasks";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { applyCompleteSessions, getState, reset, subscribe } from "../../lib/store";
import { todoReadsChanged } from "../../lib/todo-read-changes";
import { TasksBasicPage } from "./TasksBasicPage";
import { resetTasksRailCollapsedForTest } from "./tasks-split-layout";
import { chooseTasksViewMode, TASKS_VIEW_KEY, TasksViewSwitcher } from "./TasksViewSwitcher";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));
const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
  }
};

const SPLIT_ACTIVE = [
  { id: "req_1", manager: "assistant", title: "Ship graph", phase: "working", updated_at: "2026-12-01T10:00:00Z", created_at: "2026-12-01T09:00:00Z", planning: { notes: "", after: [], agents: [], prerequisite_blockers: [], require_accepted_after: false, dependencies_complete: true } },
  { id: "piece_1", manager: "assistant", title: "Build DAG", phase: "working", part_of: "req_1", updated_at: "2026-12-01T10:01:00Z", created_at: "2026-12-01T09:01:00Z", planning: { notes: "", after: [], agents: [], prerequisite_blockers: [], require_accepted_after: false, dependencies_complete: true } },
  { id: "piece_2", manager: "assistant", title: "Verify UI", phase: "idle", part_of: "req_1", updated_at: "2026-12-01T10:02:00Z", created_at: "2026-12-01T09:02:00Z", planning: { notes: "", after: ["piece_1"], agents: [], prerequisite_blockers: ["piece_1"], require_accepted_after: false, dependencies_complete: true } },
];
const PLAIN_ACTIVE = [
  { id: "solo_1", manager: "assistant", title: "Solo task", phase: "idle", updated_at: "2026-12-01T10:00:00Z", created_at: "2026-12-01T09:00:00Z" },
];

let host: HTMLDivElement;
let root: Root;
let requests: string[];
let activeList: unknown[];

function stubFetch() {
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
    const url = String(input);
    requests.push(url);
    if (url.includes("/api/v1/modules/task-workspace/board")) return json({ status_groups: [], direction_groups: [], project_groups: [], pending_decisions: [], counts: { open: 0, done: 0, cancelled: 0 } });
    if (url.includes("/api/v1/modules/task-workspace/directions")) return json({ directions: [] });
    if (url.includes("/api/v1/modules/task-workspace/repositories")) return json({ repositories: [] });
    if (url.includes("/api/v1/modules/task-workspace/write-conflicts")) return json({ conflicts: [] });
    if (url.includes("/api/v1/tasks/piece_1/timeline")) return json({ events: [] });
    if (url.includes("/api/v1/tasks/piece_1")) return json({ task: { ...SPLIT_ACTIVE[1], notes: "", quiet: false, agents: [] }, criteria: [], rounds: [], decisions: [], links: [], gates: [], handoffs: [] });
    if (url.includes("/api/v1/tasks") && url.includes("filter=closed")) return json({ tasks: [], counts: { open: activeList.length, closed: 0, needs_you: 0 } });
    if (url.includes("/api/v1/tasks")) return json({ tasks: activeList, counts: { open: activeList.length, closed: 0, needs_you: 0 } });
    if (url.includes("/api/v1/sessions")) return json({ sessions: [] });
    return json({});
  }));
}

function enableWorkspace() {
  connectModuleHub(getState, subscribe);
  registerModule(defineModule({
    id: "task-workspace",
    feature: moduleFeature("task-workspace"),
    title: () => "Workspace",
    description: () => "",
    tasksSlots: ["tasks.page"],
    load: async () => ({
      tasks: {
        "tasks.page": ({ onSwitchToBasic }) => (
          <TasksViewSwitcher
            mode="workspace"
            onChange={(next) => {
              if (next === "basic") onSwitchToBasic();
              else if (next === "request") chooseTasksViewMode("request");
            }}
          />
        ),
      },
    }),
  }));
  Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "tasks_contracts_v1", "tasks_write_routes_v1", "module.task-workspace"] });
}

function renderPage(selectedId?: string) {
  act(() => root.render(<TasksBasicPage selectedId={selectedId} />));
}

beforeEach(() => {
  localStorage.clear();
  forgetModuleSwitches();
  resetModulesForTest();
  clearTaskCache();
  resetManagerChoice();
  resetRoster();
  reset();
  resetTasksRailCollapsedForTest();
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Assistant", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true }] } as never);
  history.replaceState(null, "", "/tasks");
  requests = [];
  activeList = SPLIT_ACTIVE;
  stubFetch();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetModulesForTest();
  clearTaskCache();
  localStorage.clear();
  forgetModuleSwitches();
  vi.unstubAllGlobals();
});

describe("Tasks By request view", () => {
  it("isolates planning reads to By request and never calls /api/v1/todos", async () => {
    enableWorkspace();
    renderPage();
    await flush();
    expect(requests.some((u) => u.includes("/api/v1/todos"))).toBe(false);
    expect(requests.some((u) => u.includes("planning"))).toBe(false);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-switch-basic"]')?.click());
    await flush();
    expect(requests.some((u) => u.includes("/api/v1/todos"))).toBe(false);
    expect(requests.some((u) => u.includes("planning"))).toBe(false);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tasks-switch-request"]')?.click());
    await flush();
    expect(host.querySelector('[data-testid="tasks-request-page"]')).toBeTruthy();
    expect(requests.some((u) => u.includes("/api/v1/tasks") && u.includes("include=owner_rows%2Cplanning"))).toBe(true);
    expect(requests.some((u) => u.includes("/api/v1/todos"))).toBe(false);
  });

  it("keeps By request permanently visible, cycles Workspace <-> List <-> By request via arrows, and stays on By request with empty state", async () => {
    activeList = PLAIN_ACTIVE;
    enableWorkspace();
    renderPage();
    await flush();
    expect(host.querySelector('[data-testid="tasks-switch-request"]')).toBeTruthy();

    const wsBtn = host.querySelector<HTMLButtonElement>('[data-testid="tasks-switch-workspace"]')!;
    act(() => wsBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true })));
    await flush();
    expect(localStorage.getItem(TASKS_VIEW_KEY)).toBe("basic");

    const listBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-switch-basic"]')!;
    act(() => listBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true })));
    await flush();
    expect(localStorage.getItem(TASKS_VIEW_KEY)).toBe("request");
    expect(host.querySelector('[data-testid="tasks-request-page"]')).toBeTruthy();

    // When tasks become empty, stay in By request without auto-fallback and show the empty state.
    activeList = [];
    act(() => { todoReadsChanged(); });
    await flush();
    expect(localStorage.getItem(TASKS_VIEW_KEY)).toBe("request");
    expect(host.querySelector('[data-testid="tasks-request-page"]')).toBeTruthy();
    expect(host.querySelector("[data-graph-empty]")).toBeTruthy();

    const reqBtn = host.querySelector<HTMLButtonElement>('[data-testid="tasks-switch-request"]')!;
    act(() => reqBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })));
    await flush();
    expect(localStorage.getItem(TASKS_VIEW_KEY)).toBe("basic");
  });

  it("shows full-width DAG unselected, opens/closes side-by-side detail, and opens subagent session without selecting task", async () => {
    enableWorkspace();
    localStorage.setItem(TASKS_VIEW_KEY, "request");
    applyCompleteSessions([{
      machine_id: "mac", session_id: "s_lead", manager: "assistant", title: "Lead Agent", agent: "claude",
      state: "working", status: "working", todo: { id: "piece_1", title: "Build DAG" },
      subagents: [{ id: "sub1", description: "Check DAG", running: true }],
    } as never]);

    renderPage();
    await flush();
    expect(host.querySelector(".tasks-core-detail-host")).toBeNull();
    expect(host.querySelector('[data-node="todo:piece_1"]')).toBeTruthy();

    // Clicking subagent row navigates to <parent>@<subId> without selecting task detail.
    const subBtn = host.querySelector<HTMLButtonElement>('[data-tree-role="subagent"]');
    expect(subBtn).toBeTruthy();
    act(() => subBtn!.click());
    expect(decodeURIComponent(window.location.pathname)).toContain("s_lead@sub1");
    expect(host.querySelector(".tasks-core-detail-host")).toBeNull();

    // Clicking piece card selects task and renders side-by-side detail with data-request-detail="true".
    act(() => host.querySelector<HTMLButtonElement>('[data-node="todo:piece_1"]')?.click());
    expect(window.location.pathname).toBe("/tasks/piece_1");
    renderPage("piece_1");
    await flush();
    expect(host.querySelector('.tasks-core-detail-host[data-request-detail="true"]')).toBeTruthy();

    // Clicking selected card again closes detail back to /tasks.
    act(() => host.querySelector<HTMLButtonElement>('[data-node="todo:piece_1"]')?.click());
    expect(window.location.pathname).toBe("/tasks");
  });

  it("preserves unmodified Core flat list header without view switcher when task-workspace module is disabled", async () => {
    localStorage.setItem(TASKS_VIEW_KEY, "request");
    renderPage();
    await flush();
    expect(host.querySelector('[data-testid="tasks-view-switcher"]')).toBeNull();
    expect(host.querySelector('[data-testid="tasks-basic-page"]')).toBeTruthy();
    expect(host.querySelector('[data-testid="tasks-request-page"]')).toBeNull();
    expect(localStorage.getItem(TASKS_VIEW_KEY)).toBe("request");
  });
});
