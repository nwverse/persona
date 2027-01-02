import { describe, expect, it } from "vitest";
import { composerQuotaTarget } from "./composer-quota-target";
import { usagePools } from "./usage-pools";
import type { UnreadUsageSeat, UsageAccount, UsageSeat, UsageWindow } from "./usage-windows";

const HOUR = 3_600_000;
const later = (hours: number) => new Date(Date.now() + hours * HOUR).toISOString();
const win = (left: number, more: Partial<UsageWindow> = {}): UsageWindow => ({ label: "7d", window_minutes: 10080, used_percent: 100 - left, resets_at: later(48), ...more });
/** An account of the gateway "Relay", which says it can use it unless `place` says otherwise. */
const seat = (id: string, windows: UsageWindow[], place: Partial<UsageSeat> = {}, more: Partial<UsageAccount> = {}): UsageAccount => ({
  id, provider: "claude", name: `Seat ${id}`, sources: ["Relay"], sampled_at: later(0), windows, seats: [{ source: "src-1", state: "available", ...place }], ...more,
});
const unread = (state: UsageSeat["state"], more: Partial<UnreadUsageSeat> = {}): UnreadUsageSeat => ({ source: "src-1", provider: "claude", state, ...more });
const old = { stale: true, sampled_at: later(-9) };
const one = (accounts: UsageAccount[], left?: UnreadUsageSeat[]) => {
  const pools = usagePools(accounts, left);
  expect(pools).toHaveLength(1);
  return pools[0];
};

describe("which seats make a pool", () => {
  it("groups by source and provider, whatever the provider is called, and counts the seats without a reading", () => {
    const pools = usagePools([
      seat("a", [win(60)]), seat("b", [win(80)]), seat("cx", [win(50)], {}, { provider: "codex" }),
      seat("g1", [win(50)], {}, { provider: "agy" }), seat("g2", [win(50)], {}, { provider: "Antigravity" }),
      seat("other", [win(50)], { source: "src-2" }),
    ], [unread("available"), unread("cooling", { provider: "codex" }), unread("available", { source: "src-3" })]);
    expect(pools.map((p) => [p.provider, [...p.accounts], `${p.available}/${p.total}`])).toEqual([
      ["claude", ["a", "b"], "3/3"], ["codex", ["cx"], "1/2"], ["antigravity", ["g1", "g2"], "2/2"],
    ]);
  });

  it("leaves a lone seat, accounts no gateway lists and prepaid balances to themselves", () => {
    expect(usagePools([seat("a", [win(60)]), seat("local", [win(60)], {}, { seats: undefined, local: true })])).toEqual([]);
    const balance = { balance: { amount: "1.00", currency: "CNY" }, provider: "deepseek" };
    expect(usagePools([seat("d1", [], {}, balance), seat("d2", [], {}, balance)])).toEqual([]);
  });

  it("puts an account that several gateways serve in each one's pool", () => {
    const both = seat("both", [win(60)], {}, { seats: [{ source: "src-1", state: "available" }, { source: "src-2", state: "cooling" }] });
    const pools = usagePools([both, seat("a", [win(80)]), seat("b", [win(80)], { source: "src-2" })]);
    expect(pools.map((p) => [`${p.available}/${p.total}`, p.tight.headroom])).toEqual([["2/2", 70], ["1/2", 80]]);
  });

  it("stands only for the accounts that no other route draws on", () => {
    const covered = (...accounts: UsageAccount[]) => usagePools(accounts).map((p) => [...p.covers]);
    const other = (state: string) => ({ seats: [{ source: "src-1", state: "available" }, { source: "src-2", state }] });
    const b = seat("b", [win(80)]);
    expect(covered(seat("a", [win(0)]), b)).toEqual([["a", "b"]]);
    expect(covered(seat("a", [win(0)], {}, { local: true }), b)).toEqual([["b"]]);
    expect(covered(seat("a", [win(0)], {}, other("cooling")), b)).toEqual([["b"]]);
    // Two pools are two rows, and a gateway that took it out is no route.
    expect(covered(seat("a", [win(0)], {}, other("cooling")), b, seat("c", [win(80)], { source: "src-2" }))).toEqual([["a", "b"], ["a", "c"]]);
    expect(covered(seat("a", [win(0)], {}, other("disabled")), b)).toEqual([["a", "b"]]);
  });

  it("needs two seats in use, whatever was taken out of it", () => {
    const off = seat("off", [win(0)], { state: "disabled" });
    expect(usagePools([seat("a", [win(60)]), off])).toEqual([]);
    expect(usagePools([off, seat("off-2", [win(0)], { state: "disabled" })])).toEqual([]);
    expect(one([seat("a", [win(60)]), off], [unread("available")])).toMatchObject({ available: 2, total: 2 });
  });

  it("leaves out the samples that are too old to be listed, but not the seats the hub lists now", () => {
    const expired = (id: string) => seat(id, [win(0)], { state: "cooling" }, { stale: true, sampled_at: later(-73) });
    expect(usagePools([expired("a"), expired("b")])).toEqual([]);
    expect(usagePools([expired("a"), seat("b", [win(60)])])).toEqual([]);
    expect(one([expired("a")], [unread("cooling"), unread("cooling")])).toMatchObject({ available: 0, total: 2, atRisk: true });
    expect(one([seat("a", [win(0)], { state: "cooling" }, { stale: true, sampled_at: later(-71) }), seat("b", [win(60)])])).toMatchObject({ total: 2 });
  });
});

describe("a pool as a whole", () => {
  it("averages what the available seats can still schedule, and is calm next to a resting, paused or disabled one", () => {
    const healthy = [seat("a", [win(60)]), seat("b", [win(80)]), seat("c", [win(90, { protect_percent: 80 })])];
    for (const resting of [
      seat("x", [win(0)]), seat("x", [win(10, { protect_percent: 90 })]), seat("x", [win(90)], { state: "cooling" }), seat("x", [win(90)], { state: "paused" }),
      seat("x", [win(90)], { state: "unknown" }), seat("x", [win(0)], {}, old),
    ]) {
      expect(one([resting, ...healthy])).toMatchObject({ available: 3, total: 4, average: 70, tone: "green", atRisk: false });
    }
    expect(one([seat("x", [win(0)], { state: "disabled" }), ...healthy])).toMatchObject({ available: 3, total: 3, atRisk: false });
  });

  it("is at risk with no seat available, with one tight seat left, and when all of them together are tight", () => {
    expect(one([seat("a", [win(0)]), seat("b", [win(90)], { state: "cooling" })], [unread("paused")])).toMatchObject({ available: 0, total: 3, average: 0, tone: "red", atRisk: true });
    expect(one([seat("a", [win(0)]), seat("b", [win(15)])])).toMatchObject({ available: 1, average: 15, tone: "orange", atRisk: true });
    expect(one([seat("a", [win(0)]), seat("b", [win(24, { protect_percent: 80 })])])).toMatchObject({ available: 1, average: 4, tone: "red", atRisk: true });
    expect(one([seat("a", [win(0)]), seat("b", [win(20)])])).toMatchObject({ available: 1, tone: "green", atRisk: false });
    expect(one([seat("a", [win(8)]), seat("b", [win(28)])])).toMatchObject({ available: 2, average: 18, tone: "orange", atRisk: true });
    expect(one([seat("a", [win(8)]), seat("b", [win(40)])])).toMatchObject({ available: 2, average: 24, tone: "green", atRisk: false });
  });

  it("judges a source without a word on its seats by their readings, the reserve included", () => {
    const quiet = { state: undefined };
    expect(one([seat("a", [win(0)], quiet), seat("b", [win(40, { protect_percent: 70 })], quiet)]))
      .toMatchObject({ reported: false, available: 1, average: 40, tight: { headroom: 10, remaining: 40 }, tone: "orange", atRisk: true });
  });

  it("is not called short while only the gateway's word is known", () => {
    expect(one([seat("a", [], {}, { notice: "No reading" })], [unread("available")])).toMatchObject({ available: 2, total: 2, average: undefined, tone: undefined, atRisk: false });
  });

  it("takes a seat as available while one of its models is", () => {
    const roster = (...states: string[]) => ({ models: states.map((state, i) => ({ names: [`model-${i}`], state })) });
    expect(one([seat("a", [win(60)], roster("cooling", "available")), seat("b", [win(60)], roster("paused", "cooling"))])).toMatchObject({ available: 1, total: 2 });
    expect(one([seat("a", [win(60)], roster("paused", "future-state")), seat("b", [win(60)])])).toMatchObject({ available: 1, total: 2 });
  });

  it("wants one model that both the gateway schedules and has quota left", () => {
    const roster = (...models: [string, string][]) => ({ models: models.map(([name, state]) => ({ names: [name], state })) });
    const split = seat("a", [win(80, { model: "Opus" }), win(0, { model: "Sonnet" })], roster(["claude-opus-5-6", "paused"], ["claude-sonnet-5-6", "available"]));
    const paused = seat("b", [win(90)], roster(["claude-opus-5-6", "paused"], ["claude-sonnet-5-6", "paused"]));
    expect(one([split, paused])).toMatchObject({ available: 0, total: 2, average: 0, tone: "red", atRisk: true });
    // The other way round each model is what the seat can do.
    const works = seat("a", split.windows, roster(["claude-opus-5-6", "available"], ["claude-sonnet-5-6", "paused"]));
    expect(one([works, paused])).toMatchObject({ available: 1, average: 80, atRisk: false });
    // An allowance of a model's own does not stand in for a used-up plan.
    const own = seat("a", [win(0), win(95, { model: "Opus", exclusive: true })], roster(["claude-opus-5-6", "available"]));
    expect(one([own, paused])).toMatchObject({ available: 0, atRisk: true });
  });

  it.each(["available", "unknown"])("does not lend a seat the window of a model that it does not list, its gateway's word being %s", (state) => {
    // Its Sonnet window has started over, so only the account's Opus window is left.
    const lists = { state, models: [{ names: ["claude-sonnet-5-6"], state }] };
    const reset = seat("a", [win(0, { model: "Sonnet", resets_at: later(-1) }), win(80, { model: "Opus" })], lists);
    const tight = seat("b", [win(10, { model: "Sonnet" })], lists);
    const pool = one([reset, tight]);
    expect(pool).toMatchObject({ available: state === "available" ? 2 : 1, total: 2, average: 10, tone: "orange", atRisk: true });
    expect(pool.tight).toEqual({ headroom: 10, remaining: 10 });
  });

  it("says nothing of what is left when no seat has a window for a model that it lists", () => {
    const pool = (state: string) => usagePools(["a", "b"].map((id) => seat(id, [win(80, { model: "Opus" })], { state, models: [{ names: ["claude-sonnet-5-6"], state }] })));
    expect(pool("available")).toMatchObject([{ available: 2, total: 2, average: undefined, tone: undefined, atRisk: false }]);
    expect(pool("unknown")).toEqual([]);
  });

  it("matches an Antigravity model group to the gateway's answer for its models", () => {
    const agy = (id: string, gemini: string, claude: string) => seat(id, [win(70, { model: "Pro models", model_scope: "gemini" }), win(0, { model: "Partner models", model_scope: "claude/gpt" })],
      { models: [{ names: ["gemini-3-pro"], state: gemini }, { names: ["claude-opus-5-6"], state: claude }, { names: [], state: "available" }] }, { provider: "agy" });
    expect(one([agy("a", "paused", "available"), agy("b", "paused", "available")])).toMatchObject({ available: 0, atRisk: true });
    expect(one([agy("a", "available", "paused"), agy("b", "paused", "available")])).toMatchObject({ available: 1, average: 70, atRisk: false });
  });

  it("does not rest a seat for one model's used-up allowance, next to a plan window or a healthy model group", () => {
    const plan = seat("a", [win(60), win(0, { model: "Fable" })]);
    const groups = seat("b", [win(0, { model: "Gemini" }), win(80, { model: "Claude and GPT" })]);
    expect(one([plan, groups])).toMatchObject({ available: 2, average: 70, atRisk: false });
  });

  it("keeps the seats that the gateway confirms apart from the readings of others, which still tell that quota runs out", () => {
    const unknown = (id: string, left: number) => seat(id, [win(left)], { state: "unknown" });
    const confirmed = { available: 1, reported: true, readElsewhere: true, stale: false };
    expect(one([unknown("a", 5)], [unread("available")])).toMatchObject({ ...confirmed, total: 2, average: 5, tone: "orange", atRisk: true });
    // Used up, the one reading there is does not take the alert away.
    expect(one([unknown("a", 0)], [unread("available")])).toMatchObject({ ...confirmed, total: 2, average: 0, tight: { headroom: 0, remaining: 0 }, tone: "red", atRisk: true });
    expect(one([unknown("a", 60)], [unread("available")])).toMatchObject({ ...confirmed, total: 2, average: 60, tone: "green", atRisk: false });
    expect(one([unknown("a", 0), unknown("b", 60)], [unread("available")])).toMatchObject({ ...confirmed, total: 3, average: 60, atRisk: false });
    // An out-of-date reading tells nothing of now, and the readings of the seats the gateway confirms come first.
    expect(one([{ ...unknown("a", 0), ...old }], [unread("available")])).toMatchObject({ available: 1, total: 2, average: undefined, tone: undefined, atRisk: false });
    const measured = one([unknown("a", 0), seat("b", [win(60)])], [unread("available")]);
    expect(measured).toMatchObject({ available: 2, total: 3, average: 60, atRisk: false });
    expect(measured.readElsewhere).toBeUndefined();
  });

  it("still tells from current readings that quota runs out while the gateway's list says nothing of now", () => {
    const unknown = { state: "unknown", models: [{ names: ["claude-opus-5-6"], state: "unknown" }] };
    expect(one([seat("a", [win(5)], unknown), seat("b", [win(10)], unknown)]))
      .toMatchObject({ available: 2, total: 2, average: 7.5, reported: false, stale: false, tone: "orange", atRisk: true });
    expect(one([seat("a", [win(0)], unknown), seat("b", [win(0)], unknown)])).toMatchObject({ available: 0, reported: false, tone: "red", atRisk: true });
    expect(one([seat("a", [win(60)], unknown), seat("b", [win(80)], unknown)])).toMatchObject({ average: 70, reported: false, stale: false, atRisk: false });
    // A seat known by neither is counted, as available by neither.
    expect(one([seat("a", [win(5)], unknown), seat("old", [win(90)], unknown, old)], [unread("unknown")])).toMatchObject({ available: 1, total: 3, average: 5, atRisk: true });
    // Where the list does answer for one seat, another it does not answer for is not said to be available.
    expect(one([seat("a", [win(60)]), seat("b", [win(5)], unknown)])).toMatchObject({ available: 1, total: 2, average: 60, reported: true, atRisk: false });
    expect(one([seat("a", [win(60)], { state: "cooling" }), seat("b", [win(60)], unknown)])).toMatchObject({ available: 0, total: 2, reported: true, atRisk: true });
  });

  it("does not take a seat without a reading for proof that a failing gateway is healthy", () => {
    const failed = seat("a", [win(50)], {}, { ...old, problem: "error" });
    expect(one([failed], [unread("available")])).toMatchObject({ available: 1, total: 2, average: undefined, atRisk: true });
    expect(one([failed, seat("b", [], {}, { notice: "No reading" })])).toMatchObject({ available: 1, atRisk: true });
    expect(one([failed, seat("b", [win(60)])], [unread("available")])).toMatchObject({ available: 2, total: 3, atRisk: false });
    expect(one([seat("off", [win(50)], { state: "disabled" }, { problem: "error" })], [unread("available"), unread("available")])).toMatchObject({ total: 2, atRisk: false });
  });

  it("says nothing of now from old readings alone, and is at risk only once the gateway fails", () => {
    expect(one([seat("a", [win(0)], { state: "unknown" }, old), seat("b", [win(60)], { state: "unknown" }, old)])).toMatchObject({ stale: true, tone: undefined, atRisk: false });
    const failed = { ...old, problem: "unreachable" };
    expect(one([seat("a", [win(50)], { state: "unknown" }, failed), seat("b", [win(60)], { state: "unknown" }, failed)])).toMatchObject({ stale: true, atRisk: true });
    // One seat the gateway could not read, next to one it can use.
    expect(one([seat("a", [win(50)], {}, { problem: "error" }), seat("b", [win(60)])])).toMatchObject({ stale: false, atRisk: false });
    expect(one([seat("a", [win(50)], {}, { problem: "error" }), seat("b", [win(60)], {}, { problem: "error" })])).toMatchObject({ stale: false, atRisk: true });
    // Without a window left there is no number to stand for: the accounts keep their notices.
    const retired = { ...old, hide_stale_windows: true };
    expect(usagePools([seat("a", [win(0)], { state: "unknown" }, retired), seat("b", [win(60)], { state: "unknown" }, retired)])).toEqual([]);
  });

  it("counts and averages as the message box's ring does for a model without windows of its own", () => {
    const accounts = [
      seat("a", [win(60)]), seat("b", [win(90, { protect_percent: 80 })]), seat("c", [win(0)]), seat("d", [win(90)], { state: "paused" }),
      seat("e", [win(90)], { state: "disabled" }), seat("f", [win(50)], {}, old),
    ];
    const left = [unread("available"), unread("cooling")];
    const ring = composerQuotaTarget(accounts, left, { machineId: "m1", engine: "claude", launcher: "work", modelIds: ["claude-opus-5-6"], route: { source: "src-1", provider: "auto" } }, "tightest");
    if (ring?.kind !== "pool") throw new Error(`expected a pool, got ${ring?.kind}`);
    const { available, total, average, reported, gateway } = ring;
    expect({ available, total, average, reported, gateway }).toEqual({ available: 3, total: 7, average: 65, reported: true, gateway: "Relay" });
    expect(one(accounts, left)).toMatchObject({ available, total, average, reported, gateway });
  });
});
