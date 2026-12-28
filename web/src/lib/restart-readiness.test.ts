// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { createReadinessGate, listsRecovered, probeStillStarting, READY_MAX_MS } from "./restart-readiness";
import type { Calm } from "./new-version";

const calm: Calm = { hidden: false, draft: false, overlay: false, quietMs: 60_000 };

describe("createReadinessGate", () => {
  it("probes once and returns true when the lists recover", async () => {
    const probe = vi.fn(async () => true);
    const gate = createReadinessGate(() => 1_000, probe);
    await expect(gate.gate(calm)).resolves.toBe(true);
    expect(probe).toHaveBeenCalledOnce();
  });

  it("answers false while busy and restarts the window when quiet again", async () => {
    let now = 1_000;
    const probe = vi.fn(async () => false);
    const gate = createReadinessGate(() => now, probe);
    expect(await gate.gate(calm)).toBe(false);
    expect(probe).toHaveBeenCalledTimes(1);
    now += READY_MAX_MS + 1;
    expect(await gate.gate({ ...calm, draft: true })).toBe(false);
    expect(probe).toHaveBeenCalledTimes(1);
    expect(await gate.gate(calm)).toBe(false);
    expect(probe).toHaveBeenCalledTimes(2);
  });

  it("keeps the page at the cap and opens another window instead of force-reloading", async () => {
    let now = 1_000;
    const probe = vi.fn(async () => false);
    const gate = createReadinessGate(() => now, probe);
    expect(await gate.gate(calm)).toBe(false);
    now += READY_MAX_MS;
    expect(await gate.gate(calm)).toBe(false); // cap: reset the window, no reload
    expect(await gate.gate(calm)).toBe(false); // next tick opens a fresh window and probes
    expect(probe).toHaveBeenCalledTimes(2);
    expect(gate.windows()).toBe(2);
  });

  it("treats an unknown 409 after the switch as still starting and 401/404 as a definite answer", () => {
    expect(probeStillStarting({ status: 409 })).toBe(true);
    expect(probeStillStarting({ status: 409, code: "history_changed" })).toBe(true);
    expect(probeStillStarting({ status: 401 })).toBe(false);
    expect(probeStillStarting({ status: 403 })).toBe(false);
    expect(probeStillStarting({ status: 404 })).toBe(false);
  });

  it("probes the exact first-screen list reads, including assistant tasks and the federated session query", async () => {
    const calls: string[] = [];
    const fetchMock = vi.fn(async (url: string) => {
      calls.push(url);
      // Live restart test 2026-12-29: a bare limit=1 probe answered 200 while the real cross-machine session query
      // still answered 409 and /assistant/tasks took ~10 s. Those must keep the old page.
      if (url.includes("/sessions?") && url.includes("cross_machine_hierarchy=1")) {
        return new Response(JSON.stringify({ code: "revision_expired" }), {
          status: 409, headers: { "content-type": "application/json" },
        });
      }
      if (url.includes("/assistant/tasks")) {
        return new Response(JSON.stringify({ code: "assistant_offline" }), {
          status: 503, headers: { "content-type": "application/json" },
        });
      }
      return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);
    expect(await listsRecovered()).toBe(false);
    expect(calls.some((u) => u.includes("/tasks/revision"))).toBe(false);
    expect(calls.some((u) => u.includes("/tasks?limit=1"))).toBe(true);
    expect(calls.some((u) => u.includes("cross_machine_hierarchy=1"))).toBe(true);
    expect(calls.some((u) => u.includes("/assistant/tasks"))).toBe(true);

    // every real first-screen read answers 200: ready to reload
    fetchMock.mockImplementation(async (url: string) => {
      calls.push(url);
      return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
    });
    expect(await listsRecovered()).toBe(true);
    vi.unstubAllGlobals();
  });

  it("does not release while /assistant/tasks is still starting even if the other lists answer", async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.includes("/assistant/tasks")) {
        return new Response("slow", { status: 503, headers: { "content-type": "application/json" } });
      }
      return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);
    expect(await listsRecovered()).toBe(false);
    vi.unstubAllGlobals();
  });

  it("keeps waiting through repeated 409s and releases only after both lists recover", async () => {
    let status = 409;
    let calls = 0;
    const gate = createReadinessGate(() => Date.now(), async () => {
      calls += 1;
      return status === 200;
    });
    expect(await gate.gate(calm)).toBe(false);
    expect(await gate.gate(calm)).toBe(false);
    expect(calls).toBe(2); // each completed tick re-probes within the window
    status = 200;
    expect(await gate.gate(calm)).toBe(true);
  });

  it("gates two tabs independently through the same restart window", async () => {
    // Two open tabs each run their own checker/gate instance; one must not reload while the other waits.
    let ready = false;
    const probe = vi.fn(async () => ready);
    const tab1 = createReadinessGate(() => 1_000, probe);
    const tab2 = createReadinessGate(() => 1_000, probe);
    expect(await tab1.gate(calm)).toBe(false);
    expect(await tab2.gate(calm)).toBe(false);
    expect(probe).toHaveBeenCalledTimes(2);
    ready = true;
    expect(await tab1.gate(calm)).toBe(true);
    expect(await tab2.gate(calm)).toBe(true);
  });

  it("does not start a second probe while one is in flight", async () => {
    let resolve!: (v: boolean) => void;
    const probe = vi.fn(() => new Promise<boolean>((r) => { resolve = r; }));
    const gate = createReadinessGate(() => 1_000, probe);
    const first = gate.gate(calm);
    const second = gate.gate(calm);
    expect(await second).toBe(false);
    expect(probe).toHaveBeenCalledOnce();
    resolve(true);
    expect(await first).toBe(true);
  });

  it("swallows a rejecting probe and keeps waiting", async () => {
    const gate = createReadinessGate(() => 1_000, async () => { throw new Error("boom"); });
    await expect(gate.gate(calm)).resolves.toBe(false);
  });

  it("classifies restart-gap refusals as still starting and other answers as ready", () => {
    expect(probeStillStarting({ status: 409, code: "revision_expired" })).toBe(true);
    expect(probeStillStarting({ status: 409, code: "cursor_expired" })).toBe(true);
    expect(probeStillStarting({ status: 409, code: "tasks_contracts_unavailable" })).toBe(true);
    expect(probeStillStarting({ status: 409, code: "task_revision_unavailable" })).toBe(true);
    expect(probeStillStarting({ status: 503 })).toBe(true);
    expect(probeStillStarting(new Error("network"))).toBe(true);
    expect(probeStillStarting({ status: 400, code: "invalid_query" })).toBe(false);
    expect(probeStillStarting({ status: 401 })).toBe(false);
  });
});
