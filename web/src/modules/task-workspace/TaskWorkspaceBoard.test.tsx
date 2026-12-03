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

  it("renders dual-mode right workspace canvas, moves 5 governance tabs out of left rail, and filters all tabs by direction scope (P4-14b)", async () => {
    const TWO_DIR_BOARD = {
      status_groups: [
        { key: "needs_you", total_count: 2, visible_count: 2, entries: [{ todo_id: "todo_rel_1" }, { todo_id: "todo_ui_1" }] },
        { key: "in_progress", total_count: 2, visible_count: 2, entries: [{ todo_id: "todo_rel_2" }, { todo_id: "todo_ui_2" }] },
      ],
      direction_groups: [
        {
          direction_id: "dir_release",
          label: "Release",
          counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["todo_rel_1", "todo_rel_2"],
        },
        {
          direction_id: "dir_ui",
          label: "Design System",
          counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 2 },
          todo_ids: ["todo_ui_1", "todo_ui_2"],
        },
      ],
      project_groups: [],
      pending_decisions: [
        { todo_id: "todo_rel_1", ask_id: "a1", asked_at: "2026-12-01T10:00:00Z", ask: { verdict: "Ship release?", asked_at: "2026-12-01T10:00:00Z" } },
        { todo_id: "todo_ui_1", ask_id: "a2", asked_at: "2026-12-01T10:05:00Z", ask: { verdict: "Approve token?", asked_at: "2026-12-01T10:05:00Z" } },
      ],
      sidebar_tree: [],
      counts: { needs_you: 2, can_wait: 0, in_progress: 2, pending_review: 0, waiting: 0, todo: 0, someday: 0, done: 0, cancelled: 0, open_total: 4 },
    };

    const TWO_DIR_TASKS: TaskSummary[] = [
      { id: taskID("todo_rel_1"), manager: taskManagerID("team-mgr"), title: "Ship v1.4" as never, phase: "needs_you", updated_at: "2026-12-01T10:00:00Z" },
      { id: taskID("todo_rel_2"), manager: taskManagerID("team-mgr"), title: "Verify changelog" as never, phase: "working", updated_at: "2026-12-01T10:01:00Z" },
      { id: taskID("todo_ui_1"), manager: taskManagerID("team-mgr"), title: "Polish detail header" as never, phase: "needs_you", updated_at: "2026-12-01T10:02:00Z" },
      { id: taskID("todo_ui_2"), manager: taskManagerID("team-mgr"), title: "Audit dark contrast" as never, phase: "working", updated_at: "2026-12-01T10:03:00Z" },
    ];

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          const dir = url.searchParams.get("direction");
          if (dir === "dir_release") {
            return json({
              ...TWO_DIR_BOARD,
              status_groups: [
                { key: "needs_you", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_rel_1" }] },
                { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: "todo_rel_2" }] },
              ],
              pending_decisions: [TWO_DIR_BOARD.pending_decisions[0]],
              counts: { ...TWO_DIR_BOARD.counts, needs_you: 1, in_progress: 1, open_total: 2 },
            });
          }
          return json(TWO_DIR_BOARD);
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({
            directions: [
              { id: "dir_release", name: "Release" },
              { id: "dir_ui", name: "Design System" },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") {
          return json({
            conflicts: [
              { task_a: "todo_rel_1", task_b: "todo_rel_2", repo_key: "example/release", layer: "static", action: "serialize" },
              { task_a: "todo_ui_1", task_b: "todo_ui_2", repo_key: "example/ui", layer: "runtime", action: "serialize" },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/decisions/groups") {
          return json({
            total_pending: 2,
            groups: [
              {
                key: "g1",
                cause_kind: "singleton",
                label: "Release",
                count: 1,
                items: [{ task_id: "todo_rel_1", ask_id: "a1", asked_at: "2026-12-01T10:00:00Z", ask: { verdict: "Ship release?", asked_at: "2026-12-01T10:00:00Z" } }],
              },
              {
                key: "g2",
                cause_kind: "singleton",
                label: "UI",
                count: 1,
                items: [{ task_id: "todo_ui_1", ask_id: "a2", asked_at: "2026-12-01T10:05:00Z", ask: { verdict: "Approve token?", asked_at: "2026-12-01T10:05:00Z" } }],
              },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/mergetrain") {
          return json({
            repos: [
              {
                repo_key: "example/release",
                head: { todo_id: "todo_rel_1", pr_number: 101, state: "active", policy: "auto_merge", approved: true, position: 1, conflicts: false },
                queue: [],
              },
              {
                repo_key: "example/ui",
                head: { todo_id: "todo_ui_1", pr_number: 202, state: "queued", policy: "human_review_required", approved: false, position: 1, conflicts: false },
                queue: [],
              },
            ],
            by_todo: {},
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={TWO_DIR_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot">Detail view</div>}
        />,
      ),
    );
    await flush();

    // 1. Default (!selectedId): right pane renders Workspace Canvas (NOT detail placeholder); left pane has NO 5-tab cockpit bar
    const leftPane = host.querySelector(".tw-board-pane")!;
    const rightCanvas = host.querySelector('[data-testid="tw-workspace-canvas"]')!;
    expect(rightCanvas).not.toBeNull();
    expect(leftPane.querySelector('[data-testid="tw-cockpit-bar"]')).toBeNull();
    expect(rightCanvas.querySelector('[data-testid="tw-cockpit-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="detail-slot"]')).toBeNull();
    // Global counts show 2 pending decisions and 2 write conflicts
    expect(host.querySelector('[data-testid="tw-tab-decisions-count"]')?.textContent).toBe("2");
    expect(host.querySelector('[data-testid="tw-tab-conflicts-count"]')?.textContent).toBe("2");

    // 2. Click Direction scope "Release" -> canvas switches to direction scope and filters ALL tabs automatically!
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-scope-dir-dir_release"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-canvas-title"]')?.textContent).toBe("Release");
    expect(host.querySelector('[data-testid="tw-tab-decisions-count"]')?.textContent).toBe("1");
    expect(host.querySelector('[data-testid="tw-tab-conflicts-count"]')?.textContent).toBe("1");

    // Decisions tab shows only todo_rel_1
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-decisions"]')!.click());
    await flush();
    expect([...host.querySelectorAll('[data-testid="tw-decision-item"]')].map((el) => el.getAttribute("data-task-id"))).toEqual([
      "todo_rel_1",
    ]);

    // Conflicts tab shows only example/release conflict
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-conflicts"]')!.click());
    await flush();
    const conflictCards = host.querySelectorAll('[data-testid="tw-conflict-card"]');
    expect(conflictCards.length).toBe(1);
    expect(conflictCards[0]?.textContent).toContain("example/release");

    // Merge train tab shows only example/release PR #101
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-mergetrain"]')!.click());
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-mergetrain-repo"]').length).toBe(1);
    expect(host.textContent).toContain("PR #101");
    expect(host.textContent).not.toContain("PR #202");

    // 3. Selecting a specific task switches right pane to Specific Task Mode (detailPane)
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          selectedId="todo_rel_1"
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={TWO_DIR_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div data-testid="detail-slot">Detail view</div>}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="detail-slot"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-workspace-canvas"]')).toBeNull();
  });

  it("consumes P4-14a hierarchy child_items & parent with zero N+1 hydration and obeys todos_v2 done-children collapse thresholds", async () => {
    const hydratedTaskFetches: string[] = [];
    const buildChildren = (openCount: number, doneCount: number): TaskSummary[] => {
      const items: TaskSummary[] = [];
      for (let i = 1; i <= openCount; i++) {
        items.push({
          id: taskID(`todo_open_${i}`),
          manager: taskManagerID("team-mgr"),
          title: `Active subtask ${i}` as never,
          phase: i === 1 ? "needs_you" : "working",
          updated_at: "2026-12-01T11:00:00Z",
        });
      }
      for (let i = 1; i <= doneCount; i++) {
        items.push({
          id: taskID(`todo_done_${i}`),
          manager: taskManagerID("team-mgr"),
          title: `Finished subtask ${i}` as never,
          phase: i % 5 === 0 ? "cancelled" : "done",
          updated_at: "2026-11-28T09:00:00Z",
        });
      }
      return items;
    };

    const cases: Record<string, { open: number; done: number }> = {
      todo_many: { open: 2, done: 75 },
      todo_done_3: { open: 0, done: 3 },
      todo_done_4: { open: 0, done: 4 },
      todo_mixed_small: { open: 1, done: 2 },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname.startsWith("/api/v1/tasks/")) {
          hydratedTaskFetches.push(url.pathname);
          return json({});
        }
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(FULL_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/repositories") return json({ repositories: [] });
        const match = /^\/api\/v1\/modules\/task-workspace\/hierarchy\/(.+)$/.exec(url.pathname);
        if (match) {
          const spec = cases[match[1]!];
          if (spec) {
            const items = buildChildren(spec.open, spec.done);
            return json({
              task_id: match[1],
              part_of: "todo_parent_1",
              parent: {
                id: "todo_parent_1",
                manager: "team-mgr",
                title: "Parent Epic",
                phase: "working",
                updated_at: "2026-12-01T08:00:00Z",
              },
              children: items.map((c) => c.id),
              child_items: items,
            });
          }
        }
        return json({});
      }),
    );

    const makeDetail = (id: string): TaskDetailsResponse => ({
      task: {
        id: taskID(id),
        manager: taskManagerID("team-mgr"),
        title: `Task ${id}` as never,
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
      links: [],
    });

    // Case 1: 2 open + 75 done -> renders 2 open rows, folds 75 done behind toggle, ZERO N+1 task fetches!
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_many"
          manager="team-mgr"
          detail={makeDetail("todo_many")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();

    expect(hydratedTaskFetches).toEqual([]);
    expect(host.querySelector('[data-testid="tw-detail-parent"]')?.textContent).toContain("Parent Epic");
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="false"]').length).toBe(2);
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();
    const doneToggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-detail-children-done-toggle"]')!;
    expect(doneToggle).not.toBeNull();
    expect(doneToggle.getAttribute("aria-expanded")).toBe("false");
    expect(doneToggle.textContent).toContain("75");

    // Clicking toggle expands all 75 completed rows without any N+1 fetch
    act(() => doneToggle.click());
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="true"]').length).toBe(75);
    expect(hydratedTaskFetches).toEqual([]);

    // Case 2: 0 open + 3 done -> expanded by default (todos_v2 rule: open === 0 && done <= 3)
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_done_3"
          manager="team-mgr"
          detail={makeDetail("todo_done_3")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-detail-children-done-toggle"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="true"]').length).toBe(3);

    // Case 3: 0 open + 4 done -> collapsed by default (done > 3)
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_done_4"
          manager="team-mgr"
          detail={makeDetail("todo_done_4")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-detail-children-done-toggle"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();

    // Case 4: 1 open + 2 done -> done collapsed by default (open > 0)
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_mixed_small"
          manager="team-mgr"
          detail={makeDetail("todo_mixed_small")}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(host.querySelectorAll('[data-testid="tw-detail-subtask-row"][data-terminal="false"]').length).toBe(1);
    expect(host.querySelector('[data-testid="tw-detail-children-done-toggle"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-detail-children-done-list"]')).toBeNull();
    expect(hydratedTaskFetches).toEqual([]);
  });
});
