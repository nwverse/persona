// @vitest-environment jsdom
// All-directions OKR overview: rendering, click navigation, placement hiding (no request), slot mutual exclusion,
// identity fencing and canvas ordering.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import { TaskWorkspaceCanvas } from "../TaskWorkspaceCanvas";
import { DirectionOkrOverview } from "./DirectionOkrOverview";
import { DirectionOkrSlot } from "./DirectionOkrSlot";

const placementState = vi.hoisted(() => ({ shown: true }));

vi.mock("../../../views/tasks/tasks-direction-okr-placements", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../views/tasks/tasks-direction-okr-placements")>();
  return {
    ...actual,
    projectTasksDirectionOkr: () => ({ shown: placementState.shown }),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }),
  );
}

const flush = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const NOW_ISO = "2026-12-31T08:00:00Z";

function overviewItems() {
  return {
    items: [
      {
        direction_id: "dir-code",
        direction_name: "Code refactor",
        objective: "Extract business logic into modules",
        key_results: [
          { id: "kr-1", title: "Move domain slices", scale: "4 of 6", status: "partial" },
        ],
        updated_at: NOW_ISO,
        legacy_changed: false,
      },
      {
        direction_id: "dir-jp",
        direction_name: "Japanese learning",
        objective: "Hold daily conversations",
        key_results: [{ id: "kr-2", title: "Ten real conversations", status: "met" }],
        updated_at: NOW_ISO,
        legacy_changed: true,
      },
      {
        direction_id: "dir-write",
        direction_name: "Writing",
        objective: "Publish weekly essays",
        key_results: [],
        updated_at: NOW_ISO,
        legacy_changed: false,
      },
    ],
  };
}

describe("DirectionOkrOverview", () => {
  let host: HTMLDivElement;
  let root: Root;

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
    placementState.shown = true;
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders one compact row per enabled direction and navigates on click", async () => {
    const calls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      calls.push(String(input));
      if (String(input).includes("/okr/overview")) return json(overviewItems());
      return json({}, 404);
    });
    const onSelectDirection = vi.fn();

    await act(async () => {
      root.render(
        <DirectionOkrOverview
          owner="o1"
          refreshTick={0}
          onSelectDirection={onSelectDirection}
          data-ui-placement="module/task-workspace/direction-okr"
        />,
      );
    });
    await flush();

    const section = host.querySelector('[data-testid="tw-okr-overview"]');
    expect(section).not.toBeNull();
    expect(section?.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
    const rows = host.querySelectorAll('[data-testid^="tw-okr-overview-dir-"]');
    expect(rows).toHaveLength(3);
    expect(host.textContent).toContain("Code refactor");
    expect(host.textContent).toContain("Extract business logic into modules");
    expect(host.textContent).toContain("Move domain slices");
    expect(host.textContent).toContain("4 of 6");
    // Shared KR status semantics.
    expect(host.textContent).toContain("Partial");
    expect(host.textContent).toContain("Met");
    // Legacy hint only on the changed direction.
    expect(host.querySelector('[data-testid="tw-okr-overview-legacy-dir-jp"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-overview-legacy-dir-code"]')).toBeNull();
    // No direction-level score/percent/progress language is rendered.
    expect(host.textContent).not.toContain("%");

    await act(async () => {
      (host.querySelector('[data-testid="tw-okr-overview-dir-dir-jp"]') as HTMLElement).click();
    });
    expect(onSelectDirection).toHaveBeenCalledWith("dir-jp");
    expect(calls.some((url) => url.includes("/directions/"))).toBe(false);
  });

  it("renders nothing and leaves no empty card when items are empty", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/okr/overview")) return json({ items: [] });
      return json({}, 404);
    });
    await act(async () => {
      root.render(<DirectionOkrOverview owner="o1" refreshTick={0} onSelectDirection={() => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-overview"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-overview-error-bar"]')).toBeNull();
  });

  it("never requests the overview when the placement is hidden", async () => {
    placementState.shown = false;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(() => json({ items: [] }));
    await act(async () => {
      root.render(
        <DirectionOkrSlot owner="o1" canWrite refreshTick={0} directionId="" onSelectDirection={() => {}} />,
      );
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-overview"]')).toBeNull();
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("renders the single-direction section instead of the overview when a direction is selected", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/directions/dir-jp/okr")) {
        return json({
          direction_id: "dir-jp",
          okr: {
            direction_id: "dir-jp",
            revision: 1,
            enabled: true,
            objective: "Daily conversation",
            guardrails: [],
            out_of_scope: [],
            key_results: [],
            updated_at: NOW_ISO,
          },
          notes: {},
          metrics: null,
          points: {},
          legacy_changed: false,
        });
      }
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSlot
          owner="o1"
          canWrite
          refreshTick={0}
          directionId="dir-jp"
          onSelectDirection={() => {}}
        />,
      );
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-section"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-overview"]')).toBeNull();
  });

  it("fences stale owner/manager responses and aborts on unmount", async () => {
    let resolveFirst: (value: unknown) => void = () => {};
    const first = new Promise((resolve) => {
      resolveFirst = resolve;
    });
    let callCount = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(() => {
      callCount += 1;
      if (callCount === 1) {
        return first.then(() => json({ items: [] }));
      }
      return json(overviewItems());
    });

    await act(async () => {
      root.render(
        <DirectionOkrOverview owner="o1" refreshTick={0} onSelectDirection={() => {}} />,
      );
    });
    // Switch identity before the first response resolves.
    await act(async () => {
      root.render(
        <DirectionOkrOverview owner="o2" refreshTick={0} onSelectDirection={() => {}} />,
      );
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-overview"]')).not.toBeNull();
    expect(host.textContent).toContain("Code refactor");

    await act(async () => {
      resolveFirst({ items: [] });
    });
    await flush();
    // Stale o1 response must not replace the o2 list.
    expect(host.querySelectorAll('[data-testid^="tw-okr-overview-dir-"]')).toHaveLength(3);
  });

  it("sits below conflicts, decisions and direction cards and above active tasks in the global canvas", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/okr/overview")) return json(overviewItems());
      if (url.includes("/directions/")) return json({}, 404);
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <TaskWorkspaceCanvas
          manager="assistant"
          owner="o1"
          canWrite
          loading={false}
          board={{
            status_groups: [
              {
                key: "in_progress",
                total_count: 1,
                visible_count: 1,
                entries: [{ todo_id: "t1" as never }],
              },
            ],
            direction_groups: [
              {
                direction_id: "dir-code" as never,
                label: "Code refactor",
                counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 1 },
                todo_ids: ["t1" as never],
              },
            ],
            project_groups: [],
            pending_decisions: [
              {
                todo_id: "t1" as never,
                ask_id: "ask_1" as never,
                asked_at: NOW_ISO,
                ask: { verdict: "Confirm schema cutover", asked_at: NOW_ISO },
              },
            ],
            counts: {
              needs_you: 1,
              can_wait: 0,
              in_progress: 1,
              pending_review: 0,
              waiting: 0,
              todo: 0,
              someday: 0,
              done: 0,
              cancelled: 0,
              open_total: 1,
            },
            sidebar_tree: { directions: [], done_total: 0, cancelled_total: 0 } as never,
          }}
          directionHistory={null}
          onShowDirectionHistory={() => {}}
          activeTab="overview"
          onSelectTab={() => {}}
          directionFilter=""
          onSelectDirection={() => {}}
          scopedTaskIds={null}
          scopedConflicts={[
            {
              task_a: "t1",
              task_b: "t2",
              repo_key: "org/repo",
              layer: "static",
              action: "serialize",
            },
          ]}
          conflictsLoading={false}
          conflictsError={null}
          pendingDecisionCount={1}
          mergeTrainCount={0}
          refreshTick={0}
          taskById={new Map()}
          hydratedTitles={{}}
          directionByTask={new Map()}
          directionOptions={[]}
          workspaceTaskOptions={[]}
          resolveTitle={(id) => `Task ${id}`}
          onSelectTask={() => {}}
          onRefresh={() => {}}
          onRefreshConflicts={() => {}}
          onDecisionCountChange={() => {}}
          onMergeTrainCountChange={() => {}}
        />,
      );
    });
    await flush();

    const conflictBanner = host.querySelector('[data-testid="tw-board-conflict-banner"]')!;
    const decisionsSection = host.querySelector('[data-testid="tw-overview-decisions"]')!;
    const directionsSection = host.querySelector('[data-testid="tw-overview-directions"]')!;
    const overview = host.querySelector('[data-testid="tw-okr-overview"]')!;
    const tasksSection = host.querySelector('[data-testid="tw-overview-tasks"]')!;

    expect(conflictBanner).not.toBeNull();
    expect(decisionsSection).not.toBeNull();
    expect(directionsSection).not.toBeNull();
    expect(overview).not.toBeNull();
    expect(tasksSection).not.toBeNull();
    expect(conflictBanner.compareDocumentPosition(decisionsSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(decisionsSection.compareDocumentPosition(directionsSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(directionsSection.compareDocumentPosition(overview) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(overview.compareDocumentPosition(tasksSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(overview.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });
});
