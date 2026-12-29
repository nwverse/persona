// @vitest-environment jsdom
// The optional Steps section of task detail (#49376): hidden until Interface layout shows it, it draws the lead Agent's
// checklist with the rows of an opened In progress row (#24551), in both layouts of the page.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
});

const placements = vi.hoisted(() => ({ value: undefined as PublicPlacements | undefined }));
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placements.value,
}));

import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { initI18n } from "../../i18n";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { PlanStep, Session } from "../../lib/types";
import { uIPlacementID, uIPlacementRegionID, uIPlacementScope, type UIPlacementVisibility } from "../../lib/ui-placements-wire";
import { RowStepsBody } from "../assistant/RowSteps";
import { TaskDetailView } from "./TaskDetailView";
import { TASKS_AGENT_STEPS, TASKS_DETAIL_TOOLBAR_REGION } from "./tasks-detail-toolbar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-05T00:00:00Z";
const STEPS: PlanStep[] = [
  { text: "Read the brief", status: "done" },
  { text: "Draft the notes", status: "in_progress" },
  { text: "Ask for a review", status: "pending" },
  { text: "Translate the notes", status: "skipped" },
  { text: "Run the link check", status: "failed" },
];
const plan = (items: PlanStep[] | undefined) => ({ done: 1, total: 5, current: "Drafting the notes", ...(items ? { items } : {}) });
const session = (over: Partial<Session> = {}): Session => ({
  machine_id: "m1", session_id: "s1", title: "Release notes", cwd: "/code", status: "working", state: "working", updated_at: AT, plan: plan(STEPS), ...over,
});
const show = (visibility: UIPlacementVisibility) => {
  placements.value = {
    effective: [{
      region_id: uIPlacementRegionID(TASKS_DETAIL_TOOLBAR_REGION), scope: uIPlacementScope("web:regular"),
      entries: [{ id: uIPlacementID(TASKS_AGENT_STEPS), visibility, binding: { hosts: ["web"] } }],
    }],
  } as unknown as PublicPlacements;
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  reset();
  clearTaskCache();
  settleRosterDefault();
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true }] });
  placements.value = undefined;
  host = document.createElement("div");
  document.body.append(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  clearTaskCache();
  reset();
  vi.unstubAllGlobals();
});

async function render(tabbed: boolean, live: Session | undefined, over: Partial<TaskDetailsResponse["task"]> = {}) {
  applyCompleteSessions(live ? [live] : [], [], {
    assistant: { manager: "assistant", machine_id: "m1", conversations: [], task_detail_tabs: tabbed },
  });
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, location.origin);
    if (url.pathname === "/api/v1/tasks/todo_s") {
      const detail: TaskDetailsResponse = {
        task: {
          id: taskID("todo_s"), manager: taskManagerID("assistant"), title: "Prepare the release notes", notes: "", phase: "working",
          created_at: AT, updated_at: AT, done_at: null, quiet: false, agents: [{ machine_id: "m1", session_id: "s1", linked_at: AT }], ...over,
        },
        criteria: [{ id: "c1", todo_id: "todo_s", text: "The notes name every change", state: "pending" } as never],
        rounds: [], decisions: [], links: [], gates: [], handoffs: [],
      };
      return Response.json(detail);
    }
    if (url.pathname === "/api/v1/tasks/todo_s/timeline") return Response.json({ id: "todo_s", manager: "assistant", events: [] });
    return Response.json({});
  }));
  root = createRoot(host);
  await act(async () => root.render(<TaskDetailView taskId="todo_s" manager="assistant" canWrite />));
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
  expect(host.textContent).toContain("Prepare the release notes");
}

const section = () => host.querySelector<HTMLElement>('[data-testid="task-agent-steps"]');
const rows = (from: ParentNode) => [...from.querySelectorAll("[data-overview-plan-step]")];

/** The rows an opened In progress row draws for the same checklist. */
async function inProgressRows(stopped?: "interrupted" | "failed") {
  const other = document.createElement("div");
  const tray = createRoot(other);
  await act(async () => tray.render(<RowStepsBody todoId="todo_s" steps={{ steps: [], planItems: STEPS, stopped }} />));
  const html = rows(other).map((row) => row.outerHTML);
  act(() => tray.unmount());
  return html;
}

describe.each([false, true])("the Steps section (task_detail_tabs=%s)", (tabbed) => {
  it("is off by default, and showing it adds the section and changes nothing else", async () => {
    await render(tabbed, session());
    expect(section()).toBeNull();
    const byDefault = host.innerHTML;
    act(() => root.unmount());

    show("hidden");
    await render(tabbed, session());
    const hidden = host.innerHTML;
    act(() => root.unmount());

    show("pinned");
    await render(tabbed, session());
    section()!.remove();
    const rest = host.innerHTML;
    // useId numbers its values per root in a page, so only those differ between the three.
    const plain = (html: string) => html.replace(/_r_[0-9a-z]+_/g, "_r_");
    expect(plain(hidden)).toBe(plain(byDefault));
    expect(plain(rest)).toBe(plain(byDefault));
  });

  it("draws each step as the In progress row does, once, between the glance card and the brief", async () => {
    show("pinned");
    await render(tabbed, session());
    expect(host.querySelectorAll('[data-testid="task-agent-steps"]')).toHaveLength(1);
    expect(section()!.dataset.uiPlacement).toBe(TASKS_AGENT_STEPS);
    expect(section()!.querySelector(".tasks-core-section-heading")!.textContent).toBe("Steps · 1/5");
    expect(rows(section()!).map((row) => row.getAttribute("data-overview-plan-step-status")))
      .toEqual(["done", "in_progress", "pending", "skipped", "failed"]);
    expect(rows(section()!).map((row) => row.outerHTML)).toEqual(await inProgressRows());
    // The page is the task already: no button of the tray's row comes with the list.
    expect(section()!.querySelector("button, a")).toBeNull();
    const follows = (a: Element, b: Element) => Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
    expect(follows(host.querySelector('[data-testid="task-glance"]')!, section()!)).toBe(true);
    expect(follows(section()!, host.querySelector("[data-task-story-scene]")!)).toBe(true);
    if (tabbed) expect(follows(section()!, host.querySelector('[role="tablist"]')!)).toBe(true);
  });

  it("stops the step under way once the Agent was interrupted", async () => {
    show("pinned");
    await render(tabbed, session({ status: "idle", state: "idle", turn_error: "The model service stopped answering" }));
    expect(rows(section()!)[1]!.getAttribute("data-overview-plan-step-status")).toBe("interrupted");
    expect(rows(section()!).map((row) => row.outerHTML)).toEqual(await inProgressRows("interrupted"));
  });

  it.each<[string, Session | undefined, Partial<TaskDetailsResponse["task"]>]>([
    ["no Agent is linked", undefined, { agents: [] }],
    ["the linked session is gone", undefined, {}],
    ["the session was released", session(), { agents: [{ machine_id: "m1", session_id: "s1", linked_at: AT, released_at: AT }] }],
    ["the Agent reports no plan", session({ plan: undefined }), {}],
    ["an older node sends only the counts", session({ plan: plan(undefined) }), {}],
    ["the checklist is empty", session({ plan: plan([]) }), {}],
  ])("draws nothing when %s", async (_, live, over) => {
    show("pinned");
    await render(tabbed, live, over);
    expect(section()).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${TASKS_AGENT_STEPS}"]`)).toBeNull();
  });
});
