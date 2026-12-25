// @vitest-environment jsdom
// Neutral Health host client contracts (#41609):
// - default-manager isolation for reports, memory, conversations, and Health track dispatch
// - checkup report upload validation & sequential upload
// - strict dispatch payload building & external launcher rejection
// - HealthScopeWriteQueue serialization, queued-write abort on settled default-manager switch, and mid/scope invalidation
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { api } from "./api";
import { MAX_FILE } from "./attachments";
import {
  buildHealthDispatchPayload,
  deleteHealthMemory,
  deleteHealthReport,
  HealthScopeWriteQueue,
  listHealthMemory,
  listHealthReports,
  saveHealthTrackDispatch,
  StaleHealthScopeError,
  startHealthSpaceConversation,
  uploadHealthReports,
} from "./health-reports";
import { chooseManager, resetManagerChoice, setRosterDefault, settleRosterDefault } from "./manager-choice";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface SeenRequest {
  method: string;
  url: string;
  manager: string | null;
  body?: unknown;
}

const realFetch = globalThis.fetch;
let seen: SeenRequest[];

beforeEach(() => {
  seen = [];
  resetManagerChoice();
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input).replace(/^.*\/api\/v1/, "");
    const headers = new Headers(init?.headers);
    let body: unknown;
    if (typeof init?.body === "string") {
      try {
        body = JSON.parse(init.body);
      } catch {
        body = init.body;
      }
    }
    seen.push({
      method: init?.method ?? "GET",
      url,
      manager: headers.get("X-Persona-Manager"),
      body,
    });
    if (url.includes("/files?")) {
      const name = new URL(url, "http://persona.invalid").searchParams.get("name") ?? "report.pdf";
      return new Response(JSON.stringify({ path: `/health/reports/${name}` }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }
    return new Response(JSON.stringify({ reports: [], files: [], session: { session_id: "c1", machine_id: "mac-a" }, slug: "health", revision: 2 }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
  }) as typeof fetch;
});

afterEach(() => {
  globalThis.fetch = realFetch;
  resetManagerChoice();
});

describe("health host client default-manager isolation", () => {
  it("keeps Health conversations, memory, reports, and track dispatch isolated from a chosen non-default manager", async () => {
    chooseManager("m-1");
    seen.length = 0;

    // Control: an ordinary assistant request without space= sends the chosen manager header.
    await api("/assistant/memory");
    expect(seen.at(-1)?.manager).toBe("m-1");

    seen.length = 0;
    await startHealthSpaceConversation({ prompt: "Check my sleep" });
    await listHealthMemory();
    await deleteHealthMemory("sleep.md");
    await listHealthReports("mac-a");
    await deleteHealthReport("mac-a", "annual.pdf");
    await saveHealthTrackDispatch(1, { launcher: "codex", model: "gpt-5.4" });

    expect(seen.map((s) => `${s.method} ${s.url}`)).toEqual([
      "POST /assistant/conversations?space=health",
      "GET /assistant/memory?space=health",
      "DELETE /assistant/memory/sleep.md?space=health",
      "GET /machines/mac-a/health/reports",
      "DELETE /machines/mac-a/health/reports/annual.pdf",
      "PUT /assistant/tracks/health",
    ]);
    expect(seen.map((s) => s.manager)).toEqual([null, null, null, null, null, null]);
  });
});

describe("health report upload and dispatch payload helpers", () => {
  it("validates MAX_FILE before uploading and quotes paths with spaces", async () => {
    const oversized = new File(["x"], "huge.pdf", { type: "application/pdf" });
    Object.defineProperty(oversized, "size", { value: MAX_FILE + 1 });
    await expect(uploadHealthReports("mac-a", [oversized])).rejects.toThrow();
    expect(seen).toEqual([]);

    const f1 = new File(["a"], "annual checkup.pdf", { type: "application/pdf" });
    const f2 = new File(["b"], "labs.png", { type: "image/png" });
    const prompt = await uploadHealthReports("mac-a", [f1, f2]);
    expect(seen.map((s) => `${s.method} ${s.url}`)).toEqual([
      "POST /machines/mac-a/files?name=annual%20checkup.pdf&dest=health",
      "POST /machines/mac-a/files?name=labs.png&dest=health",
    ]);
    expect(prompt).toContain("'/health/reports/annual checkup.pdf'");
    expect(prompt).toContain("/health/reports/labs.png");
  });

  it("buildHealthDispatchPayload drops runtime/channel when launcher is set and returns null when empty", () => {
    expect(buildHealthDispatchPayload({ launcher: "", runtime: "", channel: "", model: "", effort: "" })).toBeNull();
    expect(
      buildHealthDispatchPayload({ launcher: " codex ", runtime: "claude", channel: "gw", model: " gpt-5.4 ", effort: " high " }),
    ).toEqual({
      launcher: "codex",
      model: "gpt-5.4",
      effort: "high",
    });
    expect(
      buildHealthDispatchPayload({ launcher: "", runtime: " claude ", channel: " gw ", model: " opus ", effort: "" }),
    ).toEqual({
      runtime: "claude",
      channel: "gw",
      model: "opus",
    });
  });

  it("rejects external launchers before sending PUT /assistant/tracks/health", () => {
    const externalId = "persona_ext_0123456789abcdef0123456789abcdef";
    expect(() => saveHealthTrackDispatch(1, { launcher: externalId })).toThrow(/external launcher/i);
    expect(seen).toEqual([]);
  });
});

describe("HealthScopeWriteQueue manager and scope fencing", () => {
  it("aborts queued writes before dispatch and marks in-flight writes stale when settled default manager moves", async () => {
    setRosterDefault("m1");
    settleRosterDefault();

    const queue = new HealthScopeWriteQueue();
    const dispatched: Array<{ manager: string; id: string }> = [];
    let currentManager = "m1";
    const w1Gate = deferred<string>();

    try {
      const p1 = queue.enqueue(() => {
        dispatched.push({ manager: currentManager, id: "w1" });
        return w1Gate.promise;
      });
      const p2 = queue.enqueue(async () => {
        dispatched.push({ manager: currentManager, id: "w2" });
        return "w2-ok";
      });
      const p2Outcome = p2.then(() => "resolved", (err) => err);

      await Promise.resolve();
      expect(dispatched).toEqual([{ manager: "m1", id: "w1" }]);

      // Move settled default manager to m2 before w1 finishes.
      currentManager = "m2";
      setRosterDefault("m2");

      // Resolving w1 must mark it stale (current: false) and abort queued w2 before dispatch.
      w1Gate.resolve("w1-ok");
      const r1 = await p1;
      expect(r1).toEqual({ value: "w1-ok", current: false });
      expect(await p2Outcome).toBeInstanceOf(StaleHealthScopeError);
      expect(dispatched).toEqual([{ manager: "m1", id: "w1" }]);

      // New writes against m2 run cleanly and resolve current: true.
      const r3 = await queue.enqueue(async () => {
        dispatched.push({ manager: currentManager, id: "w3" });
        return "w3-ok";
      });
      expect(r3).toEqual({ value: "w3-ok", current: true });
      expect(dispatched).toEqual([
        { manager: "m1", id: "w1" },
        { manager: "m2", id: "w3" },
      ]);
    } finally {
      queue.dispose();
    }
  });

  it("aborts queued writes on explicit invalidation (e.g. machine mid switch)", async () => {
    const queue = new HealthScopeWriteQueue();
    const gate = deferred<string>();
    const dispatched: string[] = [];
    try {
      const p1 = queue.enqueue(() => {
        dispatched.push("mac-a-1");
        return gate.promise;
      });
      const p2 = queue.enqueue(async () => {
        dispatched.push("mac-a-2");
        return "done";
      });
      const p2Outcome = p2.then(() => "resolved", (err) => err);

      await Promise.resolve();
      queue.invalidate();
      gate.resolve("late-a");

      expect(await p1).toEqual({ value: "late-a", current: false });
      expect(await p2Outcome).toBeInstanceOf(StaleHealthScopeError);
      expect(dispatched).toEqual(["mac-a-1"]);
    } finally {
      queue.dispose();
    }
  });
});
