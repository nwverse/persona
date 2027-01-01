// What the composer quota ring stands for in one session: a single account, a gateway's account pool, or readings that
// are all out of date. Pure and loaded only with the lazy ring (zero FIRST_SCREEN_BUDGET impact).
//
// Whose quota it is comes from the hub's manager (`quota_route`, the binding dispatch uses), never from names or
// addresses: another account's quota is worse than none. Which windows count for a model, and which seats can take
// work, follow the manager's rules too (server/internal/assistant/models/headroom). The seats' rules are usage-pools.ts,
// which the sidebar shares.
import { matchesComposerQuotaWindow, pickComposerQuotaWindow, type ComposerQuotaWindow } from "./composer-quota-window";
import { sameLauncherModel } from "./model-switch";
import { canonicalLocalProvider } from "./panel-quotas";
import type { LauncherQuotaRoute } from "./types";
import { antigravityPoolFamily, gatewayName, gatewayWord, latest, poolTotals, quotaSeat, reading, seatOrder, windowApplies, type PoolTotals, type QuotaSeat } from "./usage-pools";
import type { UnreadUsageSeat, UsageAccount, UsageSeat, UsageWindow } from "./usage-windows";

export type { QuotaSeat };

export interface ComposerQuotaSession {
  machineId: string;
  machineName?: string;
  engine: string;
  /** The launcher's startup ID (PillSetup.provider). */
  launcher: string;
  /** `launcherQuotaRoute` of it. Undefined: not known, so only an account the hub bound to the launcher counts. */
  route?: LauncherQuotaRoute;
  /** Every ID the session's model is known by; empty while it is unknown. */
  modelIds: readonly string[];
  /** The model's name for people, while no ID is known. */
  model?: string;
}

/** How a fresh reading is asked for: from this computer's own Antigravity, from the computers' collectors, or from what
 *  the hub last read of the gateway, which it reads on a schedule of its own. */
export type QuotaRefresh = "native" | "computers" | "gateway";

export type ComposerQuotaTarget =
  | { kind: "account"; account: UsageAccount; window: UsageWindow; /** Present for a gateway's account. */ seat?: QuotaSeat }
  | (PoolTotals & {
      kind: "pool";
      /** The gateway's name; "" when the answer does not tell it apart. */
      gateway: string;
      /** Available seats first, then cooling ones by recovery, paused, out of date, unread and off. */
      seats: QuotaSeat[];
    })
  | { kind: "stale"; accounts: UsageAccount[]; /** Absent when no sample has a valid time. */ sampledAt?: string; refresh: QuotaRefresh };

const PROVIDER_MODELS: Record<string, RegExp | undefined> = {
  claude: /claude|opus|sonnet|haiku|fable/i,
  codex: /gpt|codex|(?:^|[\s/_-])o\d/i,
};
/** The agents' own names, which run on the computer's sign-in unless something says otherwise. */
const OWN_SIGN_IN = new Set(["claude", "claude-desktop", "codex", "codex-app", "agy", "antigravity"]);
const EFFORT_SUFFIX = /-(?:minimal|low|medium|high|xhigh|max|ultra)$/i;

/** The launcher's route as its manager resolved it. An older manager says nothing: then only an agent's own name without
 *  a gateway is taken for the computer's sign-in. Undefined while `launchers` is not read. */
export function launcherQuotaRoute(name: string, launchers?: readonly { name: string; base_url?: string; quota_route?: LauncherQuotaRoute }[]): LauncherQuotaRoute | undefined {
  const listed = launchers?.find((l) => l.name === name);
  return listed?.quota_route ?? (launchers && !listed?.base_url && OWN_SIGN_IN.has(name) ? { local: true } : undefined);
}

/** The windows a request for the model counts against. Its own exclusive window replaces the plan's of the same length. */
function applicableWindows(provider: string, windows: readonly UsageWindow[], models: readonly string[]): UsageWindow[] {
  const applies = windows.filter((w) => windowApplies(provider, w, models));
  const replaced = new Set(applies.filter((w) => w.model?.trim() && w.exclusive).map((w) => w.window_minutes));
  return applies.filter((w) => w.model?.trim() || !replaced.has(w.window_minutes));
}

/** A local account's windows: the plan's alone while it has one, as the sidebar ranks it, else the model's own pool. */
function localWindows(provider: string, account: UsageAccount, models: readonly string[]): UsageWindow[] {
  const windows = account.windows.filter((w) => !w.model_scope || windowApplies(provider, w, models));
  const plan = applicableWindows(provider, windows, models).filter((w) => !w.model?.trim() || w.exclusive);
  if (plan.length) return plan;
  const exact = windows.filter((w) => models.some((m) => m.toLowerCase() === w.model?.toLowerCase()));
  if (exact.length || provider !== "antigravity") return exact.length ? exact : applicableWindows(provider, windows, models);
  const family = models.map(antigravityPoolFamily).find(Boolean);
  return family ? windows.filter((w) => antigravityPoolFamily(w.model) === family) : [];
}

function staleTarget(accounts: UsageAccount[], refresh: QuotaRefresh): ComposerQuotaTarget {
  return { kind: "stale", accounts, sampledAt: latest(accounts.map((a) => a.sampled_at)), refresh };
}

function poolTarget(
  accounts: readonly UsageAccount[], unread: readonly UnreadUsageSeat[], s: ComposerQuotaSession, route: LauncherQuotaRoute, mode: ComposerQuotaWindow, now: number,
): ComposerQuotaTarget | undefined {
  // The provider and the name the model is counted under, as resolvePoolProvider decides them.
  const own = canonicalLocalProvider(s.engine);
  const counted = Object.entries(route.model_pools ?? {})
    .find(([model]) => s.modelIds.some((id) => sameLauncherModel(id, model) || sameLauncherModel(id.replace(EFFORT_SUFFIX, ""), model)))?.[1];
  const bridged = ["claude", "codex", "antigravity"].find((p) => p === canonicalLocalProvider(counted ?? ""));
  const provider = !route.provider || route.provider === "auto" ? bridged ?? own : canonicalLocalProvider(route.provider);
  // An empty name is one the manager does not send out: whose windows the model counts against is then not known.
  if (provider !== (bridged ?? own) || counted === "") return undefined;
  const known = s.modelIds.length ? s.modelIds : s.model ? [s.model] : [];
  const models = counted && !bridged ? [counted] : known;

  const seatIn = (a: UsageAccount) => a.seats?.find((seat) => seat.source === route.source);
  const rows = accounts.filter((a) => seatIn(a) && canonicalLocalProvider(a.provider) === provider);
  const listed = unread.filter((seat) => seat.source === route.source && canonicalLocalProvider(seat.provider) === provider);
  // A roster answers for a model's ID. Without one, nothing says which seats offer the model.
  if (!s.modelIds.length && [...rows.map(seatIn), ...listed].some((seat) => seat?.models?.length)) return undefined;
  const offers = (seat?: UsageSeat) => seat?.models?.some((m) => m.names.some((name) => known.some((id) => sameLauncherModel(name, id))));
  if (known.length && !counted && !known.some((m) => PROVIDER_MODELS[provider]?.test(m) ?? true) && ![...rows.map(seatIn), ...listed].some(offers)) return undefined;

  // A roster has the model under its ID or a public alias. One that has it under neither does not offer it.
  const wordOn = (seat: UsageSeat) => gatewayWord(seat, seat.models?.length ? seat.models.find((m) => m.names.some((name) => s.modelIds.some((id) => sameLauncherModel(name, id)))) ?? { state: "paused" } : undefined);
  const seats = rows.flatMap((a): QuotaSeat[] => {
    // The model comes first: an account that only measures other models is no seat for this one, however old it is.
    const applicable = applicableWindows(provider, a.windows, models);
    const seat = seatIn(a)!;
    if (a.windows.length ? !applicable.length : !seat.state) return [];
    const read = reading(a, applicable, now);
    const cycle = mode === "tightest" ? [] : read.windows.filter((w) => matchesComposerQuotaWindow(w, mode));
    return [quotaSeat(a.id, seat, a, read, wordOn(seat), cycle)];
  }).concat(listed.map((seat, i) => quotaSeat(`unread:${i}`, seat, undefined, { stale: false, windows: [] }, wordOn(seat)))).sort(seatOrder);

  const pool = seats.filter((seat) => seat.state !== "off");
  if (pool.every((seat) => seat.state === "stale" || seat.state === "unread")) {
    const old = pool.flatMap((seat) => (seat.state === "stale" && seat.account ? [seat.account] : []));
    return old.length ? staleTarget(old, "gateway") : undefined;
  }
  const totals = poolTotals(seats);
  const [only] = pool;
  if (pool.length === 1 && only.account && only.window && totals.available) return { kind: "account", account: only.account, window: only.window, seat: only };
  return { kind: "pool", gateway: gatewayName(rows), seats, ...totals };
}

/** The local accounts the launcher can run on, however old their readings are. One the hub bound to it leaves no room for
 *  another. Otherwise only the computer's own sign-in is taken, and only where it is known to be read on this computer. */
function ownAccounts(accounts: readonly UsageAccount[], s: ComposerQuotaSession, provider: string): UsageAccount[] {
  if (!["claude", "codex", "antigravity"].includes(provider)) return [];
  const local = accounts.filter((a) => a.local && canonicalLocalProvider(a.provider) === provider);
  const boundHere = (a: UsageAccount) => a.machine_launchers?.[s.machineId] ?? [];
  const bound = local.filter((a) => boundHere(a).includes(s.launcher));
  const profiles = provider === "antigravity" && (s.launcher.startsWith("agy@") || s.launcher === "agy" && local.some((a) => boundHere(a).some((name) => name.startsWith("agy@"))));
  if (bound.length || profiles || !s.route?.local) return bound;
  // An older hub names no computer: the account may then be this one's, unless its bindings are another computer's.
  const readHere = (a: UsageAccount) => (a.machines?.length ? a.machines.includes(s.machineName ?? "") : !Object.keys(a.machine_launchers ?? {}).length);
  return local.filter((a) => !boundHere(a).length && readHere(a));
}

function localTarget(accounts: readonly UsageAccount[], s: ComposerQuotaSession, mode: ComposerQuotaWindow, now: number): ComposerQuotaTarget | undefined {
  const provider = canonicalLocalProvider(s.engine);
  const models = [...s.modelIds, ...(s.model ? [s.model] : [])];
  // The model comes before the choice of account and its age, as in a pool.
  const readings = ownAccounts(accounts, s, provider).flatMap((account) => {
    const windows = localWindows(provider, account, models);
    return windows.length ? [{ account, ...reading(account, windows, now) }] : [];
  });
  const live = readings.filter((r) => !r.stale && r.windows.length);
  if (live.length === 1) return { kind: "account", account: live[0].account, window: pickComposerQuotaWindow(live[0].windows, mode)! };
  if (live.length || !readings.length || !readings.every((r) => r.stale)) return undefined;
  const old = readings.map((r) => r.account);
  const native = provider === "antigravity" && old.every((a) => a.machine_launchers?.[s.machineId]?.includes(s.launcher));
  return staleTarget(old, native ? "native" : "computers");
}

/** Resolves the ring for a session from the shared usage answer. Undefined draws nothing: no subscription quota, or no
 *  certain match. */
export function composerQuotaTarget(
  accounts: readonly UsageAccount[],
  unread: readonly UnreadUsageSeat[],
  s: ComposerQuotaSession,
  mode: ComposerQuotaWindow,
  now = Date.now(),
): ComposerQuotaTarget | undefined {
  if (s.route?.source) return poolTarget(accounts, unread, s, s.route, mode, now);
  return s.route && !s.route.local ? undefined : localTarget(accounts, s, mode, now);
}
