// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { reset } from "../../lib/store";
import type { TaskGlance } from "../../lib/task-glance";
import { taskStory, type TaskStory as TaskStoryData } from "../../lib/task-story";
import type { TodoJourney } from "../../lib/task-story-journey";
import { fetchTodoJourney } from "../../lib/task-story-journey";
import type { Todo } from "../../lib/todos";
import { visibleTaskStoryPlacements } from "./task-story-placements.test-fixture";
import {
  TaskStoryCriteria,
  TaskStoryDecision,
  TaskStoryJourney,
  TaskStoryJourneyProvider,
  TaskStoryLatestChange,
  TaskStoryScene,
  TaskStorySummary,
} from "./TaskStory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const NOW = Date.parse("2026-12-24T12:00:00Z");
const at = (minutesAgo: number) => new Date(NOW - minutesAgo * 60_000).toISOString();
const glance: TaskGlance = { state: "working", status: { tone: "working", icon: "play", text: "Working" } };

function todo(over: Partial<Todo> = {}): Todo {
  return { id: "story-task", title: "Story fixture", created_at: at(100), updated_at: at(1), done_at: null, agents: [], ...over };
}

const journey: TodoJourney = {
  todo_id: "story-task",
  title: "Story fixture",
  events: [
    { id: "created", at: at(100), category: "lifecycle", code: "created", params: {} },
    { id: "decision", at: at(50), category: "supervision", code: "decision_recorded", params: { question: "Proceed?", choice: "Yes" } },
    { id: "merged", at: at(5), category: "pr", code: "pr_merged", params: { pr_title: "PR #17" }, url: "https://example.com/pull/17" },
  ],
  count: 3,
  next_action: { action: "verify_work", reason: "accepted_user_check", age_seconds: 0 },
  history_limits: ["reviews_bounded"],
};

vi.mock("../../lib/task-story-journey", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/task-story-journey")>();
  return { ...actual, fetchTodoJourney: vi.fn() };
});

vi.mock("./task-story-placements", async (original) => {
  const actual = await original<typeof import("./task-story-placements")>();
  return { ...actual, projectTaskStory: () => actual.projectTaskStory(visibleTaskStoryPlacements, "regular") };
});

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  reset();
  setToken("tok-test");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.mocked(fetchTodoJourney).mockReset().mockResolvedValue(journey);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

function render(node: ReactNode) {
  act(() => root.render(node));
}

async function flush() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}

describe("Task Story evidence presentation", () => {
  it("draws an agent-met criterion as reported, never as verified", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        done_when: ["The result is live"],
        criteria: [{ criterion: "The result is live", state: "met", by: "agent:m1/worker", evidence: "The Agent said it checked", at: at(2) }],
      },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryCriteria todo={row} story={story} />);
    const criterion = host.querySelector<HTMLElement>("[data-task-story-criterion]")!;
    expect(criterion.dataset.storyConfidence).toBe("reported");
    expect(criterion.textContent).toContain("Reported met");
    expect(criterion.textContent).not.toContain("Verified");
    expect(criterion.querySelector("button .text-green")).toBeNull();
    act(() => criterion.querySelector<HTMLButtonElement>("button")!.click());
    expect(criterion.textContent).toContain("The Agent said it checked");
    expect(criterion.textContent).toContain("Reported only; not verified");
  });

  it("links a merged change while keeping deployment unknown or reported separate", () => {
    const row = todo({
      delivery: { state: "merged" },
      pr_status: { url: "https://example.com/pull/17", title: "PR #17", state: "merged", draft: false, review: "approved", checks: "success", conflicts: false, checked_at: at(5) },
      supervision: { supervisor: "main", progress: { kind: "done", text: "Deployed to production", at: at(1) } },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    const latest = host.querySelector<HTMLElement>("[data-task-story-latest]")!;
    expect(latest.textContent).toContain("PR #17 merged · not deployed");
    expect(latest.querySelector("a[href='https://example.com/pull/17']")).not.toBeNull();
    expect(latest.querySelector("[data-task-story-reported]")?.textContent).toContain("Deployed to production");
    expect(latest.querySelector("[data-task-story-reported]")?.getAttribute("data-story-confidence")).toBe("reported");
    expect(latest.textContent).not.toContain("Deployment verified");
  });

  it("shows unknown as-of and unknown verified change instead of inferring them", () => {
    const row = todo();
    render(<TaskStorySummary todo={row} glance={glance} showStatus />);
    expect(host.querySelector("[data-task-story-as-of-unknown]")?.textContent).toBe("As of unknown");
    expect(host.querySelector("[data-task-story-latest]")?.textContent).toContain("Latest verified change: unknown");
    expect(host.querySelector("[data-task-story-as-of]")).toBeNull();
  });

  it("keeps decision facts and evidence read-only", () => {
    const row = todo({
      supervision: { supervisor: "main", state: "needs_user" },
      ask: {
        outcome: "decide",
        verdict: "Needs your decision",
        question: "Release now?",
        recommend: "Hold",
        cost_of_waiting: "One day later",
        asked_at: at(3),
        link: "https://example.com/release-evidence",
      },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryDecision story={story} todoId={row.id} />);
    const decision = host.querySelector<HTMLElement>("[data-task-story-decision]")!;
    expect(decision.textContent).toContain("Release now?");
    expect(decision.textContent).toContain("Recommended: Hold");
    expect(decision.textContent).toContain("Impact of waiting: One day later");
    expect(decision.querySelector("a[href='https://example.com/release-evidence']")).not.toBeNull();
    expect(decision.querySelector("button")).toBeNull();
  });

  it("orders the scene, folds origin/prior decisions and keeps raw history out of material Journey", async () => {
    const row = todo();
    const action = vi.fn();
    render(<TaskStoryScene todo={row} glance={glance}
      current={<div data-testid="current-slot">Current</div>}
      decision={<button data-testid="decision-slot" onClick={action}>Existing decision action</button>}
      criteria={<div data-testid="criteria-slot">Criteria</div>}
      origin={<div data-testid="origin-slot">Original request</div>}>
      <div data-testid="actions-slot">Existing task actions</div>
    </TaskStoryScene>);
    const scene = host.querySelector<HTMLElement>("[data-task-story-scene]")!;
    expect(scene.children[0].querySelector("[data-testid=current-slot]")).not.toBeNull();
    expect(scene.children[1].getAttribute("data-testid")).toBe("decision-slot");
    expect(scene.children[2].getAttribute("data-testid")).toBe("criteria-slot");
    expect(scene.children[3].querySelector("[data-testid=origin-slot]")).toBeNull();
    expect(scene.children[4].getAttribute("data-task-story-history")).not.toBeNull();
    expect(scene.children[5].getAttribute("data-testid")).toBe("actions-slot");
    expect(scene.querySelectorAll("[data-testid=decision-slot]")).toHaveLength(1);
    act(() => scene.querySelector<HTMLButtonElement>("[data-testid=decision-slot]")!.click());
    expect(action).toHaveBeenCalledTimes(1);

    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(vi.mocked(fetchTodoJourney)).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-task-story-history] [data-task-story-event='pr_merged']")).not.toBeNull();
    expect(host.querySelectorAll("[data-task-story-history] [data-task-story-event]")).toHaveLength(1);
    const originToggle = scene.children[3].querySelector<HTMLButtonElement>("button")!;
    act(() => originToggle.click());
    expect(host.querySelector("[data-testid=origin-slot]")).not.toBeNull();
    expect(host.querySelector("[data-task-story-event='created']")).not.toBeNull();
    expect(host.querySelector("[data-task-story-event='decision_recorded']")).not.toBeNull();
    expect(host.querySelector("[data-task-story-history] [data-task-story-event='decision_recorded']")).toBeNull();
  });

  it("localizes dropped criteria and never paints non-met states green", () => {
    const row = todo();
    const story = {
      ...taskStory({ todo: row, now: NOW }),
      criteria: [
        { entry: { criterion: "Removed from scope", mark: "dropped" }, confidence: "unknown" },
        { entry: { criterion: "Checked missing", mark: "missing" }, confidence: "verified" },
        { entry: { criterion: "Reported missing", mark: "missing" }, confidence: "reported" },
        { entry: { criterion: "Checked stale", mark: "stale" }, confidence: "verified" },
        { entry: { criterion: "Checked open", mark: "open" }, confidence: "verified" },
      ],
    } satisfies TaskStoryData;
    render(<TaskStoryCriteria todo={row} story={story} />);
    expect(host.textContent).toContain("Dropped");
    expect(host.textContent).not.toContain("criterion-review.acceptance_dropped");
    const rows = [...host.querySelectorAll<HTMLElement>("[data-task-story-criterion]")];
    for (const criterion of rows) expect(criterion.querySelector(".text-green")).toBeNull();
    expect(rows[1].querySelector(".text-red")).not.toBeNull();
    expect(rows[2].querySelector(".text-red")).not.toBeNull();
    expect(rows[3].querySelector(".text-orange")).not.toBeNull();
    expect(rows[4].querySelector(".text-ink-3")).not.toBeNull();
  });

  it("preserves recorded evidence when a safe URL is a filtered self-link", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        reviews: [{ at: at(2), verdict: "accepted", link: "https://example.com/todos/story-task", note: "Recorded review evidence" }],
      },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    expect(host.querySelector("[data-task-story-evidence-text]")?.textContent).toBe("Recorded review evidence");
    expect(host.querySelector("a[href*='todos/story-task']")).toBeNull();
  });

  it("uses a safe deep link when a Journey event's primary URL is rejected", async () => {
    vi.mocked(fetchTodoJourney).mockResolvedValue({
      ...journey,
      events: [{ id: "merged-safe", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR safe" }, url: "", deep_link: "https://example.com/pull/safe" }],
    });
    render(<TaskStoryJourney todo={todo()} />);
    await flush();
    expect(host.querySelector("[data-task-story-event='pr_merged'] a[href='https://example.com/pull/safe']")).not.toBeNull();
  });

  it("does not expose task A's Journey or verified change during a synchronous switch to task B", async () => {
    const aJourney = { ...journey, todo_id: "a", events: [{ id: "a-merge", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR A" }, url: "https://example.com/pull/a" }] };
    const bJourney = { ...journey, todo_id: "b", events: [{ id: "b-merge", at: at(1), category: "pr", code: "pr_merged", params: { pr_title: "PR B" }, url: "https://example.com/pull/b" }] };
    const pendingB = deferred<TodoJourney>();
    vi.mocked(fetchTodoJourney).mockImplementation((id) => id === "a" ? Promise.resolve(aJourney) : pendingB.promise);
    render(<TaskStoryScene todo={todo({ id: "a", title: "A" })} glance={glance} />);
    await flush();
    expect(host.textContent).toContain("PR A");
    render(<TaskStoryScene todo={todo({ id: "b", title: "B" })} glance={glance} />);
    expect(host.textContent).not.toContain("PR A");
    expect(host.querySelector("[data-task-story-history]")?.textContent).toContain("Reading Journey history");
    await act(async () => {
      pendingB.resolve(bJourney);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(host.textContent).toContain("PR B");
  });

  it("keeps loaded Journey history in place during a same-task refresh", async () => {
    const before = { ...journey, events: [{ id: "before", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR before" } }] };
    const after = { ...journey, events: [{ id: "after", at: at(1), category: "pr", code: "pr_merged", params: { pr_title: "PR after" } }] };
    const pending = deferred<TodoJourney>();
    vi.mocked(fetchTodoJourney).mockResolvedValueOnce(before).mockImplementationOnce(() => pending.promise);
    const row = todo({ updated_at: at(10) });
    render(<TaskStoryJourney todo={row} />);
    await flush();
    expect(host.textContent).toContain("PR before");
    render(<TaskStoryJourney todo={{ ...row, updated_at: at(0) }} />);
    expect(host.textContent).toContain("PR before");
    expect(host.textContent).not.toContain("Reading Journey history");
    await act(async () => {
      pending.resolve(after);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(host.textContent).toContain("PR after");
    expect(host.textContent).not.toContain("PR before");
  });

  it("does not repeat ordinary progress text as evidence in compact or full mode", () => {
    const row = todo({ supervision: { supervisor: "main", progress: { kind: "progress", text: "Checking the build", at: at(1) } } });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    expect(host.querySelector("[data-task-story-reported]")?.textContent?.split("Checking the build")).toHaveLength(2);
    expect(host.querySelector("[data-task-story-evidence-text]")).toBeNull();
    expect(host.querySelector("[data-task-story-evidence-ref]")).toBeNull();
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact />);
    expect(host.querySelector("[data-task-story-reported]")?.textContent?.split("Checking the build")).toHaveLength(2);
    expect(host.querySelector("[data-task-story-evidence-text]")).toBeNull();
    expect(host.querySelector("[data-task-story-evidence-ref]")).toBeNull();
  });

  it("labels a served run start as recorded, not verified, and shows its reason once", () => {
    const row = todo();
    const served = {
      task: { id: row.id, title_known: true, evidence: [] },
      current: { status: "working", delivery_state: "unknown", evidence: [] },
      next_action: { action: "monitor_running", reason: "agent_running", age_seconds: 0, evidence: [] },
      criteria_known: true,
      criteria: [],
      latest_change: { event_id: "run-started", code: "run_started", at: at(1), params: { note: "Worker booted" }, verification: "recorded", evidence: [{ kind: "journey_event", ref: "run-started" }] },
      blockers_known: true,
      blockers: [],
      pending_decision_known: true,
      pending_decision: null,
      prior_decisions_known: true,
      prior_decisions: [],
      as_of: at(0),
      source_revision: "recorded-revision",
      history_limits: [],
    };
    const story = taskStory({ todo: row, glance, journey: { ...journey, events: [], story: served }, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    const latest = host.querySelector<HTMLElement>("[data-task-story-latest]")!;
    expect(latest.textContent).toContain("Latest recorded change: Run started — Worker booted");
    expect(latest.textContent).not.toContain("Latest verified change: Run started");
    expect(latest.textContent?.split("Worker booted")).toHaveLength(2);
    expect(latest.querySelector("[data-story-verification='recorded']")).not.toBeNull();
  });

  it("shares one Journey read between the Core summary and history", async () => {
    const row = todo();
    render(<TaskStoryJourneyProvider todo={row}>
      <TaskStorySummary todo={row} glance={glance} />
      <TaskStoryJourney todo={row} />
    </TaskStoryJourneyProvider>);
    await flush();
    expect(vi.mocked(fetchTodoJourney)).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-task-story-latest]")?.textContent).toContain("PR #17 merged");
    expect(host.querySelector("[data-task-story-history] [data-task-story-event='pr_merged']")?.textContent).toContain("PR #17 merged");
  });

  it("retains loaded history and offers Retry when a same-task refresh fails", async () => {
    const before = { ...journey, events: [{ id: "before-error", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR before error" } }] };
    const after = { ...journey, events: [{ id: "after-error", at: at(1), category: "pr", code: "pr_merged", params: { pr_title: "PR after retry" } }] };
    vi.mocked(fetchTodoJourney).mockResolvedValueOnce(before).mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(after);
    const row = todo({ updated_at: at(10) });
    render(<TaskStoryJourney todo={row} />);
    await flush();
    expect(host.textContent).toContain("PR before error");
    render(<TaskStoryJourney todo={{ ...row, updated_at: at(0) }} />);
    await flush();
    expect(host.textContent).toContain("PR before error");
    expect(host.querySelector("[role=alert]")?.textContent).toContain("offline");
    const retry = [...host.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "Retry")!;
    act(() => retry.click());
    await flush();
    expect(host.textContent).toContain("PR after retry");
    expect(host.textContent).not.toContain("PR before error");
    expect(host.querySelector("[role=alert]")).toBeNull();
  });

  it("renders unavailable history as unknown", async () => {
    vi.mocked(fetchTodoJourney).mockResolvedValue(null);
    render(<TaskStoryJourney todo={todo()} />);
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(vi.mocked(fetchTodoJourney)).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-task-story-history-unknown]")).not.toBeNull();
    expect(host.querySelector("[data-task-story-history]")?.textContent).toContain("Journey history unknown");
    expect(host.querySelector("[data-task-story-event]")).toBeNull();
  });
});
