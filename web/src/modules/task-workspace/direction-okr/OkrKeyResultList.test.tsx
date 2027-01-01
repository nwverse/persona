// @vitest-environment jsdom
// Lightweight key result layout: title/scale/status collapsed; expansion reveals exactly criteria, progress
// notes (paginated) and live linked tasks. Old reason/gap/next/evidence/verification/metric bindings are gone.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import type { TaskSummary } from "../../../features/tasks";
import { setCachedTaskDetail, setCachedTaskList } from "../../../features/tasks";
import type { DirectionOkrSnapshot } from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";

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
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const T0 = "2026-12-20T09:00:00Z";
const T1 = "2026-12-28T10:00:00Z";
const T2 = "2026-12-21T09:00:00Z";

const SNAPSHOT: DirectionOkrSnapshot = {
  direction_id: "dir_okr",
  okr: {
    direction_id: "dir_okr",
    revision: 2,
    enabled: true,
    objective: "Core keeps only conversation, tasks, approval and history.",
    guardrails: ["No new hard dependencies.", "Keep data local-first."],
    out_of_scope: ["Cross-direction dashboards"],
    key_results: [
      {
        id: "kr-1",
        title: "Each capability installs independently",
        scale: "0–100%",
        status: "partial",
        criteria: ["Turn off every optional feature on an isolated hub.", "Finish one dispatch and approval."],
        linked_task_ids: ["task-known-1", "task-gone-2"],
      },
      {
        id: "kr-2",
        title: "Upgrades need no manual installs",
        status: "met",
        criteria: ["Upgrade from the previous stable release."],
        linked_task_ids: [],
      },
    ],
    updated_at: T1,
  },
  notes: {
    "kr-1": {
      items: [
        { id: "n3", direction_id: "dir_okr", kr_id: "kr-1", text: "Third note (newest).", at: T1 },
        { id: "n2", direction_id: "dir_okr", kr_id: "kr-1", text: "Second note.", at: T2 },
        { id: "n1", direction_id: "dir_okr", kr_id: "kr-1", text: "First note (oldest).", at: T0 },
      ],
      next_cursor: "cur-notes-1",
    },
  },
  metrics: null,
  points: {},
  legacy_changed: false,
};

const knownTask = {
  id: "task-known-1",
  manager: "assistant",
  title: "Migrate the recording package",
  phase: "working",
  updated_at: T1,
} as TaskSummary;

describe("DirectionOkrSection key-result layout", () => {
  let host: HTMLDivElement;
  let root: Root;
  let onSelectTask: (id: string, manager?: string) => void;

  beforeAll(async () => {
    await initI18n("en", {
      en: async () => ({
        default: Object.fromEntries(
          Object.entries(enTaskWorkspace).map(([k, v]) => [`task-workspace.${k}`, v]),
        ),
        fallbacks: {},
      }),
    });
  });

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    onSelectTask = vi.fn();
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  function mockFetch(handler?: (url: string) => Promise<Response>) {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (handler) return handler(url);
      if (url.includes("/directions/dir_okr/okr")) return json(SNAPSHOT);
      return json({}, 404);
    });
  }

  async function render(taskById = new Map([["task-known-1", knownTask]])) {
    mockFetch();
    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_okr"
          manager="assistant"
          owner="owner-1"
          canWrite
          refreshTick={0}
          taskById={taskById}
          onSelectTask={onSelectTask}
        />,
      );
    });
    await flush();
  }

  it("shows objective, guardrails and collapsed KR rows with scale and status only", async () => {
    await render();

    expect(host.querySelector('[data-testid="tw-okr-objective"]')?.textContent).toContain(
      "Core keeps only conversation",
    );
    expect(host.querySelector('[data-testid="tw-okr-guardrails"]')?.textContent).toContain(
      "No new hard dependencies.",
    );
    expect(host.querySelector('[data-testid="tw-okr-out-of-scope"]')?.textContent).toContain(
      "Cross-direction dashboards",
    );

    const row1 = host.querySelector('[data-testid="tw-okr-kr-kr-1"]');
    expect(row1).toBeTruthy();
    expect(row1?.getAttribute("data-status")).toBe("partial");
    expect(row1?.textContent).toContain("Partial");
    expect(row1?.textContent).toContain("0–100%");
    expect(row1?.textContent).toContain("Each capability installs independently");

    // Old fields are gone from both collapsed and expanded views.
    expect(host.textContent).not.toContain("Judgment basis");
    expect(host.textContent).not.toContain("Biggest gap");
    expect(host.textContent).not.toContain("Evidence");
    expect(host.textContent).not.toContain("Not verified yet");
    expect(host.querySelector('[data-testid="tw-okr-ratios"]')).toBeNull();
    expect(host.querySelector('[role="progressbar"]')).toBeNull();
  });

  it("expands exactly three zones: criteria, progress notes and linked tasks", async () => {
    await render();

    expect(host.querySelector('[data-testid="tw-okr-kr-detail-kr-1"]')).toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-toggle-kr-1"]')!.click();
    });
    await flush();

    const detail = host.querySelector('[data-testid="tw-okr-kr-detail-kr-1"]')!;
    expect(detail).toBeTruthy();

    const criteria = detail.querySelector('[data-testid="tw-okr-kr-criteria-kr-1"]')!;
    expect(criteria.textContent).toContain("Turn off every optional feature");

    const notes = detail.querySelector('[data-testid="tw-okr-kr-notes-kr-1"]')!;
    const noteTexts = [...notes.querySelectorAll('[data-testid^="tw-okr-kr-note-"]')].map((el) => el.textContent);
    expect(noteTexts).toEqual([
      expect.stringContaining("Third note"),
      expect.stringContaining("Second note"),
      expect.stringContaining("First note"),
    ]);

    const tasks = detail.querySelector('[data-testid="tw-okr-kr-tasks-kr-1"]')!;
    // Known task: live title, clickable and routed with its manager.
    const link = tasks.querySelector('[data-testid="tw-okr-task-link-task-known-1"]') as HTMLButtonElement;
    expect(link).toBeTruthy();
    expect(link.textContent).toContain("Migrate the recording package");
    await act(async () => {
      link.click();
    });
    expect(onSelectTask).toHaveBeenCalledWith("task-known-1", "assistant");

    // Unknown/deleted/unauthorized task: short-id placeholder only, no title and no click target.
    const placeholder = tasks.querySelector(
      '[data-testid="tw-okr-task-placeholder-task-gone-2"]',
    ) as HTMLElement;
    expect(placeholder).toBeTruthy();
    expect(placeholder.textContent).toMatch(/^Task .{1,8}$/);
    expect(placeholder.textContent).not.toContain("secret title");
    expect(tasks.querySelector('[data-testid="tw-okr-task-link-task-gone-2"]')).toBeNull();
    expect(tasks.querySelector("button")).toBe(link);
  });

  it("paginates progress notes with the embedded next_cursor, appends and de-duplicates by id", async () => {
    const requested: string[] = [];
    mockFetch((url) => {
      requested.push(url);
      if (url.includes("/directions/dir_okr/okr?")) {
        const search = new URL(url, "http://hub.local").searchParams;
        expect(search.get("kr_id")).toBe("kr-1");
        // The first continuation call reuses the cursor embedded in the aggregate page.
        expect(search.get("cursor")).toBe("cur-notes-1");
        return json({
          items: [
            { id: "n3", kr_id: "kr-1", text: "Third note (newest).", at: T1 },
            { id: "n0", kr_id: "kr-1", text: "Even older note.", at: "2026-12-19T00:00:00Z" },
          ],
        });
      }
      if (url.includes("/directions/dir_okr/okr")) return json(SNAPSHOT);
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_okr" owner="owner-1" canWrite refreshTick={0} />,
      );
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-toggle-kr-1"]')!.click();
    });
    await flush();

    const loadMore = () =>
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-notes-loadmore-kr-1"]')!;
    expect(loadMore()).toBeTruthy();

    await act(async () => {
      loadMore().click();
    });
    await flush();

    const notes = host.querySelectorAll('[data-testid^="tw-okr-kr-note-"]');
    // n3 is duplicated by the page and de-duplicated; n0 is appended once.
    expect(notes.length).toBe(4);
    expect(
      requested.some((url) => url.includes("kr_id=kr-1") && url.includes("cursor=cur-notes-1")),
    ).toBe(true);
    // No next_cursor on the page response: the button disappears.
    expect(host.querySelector('[data-testid="tw-okr-kr-notes-loadmore-kr-1"]')).toBeNull();
  });

  it("never leaks cached/list titles when the task left taskById or the live detail is rejected", async () => {
    const cachedTask = {
      id: "task-known-1",
      manager: "assistant",
      title: "CACHED SECRET TITLE",
      phase: "working",
      updated_at: T1,
    } as TaskSummary;
    // The task exists in historical detail and list caches, but the current scope map omits it.
    setCachedTaskDetail("assistant", "task-known-1", {
      task: cachedTask,
    } as never);
    setCachedTaskList("assistant", { tasks: [cachedTask] } as never);

    mockFetch();

    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_okr"
          manager="assistant"
          owner="owner-1"
          canWrite
          refreshTick={0}
          taskById={new Map()}
          onSelectTask={onSelectTask}
        />,
      );
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-toggle-kr-1"]')!.click();
    });
    await flush();

    const tasks = host.querySelector('[data-testid="tw-okr-kr-tasks-kr-1"]')!;
    const placeholder = tasks.querySelector(
      '[data-testid="tw-okr-task-placeholder-task-known-1"]',
    ) as HTMLElement;
    expect(placeholder).toBeTruthy();
    expect(placeholder.textContent).toMatch(/^Task .{1,8}$/);
    expect(tasks.textContent).not.toContain("CACHED SECRET TITLE");
    expect(tasks.querySelector('[data-testid="tw-okr-task-link-task-known-1"]')).toBeNull();
    expect(onSelectTask).not.toHaveBeenCalled();
  });

  describe("live detail access is re-checked for the same direction", () => {
    const LIVE_ID = "task-gone-2";
    const row = (testId: string) => host.querySelector(`[data-testid="tw-okr-task-${testId}-${LIVE_ID}"]`);
    // Each entry answers one detail read of LIVE_ID, in order.
    let detailReads: ((response: Response) => void)[];
    const liveDetail = (title: string) =>
      json({ task: { id: LIVE_ID, manager: "assistant", title, phase: "working", updated_at: T1 } });

    async function show(refreshTick: number, taskById = new Map([["task-known-1", knownTask]])) {
      await act(async () => {
        root.render(
          <DirectionOkrSection
            directionId="dir_okr"
            manager="assistant"
            owner="owner-1"
            canWrite
            refreshTick={refreshTick}
            taskById={taskById}
            onSelectTask={onSelectTask}
          />,
        );
      });
      await flush();
    }

    async function answer(index: number, response: Promise<Response>) {
      detailReads[index](await response);
      await flush();
    }

    function expectPlaceholder() {
      expect(row("link")).toBeNull();
      expect(row("placeholder")?.textContent).toMatch(/^Task .{1,8}$/);
      expect(row("placeholder")?.closest("button")).toBeNull();
      expect(host.textContent).not.toContain("LIVE TITLE");
    }

    beforeEach(async () => {
      detailReads = [];
      mockFetch((url) => {
        if (url.includes("/directions/dir_okr/okr")) return json(SNAPSHOT);
        if (url.includes(`/tasks/${LIVE_ID}`)) {
          return new Promise<Response>((resolve) => detailReads.push(resolve));
        }
        return json({}, 404);
      });
      await show(0);
      await act(async () => {
        host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-toggle-kr-1"]')!.click();
      });
      await flush();
      expect(detailReads).toHaveLength(1);
    });

    it("drops the old title on refresh and stays a placeholder once the task is gone", async () => {
      await answer(0, liveDetail("LIVE TITLE"));
      expect(row("link")?.textContent).toContain("LIVE TITLE");

      await show(1);
      // The new read is still pending: the earlier authorization no longer counts.
      expect(detailReads).toHaveLength(2);
      expectPlaceholder();

      await answer(1, json({ error: "not found" }, 404));
      expectPlaceholder();
    });

    it("shows the title again only after the refreshed read succeeds", async () => {
      await answer(0, liveDetail("LIVE TITLE"));
      await show(1);
      expectPlaceholder();
      await answer(1, liveDetail("Renamed task"));
      expect(row("link")?.textContent).toContain("Renamed task");
    });

    it("ignores a read that started before the refresh", async () => {
      await show(1);
      expect(detailReads).toHaveLength(2);
      await answer(0, liveDetail("LIVE TITLE"));
      expectPlaceholder();
      await answer(1, json({ error: "forbidden" }, 403));
      expectPlaceholder();
    });

    it("re-checks when the visible task set changes, but not when only the map is rebuilt", async () => {
      await answer(0, liveDetail("LIVE TITLE"));
      await show(0, new Map([["task-known-1", { ...knownTask }]]));
      expect(detailReads).toHaveLength(1);
      expect(row("link")?.textContent).toContain("LIVE TITLE");

      await show(0, new Map());
      expect(detailReads).toHaveLength(2);
      expectPlaceholder();
    });

    it("re-checks after the section's own refresh button", async () => {
      await answer(0, liveDetail("LIVE TITLE"));
      await act(async () => {
        host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-refresh"]')!.click();
      });
      await flush();
      expect(detailReads).toHaveLength(2);
      expectPlaceholder();
    });
  });

  it("renders an empty linked-task zone without fetching when no task ids exist", async () => {
    await render();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-toggle-kr-2"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-kr-tasks-empty"]')?.textContent).toContain(
      "No linked tasks.",
    );
  });
});
