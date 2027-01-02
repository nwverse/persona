// @vitest-environment jsdom
// Bounded seeded interleavings of the time zone report (#53178): several tabs of one browser, credentials replaced at
// any moment, hub answers that arrive late, in any order or not at all, damaged storage and a moving clock. Each seed
// is one reproducible run; the model below knows only what the hub saw and what the browser stored.
import { afterEach, expect, it, vi } from "vitest";

const SEEDS = 240;
const STEPS = 45;
const SHARED_KEY = "persona.timezoneReport";

class ApiError extends Error {
  constructor(public status: number) { super(String(status)); }
}

type Kind = "owner" | "readonly" | "expiring" | "unlisted";
interface Credential { token: string; device: string; kind: Kind }
interface Request { tab: number; path: string; token: string; owner: string; settled: boolean; failedAt?: number; answer: (ok: boolean, status?: number) => void }
interface Tab {
  module: typeof import("./user-timezone");
  listeners: (() => void)[];
  verified: Set<string>;
}

let world: World;

/** What `./api` is to one tab. Every tab has its own module state, so each import below gets its own. */
function apiOf(tab: number) {
  return {
    api: (path: string, init: { token?: string; tokenOwner?: string } = {}) => world.send(tab, path, init),
    ApiError,
    getToken: () => world.readToken(),
    credentialOwner: () => world.owner(),
    isTemporaryViewSession: () => false,
    onCredentialChange: (listener: () => void) => { world.listen(tab, listener); },
  };
}

function mulberry32(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let value = state;
    value = Math.imul(value ^ (value >>> 15), value | 1);
    value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
    return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
  };
}

/** Lets every promise that can go on without an event do so, then reports a broken rule. */
async function settle(): Promise<void> {
  for (let turn = 0; turn < 40; turn++) await Promise.resolve();
  expect(world.broken).toEqual([]);
}

class World {
  tabs: Tab[] = [];
  requests: Request[] = [];
  hits: Record<string, number> = {};
  current: Credential = { token: "", device: "", kind: "unlisted" };
  /** The last report result a tab stored and nothing damaged since. */
  kept: { device: string; outcome: string; at: number } | null = null;
  /** Rules seen broken. The report treats whatever a request throws as a failed request, so they are kept here. */
  broken: string[] = [];
  /** Nobody signs in or out any more. */
  quiet = false;
  private epoch = 0;
  private issued = 0;
  private known = new Map<string, Credential>();
  private signedIn = new Map<string, string>(); // owner to its token
  private held: Promise<unknown> = Promise.resolve();

  constructor(readonly rng: () => number, readonly locks: boolean) {}

  hit(name: string) { this.hits[name] = (this.hits[name] ?? 0) + 1; }
  chance(p: number) { return this.rng() < p; }
  must(holds: boolean, rule: string) { if (!holds) this.broken.push(rule); }
  pick<T>(from: readonly T[]): T { return from[Math.floor(this.rng() * from.length)]!; }

  owner() { return `owner-${this.epoch}`; }
  listen(tab: number, listener: () => void) { this.tabs[tab]!.listeners.push(listener); }

  /** Another tab may store a new credential right after this one was read. */
  readToken() {
    const { token } = this.current;
    if (token && !this.quiet && this.chance(0.01)) { this.hit("swapped after a read"); this.replace(); }
    return token;
  }

  replace(kind = this.pick<Kind>(["owner", "owner", "owner", "readonly", "expiring", "unlisted"])) {
    const back = [...this.known.values()].filter((c) => c.kind === kind);
    if (!this.quiet && back.length && this.chance(0.3)) { this.current = this.pick(back); this.hit("earlier credential again"); }
    else {
      const n = ++this.issued;
      this.current = { token: `token-${n}`, device: `dev-${n}`, kind };
      this.known.set(this.current.token, this.current);
    }
    this.epoch++;
    this.signedIn.set(this.owner(), this.current.token);
  }

  signOut() { this.current = { token: "", device: "", kind: "unlisted" }; this.epoch++; }

  send(tab: number, path: string, named: { token?: string; tokenOwner?: string }): Promise<unknown> {
    this.must((named.tokenOwner ?? this.owner()) === this.owner(), "nothing is sent for a sign-in already seen replaced");
    // ... or between the page's last look and the request taking its credential.
    if (!this.quiet && this.chance(0.08)) { this.hit(`swapped while sending ${path}`); this.replace(); }
    const token = named.token ?? this.current.token;
    const owner = named.tokenOwner ?? this.owner();
    const sender = this.known.get(token);
    const at = Date.now();
    this.must(named.token !== undefined && named.token === this.signedIn.get(owner), "a request names the credential of its sign-in");
    const failed = this.requests.findLast((r) => r.tab === tab && r.owner === owner)?.failedAt;
    this.must(failed === undefined || at - failed >= 60_000, "a failure is not followed by another try at once");
    const request: Request = { tab, path, token, owner, settled: false, answer: () => {} };
    if (path === "/assistant") {
      this.hit("write");
      this.must(sender?.kind === "owner", "only the owner's lasting full device writes");
      this.must(this.tabs[tab]!.verified.has(token), "the credential that writes is one this tab verified");
      this.must(!this.writing(tab, owner), "one write at a time for a sign-in");
      if (this.locks && this.kept && this.kept.device === sender?.device) {
        this.must(at - this.kept.at >= 60_000, "tabs share a result until it is old");
        this.hit("write after the shared result aged");
      }
    } else this.must(path === "/auth/tokens", `unexpected request ${path}`);
    this.requests.push(request);
    return new Promise((resolve, reject) => {
      request.answer = (ok, status = 0) => {
        request.settled = true;
        if (!ok && status !== 403) request.failedAt = Date.now();
        if (!ok) { reject(status ? new ApiError(status) : new Error("offline")); return; }
        if (path === "/auth/tokens") {
          const full = { id: sender!.device, role: sender!.kind === "readonly" ? "readonly" : "full", ...(sender!.kind === "expiring" ? { expires_at: "2030-01-01T00:00:00Z" } : {}) };
          if (sender!.kind === "owner") this.tabs[tab]!.verified.add(token);
          resolve({ current: sender!.device, tokens: sender!.kind === "unlisted" ? [] : [full] });
        } else resolve({});
      };
    });
  }

  writing(tab: number, owner: string) { return this.requests.some((r) => r.path === "/assistant" && !r.settled && r.tab === tab && r.owner === owner); }

  async answer(request: Request, ok: boolean, status?: number) {
    request.answer(ok, status);
    if (request.path !== "/assistant") return settle();
    const reached = { device: this.known.get(request.token)!.device, outcome: ok ? "done" : status === 403 ? "refused" : "failed", at: Date.now() };
    const was = localStorage.getItem(SHARED_KEY);
    if (this.locks) this.kept = reached; // kept before the lock passes on, so the next tab to write has seen it
    await settle();
    const stored = localStorage.getItem(SHARED_KEY);
    // Without locks another tab may have kept the same result at the same moment.
    if (!this.locks && stored === was) return;
    expect(JSON.parse(stored!), "a result is kept under the device that got it").toMatchObject(reached);
    this.kept = reached;
  }

  lock = (_name: string, _options: unknown, run: () => Promise<unknown>): Promise<unknown> => {
    if (this.chance(0.05)) { this.hit("lock timed out"); return Promise.reject(new DOMException("timed out", "TimeoutError")); }
    const turn = this.held.then(run);
    this.held = turn.catch(() => {});
    return turn;
  };

  async openTab() {
    const index = this.tabs.length;
    const tab: Tab = { module: null!, listeners: [], verified: new Set() };
    this.tabs.push(tab);
    vi.resetModules();
    vi.doMock("./api", () => apiOf(index));
    tab.module = await import("./user-timezone");
  }
}

afterEach(() => {
  vi.useRealTimers();
  vi.doUnmock("./api");
  localStorage.clear();
  Reflect.deleteProperty(navigator, "webdriver");
  Reflect.deleteProperty(navigator, "locks");
});

async function run(seed: number): Promise<World> {
  const rng = mulberry32(seed);
  localStorage.clear();
  vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-28T05:00:00Z") });
  world = new World(rng, rng() < 0.6);
  const automated = rng() < 0.08;
  Object.defineProperty(navigator, "webdriver", { configurable: true, value: automated });
  Object.defineProperty(navigator, "locks", { configurable: true, value: world.locks ? { request: world.lock } : undefined });
  for (let n = 1 + Math.floor(rng() * 3); n > 0; n--) await world.openTab();
  world.replace();
  for (const tab of world.tabs) if (world.chance(0.7)) tab.module.startBrowserTimezoneSync();

  let waiting = 0;
  const read = (n: number) => {
    waiting++;
    // A usage read goes out once this resolves, with the credential stored then: that one's write must be over.
    void world.tabs[n]!.module.ensureBrowserTimezoneSynced().then(() => {
      waiting--;
      world.must(!world.writing(n, world.owner()), "a read does not overtake its own sign-in's write");
    });
  };

  for (let step = 0; step < STEPS; step++) {
    const pending = world.requests.filter((r) => !r.settled);
    const event = rng();
    if (event < 0.35) read(Math.floor(rng() * world.tabs.length));
    else if (event < 0.72 && pending.length) {
      const fate = rng();
      if (fate < 0.7) { world.hit("answered"); await world.answer(world.pick(pending), true); }
      else if (fate < 0.88) { world.hit("failed"); await world.answer(world.pick(pending), false); }
      else { world.hit("refused"); await world.answer(world.pick(pending), false, 403); }
    } else if (event < 0.8) {
      world.hit(world.requests.some((r) => r.path === "/auth/tokens" && !r.settled) ? "replaced during verification" : "replaced");
      if (world.chance(0.15)) world.signOut(); else world.replace();
      for (const tab of world.tabs) if (world.chance(0.5)) tab.listeners.forEach((changed) => changed());
    } else if (event < 0.92) vi.setSystemTime(Date.now() + world.pick([1, 1_000, 30_000, 59_999, 60_000, 200_000]));
    else if (event < 0.95) {
      world.hit("storage damaged");
      const kept = localStorage.getItem(SHARED_KEY);
      const damaged = world.pick(["{", "null", "[]", "7", kept?.replace(/"outcome":"\w+"/, '"outcome":"lost"') ?? "{}"]);
      localStorage.setItem(SHARED_KEY, damaged);
      world.kept = null;
    }
    await settle();
  }

  // Quiet again: every answer arrives, nothing is left waiting, and the owner's browser gets its zone saved.
  const drain = async (failing = "") => {
    for (let n = 0; n < 200; n++) {
      const open = world.requests.find((r) => !r.settled);
      if (!open) return;
      await world.answer(open, open.path !== failing);
      await settle();
    }
    throw new Error("the report never comes to rest");
  };
  world.quiet = true;
  await drain();
  expect(waiting, "every read goes on").toBe(0);
  world.replace("owner");
  if (world.chance(0.3)) {
    world.hit("unknown outcome kept");
    localStorage.setItem(SHARED_KEY, JSON.stringify({ device: world.current.device, zone: world.tabs[0]!.module.browserTimeZone(), outcome: "lost", at: Date.now() }));
  }
  read(0);
  await settle();
  await drain(world.pick(["", "/auth/tokens", "/assistant"]));
  const saved = () => world.kept?.outcome === "done" && world.kept.device === world.current.device;
  for (let n = 0; n < 20 && !automated && !saved(); n++) { // more than one round when a lock times out again
    world.hit("retried to the end");
    vi.setSystemTime(Date.now() + 60_000);
    read(0);
    await settle();
    await drain();
  }
  expect(waiting).toBe(0);
  if (automated) {
    world.hit("automated");
    expect(world.requests).toEqual([]);
  } else {
    expect(saved(), "the owner's browser gets its zone saved").toBe(true);
  }
  return world;
}

it("keeps the report's rules under seeded interleavings", async () => {
  const hits: Record<string, number> = {};
  for (let seed = 1; seed <= SEEDS; seed++) {
    try {
      for (const [name, n] of Object.entries((await run(seed)).hits)) hits[name] = (hits[name] ?? 0) + n;
    } catch (err) {
      throw new Error(`seed ${seed}: ${err instanceof Error ? err.message : String(err)}`, { cause: err });
    }
  }
  for (const branch of [
    "write", "answered", "failed", "refused", "replaced during verification", "earlier credential again", "swapped after a read",
    "swapped while sending /auth/tokens", "swapped while sending /assistant", "write after the shared result aged",
    "lock timed out", "storage damaged", "unknown outcome kept", "automated", "retried to the end",
  ]) expect(hits[branch] ?? 0, `never exercised: ${branch}`).toBeGreaterThanOrEqual(5);
}, 60_000);
