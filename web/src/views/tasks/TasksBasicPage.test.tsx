// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, getCachedTaskList } from "../../features/tasks";
import { t } from "../../i18n";
import { MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { reset } from "../../lib/store";
import { TasksBasicPage } from "./TasksBasicPage";
import { TaskDetailView } from "./TaskDetailView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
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

function json(body: unknown, status = 200, headers: Record<string, string> = {}) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json", ...headers },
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

function makeRichDetail(overrides: Record<string, unknown> = {}) {
  return {
    task: {
      id: "todo_cold_51",
      manager: "team-mgr",
      title: "Ship Core Tasks Web UI",
      notes: "Keep flat list minimal and fast.",
      phase: "needs_you",
      created_at: "2026-12-01T08:00:00Z",
      updated_at: "2026-12-01T10:30:00Z",
      done_at: null,
      seen_at: null,
      quiet: false,
      start_error: "Agent launcher timed out",
      wait: { kind: "user", reason: "Choose rollout scope" },
      agents: [
        {
          machine_id: "mac-studio",
          session_id: "sess_abc",
          linked_at: "2026-12-01T08:05:00Z",
          title: "Frontend worker",
          agent: "claude",
        },
      ],
      images: [
        {
          id: "img_1",
          mime: "image/png",
          width: 400,
          height: 300,
          url: "/api/v1/tasks/todo_cold_51/images/img_1?manager=team-mgr",
          name: "mockup.png",
        },
      ],
      brief: {
        id: "brief_1",
        created_at: "2026-12-01T08:00:00Z",
        started_by: "owner",
        goal: "Deliver minimalist /tasks list and 5-loop detail",
        expect_minutes: 45,
        out_of_bounds: ["Do not add kanban board"],
      },
      ask: {
        verdict: "Approve the flat /tasks release scope?",
        outcome: "decide",
        asked_at: "2026-12-01T10:00:00Z",
        recommend: "Ship flat core",
        options: [
          { label: "Ship flat core" },
          { label: "Hold for review" },
        ],
      },
      external_run: {
        source: "github_actions",
        run_id: "run-9001",
        status: "running",
        updated_at: "2026-12-01T10:25:00Z",
        summary: "CI web verification running",
        url: "https://example.com/runs/9001",
      },
      ...overrides,
    },
    criteria: [
      { criterion: "Zero board requests", state: "met", evidence: "Verified by unit tests" },
      { criterion: "Mobile 390px layout clean", state: "unchecked" },
    ],
    rounds: [{ round: 1, estimate_minutes: 45, verdict: "in_progress", summary: "Initial pass" }],
    decisions: [
      {
        id: "dec_1",
        todo_id: "todo_cold_51",
        question: "Icon choice?",
        choice: "Target icon",
        reason: "Distinct from todos checkbox",
        source: "manual",
        created_at: "2026-12-01T08:15:00Z",
      },
    ],
    gates: [
      {
        id: "blk_1",
        kind: "pr_merged",
        target: "https://github.com/nwverse/persona/pull/20112",
        state: "active",
        edge_epoch: 1,
        created_at: "2026-12-01T08:10:00Z",
        updated_at: "2026-12-01T08:10:00Z",
      },
    ],
    links: [
      {
        id: "link_del",
        kind: "github_pr",
        external_ref: "nwverse/persona#20400",
        role: "delivery",
        delivery_state: "open",
        label: "P2-9 Web Core PR",
        url: "https://example.com/pr/20400",
        created_at: "2026-12-01T08:20:00Z",
        updated_at: "2026-12-01T08:20:00Z",
      },
      {
        id: "link_ref",
        kind: "doc",
        external_ref: "spec-v3",
        role: "reference",
        label: "Architecture Spec",
        created_at: "2026-12-01T08:20:00Z",
        updated_at: "2026-12-01T08:20:00Z",
      },
      {
        id: "link_ctx",
        kind: "kb_project",
        external_ref: "tasks-evolution",
        role: "context",
        label: "Tasks Evolution Context",
        created_at: "2026-12-01T08:20:00Z",
        updated_at: "2026-12-01T08:20:00Z",
      },
    ],
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  clearTaskCache();
  resetManagerChoice();
  resetRoster();
  reset();
  history.replaceState(null, "", "/tasks");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  URL.createObjectURL = vi.fn(() => "blob:mock-image");
  URL.revokeObjectURL = vi.fn();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearTaskCache();
  resetManagerChoice();
  resetRoster();
  reset();
  vi.unstubAllGlobals();
});

describe("TasksBasicPage", () => {
  it.each([
    { scope: "a single assistant", target: null },
    { scope: "the default assistant on a mixed-capability hub", target: "assistant" },
  ])("loads, pages and creates tasks for $scope", async ({ target }) => {
    const roster = {
      default: "assistant",
      managers: [{ id: "assistant", name: "Default", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true }],
    };
    if (target) {
      roster.managers.push({ id: "team-mgr", name: "Team", online: true, tasks_contracts_v1: false, tasks_write_routes_v1: false });
    }
    setRoster(roster);

    const requestedUrls: string[] = [];
    const taskManagers: (string | null)[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = String(input);
        requestedUrls.push(url);
        if (url === "/api/v1/managers") return json(roster);
        if (url.startsWith("/api/v1/tasks")) {
          const manager = new Headers(init?.headers).get(MANAGER_HEADER);
          taskManagers.push(manager);
          if (target && manager !== target) {
            return json({ code: "tasks_contracts_unavailable", error: "off" }, 409);
          }
        }
        if (url.includes("/api/v1/tasks") && init?.method === "POST") {
          return json({
            task: {
              id: "todo_created",
              manager: "assistant",
              title: "Draft release notes",
              notes: "Short summary",
              created_at: "2026-12-01T12:00:00Z",
              updated_at: "2026-12-01T12:00:00Z",
              quiet: false,
            },
          });
        }
        if (url.includes("cursor=page2")) {
          return json({
            tasks: [
              {
                id: "todo_3",
                manager: "assistant",
                title: "Second page item",
                phase: "idle",
                updated_at: "2026-12-01T07:00:00Z",
              },
            ],
            counts: { open: 3, closed: 1, needs_you: 1 },
          });
        }
        if (url.startsWith("/api/v1/tasks")) {
          return json({
            tasks: [
              {
                id: "todo_1",
                manager: "assistant",
                title: "Review API contract",
                phase: "needs_you",
                updated_at: "2026-12-01T11:00:00Z",
                wait: { kind: "user", reason: "Confirm schema" },
              },
              {
                id: "todo_2",
                manager: "assistant",
                title: "Completed migration",
                phase: "done",
                updated_at: "2026-12-01T09:00:00Z",
              },
            ],
            counts: { open: 2, closed: 1, needs_you: 1 },
            next_cursor: "page2",
          });
        }
        return json({});
      }),
    );

    act(() => root.render(<TasksBasicPage />));
    await flush();

    expect(taskManagers).toEqual([target]);
    expect(getCachedTaskList(target ?? undefined)?.tasks).toHaveLength(2);

    // Zero board requests and zero legacy /todos requests.
    expect(requestedUrls.some((u) => u.includes("board"))).toBe(false);
    expect(requestedUrls.some((u) => u.includes("/todos"))).toBe(false);
    expect(host.textContent).toContain("Review API contract");
    expect(host.textContent).toContain("Confirm schema");
    expect(host.textContent).not.toContain("Completed migration");

    // Load more cursor pagination.
    const loadMoreBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.load_more")))!;
    expect(loadMoreBtn).toBeTruthy();
    act(() => loadMoreBtn.click());
    await flush();
    expect(host.textContent).toContain("Second page item");

    // Switch filter to Done.
    const doneTab = [...host.querySelectorAll('[role="tab"]')].find((el) => el.textContent?.includes(t("tasks-core.filter_done"))) as HTMLElement;
    act(() => doneTab.click());
    await flush();
    expect(host.textContent).toContain("Completed migration");
    expect(host.textContent).not.toContain("Review API contract");

    // Quick create task.
    const newBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.new_task")))!;
    act(() => newBtn.click());
    await flush();
    const form = host.querySelector<HTMLFormElement>('[data-testid="tasks-create-form"]')!;
    const titleInput = form.querySelector<HTMLInputElement>("input")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => {
      setter.call(titleInput, "Draft release notes");
      titleInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await flush();
    expect(location.pathname).toBe("/tasks/todo_created");
    expect(new Set(taskManagers)).toEqual(new Set([target]));
  });

  it("shows calm kernel-off state when backend returns 409 tasks_contracts_unavailable", async () => {
    vi.stubGlobal("fetch", vi.fn(() => json({ code: "tasks_contracts_unavailable", error: "off" }, 409)));
    act(() => root.render(<TasksBasicPage />));
    await flush();
    expect(host.querySelector('[data-testid="tasks-kernel-off"]')).not.toBeNull();
    expect(host.textContent).toContain(t("tasks-core.kernel_off_title"));
  });
});

describe("TaskDetailView independent (manager, id) cold read and 5 closed loops", () => {
  it("cold-reads a task not present in the list, renders all 5 loops, and executes core write actions", async () => {
    const requests: { method: string; url: string; manager: string | null }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        const headers = new Headers(init?.headers);
        requests.push({ method, url, manager: headers.get(MANAGER_HEADER) });

        if (url.includes("/images/img_1")) {
          return Promise.resolve(new Response(new Blob(["png-bytes"], { type: "image/png" }), { status: 200 }));
        }
        if (url.endsWith("/timeline")) {
          return json({
            id: "todo_cold_51",
            manager: "team-mgr",
            events: [
              { kind: "created", at: "2026-12-01T08:00:00Z", cause_ref: { kind: "task", id: "todo_prev" } },
              { kind: "started", at: "2026-12-01T08:05:00Z" },
              { kind: "delivered", at: "2026-12-01T10:25:00Z", cause_ref: { kind: "external_run", id: "github_actions/run-9001" } },
            ],
          });
        }
        if (method === "GET" && url.endsWith("/api/v1/tasks/todo_cold_51")) {
          return json(makeRichDetail());
        }
        if (url.endsWith("/done-check")) {
          return json({ verdict: "not_done", applied: true });
        }
        if (url.includes("/asks/") && url.endsWith("/answer")) {
          return json({ ask: "todo:decision@2026-12-01T10:00:00Z", outcome: "answered" });
        }
        return json({
          ok: true,
          task: {
            id: "todo_cold_51",
            manager: "team-mgr",
            title: "Ship Core Tasks Web UI",
            notes: "Keep flat list minimal and fast.",
            created_at: "2026-12-01T08:00:00Z",
            updated_at: "2026-12-01T10:35:00Z",
            quiet: true,
          },
        });
      }),
    );

    history.replaceState(null, "", "/tasks/todo_cold_51?manager=team-mgr");
    act(() => root.render(<TaskDetailView taskId="todo_cold_51" manager="team-mgr" />));
    await flush();

    // Verify cold read hit GET /api/v1/tasks/todo_cold_51 with X-Persona-Manager: team-mgr
    expect(requests.some((r) => r.method === "GET" && r.url === "/api/v1/tasks/todo_cold_51" && r.manager === "team-mgr")).toBe(true);
    expect(requests.some((r) => r.method === "GET" && r.url === "/api/v1/tasks/todo_cold_51/timeline" && r.manager === "team-mgr")).toBe(true);
    expect(requests.some((r) => r.method === "GET" && r.url === "/api/v1/tasks/todo_cold_51/images/img_1" && r.manager === "team-mgr")).toBe(true);

    // Loop 2: Brief, criteria & rounds
    expect(host.querySelector('[data-testid="task-brief-section"]')?.textContent).toContain("Deliver minimalist /tasks list");
    expect(host.textContent).toContain("Zero board requests");
    expect(host.textContent).toContain("Verified by unit tests");

    // Loop 3: Ask card, start retry, and recorded decisions
    expect(host.querySelector('[data-testid="task-ask-card"]')?.textContent).toContain("Approve the flat /tasks release scope?");
    expect(host.querySelector('[data-testid="task-start-error"]')?.textContent).toContain("Agent launcher timed out");
    expect(host.querySelector('[data-testid="task-decisions-section"]')?.textContent).toContain("Target icon");

    // Loop 4: Gates, 3 link roles (delivery/reference/context), timeline with cause_ref, images
    expect(host.querySelector('[data-testid="task-gates-section"]')?.textContent).toContain("pull/20112");
    expect(host.querySelector('[data-link-role="delivery"]')?.textContent).toContain("P2-9 Web Core PR");
    expect(host.querySelector('[data-link-role="reference"]')?.textContent).toContain("Architecture Spec");
    expect(host.querySelector('[data-link-role="context"]')?.textContent).toContain("Tasks Evolution Context");
    expect(host.querySelector('[data-testid="task-timeline-section"]')?.textContent).toContain("github_actions/run-9001");
    expect(host.querySelector('[data-testid="task-timeline-section"]')?.textContent).toContain("todo_prev");

    // Loop 5: Linked agents & external_run
    expect(host.querySelector('[data-testid="task-agents-section"]')?.textContent).toContain("Frontend worker");
    expect(host.querySelector('[data-testid="task-external-run-section"]')?.textContent).toContain("github_actions / run-9001");
    expect(host.querySelector('[data-testid="task-external-run-section"]')?.textContent).toContain("CI web verification running");

    // Trigger Loop 3 decision answer button
    const optBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Ship flat core"))!;
    act(() => optBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "POST" && r.url.includes("/asks/todo%3Adecision%402026-12-01T10%3A00%3A00Z/answer"))).toBe(true);

    // Trigger Loop 4 satisfy gate
    const satisfyBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("tasks-core.gate_satisfy"))!;
    act(() => satisfyBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "POST" && r.url === "/api/v1/tasks/todo_cold_51/gates/blk_1/satisfy")).toBe(true);

    // Trigger Loop 5 open agent navigation
    const openAgentBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.agent_open")))!;
    act(() => openAgentBtn.click());
    await flush();
    expect(location.pathname).toBe("/s/mac-studio/sess_abc");

    // Loop 1 mutations: Mark done, Quiet, Seen, Re-check, and Delete confirmation dialog
    const doneBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.action_complete")))!;
    act(() => doneBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "PATCH" && r.url === "/api/v1/tasks/todo_cold_51")).toBe(true);

    const quietBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.action_quiet_on")))!;
    act(() => quietBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "PUT" && r.url === "/api/v1/tasks/todo_cold_51/quiet")).toBe(true);

    const seenBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.action_mark_seen")))!;
    act(() => seenBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "PUT" && r.url === "/api/v1/tasks/todo_cold_51/seen")).toBe(true);

    const checkBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.action_done_check")))!;
    act(() => checkBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "POST" && r.url === "/api/v1/tasks/todo_cold_51/done-check")).toBe(true);

    // Loop 5 clear external run
    const clearExtBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("tasks-core.external_run_clear"))!;
    act(() => clearExtBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "DELETE" && r.url === "/api/v1/tasks/todo_cold_51/external-run")).toBe(true);

    // Delete uses in-app confirmation Dialog (never window.confirm)
    const deleteBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.action_delete")))!;
    act(() => deleteBtn.click());
    await flush();
    const dialog = document.body.querySelector('[role="dialog"]')!;
    expect(dialog).toBeTruthy();
    const confirmDeleteBtn = [...dialog.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.action_delete")))!;
    act(() => confirmDeleteBtn.click());
    await flush();
    expect(requests.some((r) => r.method === "DELETE" && r.url === "/api/v1/tasks/todo_cold_51")).toBe(true);
  });

  it("treats ONLY strict 404 task_not_found as deleted; preserves URL and offers Retry when offline", async () => {
    // 1. Offline 503 preserves URL and retries cleanly.
    let attempt = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = String(input);
        if (url.endsWith("/timeline")) return json({ id: "todo_offline", manager: "remote", events: [] });
        attempt++;
        if (attempt === 1) {
          return json({ code: "assistant_offline", error: "assistant offline" }, 503);
        }
        return json(makeRichDetail({ id: "todo_offline", manager: "remote", title: "Recovered after retry" }));
      }),
    );

    history.replaceState(null, "", "/tasks/todo_offline?manager=remote");
    act(() => root.render(<TaskDetailView taskId="todo_offline" manager="remote" />));
    await flush();

    expect(host.querySelector('[data-testid="task-detail-error"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="task-detail-deleted"]')).toBeNull();
    expect(location.pathname + location.search).toBe("/tasks/todo_offline?manager=remote");

    const retryBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.retry")))!;
    act(() => retryBtn.click());
    await flush();
    expect(host.querySelector('[data-testid="task-detail-view"]')).not.toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("tasks-core.title_label")}"]`)?.value).toBe("Recovered after retry");

    // 2. Plain 404 WITHOUT task_not_found code is NOT treated as deleted.
    vi.stubGlobal("fetch", vi.fn(() => json({ error: "proxy not found" }, 404)));
    act(() => root.render(<TaskDetailView taskId="todo_proxy_404" manager="remote" />));
    await flush();
    expect(host.querySelector('[data-testid="task-detail-error"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="task-detail-deleted"]')).toBeNull();

    // 3. Strict 404 with code "task_not_found" shows deleted screen.
    vi.stubGlobal("fetch", vi.fn(() => json({ code: "task_not_found", error: "not found" }, 404)));
    act(() => root.render(<TaskDetailView taskId="todo_gone" manager="remote" />));
    await flush();
    expect(host.querySelector('[data-testid="task-detail-deleted"]')).not.toBeNull();
  });

  it("hides dismissed decide asks using durable decision_review across reload and cold-open, and restores on Undo", async () => {
    const calls: { method: string; url: string; body: unknown }[] = [];
    let dismissed = false;
    const reviewAt = "2026-12-01T09:59:30Z";
    const askPayload = {
      verdict: "Approve the flat /tasks release scope?",
      outcome: "decide",
      asked_at: "2026-12-01T10:00:00Z",
      options: [{ label: "Ship flat core" }, { label: "Hold for review" }],
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ method, url, body });

        if (url.endsWith("/timeline")) {
          return json({ id: "todo_dismiss", manager: "team-mgr", events: [] });
        }
        if (url.endsWith("/decision-dismiss")) {
          dismissed = true;
          return json({ review_at: reviewAt, dismissal_id: "dismiss_receipt_1" });
        }
        if (url.endsWith("/decision-undo-dismiss")) {
          dismissed = false;
          return json({ review_at: reviewAt });
        }
        if (url.endsWith("/tasks/todo_dismiss")) {
          // Real manager keeps returning `ask` after dismiss; durable dismissal is signaled by `decision_review.dismissal_id`.
          return json(
            makeRichDetail({
              id: "todo_dismiss",
              images: [],
              supervision: {
                state: "needs_user",
                reviews: [{ at: reviewAt, verdict: "needs_user", note: "Pick rollout scope" }],
              },
              ask: askPayload,
              decision_review: dismissed
                ? { review_at: reviewAt, dismissal_id: "dismiss_receipt_1" }
                : { review_at: reviewAt },
            }),
          );
        }
        if (url.endsWith("/tasks/todo_other")) {
          return json(makeRichDetail({ id: "todo_other", images: [], ask: null }));
        }
        return json({});
      }),
    );

    act(() => root.render(<TaskDetailView taskId="todo_dismiss" manager="team-mgr" />));
    await flush();

    // Dismiss decision -> sends review_at from supervision review round (not asked_at key).
    const dismissBtn = [...host.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === t("tasks-core.ask_dismiss"),
    )!;
    expect(dismissBtn).toBeTruthy();
    act(() => dismissBtn.click());
    await flush();

    const dismissCall = calls.find((c) => c.method === "POST" && c.url === "/api/v1/tasks/todo_dismiss/decision-dismiss");
    expect(dismissCall?.body).toEqual({ review_at: reviewAt });

    // Even though the real manager keeps returning `ask`, the interactive decision options are hidden and Undo stays reachable.
    expect(host.textContent).not.toContain("Approve the flat /tasks release scope?");
    expect(host.textContent).not.toContain("Ship flat core");
    expect(host.textContent).toContain(t("tasks-core.ask_dismissed_label"));
    expect(
      [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("tasks-core.ask_undo_dismiss")),
    ).toBeTruthy();

    // Switch away to another task and cold-open back (no in-memory dismissReceipt): durable decision_review still hides ask and offers Undo.
    act(() => root.render(<TaskDetailView taskId="todo_other" manager="team-mgr" />));
    await flush();
    expect(
      [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("tasks-core.ask_undo_dismiss")),
    ).toBeUndefined();

    clearTaskCache();
    act(() => root.render(<TaskDetailView taskId="todo_dismiss" manager="team-mgr" />));
    await flush();
    expect(host.textContent).not.toContain("Approve the flat /tasks release scope?");
    const coldUndoBtn = [...host.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === t("tasks-core.ask_undo_dismiss"),
    )!;
    expect(coldUndoBtn).toBeTruthy();

    // Clicking Undo sends both review_at and dismissal_id and makes the decision ask interactive again.
    act(() => coldUndoBtn.click());
    await flush();

    const undoCall = calls.find(
      (c) => c.method === "POST" && c.url === "/api/v1/tasks/todo_dismiss/decision-undo-dismiss",
    );
    expect(undoCall?.body).toEqual({ review_at: reviewAt, dismissal_id: "dismiss_receipt_1" });
    expect(host.textContent).toContain("Approve the flat /tasks release scope?");
    expect(host.textContent).toContain("Ship flat core");
    expect(
      [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("tasks-core.ask_undo_dismiss")),
    ).toBeUndefined();
  });

  it("keeps task image blob URLs alive across detail reloads and revokes only on unmount", async () => {
    let imageFetches = 0;
    const revokeSpy = vi.fn();
    URL.revokeObjectURL = revokeSpy;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = String(input);
        if (url.includes("/images/img_1")) {
          imageFetches++;
          return Promise.resolve(new Response(new Blob(["png-bytes"], { type: "image/png" }), { status: 200 }));
        }
        if (url.endsWith("/timeline")) {
          return json({ id: "todo_img_stable", manager: "team-mgr", events: [] });
        }
        if (url.endsWith("/quiet") && init?.method === "PUT") {
          return json({
            task: {
              id: "todo_img_stable",
              manager: "team-mgr",
              title: "Image stability task",
              notes: "",
              created_at: "2026-12-01T08:00:00Z",
              updated_at: "2026-12-01T10:35:00Z",
              quiet: true,
            },
          });
        }
        return json(
          makeRichDetail({
            id: "todo_img_stable",
            title: "Image stability task",
            images: [
              {
                id: "img_1",
                mime: "image/png",
                width: 400,
                height: 300,
                url: "/api/v1/tasks/todo_img_stable/images/img_1?manager=team-mgr",
                name: "mockup.png",
              },
            ],
          }),
        );
      }),
    );

    act(() => root.render(<TaskDetailView taskId="todo_img_stable" manager="team-mgr" />));
    await flush();

    expect(imageFetches).toBe(1);
    expect(revokeSpy).toHaveBeenCalledTimes(0);

    // Triggering a mutation reloads detail with a new images array reference; existing blob URL must NOT be revoked or re-fetched.
    const quietBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("tasks-core.action_quiet_on")))!;
    act(() => quietBtn.click());
    await flush();

    expect(imageFetches).toBe(1);
    expect(revokeSpy).toHaveBeenCalledTimes(0);

    // Unmounting releases the object URL cleanly.
    act(() => root.unmount());
    expect(revokeSpy).toHaveBeenCalledTimes(1);
    root = createRoot(host);
  });

  it("drops unsafe URL schemes and userinfo URLs from task links and external run", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = String(input);
        if (url.endsWith("/timeline")) {
          return json({ id: "todo_xss_1", manager: "team-mgr", events: [] });
        }
        const detail = makeRichDetail({
          id: "todo_xss_1",
          title: "Untrusted links task",
          images: [],
          external_run: {
            source: "ci",
            run_id: "run-bad",
            status: "running",
            updated_at: "2026-12-01T10:25:00Z",
            url: "javascript:alert(1)",
          },
        });
        return json({
          ...detail,
          links: [
            {
              id: "lk_js",
              kind: "doc",
              external_ref: "bad-js",
              role: "reference",
              label: "JS Link",
              url: "javascript:alert(1)",
              created_at: "2026-12-01T08:20:00Z",
              updated_at: "2026-12-01T08:20:00Z",
            },
            {
              id: "lk_data",
              kind: "doc",
              external_ref: "bad-data",
              role: "reference",
              label: "Data Link",
              url: "data:text/html,<script>alert(1)</script>",
              created_at: "2026-12-01T08:20:00Z",
              updated_at: "2026-12-01T08:20:00Z",
            },
            {
              id: "lk_userinfo",
              kind: "doc",
              external_ref: "bad-userinfo",
              role: "reference",
              label: "Userinfo Link",
              url: "https://user:pass@evil.example/secret",
              created_at: "2026-12-01T08:20:00Z",
              updated_at: "2026-12-01T08:20:00Z",
            },
            {
              id: "lk_rel",
              kind: "doc",
              external_ref: "bad-rel",
              role: "reference",
              label: "Single Slash Bypass",
              url: "https:/admin",
              created_at: "2026-12-01T08:20:00Z",
              updated_at: "2026-12-01T08:20:00Z",
            },
            {
              id: "lk_ok",
              kind: "github_pr",
              external_ref: "example/repo#99",
              role: "delivery",
              delivery_state: "open",
              label: "Safe PR",
              url: " https://example.com/pr/99 ",
              created_at: "2026-12-01T08:20:00Z",
              updated_at: "2026-12-01T08:20:00Z",
            },
          ],
        });
      }),
    );

    act(() => root.render(<TaskDetailView taskId="todo_xss_1" manager="team-mgr" />));
    await flush();

    const linksSection = host.querySelector('[data-testid="task-links-section"]')!;
    const linkAnchors = [...linksSection.querySelectorAll("a")];
    expect(linkAnchors.map((a) => a.getAttribute("href"))).toEqual(["https://example.com/pr/99"]);

    const extSection = host.querySelector('[data-testid="task-external-run-section"]')!;
    expect(extSection.querySelectorAll("a").length).toBe(0);
  });
});
