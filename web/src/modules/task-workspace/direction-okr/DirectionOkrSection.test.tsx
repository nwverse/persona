// @vitest-environment jsdom
// Direction OKR section tests: new single-direction lightweight contract, independent metrics,
// legacy-change notice, placement and direction-switch fencing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import zhTaskWorkspace from "../locales/zh-Hans/task-workspace.json";
import jaTaskWorkspace from "../locales/ja/task-workspace.json";
import { TaskWorkspaceCanvas } from "../TaskWorkspaceCanvas";
import type { DirectionOkrSnapshot } from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";
import { DirectionOkrSlot } from "./DirectionOkrSlot";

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

const NOW_ISO = "2026-12-31T00:00:00Z";

function enabledSnapshot(directionId = "dir_refactor"): DirectionOkrSnapshot {
  return {
    direction_id: directionId,
    okr: {
      direction_id: directionId,
      revision: 2,
      enabled: true,
      objective: "Extract business logic from root packages into domain slices",
      guardrails: ["No new root packages."],
      out_of_scope: ["Cross-direction overview"],
      key_results: [
        {
          id: "kr-1",
          title: "Business logic moves into domain slices",
          scale: "0–100%",
          status: "met",
          criteria: ["Every non-test change lives in a module."],
          linked_task_ids: [],
        },
      ],
      updated_at: NOW_ISO,
    },
    notes: {
      "kr-1": {
        items: [{ id: "n1", direction_id: directionId, kr_id: "kr-1", text: "Slice extracted.", at: NOW_ISO }],
        next_cursor: "",
      },
    },
    metrics: null,
    points: {},
    legacy_changed: false,
  };
}

function emptySnapshot(directionId = "dir_empty"): DirectionOkrSnapshot {
  return {
    direction_id: directionId,
    okr: null,
    notes: {},
    metrics: null,
    points: {},
    legacy_changed: false,
  };
}

describe("DirectionOkrSection", () => {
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
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders a gentle not-enabled empty state and never calls the legacy URL", async () => {
    const calls: string[] = [];
    let mode: "empty" | "unavailable" = "empty";
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      calls.push(url);
      if (mode === "unavailable") return json({ code: "storage_unavailable" }, 503);
      return json(emptySnapshot("dir_empty"));
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    const bar = host.querySelector('[data-testid="tw-okr-empty-bar"]');
    expect(bar).not.toBeNull();
    expect(bar?.getAttribute("data-state")).toBe("not_enabled");
    expect(bar?.textContent).toContain("not enabled");
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();
    expect(calls.every((url) => url.includes("/directions/dir_empty/okr"))).toBe(true);
    expect(calls.some((url) => url.includes("/okr/directions/"))).toBe(false);

    mode = "unavailable";
    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={1} />);
    });
    await flush();
    expect(host.innerHTML).toBe("");
  });

  it("shows the closed state when the record exists but enabled=false", async () => {
    const closed = emptySnapshot("dir_closed");
    closed.okr = {
      direction_id: "dir_closed",
      revision: 1,
      enabled: false,
      objective: "",
      guardrails: [],
      out_of_scope: [],
      key_results: [],
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(closed));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_closed" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    const bar = host.querySelector('[data-testid="tw-okr-empty-bar"]');
    expect(bar?.getAttribute("data-state")).toBe("closed");
    expect(bar?.textContent).toContain("turned off");
    expect(host.textContent).not.toContain("Out of scope");
  });

  it("keeps independent metrics visible when OKR is disabled", async () => {
    const snapshot = emptySnapshot("dir_indep");
    snapshot.metrics = {
      direction_id: "dir_indep",
      revision: 1,
      enabled: true,
      metrics: [{ id: "m1", title: "Dispatch latency", unit: "ms", baseline: 120, target: 80 }],
      table: null,
    };
    snapshot.points = {
      m1: {
        items: [{ id: "p1", direction_id: "dir_indep", metric_id: "m1", value: 90, at: NOW_ISO }],
        next_cursor: "",
      },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(snapshot));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_indep" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-empty-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-metrics-section"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-metric-m1"]')).not.toBeNull();
  });

  it("renders metric latest value, chart and table; an empty metric shows its quiet empty state", async () => {
    const snapshot = enabledSnapshot("dir_metrics");
    snapshot.metrics = {
      direction_id: "dir_metrics",
      revision: 1,
      enabled: true,
      metrics: [
        { id: "m1", title: "Latency", unit: "ms", baseline: 120, target: 80 },
        { id: "m2", title: "Empty metric" },
      ],
      table: { title: "Manual table", columns: ["Repo", "Count"], rows: [["core", "3"]] },
    };
    snapshot.points = {
      m1: {
        items: [
          { id: "p3", direction_id: "dir_metrics", metric_id: "m1", value: 90, at: "2026-12-30T00:00:00Z" },
          { id: "p2", direction_id: "dir_metrics", metric_id: "m1", value: 100, at: "2026-12-29T00:00:00Z" },
          { id: "p1", direction_id: "dir_metrics", metric_id: "m1", value: 110, at: "2026-12-28T00:00:00Z" },
        ],
        next_cursor: "",
      },
      m2: { items: [], next_cursor: "" },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(snapshot));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_metrics" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    // A metric definition without readings still renders its card with a quiet empty state.
    const emptyMetric = host.querySelector('[data-testid="tw-okr-metric-m2"]');
    expect(emptyMetric).not.toBeNull();
    expect(emptyMetric?.textContent).toContain("No data");
    expect(host.querySelector('[data-testid="tw-okr-trend-empty"]')).not.toBeNull();
    const latest = host.querySelector('[data-testid="tw-okr-metric-latest-m1"]');
    expect(latest?.textContent).toContain("90 ms");
    expect(host.querySelector('[data-testid="tw-okr-metric-baseline-m1"]')?.textContent).toContain("120 ms");
    expect(host.querySelector('[data-testid="tw-okr-metric-target-m1"]')?.textContent).toContain("80 ms");
    expect(host.querySelectorAll('[data-testid="tw-okr-trend-chart"] circle')).toHaveLength(3);

    const table = host.querySelector('[data-testid="tw-okr-metrics-table"]');
    expect(table).not.toBeNull();
    expect(table?.textContent).toContain("Manual table");
    expect(table?.textContent).toContain("Repo");
    expect(table?.textContent).toContain("core");
    expect(table?.querySelectorAll('[data-testid^="tw-okr-table-row-"] tr, tbody tr')).toHaveLength(1);
  });

  it("renders a zero-value and an order-only reading in the chart", async () => {
    const snapshot = enabledSnapshot("dir_order");
    snapshot.metrics = {
      direction_id: "dir_order",
      revision: 1,
      enabled: true,
      metrics: [{ id: "mz", title: "Count", unit: "count" }],
    };
    snapshot.points = {
      mz: {
        items: [
          { id: "z1", direction_id: "dir_order", metric_id: "mz", value: 0, order: 2 },
          { id: "o1", direction_id: "dir_order", metric_id: "mz", value: 5, order: 1 },
        ],
        next_cursor: "",
      },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(snapshot));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_order" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-trend-chart"]')).not.toBeNull();
    expect(host.querySelectorAll('[data-testid="tw-okr-trend-chart"] circle')).toHaveLength(2);
    expect(host.querySelector('[data-testid="tw-okr-metric-latest-mz"]')?.textContent).toContain("0 count");
  });

  it("loads more metric points with the embedded cursor and de-duplicates", async () => {
    const snapshot = enabledSnapshot("dir_points");
    snapshot.metrics = {
      direction_id: "dir_points",
      revision: 1,
      enabled: true,
      metrics: [{ id: "m1", title: "Latency", unit: "ms" }],
    };
    snapshot.points = {
      m1: {
        items: [{ id: "p3", direction_id: "dir_points", metric_id: "m1", value: 90, at: NOW_ISO }],
        next_cursor: "cur-m1",
      },
    };
    const requested: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      requested.push(url);
      if (url.includes("metric_id=m1")) {
        expect(url).toContain("cursor=cur-m1");
        return json({
          items: [
            { id: "p3", direction_id: "dir_points", metric_id: "m1", value: 90, at: NOW_ISO },
            { id: "p2", direction_id: "dir_points", metric_id: "m1", value: 100, at: NOW_ISO },
          ],
        });
      }
      return json(snapshot);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_points" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    const button = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-metric-loadmore-m1"]')!;
    expect(button).toBeTruthy();
    await act(async () => button.click());
    await flush();
    // p3 is duplicated by the page and de-duplicated; p2 is appended.
    expect(host.querySelectorAll('[data-testid="tw-okr-trend-chart"] circle')).toHaveLength(2);
    expect(
      requested.some((url) => url.includes("metric_id=m1") && url.includes("cursor=cur-m1")),
    ).toBe(true);
    expect(host.querySelector('[data-testid="tw-okr-metric-loadmore-m1"]')).toBeNull();
  });

  it("shows the metrics board for a table-only definition without points", async () => {
    const snapshot = enabledSnapshot("dir_table");
    snapshot.metrics = {
      direction_id: "dir_table",
      revision: 1,
      enabled: true,
      // No metric definitions at all; the manual table alone makes the board visible.
      metrics: [],
      table: { title: "Manual table", columns: ["A", "B"], rows: [["x", "y"]] },
    };
    snapshot.points = {};
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(snapshot));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_table" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-metrics-section"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-metrics-table"]')).not.toBeNull();
    expect(host.querySelector('[data-testid^="tw-okr-metric-"]')).toBeNull();
  });

  it("hides the metrics board entirely when metrics.enabled is false", async () => {
    const snapshot = enabledSnapshot("dir_off");
    snapshot.metrics = {
      direction_id: "dir_off",
      revision: 1,
      enabled: false,
      metrics: [{ id: "m1", title: "Latency" }],
    };
    snapshot.points = {
      m1: { items: [{ id: "p1", direction_id: "dir_off", metric_id: "m1", value: 1 }], next_cursor: "" },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(snapshot));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_off" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-metrics-section"]')).toBeNull();
  });

  it("shows the legacy_changed notice once and lets the reader dismiss it", async () => {
    const snapshot = enabledSnapshot("dir_legacy");
    snapshot.legacy_changed = true;
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(snapshot));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_legacy" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    const banner = host.querySelector('[data-testid="tw-okr-legacy-banner"]');
    expect(banner?.textContent).toContain("older version");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-legacy-dismiss"]')!.click();
    });
    expect(host.querySelector('[data-testid="tw-okr-legacy-banner"]')).toBeNull();
  });

  it("does not let a slow response from the previous direction paint the current one", async () => {
    let resolveSlow: (() => void) | null = null;
    const slowGate = new Promise<void>((resolve) => {
      resolveSlow = resolve;
    });

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/directions/dir-a/okr")) {
        return slowGate.then(() => json(enabledSnapshot("dir-a")));
      }
      if (url.includes("/directions/dir-b/okr")) {
        return json(enabledSnapshot("dir-b"));
      }
      return json({}, 404);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir-a" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();
    // The slow direction has not resolved yet; nothing is rendered.
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir-b" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-objective"]')?.textContent).toContain(
      "domain slices",
    );
    expect(host.textContent).not.toContain("dir-a");

    // The old request resolves after the switch. Abort/alive fencing must drop it.
    await act(async () => {
      resolveSlow?.();
      await slowGate;
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-objective"]')?.textContent).toContain("domain slices");
    expect(host.textContent).not.toContain("dir-a");
    expect(host.querySelectorAll('[data-testid="tw-okr-kr-kr-1"]')).toHaveLength(1);
  });

  it("places OKR strictly below conflicts/decisions and above active tasks in the canvas", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/directions/dir_refactor/okr")) return json(enabledSnapshot("dir_refactor"));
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
                direction_id: "dir_refactor" as never,
                label: "Core Slimming",
                counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 2, total: 4 },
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
              done: 2,
              cancelled: 0,
              open_total: 1,
            },
            sidebar_tree: {
              directions: [],
              done_total: 2,
              cancelled_total: 0,
            } as never,
          }}
          directionHistory={null}
          onShowDirectionHistory={() => {}}
          activeTab="overview"
          onSelectTab={() => {}}
          directionFilter="dir_refactor"
          directionLabel="Core Slimming"
          onSelectDirection={() => {}}
          scopedTaskIds={new Set(["t1"])}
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
    const okrSection = host.querySelector('[data-testid="tw-okr-section"]')!;
    const tasksSection = host.querySelector('[data-testid="tw-overview-tasks"]')!;

    expect(conflictBanner).not.toBeNull();
    expect(decisionsSection).not.toBeNull();
    expect(okrSection).not.toBeNull();
    expect(tasksSection).not.toBeNull();

    expect(conflictBanner.compareDocumentPosition(decisionsSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(decisionsSection.compareDocumentPosition(okrSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.compareDocumentPosition(tasksSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("mounts DirectionOkrSlot with placement attribute by default", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/directions/dir_refactor/okr")) {
        return json(enabledSnapshot("dir_refactor"));
      }
      return json({}, 404);
    });

    await act(async () => {
      root.render(<DirectionOkrSlot directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    const section = host.querySelector('[data-testid="tw-okr-section"]');
    expect(section?.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("keeps en, zh-Hans, and ja task-workspace OKR locale keys in exact parity", () => {
    const enKeys = Object.keys(enTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const zhKeys = Object.keys(zhTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const jaKeys = Object.keys(jaTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    expect(enKeys.length).toBeGreaterThan(20);
    expect(zhKeys).toEqual(enKeys);
    expect(jaKeys).toEqual(enKeys);
  });
});
