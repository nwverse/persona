// @vitest-environment jsdom
// Standalone TaskDetailView cold-read tests for Issue #42252: render planned role, runtime,
// model, and reasoning effort directly from GET /api/v1/tasks/{id} task.planned_run without any
// cached feed plan state.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { getState, reset } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { TaskDetailView } from "./TaskDetailView";

vi.hoisted(() => {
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
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-26T10:00:00Z";
const roster = { default: "assistant", managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true }] };

const flush = async (times = 10) => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  reset();
  clearTaskCache();
  settleRosterDefault();
  setRoster(roster);
  Object.assign(getState(), { machines: [{ id: "m1", name: "Mac Studio", online: true } as Machine] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  clearTaskCache();
  reset();
  vi.unstubAllGlobals();
});

afterAll(async () => {
  await initI18n("zh-Hans");
});

async function renderTask(over: Partial<TaskDetailsResponse["task"]>) {
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, location.origin);
    if (url.pathname === "/api/v1/managers") return Response.json(roster);
    if (url.pathname === "/api/v1/tasks/todo_p1") {
      const detail: TaskDetailsResponse = {
        task: {
          id: taskID("todo_p1"),
          manager: taskManagerID("assistant"),
          title: "Prepare release notes",
          notes: "",
          phase: "idle",
          idle: { reason: "not_started" },
          created_at: AT,
          updated_at: AT,
          done_at: null,
          quiet: false,
          agents: [],
          ...over,
        },
        criteria: [],
        rounds: [],
        decisions: [],
        links: [],
        gates: [],
        handoffs: [],
      };
      return Response.json(detail);
    }
    if (url.pathname === "/api/v1/tasks/todo_p1/timeline") {
      return Response.json({ id: "todo_p1", manager: "assistant", events: [] });
    }
    return Response.json({});
  }));

  act(() => {
    root.render(<TaskDetailView taskId="todo_p1" manager="assistant" canWrite />);
  });
  await flush();
}

describe("TaskDetailView standalone planned_run display (#42252)", () => {
  it.each([
    ["zh-Hans", "将由 @dev · Codex · GPT-5.4 (Medium) 来做"],
    ["en", "Will be done by @dev · Codex · GPT-5.4 (Medium)"],
    ["ja", "@dev · Codex · GPT-5.4 (Medium) が担当予定"],
  ])("shows preset, runtime, model, and effort from planned_run alone in %s", async (lang, expected) => {
    await initI18n(lang);
    await renderTask({
      phase: "waiting",
      wait: { kind: "dependency", blocked_by: [{ id: taskID("todo_0"), title: "Build schema" }] },
      planned_run: {
        machine_id: "m1" as never,
        runtime: "codex",
        model: "gpt-5.4",
        preset: "dev",
        effort: "medium",
      },
    });

    const whoCell = host.querySelector('[data-testid="task-glance-who"]');
    expect(whoCell?.getAttribute("data-planned")).toBe("will");
    const lines = [...(whoCell?.querySelectorAll("p") ?? [])].map((el) => el.textContent);
    expect(lines[0]).toBe(expected);
    expect(lines[1]).toBe("Mac Studio");
  });

  it("handles older hubs without preset/effort, start failures, and closed tasks cleanly", async () => {
    await initI18n("en");
    await renderTask({
      planned_run: {
        machine_id: "m1" as never,
        runtime: "codex",
        model: "gpt-5.4",
      },
    });
    expect(host.querySelector('[data-testid="task-glance-who"] p')?.textContent).toBe("Will be done by Codex · GPT-5.4");

    clearTaskCache();
    act(() => root.unmount());
    root = createRoot(host);
    await renderTask({
      phase: "needs_you",
      needs: { kind: "retry" },
      start_error: "refused",
      planned_run: {
        machine_id: "m1" as never,
        runtime: "codex",
        model: "gpt-5.4",
        preset: "dev",
        effort: "high",
      },
    });
    const failedCell = host.querySelector('[data-testid="task-glance-who"]');
    expect(failedCell?.getAttribute("data-planned")).toBe("was");
    expect(failedCell?.querySelector("p")?.textContent).toBe("Was to be done by @dev · Codex · GPT-5.4 (High)");

    clearTaskCache();
    act(() => root.unmount());
    root = createRoot(host);
    await renderTask({
      phase: "done",
      done_at: AT,
      planned_run: {
        machine_id: "m1" as never,
        runtime: "codex",
        model: "gpt-5.4",
        preset: "dev",
        effort: "medium",
      },
    });
    expect(host.querySelector('[data-testid="task-glance-who"]')).toBeNull();
  });
});
