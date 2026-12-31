// @vitest-environment jsdom
// Lightweight key result layout: title/scale/status collapsed; expansion reveals exactly criteria, progress
// notes (paginated) and live linked tasks. Old reason/gap/next/evidence/verification/metric bindings are gone.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import type { TaskSummary } from "../../../features/tasks";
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
    "kr-1": [
      { id: "n3", direction_id: "dir_okr", kr_id: "kr-1", text: "Third note (newest).", at: T1 },
      { id: "n2", direction_id: "dir_okr", kr_id: "kr-1", text: "Second note.", at: T2 },
      { id: "n1", direction_id: "dir_okr", kr_id: "kr-1", text: "First note (oldest).", at: T0 },
    ],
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

  it("paginates progress notes with kr_id/cursor, appends and de-duplicates by note id", async () => {
    const pages: Record<string, unknown> = {
      "": {
        items: [
          { id: "n3", kr_id: "kr-1", text: "Third note (newest).", at: T1 },
          { id: "n2", kr_id: "kr-1", text: "Second note.", at: T2 },
          { id: "n1", kr_id: "kr-1", text: "First note (oldest).", at: T0 },
          { id: "n0", kr_id: "kr-1", text: "Even older note.", at: "2026-12-19T00:00:00Z" },
        ],
        next_cursor: "cur-page-2",
      },
      "cur-page-2": {
        items: [
          { id: "n0", kr_id: "kr-1", text: "Even older note.", at: "2026-12-19T00:00:00Z" },
          { id: "n-1", kr_id: "kr-1", text: "Oldest imported note." },
        ],
      },
    };

    const requested: string[] = [];
    mockFetch((url) => {
      requested.push(url);
      if (url.includes("/directions/dir_okr/okr?")) {
        const search = new URL(url, "http://hub.local").searchParams;
        const cursor = search.get("cursor") ?? "";
        const krId = search.get("kr_id");
        expect(krId).toBe("kr-1");
        const body = pages[cursor] ?? pages[""];
        return json(body);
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
    let notes = host.querySelectorAll('[data-testid^="tw-okr-kr-note-"]');
    expect(notes.length).toBe(4);
    expect(requested.some((url) => url.includes("kr_id=kr-1"))).toBe(true);
    expect(loadMore()).toBeTruthy();

    await act(async () => {
      loadMore().click();
    });
    await flush();
    notes = host.querySelectorAll('[data-testid^="tw-okr-kr-note-"]');
    expect(notes.length).toBe(5);
    // The second page request carried the opaque cursor returned by the first page.
    expect(requested.some((url) => url.includes("cursor=cur-page-2"))).toBe(true);
    expect(host.querySelector('[data-testid="tw-okr-kr-notes-loadmore-kr-1"]')).toBeNull();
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
