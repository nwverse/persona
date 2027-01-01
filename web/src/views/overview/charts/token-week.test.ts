import { describe, expect, it } from "vitest";
import { t } from "../../../i18n";
import { localDayKey, tokenWeekBuckets, tokenWeekChart } from "./token-week";
import type { UsageDay } from "../../../lib/usage-history";

// Fixed "now": 2026-12-05 (a Saturday) local; the seven buckets end on 2026-12-04 (yesterday).
const now = new Date(2026, 11, 5, 10, 0, 0);
const BASE_DATES = [
  "2026-11-28",
  "2026-11-29",
  "2026-11-30",
  "2026-12-01",
  "2026-12-02",
  "2026-12-03",
  "2026-12-04",
] as const;

function usageDays(dates: readonly string[] = [...BASE_DATES, "2026-12-05"]): UsageDay[] {
  // fetchUsageDays(8) returns the last 8 days with the last = today; the window matches the seven ending yesterday.
  return dates.map((date, i) => ({
    date,
    in: 100 + i,
    out: 200 + i,
    cache_write: 300 + i,
    cache_read: 400 + i,
    req: 10 + i,
  }));
}

function withTZ<T>(zone: string, fn: () => T): T {
  const hadTZ = Object.prototype.hasOwnProperty.call(process.env, "TZ");
  const saved = process.env.TZ;
  const initialZone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  process.env.TZ = zone;
  try {
    return fn();
  } finally {
    if (!hadTZ || saved === undefined) {
      delete process.env.TZ;
      if (initialZone && Intl.DateTimeFormat().resolvedOptions().timeZone !== initialZone) {
        process.env.TZ = initialZone;
      }
    } else {
      process.env.TZ = saved;
    }
  }
}

function isLeapYear(year: number): boolean {
  return (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0;
}

function daysInMonth(year: number, month: number): number {
  const lengths = [31, isLeapYear(year) ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return lengths[month - 1]!;
}

/** Independent pure-integer Gregorian civil day decrement (no Date arithmetic). */
function prevCivilDay(y: number, m: number, d: number): [number, number, number] {
  if (d > 1) return [y, m, d - 1];
  if (m > 1) return [y, m - 1, daysInMonth(y, m - 1)];
  return [y - 1, 12, 31];
}

function formatCivil(y: number, m: number, d: number): string {
  return `${String(y).padStart(4, "0")}-${String(m).padStart(2, "0")}-${String(d).padStart(2, "0")}`;
}

/** Independent oracle: extracts `now`'s civil date in `timeZone` via Intl and steps backward with integer calendar math. */
function oracleWeekDates(at: Date, timeZone: string): { today: string; week: string[] } {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).formatToParts(at);
  let y = Number(parts.find((p) => p.type === "year")!.value);
  let m = Number(parts.find((p) => p.type === "month")!.value);
  let d = Number(parts.find((p) => p.type === "day")!.value);
  const today = formatCivil(y, m, d);
  const rev: string[] = [];
  for (let i = 0; i < 7; i++) {
    [y, m, d] = prevCivilDay(y, m, d);
    rev.push(formatCivil(y, m, d));
  }
  return { today, week: rev.reverse() };
}

function createPrng(seed: number): () => number {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6d2b79f5) >>> 0;
    let t = Math.imul(s ^ (s >>> 15), 1 | s);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 0x1_0000_0000;
  };
}

describe("tokenWeekBuckets", () => {
  it("returns seven local days oldest-first ending yesterday and aligns the four kinds", () => {
    const beforeMs = now.getTime();
    const buckets = tokenWeekBuckets(usageDays(), now);
    expect(now.getTime()).toBe(beforeMs);
    expect(buckets).toHaveLength(7);
    expect(buckets.map((b) => b.date)).toEqual([...BASE_DATES]);
    expect(buckets.at(-1)!.date).toBe("2026-12-04");
    const last = buckets.at(-1)!;
    expect(last.parts).toEqual({ in: 106, out: 206, cache_write: 306, cache_read: 406 });
    expect(last.total).toBe(106 + 206 + 306 + 406);
    expect(last.label).toBe("12/04");
  });

  it("zero-fills missing days and tolerates a null answer", () => {
    const buckets = tokenWeekBuckets([{ date: "2026-12-04", in: 5 }], now);
    expect(buckets[0]!.total).toBe(0);
    expect(buckets.at(-1)!.parts).toEqual({ in: 5, out: 0, cache_write: 0, cache_read: 0 });
    expect(tokenWeekBuckets(null, now).every((b) => b.total === 0)).toBe(true);
  });

  it("aligns yesterday and all seven buckets across spring-forward and fall-back DST in America/Los_Angeles", () => {
    withTZ("America/Los_Angeles", () => {
      // Anti-vacuity: verify the runtime actually observes 23h and 25h local days in America/Los_Angeles.
      expect(new Date(2026, 2, 9).getTime() - new Date(2026, 2, 8).getTime()).toBe(23 * 3_600_000);
      expect(new Date(2026, 10, 2).getTime() - new Date(2026, 10, 1).getTime()).toBe(25 * 3_600_000);

      // Spring-forward: 00:30 local on 2026-03-09 (23.5h after 2026-03-08 00:00).
      const springNow = new Date("2026-03-09T00:30:00-07:00");
      const springNowMs = springNow.getTime();
      const springDates = [
        "2026-03-01",
        "2026-03-02",
        "2026-03-03",
        "2026-03-04",
        "2026-03-05",
        "2026-03-06",
        "2026-03-07",
        "2026-03-08",
        "2026-03-09",
      ];
      const springBuckets = tokenWeekBuckets(usageDays(springDates), springNow);
      expect(springNow.getTime()).toBe(springNowMs);
      expect(springBuckets.map((b) => b.date)).toEqual([
        "2026-03-02",
        "2026-03-03",
        "2026-03-04",
        "2026-03-05",
        "2026-03-06",
        "2026-03-07",
        "2026-03-08",
      ]);
      expect(springBuckets.at(-1)!.label).toBe("03/08");
      // Index 7 in springDates is 2026-03-08 (107+207+307+407 = 1028), not 2026-03-07 (1024).
      expect(springBuckets.at(-1)!.total).toBe(107 + 207 + 307 + 407);
      expect(springBuckets.every((b) => localDayKey(b.at) === b.date)).toBe(true);

      // Fall-back: 23:30 local on 2026-11-01 (24.5h after 2026-11-01 00:00).
      const fallNow = new Date("2026-11-01T23:30:00-08:00");
      const fallRows: UsageDay[] = [
        ...usageDays(["2026-10-25", "2026-10-26", "2026-10-27", "2026-10-28", "2026-10-29", "2026-10-30", "2026-10-31"]),
        { date: "2026-11-01", in: 99_999, out: 99_999, cache_write: 99_999, cache_read: 99_999 },
      ];
      const fallBuckets = tokenWeekBuckets(fallRows, fallNow);
      expect(fallBuckets.map((b) => b.date)).toEqual([
        "2026-10-25",
        "2026-10-26",
        "2026-10-27",
        "2026-10-28",
        "2026-10-29",
        "2026-10-30",
        "2026-10-31",
      ]);
      expect(fallBuckets.at(-1)!.label).toBe("10/31");
      expect(fallBuckets.at(-1)!.total).toBe(106 + 206 + 306 + 406);
      expect(fallBuckets.some((b) => b.date === "2026-11-01")).toBe(false);
      expect(fallBuckets.every((b) => localDayKey(b.at) === b.date)).toBe(true);
    });
  });

  it("handles midnight DST jumps (America/Santiago, America/Havana) and half-hour DST (Australia/Lord_Howe)", () => {
    withTZ("America/Santiago", () => {
      // 2024-09-08 skipped 00:00 -> 01:00 in America/Santiago.
      expect(new Date(2024, 8, 8).getHours()).toBe(1);
      const springNow = new Date("2024-09-09T00:30:00-03:00");
      const springBuckets = tokenWeekBuckets(
        usageDays(["2024-09-02", "2024-09-03", "2024-09-04", "2024-09-05", "2024-09-06", "2024-09-07", "2024-09-08", "2024-09-09"]),
        springNow,
      );
      expect(springBuckets.map((b) => b.date)).toEqual([
        "2024-09-02",
        "2024-09-03",
        "2024-09-04",
        "2024-09-05",
        "2024-09-06",
        "2024-09-07",
        "2024-09-08",
      ]);
      expect(springBuckets.every((b) => localDayKey(b.at) === b.date)).toBe(true);

      // 2026-04-05 fell back at midnight (00:00-03 -> 2026-04-04 23:00-04).
      const fallNow = new Date("2026-04-05T23:30:00-04:00");
      const fallBuckets = tokenWeekBuckets(
        usageDays(["2026-03-29", "2026-03-30", "2026-03-31", "2026-04-01", "2026-04-02", "2026-04-03", "2026-04-04", "2026-04-05"]),
        fallNow,
      );
      expect(fallBuckets.map((b) => b.date)).toEqual([
        "2026-03-29",
        "2026-03-30",
        "2026-03-31",
        "2026-04-01",
        "2026-04-02",
        "2026-04-03",
        "2026-04-04",
      ]);
      expect(fallBuckets.every((b) => localDayKey(b.at) === b.date)).toBe(true);
    });

    withTZ("America/Havana", () => {
      expect(new Date(2026, 2, 8).getHours()).toBe(1);
      const buckets = tokenWeekBuckets(null, new Date("2026-03-09T00:15:00-04:00"));
      expect(buckets.map((b) => b.date)).toEqual([
        "2026-03-02",
        "2026-03-03",
        "2026-03-04",
        "2026-03-05",
        "2026-03-06",
        "2026-03-07",
        "2026-03-08",
      ]);
      expect(buckets.every((b) => localDayKey(b.at) === b.date)).toBe(true);
    });

    withTZ("Australia/Lord_Howe", () => {
      expect(new Date(2026, 3, 6).getTime() - new Date(2026, 3, 5).getTime()).toBe(24.5 * 3_600_000);
      expect(new Date(2026, 9, 5).getTime() - new Date(2026, 9, 4).getTime()).toBe(23.5 * 3_600_000);
      expect(tokenWeekBuckets(null, new Date("2026-04-05T23:45:00+10:30")).map((b) => b.date)).toEqual([
        "2026-03-29",
        "2026-03-30",
        "2026-03-31",
        "2026-04-01",
        "2026-04-02",
        "2026-04-03",
        "2026-04-04",
      ]);
      expect(tokenWeekBuckets(null, new Date("2026-10-05T00:15:00+11:00")).map((b) => b.date)).toEqual([
        "2026-09-28",
        "2026-09-29",
        "2026-09-30",
        "2026-10-01",
        "2026-10-02",
        "2026-10-03",
        "2026-10-04",
      ]);
    });
  });

  it("keeps distinct civil dates and excludes today across a skipped date-line day (Pacific/Apia)", () => {
    withTZ("Pacific/Apia", () => {
      // Anti-vacuity: 2011-12-30 never existed in Pacific/Apia (jumped UTC-10 -> UTC+14).
      expect(localDayKey(new Date(2011, 11, 30))).toBe("2011-12-31");
      const rows: UsageDay[] = [
        { date: "2011-12-29", in: 42 },
        { date: "2011-12-30", in: 0 },
        { date: "2011-12-31", in: 88_888 },
      ];
      const buckets = tokenWeekBuckets(rows, new Date("2011-12-31T12:00:00+14:00"));
      expect(buckets.map((b) => b.date)).toEqual([
        "2011-12-24",
        "2011-12-25",
        "2011-12-26",
        "2011-12-27",
        "2011-12-28",
        "2011-12-29",
        "2011-12-30",
      ]);
      expect(buckets[5]!.total).toBe(42);
      expect(buckets[6]!.total).toBe(0);
    });
  });

  it("handles year, leap-year, non-leap-year rollovers and invalid Date safely", () => {
    withTZ("UTC", () => {
      expect(tokenWeekBuckets(null, new Date("2026-01-03T00:05:00Z")).map((b) => b.date)).toEqual([
        "2025-12-27",
        "2025-12-28",
        "2025-12-29",
        "2025-12-30",
        "2025-12-31",
        "2026-01-01",
        "2026-01-02",
      ]);
      expect(tokenWeekBuckets(null, new Date("2024-03-03T00:05:00Z")).map((b) => b.date)).toEqual([
        "2024-02-25",
        "2024-02-26",
        "2024-02-27",
        "2024-02-28",
        "2024-02-29",
        "2024-03-01",
        "2024-03-02",
      ]);
      expect(tokenWeekBuckets(null, new Date("2025-03-03T00:05:00Z")).map((b) => b.date)).toEqual([
        "2025-02-24",
        "2025-02-25",
        "2025-02-26",
        "2025-02-27",
        "2025-02-28",
        "2025-03-01",
        "2025-03-02",
      ]);
      const invalid = tokenWeekBuckets([{ date: "2026-12-04", in: 10 }], new Date(NaN));
      expect(invalid).toHaveLength(7);
      expect(invalid.every((b) => Number.isNaN(b.at.getTime()) && b.total === 0)).toBe(true);
    });
  });

  it("matches an independent Gregorian civil-calendar oracle across seeded samples and DST zones", () => {
    const zones = [
      "UTC",
      "America/Los_Angeles",
      "Europe/Berlin",
      "America/Santiago",
      "America/Havana",
      "Australia/Lord_Howe",
      "Asia/Shanghai",
    ] as const;

    let hit23h = 0;
    let hit25h = 0;
    let hitHalfHourDst = 0;
    let hitMidnightSkip = 0;
    let hitLeapDay = 0;
    let hitYearRollover = 0;
    let totalChecks = 0;

    // Targeted transition anchors (plus deterministic PRNG sweep across 2024-2028) ensure every DST shape is exercised.
    const transitionAnchorsMs = [
      Date.parse("2024-03-01T00:15:00Z"),
      Date.parse("2024-09-08T04:15:00Z"),
      Date.parse("2024-09-09T03:30:00Z"),
      Date.parse("2025-01-01T00:30:00Z"),
      Date.parse("2026-03-09T07:30:00Z"),
      Date.parse("2026-03-30T00:15:00Z"),
      Date.parse("2026-04-05T13:15:00Z"),
      Date.parse("2026-04-06T03:30:00Z"),
      Date.parse("2026-10-04T13:15:00Z"),
      Date.parse("2026-10-25T22:30:00Z"),
      Date.parse("2026-11-02T07:30:00Z"),
    ];
    const startMs = Date.parse("2024-01-01T00:00:00Z");
    const spanMs = Date.parse("2029-01-01T00:00:00Z") - startMs;

    for (let zi = 0; zi < zones.length; zi++) {
      const zone = zones[zi]!;
      const rand = createPrng(0x52808 ^ ((zi + 1) * 0x9e3779b1));
      withTZ(zone, () => {
        const samples: number[] = [...transitionAnchorsMs];
        for (let s = 0; s < 60; s++) {
          samples.push(startMs + Math.floor(rand() * spanMs));
        }

        for (const ms of samples) {
          const sampleNow = new Date(ms);
          const { today, week } = oracleWeekDates(sampleNow, zone);
          // Populate distinct counts for every oracle day plus today (sentinel) and one day before the window.
          const rows: UsageDay[] = [
            ...week.map((date, idx) => ({
              date,
              in: (idx + 1) * 10,
              out: (idx + 1) * 20,
              cache_write: (idx + 1) * 30,
              cache_read: (idx + 1) * 40,
            })),
            { date: today, in: 777_777, out: 0, cache_write: 0, cache_read: 0 },
          ];
          // Randomly drop one day from rows to test zero-fill alongside aligned days.
          const dropIdx = Math.floor(rand() * 8);
          const inputRows = dropIdx < 7 ? rows.filter((_, idx) => idx !== dropIdx) : rows;

          const buckets = tokenWeekBuckets(inputRows, sampleNow);
          expect(sampleNow.getTime()).toBe(ms);
          expect(buckets).toHaveLength(7);
          expect(buckets.map((b) => b.date), `zone=${zone} now=${sampleNow.toISOString()}`).toEqual(week);

          for (let i = 0; i < 7; i++) {
            const b = buckets[i]!;
            expect(b.date).not.toBe(today);
            expect(b.label).toBe(b.date.slice(5).replace("-", "/"));
            expect(localDayKey(b.at), `zone=${zone} now=${sampleNow.toISOString()} day=${b.date}`).toBe(b.date);
            if (i === dropIdx) {
              expect(b.total).toBe(0);
              expect(b.parts).toEqual({ in: 0, out: 0, cache_write: 0, cache_read: 0 });
            } else {
              expect(b.total).toBe((i + 1) * 100);
              expect(b.parts).toEqual({
                in: (i + 1) * 10,
                out: (i + 1) * 20,
                cache_write: (i + 1) * 30,
                cache_read: (i + 1) * 40,
              });
            }
            if (b.date.endsWith("-02-29")) hitLeapDay++;
            if (b.at.getHours() === 1) hitMidnightSkip++;
            if (i + 1 < 7) {
              const stepHours = (buckets[i + 1]!.at.getTime() - b.at.getTime()) / 3_600_000;
              if (stepHours === 23) hit23h++;
              else if (stepHours === 25) hit25h++;
              else if (stepHours === 23.5 || stepHours === 24.5) hitHalfHourDst++;
            }
          }
          if (week[0]!.slice(0, 4) !== week[6]!.slice(0, 4)) hitYearRollover++;
          totalChecks++;
        }
      });
    }

    expect(totalChecks).toBe(zones.length * 71);
    expect(hit23h).toBeGreaterThan(0);
    expect(hit25h).toBeGreaterThan(0);
    expect(hitHalfHourDst).toBeGreaterThan(0);
    expect(hitMidnightSkip).toBeGreaterThan(0);
    expect(hitLeapDay).toBeGreaterThan(0);
    expect(hitYearRollover).toBeGreaterThan(0);
  });
});

describe("tokenWeekChart", () => {
  it("builds a validated stacked bar spec with four aligned series and shared labels", () => {
    const item = tokenWeekChart(tokenWeekBuckets(usageDays(), now));
    expect(item.type).toBe("chart");
    expect(item.kind).toBe("bar");
    expect(item.stacked).toBe(true);
    expect(item.unit).toBe(t("overview-morning.chart_unit_tokens"));
    expect(item.series).toHaveLength(4);
    for (const series of item.series ?? []) {
      expect(series.points).toHaveLength(7);
      expect(series.points.map((p) => p.label)).toEqual(item.series![0]!.points.map((p) => p.label));
    }
    expect(item.series!.map((s) => s.name)).toEqual([
      t("machines-usage.kind_in"),
      t("machines-usage.kind_out"),
      t("machines-usage.kind_cache_write"),
      t("machines-usage.kind_cache_read"),
    ]);
    // the bottom series (in) carries the aligned input values
    expect(item.series![0]!.points.map((p) => p.value)).toEqual([100, 101, 102, 103, 104, 105, 106]);
  });
});
