// How the online meetings are written (meeting-join.ts): by day in this computer's time zone, a meeting going on now under
// today; the day headings; the start typed beside a pasted meeting; a provider's label; and async state-machine fencing.
import { beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import type { MeetingOccurrence } from "../../../lib/meetings-wire";

const apiMock = vi.hoisted(() => vi.fn());

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: apiMock,
}));

const {
  askCalendarGrant,
  byDay,
  cancelJoin,
  dayTitle,
  hm,
  joinNow,
  leaveJoin,
  meetingsState,
  providerName,
  readMore,
  readUpcoming,
  resetMeetingsForTest,
  typedStart,
} = await import("./meeting-join");

const local = (y: number, m: number, d: number, h: number, min = 0) => new Date(y, m - 1, d, h, min);
const ev = (id: string, start: Date, end: Date): MeetingOccurrence =>
  ({ provider: "feishu", event_id: id, title: id, start: start.toISOString(), end: end.toISOString() }) as MeetingOccurrence;

describe("byDay", () => {
  it("groups by the local day in order, a meeting that started yesterday and goes on now under today", () => {
    const now = local(2030, 3, 10, 9, 30);
    const days = byDay([
      ev("overnight", local(2030, 3, 9, 23), local(2030, 3, 10, 10)),
      ev("later", local(2030, 3, 10, 15), local(2030, 3, 10, 16)),
      ev("next-week", local(2030, 3, 17, 9), local(2030, 3, 17, 10)),
      ev("tomorrow", local(2030, 3, 11, 9), local(2030, 3, 11, 10)),
    ], now);
    expect(days.map((d) => d.events.map((e) => e.event_id))).toEqual([["overnight", "later"], ["tomorrow"], ["next-week"]]);
    expect(days[0].date.getTime()).toBe(local(2030, 3, 10, 0).getTime());
  });
});

describe("dayTitle", () => {
  it("says Today and Tomorrow with the date beside them, and the date alone after", () => {
    const now = local(2030, 3, 10, 9);
    expect(dayTitle(local(2030, 3, 10, 0), now).title).toBe(t("recording.meetings_today"));
    expect(dayTitle(local(2030, 3, 10, 0), now).detail).not.toBe("");
    expect(dayTitle(local(2030, 3, 11, 0), now).title).toBe(t("recording.meetings_tomorrow"));
    const later = dayTitle(local(2030, 3, 14, 0), now);
    expect(later.detail).toBe("");
    expect(later.title).not.toBe(t("recording.meetings_today"));
  });
});

describe("typedStart", () => {
  it("takes a local date and time as the hub's instant, and nothing for none or no time", () => {
    expect(typedStart("2030-01-02T09:30")).toBe(local(2030, 1, 2, 9, 30).toISOString());
    expect(typedStart("")).toBeNull();
    expect(typedStart("  ")).toBeNull();
    expect(typedStart("soon")).toBeNull();
  });
});

describe("labels", () => {
  it("writes times on the app's clock and a known provider by its name, any other as the hub names it", () => {
    expect(hm(local(2030, 1, 2, 9, 5).toISOString())).toBe("09:05");
    expect(hm("not a time")).toBe("");
    expect(providerName("feishu")).toBe(t("recording.meetings_provider_feishu"));
    expect(providerName("example")).toBe("example");
  });
});

describe("readMore and cancelJoin async fencing", () => {
  beforeEach(() => {
    apiMock.mockReset();
    resetMeetingsForTest();
  });

  it("preserves provider updates applied by askCalendarGrant while readMore is in flight", async () => {
    const first = ev("ev-1", local(2030, 3, 10, 10), local(2030, 3, 10, 11));
    const second = ev("ev-2", local(2030, 3, 25, 10), local(2030, 3, 25, 11));
    apiMock.mockResolvedValueOnce({
      providers: [{ provider: "zoom", calendar: "needs_grant" }],
      events: [first],
      until: "2030-03-24T00:00:00Z",
    });
    await readUpcoming();

    let resolveMore!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveMore = res; }));
    const morePromise = readMore();

    // User clicks Allow while Show more is still loading.
    apiMock.mockResolvedValueOnce({ link: "https://example.com/grant-zoom" });
    const link = await askCalendarGrant("zoom");
    expect(link).toBe("https://example.com/grant-zoom");

    // Show more finishes; it must append ev-2 without reverting the pending grant link.
    resolveMore({ events: [second], until: "2030-04-07T00:00:00Z" });
    await morePromise;

    const up = meetingsState().upcoming;
    expect(up.state).toBe("ready");
    if (up.state === "ready") {
      expect(up.events.map((e) => e.event_id)).toEqual(["ev-1", "ev-2"]);
      expect(up.providers).toEqual([
        { provider: "zoom", calendar: "needs_grant", grant_pending: true, grant_link: "https://example.com/grant-zoom" },
      ]);
    }
  });

  it("fences stale cancelJoin completions across joinGen generations even when joinId repeats", async () => {
    let resolveDelete!: (v: unknown) => void;

    apiMock.mockImplementation((path: string, init?: { method?: string }) => {
      if (path === "/meetings/join" && init?.method === "POST") {
        return Promise.resolve({ state: "waiting", join_id: "join-1", provider: "feishu", message: "Waiting" });
      }
      if (path === "/meetings/joins/join-1" && init?.method === "DELETE") {
        return new Promise((res) => { resolveDelete = res; });
      }
      if (path.startsWith("/meetings/upcoming")) {
        return Promise.resolve({ providers: [], events: [], until: "2030-03-24T00:00:00Z" });
      }
      if (path === "/meetings/bookings") {
        return Promise.resolve({ bookings: [] });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    });

    await joinNow({ input: "123 456 789" }, "Standup", "feishu");
    expect(meetingsState().join?.phase).toBe("waiting");

    const cancelPromise = cancelJoin();
    expect(meetingsState().join?.cancelling).toBe(true);

    // Leave and start a new join that resolves with the same joinId before DELETE settles.
    leaveJoin();
    await joinNow({ input: "123 456 789" }, "Standup", "feishu");
    expect(meetingsState().join?.joinId).toBe("join-1");
    expect(meetingsState().join?.cancelling).toBe(false);

    // Stale DELETE from the previous generation must not wipe out the newer join.
    resolveDelete({ state: "cancelled", join_id: "join-1" });
    await cancelPromise;
    expect(meetingsState().join?.phase).toBe("waiting");
    expect(meetingsState().join?.joinId).toBe("join-1");
  });
});
