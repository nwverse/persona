// @vitest-environment jsdom
// Multi-bucket Task Workspace board & detail context tests (#19908 P4-6).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse, type TaskSummary } from "../../features/tasks";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { reset } from "../../lib/store";
import { clearWorkspaceCache } from "./api";
import { TaskWorkspaceBoard } from "./TaskWorkspaceBoard";
import { TaskWorkspaceDetailContext } from "./TaskWorkspaceDetailContext";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setSelectValue(el: HTMLSelectElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const SAMPLE_TASKS: TaskSummary[] = [
  {
    id: taskID("todo_release"),
    manager: taskManagerID("team-mgr"),
    title: "Prepare release" as never,
    phase: "needs_you",
    wait: { kind: "user", reason: "Approve release notes" as never },
    updated_at: "2026-12-01T10:00:00Z",
  },
  {
    id: taskID("todo_verify"),
    manager: taskManagerID("team-mgr"),
    title: "Verify release" as never,
    phase: "working",
    updated_at: "2026-12-01T11:00:00Z",
  },
  {
    id: taskID("todo_closed"),
    manager: taskManagerID("team-mgr"),
    title: "Shipped change" as never,
    phase: "done",
    updated_at: "2026-11-30T10:00:00Z",
  },
];

const FULL_BOARD = {
  status_groups: [
    {
      key: "needs_you",
      total_count: 1,
      visible_count: 1,
      entries: [
        {
          todo_id: "todo_release",
          child_summary: { total: 2, open: 1, needs_you: 0, working: 1, done: 1 },
        },
      ],
    },
    {
      key: "in_progress",
      total_count: 1,
      visible_count: 1,
      entries: [{ todo_id: "todo_verify", parent_title: "Prepare release" }],
    },
    {
      key: "done",
      total_count: 1,
      visible_count: 1,
      entries: [{ todo_id: "todo_closed" }],
    },
  ],
  direction_groups: [
    {
      direction_id: "dir_release",
      label: "Release",
      counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 3 },
      todo_ids: ["todo_release", "todo_verify", "todo_closed"],
    },
  ],
  project_groups: [
    {
      key: "dir_release::repo_web",
      direction_id: "dir_release",
      label: "Web App",
      repositories: [{ repo_id: "repo_web", label: "example/web" }],
      todo_ids: ["todo_release", "todo_closed"],
      counts: { total: 2, open: 1, needs_you: 1 },
    },
    {
      key: "dir_release::repo_api",
      direction_id: "dir_release",
      label: "API",
      repositories: [{ repo_id: "repo_api", label: "example/api" }],
      todo_ids: ["todo_verify"],
      counts: { total: 1, open: 1, needs_you: 0 },
    },
  ],
  pending_decisions: [
    {
      todo_id: "todo_release",
      ask_id: "ask_1",
      asked_at: "2026-12-01T10:00:00Z",
      ask: { verdict: "Ship now?", asked_at: "2026-12-01T10:00:00Z" },
    },
  ],
  sidebar_tree: [],
  counts: {
    needs_you: 1,
    can_wait: 0,
    in_progress: 1,
    pending_review: 0,
    waiting: 0,
    todo: 0,
    someday: 0,
    done: 1,
    cancelled: 0,
    open_total: 2,
  },
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  clearTaskCache();
  clearWorkspaceCache();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearTaskCache();
  clearWorkspaceCache();
  vi.unstubAllGlobals();
});

describe("TaskWorkspaceBoard", () => {
  it("renders status buckets, filters by direction/repository/stale with X-Persona-Manager, and opens tasks on click", async () => {
    const boardRequests: { search: string; manager: string | null }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const headers = new Headers(init?.headers);
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          boardRequests.push({ search: url.search, manager: headers.get(MANAGER_HEADER) });
          if (url.searchParams.get("stale") === "true") {
            return json({
              ...FULL_BOARD,
              status_groups: [FULL_BOARD.status_groups[0]],
              counts: { ...FULL_BOARD.counts, in_progress: 0, done: 0, open_total: 1 },
            });
          }
          if (url.searchParams.get("repository") === "repo_api") {
            return json({
              ...FULL_BOARD,
              status_groups: [FULL_BOARD.status_groups[1]],
              counts: { ...FULL_BOARD.counts, needs_you: 0, done: 0, open_total: 1 },
            });
          }
          return json(FULL_BOARD);
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "team-mgr", directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/repositories") {
          return json({
            manager: "team-mgr",
            repositories: [
              { id: "repo_web", name: "example/web", provider_name: "GitHub" },
              { id: "repo_api", name: "example/api", provider_name: "GitHub" },
            ],
            catalog_revision: 1,
          });
        }
        return json({});
      }),
    );

    const onSelectTask = vi.fn();
    const onSwitchToBasic = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={onSelectTask}
          onSwitchToBasic={onSwitchToBasic}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot" />}
        />,
      ),
    );
    await flush();

    // Initial unfiltered board request carries X-Persona-Manager
    expect(boardRequests[0]).toEqual({ search: "", manager: "team-mgr" });
    expect(host.querySelector('[data-tw-bucket="needs_you"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-bucket="in_progress"]')).not.toBeNull();
    // Closed bucket is collapsed by default
    expect(host.querySelector('[data-tw-task="todo_closed"]')).toBeNull();
    // Expand done bucket
    act(() => host.querySelector<HTMLButtonElement>('[data-tw-bucket="done"] .tw-bucket-header')!.click());
    await flush();
    expect(host.querySelector('[data-tw-task="todo_closed"]')).not.toBeNull();

    // Click a task card to open Core TaskDetailView
    act(() => host.querySelector<HTMLButtonElement>('[data-tw-task="todo_release"]')!.click());
    expect(onSelectTask).toHaveBeenCalledWith("todo_release", "team-mgr");

    // Filter by direction
    act(() => setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-filter-direction"]')!, "dir_release"));
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?direction=dir_release");

    // Filter by repository
    act(() => setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-filter-repository"]')!, "repo_api"));
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?direction=dir_release&repository=repo_api");
    expect(host.querySelector('[data-tw-task="todo_verify"]')).not.toBeNull();
    expect(host.querySelector('[data-tw-task="todo_release"]')).toBeNull();

    // Toggle stale filter & change stale_hours
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-stale"]')!.click());
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?direction=dir_release&repository=repo_api&stale=true&stale_hours=72");

    act(() => setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-stale-hours"]')!, "24"));
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("?direction=dir_release&repository=repo_api&stale=true&stale_hours=24");

    // Reset filters restores unfiltered board
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-filter-reset"]')!.click());
    await flush();
    expect(boardRequests.at(-1)?.search).toBe("");
  });

  it("degrades gracefully on 404 (module unavailable) and 503 (manager offline) with flat-list fallback", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({ error: "not found" }, 404);
        }
        return json({ error: "not found" }, 404);
      }),
    );

    const onSwitchToBasic = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={onSwitchToBasic}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-unavailable"]')).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-unavailable"] button')!.click());
    expect(onSwitchToBasic).toHaveBeenCalledTimes(1);

    // 503 offline
    vi.stubGlobal(
      "fetch",
      vi.fn(() => json({ error: "offline", code: "assistant_offline" }, 503)),
    );
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={1}
          onSelectTask={vi.fn()}
          onSwitchToBasic={onSwitchToBasic}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-error"]')).not.toBeNull();
  });
});

describe("TaskWorkspaceDetailContext", () => {
  it("renders direction, repositories, delivery links, clickable hierarchy links, and P4-7 anchor", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(FULL_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "team-mgr", directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/repositories") {
          return json({
            manager: "team-mgr",
            repositories: [
              { id: "repo_api", name: "example/api", provider_name: "GitHub", url: "https://github.com/example/api" },
            ],
            catalog_revision: 1,
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_verify") {
          return json({ task_id: "todo_verify", part_of: "todo_release", children: ["todo_sub_1"] });
        }
        return json({});
      }),
    );

    const detail: TaskDetailsResponse = {
      task: {
        id: taskID("todo_verify"),
        manager: taskManagerID("team-mgr"),
        title: "Verify release" as never,
        notes: "",
        phase: "working",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T11:00:00Z",
        done_at: null,
        quiet: false,
        agents: [],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [
        {
          id: "lk_1",
          kind: "github_pr",
          external_ref: "example/api#42",
          role: "delivery",
          delivery_state: "open",
          label: "PR #42",
          url: "https://github.com/example/api/pull/42",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
      ],
    };

    const onOpenTask = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_verify"
          manager="team-mgr"
          detail={detail}
          canWrite
          onOpenTask={onOpenTask}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();

    const card = host.querySelector('[data-testid="task-workspace-detail-context"]')!;
    expect(card).not.toBeNull();
    expect(card.getAttribute("data-workspace-detail-anchor")).toBe("p4-7");
    expect(host.querySelector('[data-testid="tw-detail-direction"]')?.textContent).toContain("Release");
    expect(host.querySelector('[data-testid="tw-detail-repos"]')?.textContent).toContain("example/api");
    expect(host.querySelector('[data-testid="tw-detail-delivery"]')?.textContent).toContain("PR #42");

    // Clicking parent and child navigates via Core onOpenTask
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-parent"] button')!.click());
    expect(onOpenTask).toHaveBeenCalledWith("todo_release", "team-mgr");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-children"] button')!.click());
    expect(onOpenTask).toHaveBeenCalledWith("todo_sub_1", "team-mgr");
  });

  it("renders non-link chips instead of anchors for unsafe repository and delivery URLs", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({
            ...FULL_BOARD,
            project_groups: [
              {
                key: "dir_release::mixed",
                direction_id: "dir_release",
                label: "Mixed Repos",
                repositories: [
                  { repo_id: "repo_bad_js", label: "bad/js" },
                  { repo_id: "repo_bad_userinfo", label: "bad/userinfo" },
                  { repo_id: "repo_ok", label: "example/safe" },
                ],
                todo_ids: ["todo_verify"],
                counts: { total: 1, open: 1, needs_you: 0 },
              },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ manager: "team-mgr", directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/repositories") {
          return json({
            manager: "team-mgr",
            repositories: [
              { id: "repo_bad_js", name: "bad/js", url: "javascript:alert(1)" },
              { id: "repo_bad_userinfo", name: "bad/userinfo", url: "https://user:pass@evil.example/repo" },
              { id: "repo_ok", name: "example/safe", url: " https://github.com/example/safe " },
            ],
            catalog_revision: 1,
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_verify") {
          return json({ task_id: "todo_verify", part_of: "", children: [] });
        }
        return json({});
      }),
    );

    const detail: TaskDetailsResponse = {
      task: {
        id: taskID("todo_verify"),
        manager: taskManagerID("team-mgr"),
        title: "Verify release" as never,
        notes: "",
        phase: "working",
        created_at: "2026-12-01T08:00:00Z",
        updated_at: "2026-12-01T11:00:00Z",
        done_at: null,
        quiet: false,
        agents: [],
      },
      criteria: [],
      rounds: [],
      decisions: [],
      links: [
        {
          id: "lk_bad_js",
          kind: "github_pr",
          external_ref: "bad#1",
          role: "delivery",
          label: "Bad JS PR",
          url: "javascript:alert(1)",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
        {
          id: "lk_bad_rel",
          kind: "github_pr",
          external_ref: "bad#2",
          role: "delivery",
          label: "Single Slash PR",
          url: "https:/admin",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
        {
          id: "lk_safe",
          kind: "github_pr",
          external_ref: "example/safe#42",
          role: "delivery",
          label: "Safe PR #42",
          url: " https://github.com/example/safe/pull/42 ",
          created_at: "2026-12-01T09:00:00Z",
          updated_at: "2026-12-01T09:00:00Z",
        },
      ],
    };

    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_verify"
          manager="team-mgr"
          detail={detail}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();

    const reposEl = host.querySelector('[data-testid="tw-detail-repos"]')!;
    expect(reposEl.textContent).toContain("bad/js");
    expect(reposEl.textContent).toContain("bad/userinfo");
    expect([...reposEl.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/example/safe",
    ]);

    const deliveryEl = host.querySelector('[data-testid="tw-detail-delivery"]')!;
    expect(deliveryEl.textContent).toContain("Bad JS PR");
    expect(deliveryEl.textContent).toContain("Single Slash PR");
    expect([...deliveryEl.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/example/safe/pull/42",
    ]);
  });
});
