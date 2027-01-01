import { afterEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import type { OkrMetricPoint, OkrProgressNote } from "../api";
import {
  buildChartPoints,
  formatOkrDelta,
  formatOkrValue,
  latestMetricPoint,
  mergeItemsById,
  notePageState,
  orderMetricPoints,
  pointPageState,
  shortTaskId,
  sortProgressNotes,
} from "./okr-model";

// OKR values are grouped as the interface language does (formatLocale), like the numbers around them (#40546).

/** The interface in `lang` on a system set to `system`. */
async function use(lang: string, system: string) {
  vi.spyOn(navigator, "languages", "get").mockReturnValue([system]);
  await initI18n(lang);
}

function point(partial: Partial<OkrMetricPoint> & Pick<OkrMetricPoint, "id" | "value">): OkrMetricPoint {
  return { direction_id: "d1", metric_id: "m1", ...partial };
}

function note(partial: Partial<OkrProgressNote> & Pick<OkrProgressNote, "id" | "text">): OkrProgressNote {
  return { direction_id: "d1", kr_id: "kr1", ...partial };
}

describe("OKR values in the interface language", () => {
  afterEach(async () => {
    vi.restoreAllMocks();
    await initI18n("zh-Hans");
  });

  it("keeps the system's region when it is in the interface language", async () => {
    await use("en", "en-IN");
    expect(formatOkrValue(1234567)).toBe("12,34,567");
    expect(formatOkrDelta(1234567)).toBe("+12,34,567");
    expect(formatOkrDelta(-1234567, "ms")).toBe("−12,34,567 ms");
  });

  it("uses the interface language on a system in another language", async () => {
    await use("en", "de-DE");
    expect(formatOkrValue(1234567)).toBe("1,234,567");
    expect(formatOkrValue(12.5, "ms")).toBe("12.5 ms");
    expect(formatOkrValue(87.25, "%")).toBe("87.3%");
    expect(formatOkrDelta(-1234.4)).toBe("−1,234");
  });

  it("renders zero and null values explicitly", () => {
    expect(formatOkrValue(0, "ms")).toBe("0 ms");
    expect(formatOkrValue(null, "ms")).toBe("—");
    expect(formatOkrValue(undefined)).toBe("—");
  });
});

describe("metric point ordering", () => {
  it("orders timed points newest-first regardless of arrival order", () => {
    const points = [
      point({ id: "p3", value: 30, at: "2026-12-29T00:00:00Z" }),
      point({ id: "p1", value: 10, at: "2026-12-27T00:00:00Z" }),
      point({ id: "p2", value: 20, at: "2026-12-28T00:00:00Z" }),
    ];
    expect(orderMetricPoints(points).map((p) => p.id)).toEqual(["p3", "p2", "p1"]);
    const chart = buildChartPoints(points);
    expect(chart.map((p) => p.value)).toEqual([30, 20, 10]);
    expect(chart.every((p) => Boolean(p.label))).toBe(true);
    expect(latestMetricPoint(points)?.id).toBe("p3");
  });

  it("sorts order-only legacy points by descending order and labels them without a time", () => {
    const points = [
      point({ id: "o2", value: 2, order: 2 }),
      point({ id: "o1", value: 1, order: 1 }),
      point({ id: "o0", value: 0 }),
    ];
    const ordered = orderMetricPoints(points);
    expect(ordered.map((p) => p.id)).toEqual(["o2", "o1", "o0"]);
    const chart = buildChartPoints(points);
    // Labels keep the legacy order number; the trailing order-less point falls back to its index.
    expect(chart.map((p) => p.label)).toEqual(["#2", "#1", "#3"]);
    expect(chart.find((p) => p.id === "o2")?.at).toBeUndefined();
    expect(latestMetricPoint(points)?.id).toBe("o2");
  });

  it("puts a timed reading ahead of 35 order-only readings in the first 30-point page", () => {
    const legacy = Array.from({ length: 35 }, (_, index) =>
      point({ id: `order-${index}`, value: index, order: index + 1 }),
    );
    const timed = point({ id: "timed-latest", value: 42, at: "2026-12-31T00:00:00Z" });
    // The server's descending scan puts the timed reading first, then order-only readings; its embedded
    // page carries at most 30. The client must keep that order even if the list arrives shuffled.
    const serverOrder = [timed, ...legacy.sort((a, b) => (b.order ?? 0) - (a.order ?? 0))];
    const firstPage = serverOrder.slice(0, 30);
    expect(firstPage).toHaveLength(30);
    const shuffled = [...firstPage].reverse();
    const sorted = orderMetricPoints(shuffled);
    expect(sorted[0]?.id).toBe("timed-latest");
    expect(latestMetricPoint(shuffled)?.id).toBe("timed-latest");
  });

  it("keeps a real zero reading instead of dropping it", () => {
    const points = [point({ id: "z", value: 0, at: "2026-12-30T00:00:00Z" })];
    expect(buildChartPoints(points)[0]?.value).toBe(0);
  });
});

describe("progress notes", () => {
  it("sorts newest first by time and keeps missing-time notes stable at the end", () => {
    const notes = [
      note({ id: "old", text: "old", at: "2026-12-20T00:00:00Z" }),
      note({ id: "new", text: "new", at: "2026-12-28T00:00:00Z" }),
      note({ id: "legacy", text: "legacy" }),
    ];
    expect(sortProgressNotes(notes).map((n) => n.id)).toEqual(["new", "old", "legacy"]);
  });

  it("merges pages and de-duplicates by note id", () => {
    const existing = [note({ id: "n1", text: "1" }), note({ id: "n2", text: "2" })];
    const incoming = [note({ id: "n2", text: "2" }), note({ id: "n3", text: "3" })];
    const merged = mergeItemsById(existing, incoming);
    expect(merged.map((n) => n.id)).toEqual(["n1", "n2", "n3"]);
  });

  it("treats an embedded page without next_cursor as exhausted", () => {
    expect(notePageState(undefined).exhausted).toBe(true);
    expect(notePageState({ items: [note({ id: "n1", text: "1" })] }).exhausted).toBe(true);
    expect(notePageState({ items: [note({ id: "n1", text: "1" })], next_cursor: "cur-1" }).cursor).toBe(
      "cur-1",
    );
    expect(
      pointPageState({ items: [], next_cursor: "cur-p" }).exhausted,
    ).toBe(false);
  });
});

describe("task placeholder ids", () => {
  it("keeps only a short suffix for task ids", () => {
    expect(shortTaskId("task_abcdef123456")).toBe("ef123456");
    expect(shortTaskId("todo-xyz")).toBe("xyz");
    expect(shortTaskId("t1")).toBe("t1");
  });
});
