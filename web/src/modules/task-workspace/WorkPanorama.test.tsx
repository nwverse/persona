// @vitest-environment jsdom
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { taskID, taskManagerID, type TaskSummary } from "../../features/tasks";
import { t } from "../../i18n";
import { todoID } from "../../lib/ids-wire";
import { fetchTodoJourney, type TodoJourney } from "../../lib/task-story-journey";
import { todoReadsChanged } from "../../lib/todo-read-changes";
import WorkPanorama from "./WorkPanorama";
import type { WorkspaceSidebarTask } from "./workspace-tree";

vi.mock("../../lib/task-story-journey", async importOriginal => ({
  ...await importOriginal<typeof import("../../lib/task-story-journey")>(), fetchTodoJourney: vi.fn(),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = "2026-12-01T10:00:00Z";
function row(id: string, title: string, parent?: string): WorkspaceSidebarTask {
  return { id, title, manager: "team", bucket: "in_progress", updatedAt: now,
    entry: { todo_id: todoID(id), part_of: parent ? todoID(parent) : undefined },
    waitReason: "", isClosed: false, hasPendingDecision: false, repos: [] };
}
const ask: TaskSummary = { id: taskID("ask"), manager: taskManagerID("team"), title: "Missing receipt" as TaskSummary["title"],
  updated_at: now, phase: "needs_you", ask_pending: true, freshness: "recheck", freshness_reason: "source_unknown" };
const tasks = [row("parent", "Family trip"), row("child", "Rail tickets", "parent"), row("other", "Weekly notes")];
const props = {
  tasks: new Map(tasks.map(task => [task.id, task])), manager: "team", scope: null, query: "", refreshTick: 0,
  summaries: new Map([[ask.id, ask]]), includeOwnerAsks: true, onSelectTask: vi.fn(), bucketLabel: () => "Working",
};
function story(id: string, why = "Meet family"): TodoJourney {
  const next = { action: "monitor_running", reason: "running", age_seconds: 3 };
  return { todo_id: id, title: "Trip", count: 0, events: [], history_limits: [], next_action: next, story: {
    task: { id, title_known: true, evidence: [] }, as_of: now, source_revision: "1", history_limits: [],
    origin: { known: true, trigger_title: why, evidence: [] }, goal: { known: true, text: "Arrive by noon", evidence: [] },
    current: { status: "working", delivery_state: "", evidence: [] }, next_action: next,
    criteria_known: true, criteria: [], blockers_known: true, blockers: [], prior_decisions_known: false, prior_decisions: [],
    pending_decision_known: true,
    latest_report: { code: "agent_progress", at: now, text: "Almost there", params: {}, verification: "reported", evidence: [] },
    latest_verified_change: { code: "review_accepted", at: now, text: "Route confirmed", params: {}, verification: "verified", evidence: [] },
  } };
}
let host: HTMLDivElement;
let root: Root;
const load = vi.mocked(fetchTodoJourney);
const show = (extra: Partial<ComponentProps<typeof WorkPanorama>> = {}) => act(async () => root.render(<WorkPanorama {...props} {...extra} />));
const rows = () => host.querySelectorAll<HTMLButtonElement>('[data-testid="tw-story-row"]');
beforeEach(() => {
  host = document.createElement("div");
  root = createRoot(host);
  load.mockReset().mockImplementation(async id => story(id));
});
afterEach(() => act(() => root.unmount()));

it("groups children, reads only the selected record and keeps private asks out of direction and filtered scopes", async () => {
  await show();
  expect(rows()).toHaveLength(3);
  expect(rows()[2].textContent).toContain(t("task-workspace.story_recheck"));
  expect(load).toHaveBeenCalledTimes(1);
  expect(load).toHaveBeenCalledWith("parent", "team", expect.any(AbortSignal));
  expect(host.textContent).toContain("Route confirmed");
  expect(host.textContent).toContain("Almost there");
  expect(host.textContent).toContain("Meet family");
  await act(async () => [...host.querySelectorAll("button")].find(b => b.textContent === "Rail tickets")!.click());
  expect(load).toHaveBeenLastCalledWith("child", "team", expect.any(AbortSignal));
  await act(async () => host.querySelector<HTMLButtonElement>("article > button:last-child")!.click());
  expect(props.onSelectTask).toHaveBeenCalledWith("child", "team");
  await show({ query: "rail" });
  expect(rows()).toHaveLength(1);
  expect(rows()[0].textContent).toContain("Family trip");
  await show({ scope: new Set(["other"]) });
  expect(rows()).toHaveLength(1);
  expect(rows()[0].textContent).toContain("Weekly notes");
  await show({ includeOwnerAsks: false });
  expect(rows()).toHaveLength(2);
});

it("ignores a late response and updates an open scene on a relevant write", async () => {
  let resolve!: (j: TodoJourney) => void;
  load.mockImplementationOnce(() => new Promise(r => { resolve = r; })).mockResolvedValueOnce(story("other", "Current"));
  await show();
  const signal = load.mock.calls[0][2]!;
  await act(async () => rows()[1].click());
  expect(signal.aborted).toBe(true);
  await act(async () => resolve(story("parent", "Obsolete")));
  expect(host.textContent).toContain("Current");
  expect(host.textContent).not.toContain("Obsolete");
  await act(async () => todoReadsChanged({ id: "other", manager: "elsewhere" }));
  expect(load).toHaveBeenCalledTimes(2);
  load.mockResolvedValueOnce(story("other", "Revised"));
  await act(async () => todoReadsChanged({ id: "other", manager: "team" }));
  expect(host.textContent).toContain("Revised");
  load.mockRejectedValueOnce(new Error("offline"));
  await show({ refreshTick: 1 });
  expect(host.textContent).toContain("Revised");
  expect(host.textContent).toContain(t("task-story-diagram.stale"));
});

it("keeps sparse records honest and never presents an unrelated story", async () => {
  load.mockResolvedValueOnce(story("wrong", "Other person's task")).mockResolvedValueOnce(null);
  await show();
  expect(host.textContent).not.toContain("Other person's task");
  expect(host.textContent).toContain(t("task-workspace.story_unavailable"));
  await act(async () => rows()[1].click());
  expect(host.textContent).toContain(t("task-workspace.story_unavailable"));
  expect(host.textContent).not.toContain("Route confirmed");
});
