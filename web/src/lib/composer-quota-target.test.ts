import { describe, expect, it } from "vitest";
import { composerQuotaTarget, type ComposerQuotaSession, type ComposerQuotaTarget } from "./composer-quota-target";
import { pickComposerQuotaWindow, type ComposerQuotaWindow } from "./composer-quota-window";
import type { UsageAccount, UsageWindow } from "./usage-windows";

const HOUR = 3_600_000;
const later = (hours: number) => new Date(Date.now() + hours * HOUR).toISOString();
const win = (label: "5h" | "7d", left: number, more: Partial<UsageWindow> = {}): UsageWindow => ({
  label, window_minutes: label === "5h" ? 300 : 10080, used_percent: 100 - left, resets_at: later(label === "5h" ? 2 : 48), ...more,
});
/** A seat of the gateway "Relay" unless told otherwise. */
const seat = (id: string, windows: UsageWindow[], more: Partial<UsageAccount> = {}): UsageAccount => ({
  id, provider: "claude", name: `Seat ${id}`, sources: ["Relay"], sampled_at: new Date().toISOString(), windows, ...more,
});
const local = (id: string, windows: UsageWindow[], more: Partial<UsageAccount> = {}) => seat(id, windows, { sources: undefined, local: true, ...more });

const RELAY = { name: "work", base_url: "https://gateway.example.com", model: "opus" };
const session: ComposerQuotaSession = { machineId: "m1", machineName: "Desk", engine: "claude", launcher: "work", model: "Opus 5.5", launchers: [RELAY] };
const resolve = (accounts: UsageAccount[], s: Partial<ComposerQuotaSession> = {}, mode: ComposerQuotaWindow = "tightest") =>
  composerQuotaTarget(accounts, { ...session, ...s }, mode, (a) => pickComposerQuotaWindow(a.windows, mode));

function pool(target: ComposerQuotaTarget | undefined) {
  if (target?.kind !== "pool") throw new Error(`expected a pool, got ${target?.kind}`);
  return target;
}
function single(target: ComposerQuotaTarget | undefined) {
  if (target?.kind !== "account") throw new Error(`expected an account, got ${target?.kind}`);
  return target;
}

describe("a local account", () => {
  const plain = { launcher: "claude", launchers: [{ name: "claude", source: "builtin" }] };

  it("is used as before, with the window its own rule picks", () => {
    const mine = local("mine", [win("5h", 58), win("7d", 90)]);
    expect(single(resolve([mine], plain))).toEqual({ kind: "account", account: mine, window: mine.windows[0] });
    expect(single(resolve([mine], plain, "7d")).window).toBe(mine.windows[1]);
  });

  it("wins over a gateway the launcher does not use, and stays ambiguous when two match", () => {
    const mine = local("mine", [win("5h", 58)]);
    expect(single(resolve([mine, seat("a", [win("5h", 20)]), seat("b", [win("5h", 30)])], plain)).account).toBe(mine);
    expect(resolve([mine, local("other", [win("5h", 40)])], plain)).toBeUndefined();
  });

  it("gives way to the gateway the launcher sends its requests to, unless the hub bound them", () => {
    const mine = local("mine", [win("5h", 58)]);
    const relay = seat("a", [win("5h", 20)]);
    expect(single(resolve([mine, relay])).account).toBe(relay);
    expect(single(resolve([{ ...mine, machine_launchers: { m1: ["claude"] } }, relay])).account).toBe(relay);
    const bound = { ...mine, machine_launchers: { m1: ["work"] } };
    expect(single(resolve([bound, relay])).account).toBe(bound);
  });
});

describe("which gateway a session uses", () => {
  const relay = seat("a", [win("5h", 70)]);

  it("matches the only gateway of the provider when the launcher has a gateway address", () => {
    expect(single(resolve([relay])).account).toBe(relay);
    expect(single(resolve([{ ...relay, sources: undefined }])).account.id).toBe("a");
    expect(single(resolve([{ ...relay, provider: "codex" }], { engine: "codex", model: "GPT-6.2 Sol", launchers: [{ ...RELAY, agent: "codex" }] })).account.id).toBe("a");
  });

  it("draws nothing for a direct API, another vendor's model or a launcher without a gateway", () => {
    expect(resolve([relay], { launchers: [{ ...RELAY, base_url: "https://api.anthropic.com" }] })).toBeUndefined();
    expect(resolve([relay], { model: "deepseek-chat" })).toBeUndefined();
    expect(resolve([relay], { model: undefined, launchers: [{ ...RELAY, model: "glm-4.6" }] })).toBeUndefined();
    expect(resolve([relay], { launcher: "claude", launchers: [{ name: "claude", source: "builtin" }] })).toBeUndefined();
    expect(resolve([relay], { launchers: undefined })).toBeUndefined();
    expect(resolve([relay], { engine: "codex", model: "GPT-6.2 Sol" })).toBeUndefined();
  });

  it("tells several gateways apart by the launcher's name, its display name or its address", () => {
    const team = seat("t", [win("5h", 30)], { sources: ["Team pool"] });
    expect(resolve([relay, team])).toBeUndefined();
    expect(single(resolve([relay, team], { launcher: "claude-relay", launchers: undefined })).account).toBe(relay);
    expect(single(resolve([relay, team], { launchers: [{ ...RELAY, display_name: "Team Pool (Claude)" }] })).account).toBe(team);
    expect(single(resolve([relay, team], { launchers: [{ ...RELAY, base_url: "https://relay.example.com/v1" }] })).account).toBe(relay);
  });

  it("does not guess when another launcher on the computer uses a different gateway address", () => {
    const other = { name: "other", base_url: "https://elsewhere.example.com", model: "sonnet" };
    expect(resolve([relay], { launchers: [RELAY, other] })).toBeUndefined();
    expect(resolve([relay], { launchers: [RELAY, { ...other, base_url: RELAY.base_url }] })?.kind).toBe("account");
    expect(resolve([relay], { launchers: [RELAY, { ...other, model: "deepseek-chat" }] })?.kind).toBe("account");
    expect(resolve([relay], { launchers: [RELAY, { ...other, agent: "codex" }] })?.kind).toBe("account");
  });

  it("does not take a gateway named after the provider for a plain launcher's own", () => {
    expect(resolve([{ ...relay, sources: ["Claude"] }], { launcher: "claude", launchers: undefined })).toBeUndefined();
  });
});

describe("a gateway's single account", () => {
  it("follows the window choice and ranks by what can still be scheduled", () => {
    const short = win("5h", 40);
    const weekly = win("7d", 50, { protect_percent: 70 });
    const one = seat("a", [short, weekly]);
    const target = single(resolve([one]));
    expect(target.window).toBe(weekly); // 50 left, 30 reserved: 20 to schedule, less than 40
    expect(target.seat).toMatchObject({ remaining: 50, headroom: 20, cooling: false });
    expect(single(resolve([one], {}, "5h")).window).toBe(short);
  });

  it("picks the session model's Antigravity pool, and draws nothing for a model of neither pool", () => {
    const agy = seat("a", [win("5h", 97, { model: "Claude/GPT" }), win("5h", 12, { model: "Gemini" })], { provider: "agy" });
    const at = (model?: string) => resolve([agy], { engine: "agy", model, launchers: [{ ...RELAY, agent: "agy" }] });
    expect(single(at("Gemini 3 Pro")).seat?.remaining).toBe(12);
    expect(single(at("Claude Opus 4.6")).seat?.remaining).toBe(97);
    expect(at(undefined)).toBeUndefined();
  });

  it("counts a model's own window with the plan's, or in its place when the gateway says so", () => {
    const plan = win("7d", 0);
    const fable = win("7d", 80, { model: "Fable" });
    expect(single(resolve([seat("a", [plan, fable])], { model: "Fable 5.1" })).seat?.cooling).toBe(true);
    expect(single(resolve([seat("a", [plan, { ...fable, exclusive: true }])], { model: "Fable 5.1" })).seat?.headroom).toBe(80);
    expect(single(resolve([seat("a", [win("7d", 60), win("7d", 0, { model: "Fable" })])])).seat?.headroom).toBe(60);
  });
});

describe("a gateway's account pool", () => {
  const three = [seat("a", [win("5h", 80)]), seat("b", [win("5h", 60)]), seat("c", [win("5h", 70)])];
  const resting = seat("d", [win("5h", 90), win("7d", 10, { protect_percent: 90 })]);

  it("averages the available seats equally and puts the cooling seat last", () => {
    const target = pool(resolve([resting, ...three]));
    expect(target).toMatchObject({ gateway: "Relay", available: 3, headroom: 70, stale: [] });
    expect(target.seats.map((s) => s.account.id)).toEqual(["a", "c", "b", "d"]);
    expect(target.seats[3]).toMatchObject({ cooling: true, headroom: 0, remaining: 10 });
  });

  it("averages what is left above each seat's reserve", () => {
    const target = pool(resolve([seat("a", [win("5h", 80, { protect_percent: 90 })]), seat("b", [win("5h", 50)])]));
    expect(target).toMatchObject({ available: 2, headroom: 60 });
  });

  it("keeps an exhausted seat out even when the ring follows another window", () => {
    const target = pool(resolve([...three, resting], {}, "5h"));
    expect(target.available).toBe(3);
    expect(target.seats[3].window.label).toBe("7d");
  });

  it("reports no available seat, soonest reset first", () => {
    const spent = (id: string, hours: number) => seat(id, [win("5h", 0, { resets_at: later(hours) })]);
    const target = pool(resolve([spent("late", 4), spent("soon", 1), spent("mid", 2), seat("unknown", [win("5h", 0, { resets_at: undefined })])]));
    expect(target).toMatchObject({ available: 0, headroom: 0 });
    expect(target.seats.map((s) => s.account.id)).toEqual(["soon", "mid", "late", "unknown"]);
  });

  it("takes a seat the hub reports as cooling out of the average, with the hub's reset time", () => {
    const until = later(3);
    const target = pool(resolve([three[0], { ...three[1], use: { state: "cooling", cooling_until: until } }]));
    expect(target).toMatchObject({ available: 1, headroom: 80 });
    expect(target.seats[1]).toMatchObject({ cooling: true, headroom: 0, remaining: 60, resetsAt: until });
  });

  it("lists out-of-date seats apart and leaves other providers and gateways out", () => {
    const old = seat("old", [win("5h", 5)], { stale: true });
    const target = pool(resolve([...three, old, seat("x", [win("5h", 1)], { provider: "codex" })]));
    expect(target.seats).toHaveLength(3);
    expect(target.stale).toEqual([old]);
  });
});

describe("out-of-date readings", () => {
  it("are stale only when every match is, dated by the newest sample", () => {
    const newest = new Date(Date.now() - HOUR).toISOString();
    const a = seat("a", [win("5h", 10)], { stale: true, sampled_at: new Date(Date.now() - 5 * HOUR).toISOString() });
    const b = seat("b", [], { stale: true, hide_stale_windows: true, sampled_at: newest });
    expect(resolve([a, b])).toEqual({ kind: "stale", accounts: [a, b], sampledAt: newest });
    const plain = { launcher: "claude", launchers: undefined };
    const mine = local("mine", [win("5h", 10)], { stale: true });
    expect(resolve([mine], plain)?.kind).toBe("stale");
    expect(resolve([mine, local("live", [])], plain)).toBeUndefined();
  });

  it("stay blank for a launcher that does not use the account", () => {
    const mine = local("mine", [win("5h", 10)], { stale: true });
    expect(resolve([mine])).toBeUndefined();
    expect(resolve([{ ...mine, machine_launchers: { m1: ["other"] } }], { launcher: "claude", launchers: undefined })).toBeUndefined();
  });
});
