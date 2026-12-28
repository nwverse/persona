// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { createReadinessGate, probeStillStarting, READY_MAX_MS } from "./restart-readiness";
import type { Calm } from "./new-version";

const calm: Calm = { hidden: false, draft: false, overlay: false, quietMs: 60_000 };

describe("createReadinessGate", () => {
  it("probes once and returns true when the lists recover", async () => {
    const probe = vi.fn(async () => true);
    const gate = createReadinessGate(() => 1_000, probe);
    await expect(gate(calm)).resolves.toBe(true);
    expect(probe).toHaveBeenCalledOnce();
  });

  it("answers false while busy and restarts the deadline when quiet again", async () => {
    let now = 1_000;
    const probe = vi.fn(async () => false);
    const gate = createReadinessGate(() => now, probe);
    expect(await gate(calm)).toBe(false);
    expect(probe).toHaveBeenCalledTimes(1);
    now += READY_MAX_MS + 1;
    expect(await gate({ ...calm, draft: true })).toBe(false);
    expect(probe).toHaveBeenCalledTimes(1);
    expect(await gate(calm)).toBe(false);
    expect(probe).toHaveBeenCalledTimes(2);
  });

  it("returns true at the cap even if every probe fails", async () => {
    let now = 1_000;
    const probe = vi.fn(async () => false);
    const gate = createReadinessGate(() => now, probe);
    expect(await gate(calm)).toBe(false);
    now += READY_MAX_MS;
    expect(await gate(calm)).toBe(true);
    expect(probe).toHaveBeenCalledTimes(1);
  });

  it("does not start a second probe while one is in flight", async () => {
    let resolve!: (v: boolean) => void;
    const probe = vi.fn(() => new Promise<boolean>((r) => { resolve = r; }));
    const gate = createReadinessGate(() => 1_000, probe);
    const first = gate(calm);
    const second = gate(calm);
    expect(await second).toBe(false);
    expect(probe).toHaveBeenCalledOnce();
    resolve(true);
    expect(await first).toBe(true);
  });

  it("swallows a rejecting probe and relies on the deadline", async () => {
    const gate = createReadinessGate(() => 1_000, async () => { throw new Error("boom"); });
    await expect(gate(calm)).resolves.toBe(false);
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
