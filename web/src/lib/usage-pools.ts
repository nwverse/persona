// The account pool behind a gateway: which of its seats can take work now, and what they have left on average. The
// message box's ring asks it for one model (composer-quota-target.ts), the sidebar's strip for the pool as a whole, so
// both read a cooling, paused, disabled or out-of-date seat by one set of rules (docs/server/usage-windows.md "Seats of
// an account pool"). Pure, and loaded only with those two (zero FIRST_SCREEN_BUDGET impact).
import { sameLauncherModel } from "./model-switch";
import {
  accountWindows, canonicalUsageProvider, isBalanceAccount, protectReserve, remainingPercent, remainingTone, SAMPLE_MAX_AGE_MS,
  type RemainingTone, type UnreadUsageSeat, type UsageAccount, type UsageSeat, type UsageWindow,
} from "./usage-windows";

/** When a resting seat can take work again. */
export interface QuotaRecovery {
  /** Absent when nothing says. */
  at?: string;
  /** Something else that holds the seat gave no time: `at` is the earliest it can be. */
  atLeast?: boolean;
}

/** One account's share of what the gateway can use now. */
export interface QuotaSeat {
  key: string;
  /** Absent for a seat the gateway lists without a reading. */
  account?: UsageAccount;
  /** The window that decides it: the exhausted one that resets last, else the chosen window. */
  window?: UsageWindow;
  /** What the provider reports as left in `window`. */
  remaining?: number;
  /** What can still be scheduled of it: `remaining` above the protection reserve. Absent while something other than its
   *  quota keeps the seat out. */
  headroom?: number;
  /** "unread": nothing says whether it can take work. "off": taken out of the pool on purpose, so not counted. */
  state: "available" | "cooling" | "paused" | "stale" | "unread" | "off";
  /** Its reading is out of date, whatever the gateway says of the seat. */
  stale?: boolean;
  recovery?: QuotaRecovery;
  /** The gateway itself says whether it can use the seat; else its windows are all that is known. */
  reported: boolean;
}

export interface PoolTotals {
  /** How many are in the pool: all but the ones that are off. */
  total: number;
  available: number;
  /** Equal-weight mean over the available seats of what they can still schedule, or of what they have left when not
   *  `reported`: 0 once every seat is known to rest, undefined while the readings do not say. */
  average?: number;
  /** The gateway says of every seat whether it can use it. */
  reported: boolean;
}

export const time = (at?: string) => {
  const ms = at ? Date.parse(at) : NaN;
  return Number.isFinite(ms) ? ms : undefined;
};
const least = <T>(items: readonly T[], rank: (item: T) => number) => items.reduce((best, item) => (rank(item) < rank(best) ? item : best));
/** The latest of the valid times. */
export const latest = (times: readonly (string | undefined)[]) => {
  const valid = times.filter((at): at is string => time(at) !== undefined);
  return valid.length ? least(valid, (at) => -time(at)!) : undefined;
};
const mean = (values: readonly number[]) => (values.length ? values.reduce((sum, v) => sum + v, 0) / values.length : undefined);

/** What an account's reading still says, once its windows are chosen: whether it is out of date, and the windows that
 *  have not started over. The manager can retire an old reading's windows, and then nothing derived from them counts. */
export function reading(a: UsageAccount, windows: readonly UsageWindow[], now: number): { stale: boolean; windows: UsageWindow[] } {
  const tooOld = now - (time(a.sampled_at) ?? now) > SAMPLE_MAX_AGE_MS;
  const stale = Boolean(a.stale) || tooOld || now >= (time(a.stale_at) ?? Infinity);
  return { stale, windows: tooOld || (stale && a.hide_stale_windows) ? [] : windows.filter((w) => (time(w.resets_at) ?? Infinity) > now) };
}

const headroomOf = (w: UsageWindow) => remainingPercent(w.used_percent) - (protectReserve(w.protect_percent) ?? 0);

/** Words of a window's name that tell no model apart (headroom.modelGroupFiller). */
const FILLER = new Set(["and", "models", "model", "the", "all", "other", "others"]);

/** Whether use of `model` counts against a window named `named` (headroom.WindowForModel). */
function namesModel(named: string, model: string): boolean {
  const n = named.trim().toLowerCase();
  const m = model.trim().toLowerCase();
  if (!m) return false;
  if (n.includes("-") && !/[ /]/.test(n)) return sameLauncherModel(n, m);
  return m.includes(n) || n.includes(m) || n.split(/[^\p{L}\p{N}]+/u).some((word) => word.length > 2 && !FILLER.has(word) && m.includes(word));
}

type AntigravityPoolFamily = "gemini" | "claude_gpt";

/** Maps an Antigravity model ID or per-model pool label to its quota pool family. */
export function antigravityPoolFamily(value: string | undefined): AntigravityPoolFamily | undefined {
  const s = value?.trim().toLowerCase() ?? "";
  if (!s) return undefined;
  if (s.includes("gemini")) return "gemini";
  if (/(?:claude|opus|sonnet|haiku|fable|gpt|chatgpt|openai|anthropic|third[\s_-]*party)/i.test(s) || /(?:^|[\s/_-])o[134](?:$|[\s/_-]|-mini|-pro)/i.test(s)) {
    return "claude_gpt";
  }
  return undefined;
}

/** headroom.AccountWindowForModel: only Antigravity counts models in groups. */
export function windowApplies(provider: string, w: UsageWindow, models: readonly string[]): boolean {
  if (provider === "antigravity" && w.model_scope) {
    const family = w.model_scope === "gemini" ? "gemini" : "claude_gpt";
    return models.some((m) => antigravityPoolFamily(m) === family);
  }
  const named = w.model?.trim();
  return !named || models.some((m) => (provider === "antigravity" ? sameLauncherModel(named, m) : namesModel(named, m)));
}

/** What the gateway says of using a seat; `until` holds the end of each hold it named. */
export interface GatewayWord {
  state?: UsageSeat["state"];
  until: (string | undefined)[];
}

/** The gateway's word on the seat, and on one `model` of its roster. */
export function gatewayWord(seat: UsageSeat, model?: Pick<UsageSeat, "state" | "recovers_at">): GatewayWord {
  if (!seat.state || seat.state === "disabled") return { state: seat.state, until: [] };
  const words = model ? [seat, model] : [seat];
  const state = ["paused", "unknown", "cooling"].find((s) => words.some((w) => w.state === s));
  return { state: state ?? (words.every((w) => w.state === "available") ? "available" : "unknown"), until: words.filter((w) => w.state === "cooling").map((w) => w.recovers_at) };
}

/** One seat, from the gateway's word on it and the windows that count. `cycle`: the ones among them to show first. */
export function quotaSeat(
  key: string, seat: UsageSeat, account: UsageAccount | undefined, { stale, windows }: { stale: boolean; windows: readonly UsageWindow[] },
  word: GatewayWord, cycle: readonly UsageWindow[] = [],
): QuotaSeat {
  const out: QuotaSeat = { key, account, state: "available", reported: Boolean(seat.state) };
  if (word.state === "disabled") return { ...out, state: "off" };
  if (stale) out.stale = true;
  // Any exhausted window keeps the seat out, whichever cycle is followed.
  const exhausted = windows.filter((w) => headroomOf(w) <= 0);
  if (exhausted.length) out.window = least(exhausted, (w) => -(time(w.resets_at) ?? 0));
  else if (windows.length) out.window = least(cycle.length ? cycle : windows, headroomOf);
  if (out.window) out.remaining = remainingPercent(out.window.used_percent);

  const resting = account?.use?.state === "cooling";
  if (word.state === "paused") out.state = "paused";
  else if (word.state === "cooling") out.state = "cooling";
  else if (word.state === "unknown" || stale) out.state = "stale";
  else if (exhausted.length || resting) out.state = "cooling";
  else if (!windows.length && !word.state) out.state = "unread";
  if (out.state === "cooling") {
    // The seat is back when its last hold ends: one without a time leaves the known ones a lower bound. An Antigravity
    // account's own time is the earliest over all its model groups, so it only stands in when nothing else holds the seat.
    const ends = [...word.until, ...exhausted.map((w) => w.resets_at)];
    const at = latest(ends.length ? ends : [account?.use?.cooling_until]);
    out.recovery = { at, ...(at && (!ends.length || ends.some((end) => time(end) === undefined)) ? { atLeast: true } : {}) };
  }
  if (out.window && (out.state === "available" || exhausted.length)) out.headroom = Math.max(0, headroomOf(out.window));
  return out;
}

/** Available seats first, by what they can still schedule, then cooling ones by recovery, paused, out of date, unread and off. */
const STATE_ORDER: QuotaSeat["state"][] = ["available", "cooling", "paused", "stale", "unread", "off"];
export const seatOrder = (a: QuotaSeat, b: QuotaSeat) =>
  STATE_ORDER.indexOf(a.state) - STATE_ORDER.indexOf(b.state)
  || (b.headroom ?? -1) - (a.headroom ?? -1)
  || (time(a.recovery?.at) ?? Number.MAX_VALUE) - (time(b.recovery?.at) ?? Number.MAX_VALUE);

export function poolTotals(seats: readonly QuotaSeat[]): PoolTotals {
  const pool = seats.filter((seat) => seat.state !== "off");
  const available = pool.filter((seat) => seat.state === "available");
  const reported = pool.every((seat) => seat.reported);
  return {
    total: pool.length, available: available.length, reported,
    average: mean(available.flatMap((seat) => (reported ? seat.headroom : seat.remaining) ?? []))
      ?? (pool.every((seat) => seat.state === "cooling" || seat.state === "paused") ? 0 : undefined),
  };
}

const PROVIDER_TITLES: Record<string, string> = { xai: "xAI", deepseek: "DeepSeek", kimi: "Kimi" };
/** A provider's name for a title: its own spelling when known, else the id with a capital. */
export function providerTitle(provider: string): string {
  const id = canonicalUsageProvider(provider);
  return PROVIDER_TITLES[id] ?? id.charAt(0).toUpperCase() + id.slice(1);
}

/** The gateway's name; "" when the answer does not tell it apart. */
export const gatewayName = (accounts: readonly UsageAccount[]) => accounts.find((a) => a.sources?.length === 1 && a.seats?.length === 1)?.sources?.[0] ?? "";

/** One gateway's pool of a provider's accounts, as the sidebar's strip draws it. */
export interface UsagePool extends PoolTotals {
  id: string;
  provider: string;
  gateway: string;
  /** Its accounts, by row ID. */
  accounts: ReadonlySet<string>;
  /** Those of them that work only through pools, so that the pools' rows stand for them. An account that a computer is
   *  signed in to, or that a gateway serves alone, runs out for that route whatever its pools have left. */
  covers: ReadonlySet<string>;
  /** `average` is not of the available seats, which have no reading, but what the current readings of others have left. */
  readElsewhere?: boolean;
  /** No seat has a current reading or word of the gateway: the numbers say nothing of now. */
  stale: boolean;
  /** Its rank among the accounts, as tightestRemaining gives one: the means over the seats that `average` is of. */
  tight: { headroom: number; remaining: number };
  /** By what can still be scheduled; red once no seat is available. Undefined while nothing says how much is left. */
  tone?: RemainingTone;
  /** Work through the gateway is at risk: the pool as a whole is short, or it fails and no available seat has a current
   *  reading without a problem. One resting seat among healthy ones is not (#50088). */
  atRisk: boolean;
}

interface Place {
  seat: UsageSeat;
  account?: UsageAccount;
  read: ReturnType<typeof reading>;
}

/** A seat with no model in hand, judged like an account of its own (accountWindows): a used-up allowance for one model
 *  does not rest it, nor does one model's own allowance stand in for a used-up plan. A gateway that answers per model
 *  is asked for each with the windows that measure it, and the most able model counts: quota left for a model it does
 *  not schedule is no use, and neither is its yes for one that has none left. */
function wholeSeat(provider: string, { seat, account, read }: Place): QuotaSeat {
  const judge = (windows: readonly UsageWindow[], word: GatewayWord) => quotaSeat(account?.id ?? "", seat, account, { stale: read.stale, windows }, word);
  if (!seat.models?.length) return judge(accountWindows(read.windows), gatewayWord(seat));
  const byModel = seat.models.map((m) => judge(read.windows.filter((w) => windowApplies(provider, w, m.names)), gatewayWord(seat, m)));
  // A model that no window measures tells nothing next to one that is measured. When none is, the seat has no reading:
  // the windows of models that it does not list are not its own.
  const measured = byModel.filter((judged) => judged.window);
  return (measured.length ? measured : byModel).sort(seatOrder)[0];
}

const silent = (seat: QuotaSeat) => seat.state === "stale" || seat.state === "unread" || seat.state === "off";

/** A seat that the gateway's list does not answer for (it is out of date, or its key may not read it) though its quota
 *  reading is current, judged by that reading like one of a gateway without a list: it claims nothing of what is scheduled
 *  but still tells when quota runs out. Any other seat stays as it is. */
function byReading(provider: string, place: Place, seat: QuotaSeat): QuotaSeat {
  return seat.state === "stale" && !place.read.stale && place.read.windows.length ? wholeSeat(provider, { ...place, seat: { ...place.seat, state: undefined } }) : seat;
}

/** The pools with two seats or more in use, those without a reading included, by the places the hub gives each account. */
export function usagePools(accounts: readonly UsageAccount[], unread: readonly UnreadUsageSeat[] = [], now = Date.now()): UsagePool[] {
  const groups = new Map<string, { provider: string; places: Place[] }>();
  const idOf = (seat: UsageSeat, provider: string) => `pool:${canonicalUsageProvider(provider)}:${seat.source}`;
  const add = (seat: UsageSeat, provider: string, account?: UsageAccount) => {
    const id = idOf(seat, provider);
    const group = groups.get(id) ?? { provider: canonicalUsageProvider(provider), places: [] };
    groups.set(id, group);
    group.places.push({ seat, account, read: account ? reading(account, account.windows, now) : { stale: false, windows: [] } });
  };
  // A sample too old to be listed (liveAccounts) is no seat of now either, whatever its gateway said then.
  const listed = accounts.filter((a) => !isBalanceAccount(a) && now - (time(a.sampled_at) ?? now) <= SAMPLE_MAX_AGE_MS);
  for (const a of listed) for (const seat of a.seats ?? []) add(seat, a.provider, a);
  for (const seat of unread) add(seat, seat.provider);

  const pools = [...groups].flatMap(([id, { provider, places }]) => {
    const answered = places.map((place) => wholeSeat(provider, place));
    const read = places.map((place, i) => byReading(provider, place, answered[i]));
    const seats = answered.every(silent) ? read : answered;
    const totals = poolTotals(seats);
    const stale = seats.every(silent);
    if (totals.total < 2 || (stale && !seats.some((seat) => seat.window))) return [];
    const free = seats.filter((seat) => seat.state === "available");
    // Seats that are available but not read say how many can work, not how much is left. Then the current readings of the
    // seats without an answer are all that does. They add nothing to the count.
    const others = free.length && !free.some((seat) => seat.window) ? read.filter((seat, i) => seat !== answered[i] && seat.window) : [];
    const told = others.length ? others.filter((seat) => seat.state === "available") : free;
    const headroom = told.length ? mean(told.flatMap((seat) => seat.headroom ?? [])) : 0;
    const remaining = told.length ? mean(told.flatMap((seat) => seat.remaining ?? [])) : 0;
    const tone = stale || headroom === undefined ? undefined : told.length ? remainingTone(headroom) : "red";
    const failing = seats.some((seat) => seat.state !== "off" && seat.account?.problem) && !free.some((seat) => seat.window && !seat.account?.problem);
    const rows = places.flatMap(({ account }) => account ?? []);
    return [{
      id, provider, gateway: gatewayName(rows), accounts: new Set(rows.map((a) => a.id)), ...totals, stale, tone,
      ...(others.length ? { average: remaining, readElsewhere: true } : {}),
      tight: { headroom: headroom ?? 100, remaining: remaining ?? 100 },
      atRisk: failing || tone === "red" || tone === "orange",
    }];
  });
  const ids = new Set(pools.map((p) => p.id));
  const pooled = new Set(listed.filter((a) => !a.local && a.seats?.every((seat) => seat.state === "disabled" || ids.has(idOf(seat, a.provider)))).map((a) => a.id));
  return pools.map((p) => ({ ...p, covers: new Set([...p.accounts].filter((id) => pooled.has(id))) }));
}
