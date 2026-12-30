// What the composer quota ring stands for in one session: a single account, a gateway's account pool, or readings that
// are all out of date. Pure and loaded only with the lazy ring (zero FIRST_SCREEN_BUDGET impact).
//
// The hub names the gateway that reported an account (`sources`) but not which launchers use it. The match follows the
// server's order for dispatch (GatewayPoolFor): an explicit binding, then an unambiguous match by the launcher's own
// gateway address. Anything less certain draws nothing, because another account's quota is worse than none.
import { matchesComposerQuotaWindow, type ComposerQuotaWindow } from "./composer-quota-window";
import { antigravityPoolFamily, canonicalLocalProvider, localSubscriptionAccount, localSubscriptionCandidates, type QuotaLauncher } from "./panel-quotas";
import { protectReserve, remainingPercent, type UsageAccount, type UsageWindow } from "./usage-windows";

export interface ComposerQuotaSession {
  machineId: string;
  machineName?: string;
  engine: string;
  /** The launcher's startup ID (PillSetup.provider). */
  launcher: string;
  model?: string;
  /** The computer's launchers as last read; undefined before the first answer. */
  launchers?: readonly (QuotaLauncher & { display_name?: string; model?: string })[];
}

/** One account's share of what the session can use now. */
export interface QuotaSeat {
  account: UsageAccount;
  /** The window that decides it: the exhausted one that resets last, else the chosen window. */
  window: UsageWindow;
  /** What the provider reports as left. */
  remaining: number;
  /** What the gateway can still schedule: `remaining` above the protection reserve, 0 while cooling. */
  headroom: number;
  cooling: boolean;
  resetsAt?: string;
}

export type ComposerQuotaTarget =
  | { kind: "account"; account: UsageAccount; window: UsageWindow; /** Present for a gateway's account. */ seat?: QuotaSeat }
  | {
      kind: "pool";
      /** The gateway's name; "" when the hub gave none. */
      gateway: string;
      /** Available seats first, then the cooling ones by reset time. */
      seats: QuotaSeat[];
      available: number;
      /** Equal-weight mean of the available seats' headroom; 0 without any. */
      headroom: number;
      /** Seats of the same pool whose sample is too old to count. */
      stale: UsageAccount[];
    }
  | { kind: "stale"; accounts: UsageAccount[]; sampledAt: string };

/** Pay-as-you-go endpoints of the providers themselves: never an account pool. */
const DIRECT_API_HOSTS = new Set(["api.anthropic.com", "api.openai.com", "chatgpt.com"]);
const PROVIDER_MODELS: Record<string, RegExp | undefined> = {
  claude: /claude|opus|sonnet|haiku|fable/i,
  codex: /gpt|codex|(?:^|[\s/_-])o[134](?![a-z\d])/i,
};

/** `value` as "-word-word-", so that `includes` compares whole words ("-fable-" in "-claude-fable-5-"). */
const words = (value = "") => `-${value.toLowerCase().match(/[\p{L}\p{N}.]+/gu)?.join("-") ?? ""}-`;
const nameWords = (value: string) => words(value.replaceAll(".", " "));

const servesModel = (provider: string, model?: string) => !model || (PROVIDER_MODELS[provider]?.test(model) ?? true);

/** The gateway a launcher sends its requests to; undefined for the provider's own endpoint or an unknown one. */
function gatewayHost(launcher?: QuotaLauncher): string | undefined {
  try {
    const url = new URL(launcher?.base_url ?? "");
    return DIRECT_API_HOSTS.has(url.hostname) ? undefined : url.host || undefined;
  } catch {
    return undefined;
  }
}

/** The gateways that reported an account; "" for a remote account without a named one. */
const gatewaysOf = (a: UsageAccount) => (a.sources?.length ? a.sources : a.local ? [] : [""]);

/** Which of the `gateways` serving this provider the session's launcher uses, or undefined when nothing says so. */
function sessionGateway(gateways: readonly string[], provider: string, s: ComposerQuotaSession): string | undefined {
  const launcher = s.launchers?.find((l) => l.name === s.launcher);
  if (!servesModel(provider, s.model || launcher?.model)) return undefined;
  const host = gatewayHost(launcher);
  const title = nameWords([s.launcher, launcher?.display_name, host].join(" "));
  const named = gateways.filter((g) => nameWords(g) !== nameWords(provider) && title.includes(nameWords(g)));
  if (named.length) return named.length === 1 ? named[0] : undefined;
  // One gateway reports this provider and one gateway address on this computer can serve it: they are the same one.
  const rival = s.launchers?.some((l) => {
    const other = gatewayHost(l);
    return other && other !== host && canonicalLocalProvider(l.agent_type || l.agent || "claude") === provider && servesModel(provider, l.model);
  });
  return host && gateways.length === 1 && !rival ? gateways[0] : undefined;
}

/** The windows a request for `model` counts against: the plan's own and that model's. An exclusive model window replaces
 *  the plan's window of the same length. */
function gatewayWindows(account: UsageAccount, model?: string): UsageWindow[] {
  const plan = account.windows.filter((w) => !w.model?.trim());
  let own = account.windows.filter((w) => w.model?.trim() && words(model).includes(words(w.model)));
  if (!own.length && !plan.length) {
    const family = antigravityPoolFamily(model);
    own = family ? account.windows.filter((w) => antigravityPoolFamily(w.model) === family) : [];
  }
  return [...plan.filter((p) => !own.some((w) => w.exclusive && w.window_minutes === p.window_minutes)), ...own];
}

const headroomOf = (w: UsageWindow) => remainingPercent(w.used_percent) - (protectReserve(w.protect_percent) ?? 0);
const resetTime = (at?: string) => (at ? Date.parse(at) : Infinity);
const least = <T>(items: readonly T[], rank: (item: T) => number) => items.reduce((best, item) => (rank(item) < rank(best) ? item : best));

function quotaSeat(account: UsageAccount, model: string | undefined, mode: ComposerQuotaWindow): QuotaSeat | undefined {
  const windows = gatewayWindows(account, model);
  if (!windows.length) return undefined;
  // Any exhausted window keeps the seat out, whichever cycle the ring follows. It returns when the last one resets.
  const exhausted = windows.filter((w) => headroomOf(w) <= 0);
  const cycle = mode === "tightest" ? [] : windows.filter((w) => matchesComposerQuotaWindow(w, mode));
  const window = exhausted.length ? least(exhausted, (w) => -resetTime(w.resets_at)) : least(cycle.length ? cycle : windows, headroomOf);
  const resting = account.use?.state === "cooling";
  const cooling = resting || exhausted.length > 0;
  return {
    account, window, cooling,
    remaining: remainingPercent(window.used_percent),
    headroom: cooling ? 0 : headroomOf(window),
    resetsAt: (resting && account.use?.cooling_until) || window.resets_at,
  };
}

function staleTarget(accounts: UsageAccount[]): ComposerQuotaTarget {
  return { kind: "stale", accounts, sampledAt: least(accounts, (a) => -Date.parse(a.sampled_at)).sampled_at };
}

function gatewayTarget(gateway: string, members: readonly UsageAccount[], model: string | undefined, mode: ComposerQuotaWindow): ComposerQuotaTarget | undefined {
  const stale = members.filter((a) => a.stale);
  const live = members.filter((a) => !a.stale && a.windows.length);
  if (!live.length) return stale.length ? staleTarget(stale) : undefined;
  const seats = live.flatMap((a) => quotaSeat(a, model, mode) ?? []);
  if (!seats.length) return undefined;
  if (seats.length === 1 && !stale.length) return { kind: "account", account: seats[0].account, window: seats[0].window, seat: seats[0] };
  const ready = seats.filter((s) => !s.cooling).sort((a, b) => b.headroom - a.headroom);
  const cooling = seats.filter((s) => s.cooling).sort((a, b) => resetTime(a.resetsAt) - resetTime(b.resetsAt) || 0);
  return {
    kind: "pool", gateway, stale,
    seats: [...ready, ...cooling],
    available: ready.length,
    headroom: ready.length ? ready.reduce((sum, s) => sum + s.headroom, 0) / ready.length : 0,
  };
}

/**
 * Resolves the ring for a session from the shared usage answer (`displayUsageAccounts`). `localWindow` picks a local
 * account's window, which keeps its own rule. Undefined draws nothing: no subscription quota, or no certain match.
 */
export function composerQuotaTarget(
  accounts: readonly UsageAccount[],
  s: ComposerQuotaSession,
  mode: ComposerQuotaWindow,
  localWindow: (account: UsageAccount) => UsageWindow | undefined,
): ComposerQuotaTarget | undefined {
  const provider = canonicalLocalProvider(s.engine);
  const options = { machineId: s.machineId, launcherName: s.launcher };
  const bindings = (a: UsageAccount) => a.machine_launchers?.[s.machineId] ?? [];
  const mayUse = (a: UsageAccount) => !bindings(a).length || bindings(a).includes(s.launcher);

  const remote = accounts.filter((a) => canonicalLocalProvider(a.provider) === provider && gatewaysOf(a).length);
  const gateway = remote.length ? sessionGateway([...new Set(remote.flatMap(gatewaysOf))], provider, s) : undefined;
  const throughGateway = Boolean(gatewayHost(s.launchers?.find((l) => l.name === s.launcher)));

  const local = localSubscriptionAccount(accounts.filter((a) => a.windows.length), s.engine, s.machineName, options);
  if (local && mayUse(local) && !(gateway !== undefined && throughGateway && !bindings(local).length)) {
    const window = localWindow(local);
    return window && { kind: "account", account: local, window };
  }
  if (gateway !== undefined) return gatewayTarget(gateway, remote.filter((a) => gatewaysOf(a).includes(gateway)), s.model, mode);
  if (throughGateway) return undefined;
  const old = localSubscriptionCandidates(accounts, s.engine, s.machineName, options).filter(mayUse);
  return old.length && old.every((a) => a.stale) ? staleTarget(old) : undefined;
}
