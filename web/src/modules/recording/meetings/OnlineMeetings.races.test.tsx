// @vitest-environment jsdom
// The online meetings card's writes when answers come back in another order than they were sent (meeting-join.ts):
// two booking cancels answered out of order never bring back the one answered first; a booking made while a cancel
// is out stays, whether its read of the bookings answers before or after the cancel; a slow first read of the
// bookings never brings back one the hub said was gone; and a read of a waiting join that comes back while its cancel
// is out never frees Cancel for a second one.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../../lib/api";
import type { MeetingBooking, MeetingOccurrence } from "../../../lib/meetings-wire";
import { getState } from "../../../lib/store";

type Route = (body: Record<string, unknown> | undefined) => unknown;
type Call = { method: string; path: string; body?: Record<string, unknown> };
const hub = vi.hoisted(() => ({ routes: new Map<string, Route>(), calls: [] as Call[] }));

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: vi.fn(async (full: string, init?: { method?: string; json?: Record<string, unknown> }) => {
    const method = init?.method ?? "GET";
    const [path] = full.split("?");
    hub.calls.push({ method, path, body: init?.json });
    const route = hub.routes.get(`${method} ${path}`);
    if (route) {
      const out = await route(init?.json);
      if (out instanceof Error) throw out;
      return out;
    }
    if (path === "/assistant") return { meeting_transcription_ready: true };
    if (path === "/extensions/-/speech-setup") throw new Error("404");
    if (path === "/kb/recordings") return { items: [] };
    if (path === "/recordings") return { now: [] };
    return {};
  }),
}));

vi.mock("../../../lib/ui-placements-client", async (orig) => {
  const real = await orig<typeof import("../../../lib/ui-placements-client")>();
  const wire = await import("../../../lib/ui-placements-wire");
  const sheet: import("../../../lib/ui-placements-client").PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: wire.uIPlacementManagerID("owner") },
      revision: wire.uIPlacementRevision("one"),
      baseline: [],
      overrides: [],
    },
    recommendation: { digest: "test", baseline: [] },
    effective: (["web:regular", "web:compact"] as const).map((scope) => ({
      scope: wire.uIPlacementScope(scope),
      region_id: wire.uIPlacementRegionID("core/media.online-meetings"),
      entries: [{
        id: wire.uIPlacementID("module/recording/online-meetings"),
        visibility: "pinned",
        binding: { hosts: ["web"] },
      }],
    })),
  };
  return { ...real, usePublicUIPlacements: () => sheet };
});

const { MeetingsPage } = await import("./MeetingsPage");
const { resetMeetingsForTest, WAITING_POLL_MS } = await import("./meeting-join");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (mins: number) => new Date(Date.now() + mins * 60_000).toISOString();

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

const mkBooking = (id: string, title: string, eventId: string, mins: number): MeetingBooking => ({
  id: id as never,
  provider: "feishu" as never,
  repeat: "once",
  source: "owner",
  title,
  created_at: at(-60),
  next: { event_id: eventId as never, start: at(mins), end: at(mins + 30) },
});

let host: HTMLDivElement;
let root: Root;

const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector(sel) as T | null;
const qa = (sel: string) => [...document.querySelectorAll(sel)] as HTMLElement[];
const flush = () => act(async () => {});

beforeEach(() => {
  localStorage.clear();
  hub.routes.clear();
  hub.calls = [];
  Object.assign(getState(), { features: ["meetings_join"] });
  resetMeetingsForTest();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { features: [] });
});

describe("writes answered in another order than they were sent", () => {
  it("never brings back the booking whose cancel was answered first when two cancels are answered out of order", async () => {
    const bkA = mkBooking("bk_A", "Alpha Sync", "ev_A", 120);
    const bkB = mkBooking("bk_B", "Beta Sync", "ev_B", 180);
    const delA = deferred<unknown>();
    const delB = deferred<unknown>();
    const serverBookings = new Map<string, MeetingBooking>([["bk_A", bkA], ["bk_B", bkB]]);

    hub.routes.set("GET /meetings/upcoming", () => ({
      providers: [{ provider: "feishu", calendar: "ready" }],
      events: [],
      until: at(14 * 24 * 60),
    }));
    hub.routes.set("GET /meetings/bookings", () => ({ bookings: [...serverBookings.values()] }));
    hub.routes.set("DELETE /meetings/bookings/bk_A", () => {
      serverBookings.delete("bk_A");
      return delA.promise;
    });
    hub.routes.set("DELETE /meetings/bookings/bk_B", () => {
      serverBookings.delete("bk_B");
      return delB.promise;
    });

    await act(async () => root.render(<MeetingsPage />));
    await flush();
    await flush();
    await act(async () => q<HTMLElement>('[data-testid="meetings-tab-booked"]')!.click());
    expect(qa('[data-testid="booking-row"]')).toHaveLength(2);

    // Owner cancels bk_A (server processes first -> response payload has [bkB]), then cancels bk_B (payload [])
    await act(async () => q<HTMLButtonElement>('[data-testid="booking-row"][data-booking="bk_A"] [data-testid="booking-cancel"]')!.click());
    await act(async () => q<HTMLButtonElement>('[data-testid="booking-row"][data-booking="bk_B"] [data-testid="booking-cancel"]')!.click());

    // DELETE bk_B response arrives FIRST: []
    await act(async () => delB.resolve({ bookings: [] }));
    await flush();
    expect(qa('[data-testid="booking-row"]')).toHaveLength(0);

    // Delayed DELETE bk_A response arrives SECOND with earlier server snapshot [bkB]!
    await act(async () => delA.resolve({ bookings: [bkB] }));
    await flush();
    await flush();

    // bk_B was already cancelled and MUST NOT be revived!
    expect(qa('[data-testid="booking-row"]')).toHaveLength(0);
  });

  it("keeps a booking made while a cancel was out when its read of the bookings answers before the cancel", async () => {
    const bkA = mkBooking("bk_A", "Alpha Sync", "ev_A", 120);
    const bkC = mkBooking("bk_C", "Gamma Review", "ev_C", 240);
    const delA = deferred<unknown>();
    const serverBookings = new Map<string, MeetingBooking>([["bk_A", bkA]]);

    const evA: MeetingOccurrence = {
      provider: "feishu" as never,
      event_id: "ev_A" as never,
      title: "Alpha Sync",
      start: at(120),
      end: at(150),
      booking_id: "bk_A" as never,
      booking_repeat: "once",
    };
    const evC: MeetingOccurrence = {
      provider: "feishu" as never,
      event_id: "ev_C" as never,
      title: "Gamma Review",
      start: at(240),
      end: at(270),
    };

    hub.routes.set("GET /meetings/upcoming", () => ({
      providers: [{ provider: "feishu", calendar: "ready" }],
      events: [evA, evC],
      until: at(14 * 24 * 60),
    }));
    hub.routes.set("GET /meetings/bookings", () => ({ bookings: [...serverBookings.values()] }));
    hub.routes.set("DELETE /meetings/bookings/bk_A", () => {
      serverBookings.delete("bk_A");
      return delA.promise;
    });
    hub.routes.set("POST /meetings/bookings", () => {
      serverBookings.set("bk_C", bkC);
      return bkC;
    });

    await act(async () => root.render(<MeetingsPage />));
    await flush();
    await flush();

    // Start cancel of bk_A from Upcoming -> Manage
    await act(async () => q<HTMLElement>('[data-testid="meeting-row"][data-event="ev_A"] [data-testid="meeting-row-manage"]')!.click());
    await act(async () => q<HTMLElement>('[role="menuitem"]')!.click());

    // While DELETE bk_A response is in transit, owner books ev_C (POST + GET /bookings both finish -> [bkC])
    await act(async () => q<HTMLButtonElement>('[data-testid="meeting-row"][data-event="ev_C"] [data-testid="meeting-row-book"]')!.click());
    await flush();
    await flush();

    // Now delayed DELETE bk_A response { bookings: [] } arrives!
    await act(async () => delA.resolve({ bookings: [] }));
    await flush();
    await flush();

    // Switch to Booked tab: newly booked bk_C MUST NOT have been wiped out!
    await act(async () => q<HTMLElement>('[data-testid="meetings-tab-booked"]')!.click());
    expect(qa('[data-testid="booking-row"]').map((el) => el.getAttribute("data-booking"))).toEqual(["bk_C"]);
  });

  it("keeps a booking made while a cancel was out when its read of the bookings answers after the cancel", async () => {
    const bkA = mkBooking("bk_A", "Alpha Sync", "ev_A", 120);
    const bkC = mkBooking("bk_C", "Gamma Review", "ev_C", 240);
    const delA = deferred<unknown>();
    const freshGetAfterBook = deferred<unknown>();
    const serverBookings = new Map<string, MeetingBooking>([["bk_A", bkA]]);
    let getCount = 0;

    const evA: MeetingOccurrence = {
      provider: "feishu" as never,
      event_id: "ev_A" as never,
      title: "Alpha Sync",
      start: at(120),
      end: at(150),
      booking_id: "bk_A" as never,
      booking_repeat: "once",
    };
    const evC: MeetingOccurrence = {
      provider: "feishu" as never,
      event_id: "ev_C" as never,
      title: "Gamma Review",
      start: at(240),
      end: at(270),
    };

    hub.routes.set("GET /meetings/upcoming", () => ({
      providers: [{ provider: "feishu", calendar: "ready" }],
      events: [evA, evC],
      until: at(14 * 24 * 60),
    }));
    hub.routes.set("GET /meetings/bookings", () => {
      getCount++;
      if (getCount === 1) return { bookings: [...serverBookings.values()] };
      if (getCount === 2) return freshGetAfterBook.promise; // started by book(ev_C)
      return { bookings: [...serverBookings.values()] };
    });
    hub.routes.set("DELETE /meetings/bookings/bk_A", () => {
      serverBookings.delete("bk_A");
      return delA.promise;
    });
    hub.routes.set("POST /meetings/bookings", () => {
      serverBookings.set("bk_C", bkC);
      return bkC;
    });

    await act(async () => root.render(<MeetingsPage />));
    await flush();
    await flush();

    // 1. Cancel bk_A (DELETE in flight, will answer with pre-book snapshot [])
    await act(async () => q<HTMLElement>('[data-testid="meeting-row"][data-event="ev_A"] [data-testid="meeting-row-manage"]')!.click());
    await act(async () => q<HTMLElement>('[role="menuitem"]')!.click());

    // 2. Book ev_C (POST finishes, starts fresh GET /bookings #2 which is still in flight)
    await act(async () => q<HTMLButtonElement>('[data-testid="meeting-row"][data-event="ev_C"] [data-testid="meeting-row-book"]')!.click());
    await flush();
    expect(getCount).toBe(2);

    // 3. Delayed DELETE bk_A resolves FIRST with { bookings: [] }
    await act(async () => delA.resolve({ bookings: [] }));
    await flush();

    // 4. Fresh GET /bookings #2 (sent AFTER POST bk_C) resolves SECOND with { bookings: [bkC] }
    await act(async () => freshGetAfterBook.resolve({ bookings: [bkC] }));
    await flush();
    await flush();

    // Switch to Booked tab: bk_C MUST appear (fresh read must not be dropped by older DELETE)
    await act(async () => q<HTMLElement>('[data-testid="meetings-tab-booked"]')!.click());
    expect(qa('[data-testid="booking-row"]').map((el) => el.getAttribute("data-booking"))).toEqual(["bk_C"]);
  });

  it("drops a slow first read of the bookings when the hub says the cancelled booking is gone", async () => {
    const bkA = mkBooking("bk_A", "Alpha Sync", "ev_A", 120);
    const slowInitial = deferred<unknown>();
    let getCount = 0;

    hub.routes.set("GET /meetings/upcoming", () => ({
      providers: [{ provider: "feishu", calendar: "ready" }],
      events: [{
        provider: "feishu",
        event_id: "ev_A",
        title: "Alpha Sync",
        start: at(120),
        end: at(150),
        booking_id: "bk_A",
        booking_repeat: "once",
      }],
      until: at(14 * 24 * 60),
    }));
    hub.routes.set("GET /meetings/bookings", () => {
      getCount++;
      if (getCount === 1) return slowInitial.promise;
      return { bookings: [] };
    });
    hub.routes.set("DELETE /meetings/bookings/bk_A", () => new ApiError(404, "gone", { error: "gone", code: "not_found" }));

    await act(async () => root.render(<MeetingsPage />));
    await flush();
    await flush();

    await act(async () => q<HTMLElement>('[data-testid="meeting-row"][data-event="ev_A"] [data-testid="meeting-row-manage"]')!.click());
    await act(async () => q<HTMLElement>('[role="menuitem"]')!.click());
    await flush();
    await flush();

    // Slow initial read arrives late with [bkA] -> must be dropped
    await act(async () => slowInitial.resolve({ bookings: [bkA] }));
    await flush();

    await act(async () => q<HTMLElement>('[data-testid="meetings-tab-booked"]')!.click());
    expect(qa('[data-testid="booking-row"]')).toHaveLength(0);
  });

  it("keeps Cancel busy and sends one cancel when a read of the waiting join answers while the cancel is out", async () => {
    vi.useFakeTimers();
    const pollDef = deferred<unknown>();
    const deleteDef = deferred<unknown>();
    const live: MeetingOccurrence = {
      provider: "feishu" as never,
      event_id: "ev_live" as never,
      title: "Live Call",
      start: at(-10),
      end: at(50),
      in_progress: true,
    };
    hub.routes.set("GET /meetings/upcoming", () => ({
      providers: [{ provider: "feishu", calendar: "ready" }],
      events: [live],
      until: at(14 * 24 * 60),
    }));
    hub.routes.set("GET /meetings/bookings", () => ({ bookings: [] }));
    hub.routes.set("POST /meetings/join", () => ({
      provider: "feishu",
      join_id: "j_wait",
      state: "waiting",
    }));
    hub.routes.set("GET /meetings/joins/j_wait", () => pollDef.promise);
    hub.routes.set("DELETE /meetings/joins/j_wait", () => deleteDef.promise);

    await act(async () => root.render(<MeetingsPage />));
    await flush();
    await flush();

    // Enter waiting phase
    await act(async () => q<HTMLButtonElement>('[data-testid="meeting-row-join"]')!.click());
    await flush();
    expect(q('[data-testid="meeting-join"]')?.getAttribute("data-phase")).toBe("waiting");

    // Advance fake timer to start periodic pollJoin() (GET /meetings/joins/j_wait is now IN FLIGHT)
    await act(async () => {
      vi.advanceTimersByTime(WAITING_POLL_MS);
    });
    expect(hub.calls.filter((c) => c.method === "GET" && c.path === "/meetings/joins/j_wait")).toHaveLength(1);

    // Owner clicks Cancel while pollJoin() is in flight -> DELETE #1 starts, button becomes disabled/busy
    await act(async () => q<HTMLButtonElement>('[data-testid="meeting-join-cancel"]')!.click());
    expect(hub.calls.filter((c) => c.method === "DELETE" && c.path === "/meetings/joins/j_wait")).toHaveLength(1);
    expect(q<HTMLButtonElement>('[data-testid="meeting-join-cancel"]')!.disabled).toBe(true);

    // Now the stale in-flight pollJoin() resolves with state: "waiting"!
    await act(async () => {
      pollDef.resolve({ provider: "feishu", join_id: "j_wait", state: "waiting" });
      await Promise.resolve();
    });
    await flush();

    // Cancel button MUST stay busy/disabled while DELETE #1 is still in flight, and clicking it
    // MUST NOT send a second DELETE!
    const cancelBtn = q<HTMLButtonElement>('[data-testid="meeting-join-cancel"]')!;
    const stayedDisabled = cancelBtn.disabled;
    await act(async () => cancelBtn.click());
    const deletes = hub.calls.filter((c) => c.method === "DELETE" && c.path === "/meetings/joins/j_wait");

    // Clean up pending promise
    await act(async () => {
      deleteDef.resolve({ provider: "feishu", join_id: "j_wait", state: "cancelled" });
      await Promise.resolve();
    });
    await flush();

    expect({ stayedDisabled, deleteCount: deletes.length }).toEqual({ stayedDisabled: true, deleteCount: 1 });
  });
});
