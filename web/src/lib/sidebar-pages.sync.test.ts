// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";

// start-page registers its hello/PUT wiring on the mocked store and keeps module-level sync counters. Each case gets a
// fresh module graph (vi.resetModules below) so the two parameterized hub shapes cannot share that wiring or a late
// PUT response from the previous case. The map is hoisted and shared; the fresh module re-registers its handler.
const hubEvents = vi.hoisted(() => new Map<string, (msg: Record<string, unknown>) => void>());
vi.mock("./store", () => ({
  onHubEvent: (type: string, handler: (msg: Record<string, unknown>) => void) => hubEvents.set(type, handler),
  useStore: vi.fn(),
}));

// Drain the mocked fetch/Response promise chain (the PUT echo is adopted in start-page's `.then`) so a response from
// this case cannot resolve into the next one. This flushes microtasks and one macrotask; it is not a fixed wait.
const flush = async () => {
  for (let i = 0; i < 10; i++) await Promise.resolve();
  await new Promise((resolve) => setTimeout(resolve, 0));
};

beforeEach(() => {
  vi.resetModules();
  hubEvents.clear();
  localStorage.clear();
});

afterEach(async () => {
  await flush();
  vi.unstubAllGlobals();
});

it.each([false, true])("round-trips pages.more=%s and fields this browser does not edit", async (more) => {
  const original = { order: ["home"], shown: [], hidden: [], more, layoutHint: { compact: false } };
  const writes: unknown[] = [];
  const { setPairedToken } = await import("./api");
  const { getSidebarPrefs, setPageShown } = await import("./sidebar-pages");
  await import("./start-page");

  setPairedToken("test-token");
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    if (new URL(input, location.href).pathname !== "/api/v1/navigation") return Response.json({});
    if (init?.method === "PUT") {
      const body = JSON.parse(String(init.body));
      writes.push(body);
      return Response.json(body);
    }
    return Response.json({ pages: original });
  }));

  hubEvents.get("hello")!({ type: "hello", features: [] });
  // Wait for THIS case's read, keyed on the field the case varies. `order` is identical in both rows and, with shared
  // module state, could already be satisfied by the previous row's late PUT echo before this GET is adopted.
  await vi.waitFor(() => expect(getSidebarPrefs().more).toBe(more));
  setPageShown("kb", true);

  const updated = { ...original, shown: ["kb"] };
  await vi.waitFor(() => expect(writes).toHaveLength(1));
  expect(writes).toEqual([{ pages: updated }]);
  expect(getSidebarPrefs()).toEqual(updated);
});
