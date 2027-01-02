// Sidebar bottom circular quota strip (#2432, #19559, #20073, #21634, docs/server/usage-windows.md).
// Stays single-row when items fit and wraps cleanly onto aligned rows on narrow sidebars or with many pinned items.
// A gateway's account pool takes one item for all its seats (lib/usage-pools.ts, #50088).
// Clicking opens a compact sidebar-flush upward popover (`UsagePopover` in the lazy chunk), keeping chat unobstructed.
import { Fragment, useRef, useState, type ReactNode } from "react";
import { t as tr } from "../i18n";
import { countUse } from "../lib/ui-placement-activation";
import { markId } from "../lib/agent-kind";
import { useSidebarUsageMode, useUsageAlertAt } from "../lib/sidebar-usage";
import { maskUsageAccountText, usageAccountShortPrefix, useUsageAccountsHidden } from "../lib/usage-account-mask";
import { providerTitle, usagePools, type UsagePool } from "../lib/usage-pools";
import { canonicalUsageProvider, displayUsageAccounts, hasCurrentUsageReading, isHistoricalCodexReading, liveAccounts, protectReserve, remainingPercent, remainingTone, selectSidebarUsageItems, sidebarUsageNeedsAttention, sidebarUsageNotices, sidebarWindowTitle, sourceNames, tightestRemaining, usageUnreadSeats, usageWindowPinId, usedPercent, usePinnedUsageAccounts, useUsagePercentScale, useUsageWindows, type RemainingTone, type SidebarUsageItem, type UnconnectedProvider, type UnreadUsageSeat, type UsageAccount, type UsagePercentScale, type UsageWindow } from "../lib/usage-windows";
import { AgentMark } from "../ui/AgentMark";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { useEscapeClose } from "../ui/overlay";
import { lazyDialog } from "./LazyOverlay";
import type { RootOverlayProps } from "./shell/root-overlays";
import type { SidebarUsageVariant } from "./sidebar-placements";
import { USAGE_TONE_BG as TONE_BG, USAGE_TONE_TEXT as TONE_TEXT, UsageStripRingVisual } from "./UsageRing";
import { renderUsageAccountText } from "./UsageAccountText";
export { TONE_BG, TONE_TEXT };

function StripRing(props: Parameters<typeof UsageStripRingVisual>[0]) {
  return UsageStripRingVisual(props);
}
import { UsageUnconnectedLoader } from "./UsageUnconnectedLoader";

const UsagePopover = lazyDialog<RootOverlayProps<"core/shell.usage-popover"> & { open: boolean; onClose: () => void }>(
  () => import("./UsagePopover").then((m) => m.UsagePopover),
);

const shown = (p: number) => `${Math.round(p)}%`;
const ITEM_NAME = "min-w-0 flex-1 truncate text-submeta text-ink-2";
const ITEM_VALUE = "shrink-0 whitespace-nowrap text-submeta tabular-nums";

/** Resolve the brand/model mark shown inside a sidebar ring: model-specific marks distinguish multi-model windows. */
function stripMarkAgent(provider: string, model?: string): string {
  const m = model?.trim().toLowerCase();
  if (m) {
    if (m.includes("gemini")) return "gemini";
    if (m.includes("claude")) return "claude";
    if (m.includes("codex") || m.includes("gpt")) return "codex";
  }
  return canonicalUsageProvider(provider);
}

/** Short distinguishing token when multiple dense-mode items share the same brand icon (e.g. multiple Codex seats). */
function collisionLabel(account: UsageAccount, w?: UsageWindow, hidden = false): string {
  if (w?.label) return w.label;
  const raw = account.name.trim();
  if (hidden && raw.includes("@")) return usageAccountShortPrefix(raw);
  const at = raw.indexOf("@");
  if (at > 0) return raw.slice(0, Math.min(at, 4));
  const prov = canonicalUsageProvider(account.provider);
  const stripped = raw.replace(new RegExp(`^${prov}\\s*[-·]?\\s*`, "i"), "").trim();
  return (stripped || raw).slice(0, 4);
}

/** What one ring of the strip says, for an account, one of its windows or a gateway's account pool. */
interface QuotaView {
  name: string;
  /** Accessible/tooltip-safe name (emails replaced with "Account hidden" when masked). */
  safeName: string;
  /** Name and share in words, for the tooltip and the accessible label. */
  words: string;
  ringLabel: string;
  /** A pool's count in words. The ring says it instead of a percentage where the count is all there is. */
  seats?: string;
  windowLabel?: string;
  /** The figure next to the ring. */
  text: string;
  /** Undefined while nothing says how much is left. */
  value?: number;
  tone?: RemainingTone;
  stale?: boolean;
  sources: string;
}

/** `tightest`: name the window that decides an account's share too, where the strip has room for one item only. */
function accountView({ account: a, ...item }: Extract<SidebarUsageItem, { kind: "account" | "window" }>, scale: UsagePercentScale, tightest = false, hidden = false): QuotaView {
  const w = "window" in item ? item.window : undefined;
  const headroom = (win: UsageWindow) => remainingPercent(win.used_percent) - (protectReserve(win.protect_percent) ?? 0);
  const named = w ?? (tightest && a.windows.length > 0 ? a.windows.reduce((best, cur) => (headroom(cur) < headroom(best) ? cur : best)) : undefined);
  const { remaining, reserve } = w ? { remaining: remainingPercent(w.used_percent), reserve: protectReserve(w.protect_percent) ?? 0 } : tightestRemaining(a);
  const used = w ? usedPercent(w.used_percent) : usedPercent(100 - remaining);
  const value = scale === "used" ? used : remaining;
  const percent = shown(value);
  const name = w ? sidebarWindowTitle(a, w) : a.name;
  const safeName = maskUsageAccountText(name, hidden);
  const fullName = named ? `${safeName} ${named.label}` : safeName;
  return {
    name, safeName, value, tone: remainingTone(remaining, reserve), stale: a.stale, text: percent, windowLabel: named?.label,
    words: `${fullName} · ${scale === "used" ? tr("usage.used_short", { percent }) : tr("usage.left_short", { percent })}`,
    ringLabel: scale === "used" ? tr("usage.used_label", { name: fullName, percent }) : tr("usage.remaining_label", { name: fullName, percent }),
    sources: sourceNames(a).join(" · "),
  };
}

/** A pool reads "3/4 · 70%". With no seat available the count alone says so, whichever scale is chosen; without a current
 *  reading there is nothing to say of now. */
function poolView(p: UsagePool, name: string, scale: UsagePercentScale): QuotaView {
  const { available, total, average, reported } = p;
  const view = { name, safeName: name, tone: p.tone, stale: p.stale, sources: p.gateway };
  if (p.stale) return { ...view, text: "—", words: name, ringLabel: `${name} · ${tr("usage.stale_title")}` };
  const seats = tr(reported ? "usage.composer_pool_available" : "usage.composer_pool_with_quota", { available, total });
  const count = `${name} · ${seats}`;
  if (!available || average === undefined) return { ...view, value: available ? undefined : 0, text: `${available}/${total}`, words: count, ringLabel: count, seats };
  const value = scale === "used" ? usedPercent(100 - p.tight.remaining) : average;
  const percent = shown(value);
  const plain = tr(scale === "used" ? "usage.used_short" : "usage.left_short", { percent });
  // The gateway's count and the readings of other seats are two facts, so the words keep them apart.
  const share = p.readElsewhere ? tr("usage.pool_current_readings", { reading: plain }) : scale === "used" || !reported ? plain : tr("usage.composer_pool_average", { percent });
  const words = `${count} · ${share}`;
  return { ...view, value, text: `${available}/${total} · ${percent}`, words, ringLabel: words };
}

const EMPTY_UNCONNECTED: readonly UnconnectedProvider[] = [];

/** Adaptive bottom usage strip (#19559, #20073, #21634); unconnected items render only when no live, notice, or historical rows exist. */
export function UsageBars({ accounts, unread, unconnected = EMPTY_UNCONNECTED, now: fixed, attentionOnly = false, variant = "summary" }: { accounts: UsageAccount[]; /** The pool seats without a reading (usageUnreadSeats). */ unread?: readonly UnreadUsageSeat[]; unconnected?: readonly UnconnectedProvider[]; now?: number; attentionOnly?: boolean; variant?: SidebarUsageVariant }) {
  const [open, setOpenState] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const setOpen = (next: boolean | ((cur: boolean) => boolean)) => {
    setOpenState((cur) => {
      const value = typeof next === "function" ? next(cur) : next;
      if (!cur && value) countUse("core/navigation.sidebar-usage");
      return value;
    });
  };
  useEscapeClose(open, () => setOpen(false));
  const pinnedIds = usePinnedUsageAccounts();
  const percentScale = useUsagePercentScale();
  const accountsHidden = useUsageAccountsHidden();
  const live = displayUsageAccounts(accounts, fixed);
  const pools = usagePools(accounts, unread, fixed);
  const { items } = selectSidebarUsageItems(live, pinnedIds, attentionOnly, pools);
  const notices = sidebarUsageNotices(live, pinnedIds, pools).slice(0, 2);
  // The gateway's own name tells two pools of one provider apart; else it is only in the tooltip.
  const poolName = (p: UsagePool) => (p.gateway && pools.some((o) => o !== p && o.provider === p.provider) ? p.gateway : tr("usage.pool_name", { name: providerTitle(p.provider) }));

  // Automatic attention filtering can remove every healthy current item. In that case neither a historical reading
  // nor the unconnected-provider fallback may fill the empty strip: both are premises of a source-only card, not a
  // substitute for a current account that simply does not need attention (see sidebarUsageNeedsAttention).
  const hasCurrentUsage = live.some(hasCurrentUsageReading);
  const showHistorical = !hasCurrentUsage && live.some(isHistoricalCodexReading);
  const showUnconnected = !hasCurrentUsage && !items.length && !notices.length && !showHistorical && unconnected.length > 0;
  if (!items.length && !notices.length && !showUnconnected && !showHistorical) return null;

  // The unconnected strip names what it is and where the click goes (UX review D13): the provider list lives in the
  // popover, while the strip stays one readable line with a chevron instead of a truncated "Claude C… +1".
  const unconnectedTip = showUnconnected
    ? tr("usage.sidebar_unconnected_tip", { names: unconnected.map((p) => p.title).join(", ") })
    : undefined;

  const totalCount = items.length + notices.length;
  const dense = totalCount >= 3;
  const compact = totalCount >= 4;
  // A stale sign-in needs room for the explanation alongside a live account.
  const wrap = dense || notices.some((a) => a.stale && a.hide_stale_windows);

  // Count resolved mark IDs across items so identical icons in dense mode receive a compact disambiguating tag.
  const markCounts = new Map<string, number>();
  const resolvedAgents = items.map((item) => {
    const agent = item.kind === "pool" ? item.pool.provider : stripMarkAgent(item.account.provider, item.kind === "window" ? item.window.model : undefined);
    const id = markId(agent, item.kind === "pool" ? poolName(item.pool) : item.account.name);
    markCounts.set(id, (markCounts.get(id) ?? 0) + 1);
    return { agent, id };
  });

  const entries: [string, ReactNode][] = items.map((item, idx) => {
    const { agent, id } = resolvedAgents[idx];
    if (item.kind === "balance") {
      const a = item.account;
      const safeName = maskUsageAccountText(a.name, accountsHidden);
      const amount = a.balance ? `${a.balance.currency} ${a.balance.amount}`.trim() : "—";
      return [
        item.key,
        <span
          data-usage-item="balance"
          className={cx(
            "flex max-w-full items-center overflow-hidden",
            compact ? "gap-0.5" : "gap-1",
            dense ? "shrink-0" : "min-w-0 flex-1",
          )}
          title={`${safeName} · ${amount}`}
        >
          <AgentMark agent={agent} label={safeName} size={compact ? 12 : 13} decorative className={cx("text-ink", a.stale && "opacity-60")} />
          <span className={dense ? "sr-only" : ITEM_NAME}>
            {dense ? safeName : renderUsageAccountText(a.name, accountsHidden)}
          </span>
          <span className={cx(ITEM_VALUE, !a.stale && (!a.balance || Number(a.balance.amount) === 0) ? "text-orange" : "text-ink-2")}>{amount}</span>
        </span>,
      ];
    }
    const view = item.kind === "pool" ? poolView(item.pool, poolName(item.pool), percentScale) : accountView(item, percentScale, false, accountsHidden);
    const title = [view.words, view.sources && tr("usage.sources_title", { sources: view.sources }), view.stale && tr("usage.stale_title")].filter(Boolean).join(" · ");
    const subtag = dense && !compact && (markCounts.get(id) ?? 0) > 1
      ? item.kind === "pool" ? item.pool.gateway.slice(0, 4) : collisionLabel(item.account, item.kind === "window" ? item.window : undefined, accountsHidden)
      : "";
    return [
      item.key,
      <span
        data-usage-item={item.kind === "pool" ? "pool" : "quota"}
        data-usage-window={item.kind === "window" ? (accountsHidden ? maskUsageAccountText(usageWindowPinId(maskUsageAccountText(item.account.id, true), item.window), true) : item.key) : undefined}
        className={cx(
          "flex max-w-full items-center overflow-hidden",
          compact ? "gap-0.5" : "gap-1",
          dense ? "shrink-0" : "min-w-0 flex-1",
        )}
        title={title}
      >
        <StripRing
          value={view.value}
          tone={view.tone}
          stale={view.stale}
          label={view.ringLabel}
          valueText={view.seats}
          agent={agent}
          markLabel={view.safeName}
          compact={compact}
        />
        <span className={dense ? "sr-only" : ITEM_NAME}>
          {dense ? view.safeName : renderUsageAccountText(view.name, accountsHidden)}
        </span>
        {view.windowLabel && <span className={dense ? "sr-only" : "shrink-0 whitespace-nowrap text-submeta text-ink-3"}>{view.windowLabel}</span>}
        {subtag && <span data-usage-subtag className="min-w-0 truncate whitespace-nowrap text-submeta text-ink-3">{subtag}</span>}
        <span className={cx(ITEM_VALUE, "font-medium", view.stale || !view.tone ? "text-ink-2" : TONE_TEXT[view.tone])}>{view.text}</span>
      </span>,
    ];
  });

  for (const a of notices) {
    const text = a.notice?.trim() || a.headline?.trim() || "";
    const safeName = maskUsageAccountText(a.name, accountsHidden);
    const safeText = maskUsageAccountText(text, accountsHidden);
    entries.push([
      `n:${a.id}`,
      <span
        data-usage-notice-strip={maskUsageAccountText(a.id, accountsHidden)}
        className={cx("flex min-w-0 items-center gap-1.5 overflow-hidden", wrap ? "basis-full" : "flex-1")}
        title={`${safeName} · ${safeText}`}
      >
        <span className={cx("h-2 w-2 shrink-0 rounded-full bg-orange", a.stale && "opacity-60")} aria-hidden="true" />
        <span className={cx("min-w-0 truncate text-submeta text-ink-2", wrap && "max-w-1/2")}>{renderUsageAccountText(a.name, accountsHidden)}</span>
        <span className={cx("min-w-0 flex-1 text-submeta text-ink-3", !wrap && "truncate")}>{renderUsageAccountText(text, accountsHidden)}</span>
      </span>,
    ]);
  }

  const popoverProps = {
    open,
    accounts: live,
    unlistedPools: pools.filter((p) => !live.some((a) => p.accounts.has(a.id)))
      .map((p) => ({ id: p.id, provider: p.provider, name: poolName(p), seats: poolView(p, poolName(p), percentScale).seats ?? "" })),
    now: fixed,
    unconnected,
    anchor: triggerRef.current,
    fitAnchor: true,
    onClose: () => setOpen(false),
  } satisfies Parameters<typeof import("./UsagePopover").UsagePopover>[0];
  const popover = <UsagePopover {...popoverProps} />;

  if (variant === "compact" || variant === "icon") {
    const primary = items[0];
    const primaryNotice = !primary ? notices[0] : undefined;
    let triggerLabel = unconnectedTip ?? tr("usage.title");
    let compactBody: ReactNode;
    let iconBody: ReactNode;

    if (primary) {
      const { agent } = resolvedAgents[0];
      if (primary.kind === "balance") {
        const a = primary.account;
        const safeName = maskUsageAccountText(a.name, accountsHidden);
        const amount = a.balance ? `${a.balance.currency} ${a.balance.amount}`.trim() : "—";
        const warn = !a.balance || Number(a.balance.amount) === 0;
        triggerLabel = `${tr("usage.title")} · ${safeName} · ${amount}`;
        compactBody = (
          <span data-usage-item="balance" className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
            <AgentMark agent={agent} label={safeName} size={12} decorative className={cx("text-ink", a.stale && "opacity-60")} />
            <span className={cx(ITEM_VALUE, "font-medium", warn && !a.stale ? "text-orange" : "text-ink-2")}>{amount}</span>
            {warn && <Icon name="warning" size={11} stroke={2.1} className={cx("shrink-0 text-orange", a.stale && "opacity-60")} aria-hidden="true" />}
          </span>
        );
        iconBody = (
          <span className="relative inline-flex items-center justify-center">
            <AgentMark agent={agent} label={safeName} size={14} decorative className={cx("text-ink", a.stale && "opacity-60")} />
            {warn && !a.stale && <span aria-hidden="true" data-usage-alert="orange" className="absolute -top-1 -right-1 size-1.5 rounded-full bg-orange ring-1 ring-surface" />}
          </span>
        );
      } else {
        const view = primary.kind === "pool" ? poolView(primary.pool, poolName(primary.pool), percentScale) : accountView(primary, percentScale, true, accountsHidden);
        const { tone } = view;
        const alertTone = !view.stale && (tone === "red" || tone === "orange") ? tone : undefined;
        const ring = { value: view.value, tone, stale: view.stale, label: view.ringLabel, valueText: view.seats, agent, markLabel: view.safeName };
        triggerLabel = [tr("usage.title"), view.words, view.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
        compactBody = (
          <span data-usage-item={primary.kind === "pool" ? "pool" : "quota"} data-usage-window={primary.kind === "window" ? (accountsHidden ? maskUsageAccountText(usageWindowPinId(maskUsageAccountText(primary.account.id, true), primary.window), true) : primary.key) : undefined} className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
            <StripRing {...ring} compact />
            {view.windowLabel && <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">{view.windowLabel}</span>}
            <span className={cx(ITEM_VALUE, "font-medium", view.stale || !tone ? "text-ink-2" : TONE_TEXT[tone])}>{view.text}</span>
            {alertTone && (
              <span aria-hidden="true" data-usage-alert={alertTone} className={cx("inline-flex shrink-0", TONE_TEXT[alertTone])}>
                <Icon name={alertTone === "red" ? "alertCircle" : "warning"} size={11} stroke={2.1} />
              </span>
            )}
          </span>
        );
        iconBody = (
          <span className="relative inline-flex items-center justify-center">
            <StripRing {...ring} compact />
            {alertTone && (
              <span
                aria-hidden="true"
                data-usage-alert={alertTone}
                className={cx("absolute -top-0.5 -right-0.5 size-1.5 rounded-full ring-1 ring-surface", TONE_BG[alertTone])}
              />
            )}
          </span>
        );
      }
    } else if (primaryNotice) {
      const text = primaryNotice.notice?.trim() || primaryNotice.headline?.trim() || "";
      const safeName = maskUsageAccountText(primaryNotice.name, accountsHidden);
      const safeText = maskUsageAccountText(text, accountsHidden);
      triggerLabel = `${tr("usage.title")} · ${safeName} · ${safeText}`;
      compactBody = (
        <span data-usage-notice-strip={maskUsageAccountText(primaryNotice.id, accountsHidden)} className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <Icon name="warning" size={12} stroke={2.1} className={cx("shrink-0 text-orange", primaryNotice.stale && "opacity-60")} aria-hidden="true" />
          <span className="min-w-0 truncate text-submeta text-ink-2">{renderUsageAccountText(primaryNotice.name, accountsHidden)}</span>
        </span>
      );
      iconBody = <Icon name="warning" size={14} stroke={2} className={cx("text-orange", primaryNotice.stale && "opacity-60")} aria-hidden="true" />;
    } else if (showHistorical) {
      triggerLabel = `${tr("usage.title")} · ${tr("usage.codex_local_reading")}`;
      compactBody = (
        <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <StripRing />
          <span className={ITEM_NAME}>{tr("usage.codex_local_reading")}</span>
        </span>
      );
      iconBody = <Icon name="gauge" size={14} stroke={1.8} className="text-ink-2" aria-hidden="true" />;
    } else {
      compactBody = (
        <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <StripRing />
          <span data-usage-unconnected={unconnected[0]?.id} className={ITEM_NAME}>{tr("usage.sidebar_unconnected")}</span>
        </span>
      );
      iconBody = <Icon name="gauge" size={14} stroke={1.8} className="text-ink-2" aria-hidden="true" />;
    }

    const extraCount = totalCount > 1 ? totalCount - 1 : 0;
    return (
      <div
        className={cx("relative shrink-0 px-2.5 pb-2 pt-1", variant === "icon" && "flex items-center")}
        data-usage-bars
        data-usage-variant={variant}
        data-ui-placement="core/navigation.sidebar-usage"
      >
        {popover}
        <button
          ref={triggerRef}
          type="button"
          onClick={() => setOpen((o) => !o)}
          aria-haspopup="dialog"
          aria-expanded={open}
          aria-label={triggerLabel}
          title={triggerLabel}
          className={cx(
            "touch-hit flex items-center rounded-control shadow-hairline transition-colors hover:bg-hover",
            variant === "icon"
              ? "size-7 shrink-0 justify-center"
              : "w-full flex-nowrap gap-1.5 overflow-hidden whitespace-nowrap px-2 py-1 text-left",
            open ? "bg-hover/80 ring-1 ring-accent" : "bg-surface",
          )}
        >
          {variant === "icon" ? (
            iconBody
          ) : (
            <>
              {compactBody}
              {extraCount > 0 && <span className="shrink-0 text-submeta text-ink-3 tabular-nums">+{extraCount}</span>}
            </>
          )}
        </button>
      </div>
    );
  }

  return (
    <div className="relative shrink-0 px-2.5 pb-2 pt-1" data-usage-bars data-ui-placement="core/navigation.sidebar-usage">
      {popover}
      <button
        ref={triggerRef}
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-haspopup="dialog"
        aria-expanded={open}
        // Only override the accessible name for the unconnected strip; a connected button keeps the name built
        // from its visible provider names, percentages and warnings (review finding 4).
        aria-label={unconnectedTip}
        title={unconnectedTip ?? tr("usage.title")}
        className={cx(
          "touch-hit flex w-full items-center rounded-control text-left shadow-hairline transition-colors hover:bg-hover",
          wrap
            ? cx("flex-wrap gap-x-2 gap-y-1", compact ? "px-1.5 py-1.5" : "px-2 py-1")
            : "gap-1.5 px-2 py-1",
          open ? "bg-hover/80 ring-1 ring-accent" : "bg-surface",
        )}
      >
        {entries.map(([key, node], i) => (
          <Fragment key={key}>
            {i > 0 && !wrap && <span className="h-3 w-px shrink-0 bg-line" aria-hidden="true" />}
            {node}
          </Fragment>
        ))}
        {showHistorical && (
          <span className="flex min-w-0 flex-1 items-center gap-1.5">
            <StripRing />
            <span className={ITEM_NAME}>{tr("usage.codex_local_reading")}</span>
          </span>
        )}
        {showUnconnected && (
          <span className="flex min-w-0 flex-1 items-center gap-1.5 text-submeta">
            <StripRing />
            <span
              data-usage-unconnected={unconnected[0]?.id}
              className="min-w-0 flex-1 truncate text-left font-medium text-ink-2"
            >
              {tr("usage.sidebar_unconnected")}
            </span>
            <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3" aria-hidden="true" />
          </span>
        )}
      </button>
    </div>
  );
}

/** The sidebar mounts. */
export function SidebarUsage({ variant, synced }: { variant?: SidebarUsageVariant; synced?: boolean }) {
  // Off in Settings (lib/sidebar-usage.ts): nothing mounts, so the usage windows are not even read.
  const mode = useSidebarUsageMode(synced ? true : undefined);
  return mode === "off" ? null : <SidebarUsageShown always={mode === "always"} variant={variant} />;
}

/** `always`: the card shows the tightest accounts and pools whenever there is a reading, not only once one needs attention. */
function SidebarUsageShown({ always, variant }: { always: boolean; variant?: SidebarUsageVariant }) {
  useUsageAlertAt(); // draws again when the alert level changes: it decides the tones and whether the card shows
  const accounts = useUsageWindows();
  const unread = usageUnreadSeats();
  const pinned = usePinnedUsageAccounts();
  const [unconnected, setUnconnected] = useState(EMPTY_UNCONNECTED);
  const hasLiveAccounts = liveAccounts(accounts).length > 0;
  const pools = usagePools(accounts, unread); // as UsageBars draws them: a pool can be all there is
  const shown = (always && (hasLiveAccounts || pools.length > 0)) || sidebarUsageNeedsAttention(accounts, pinned, undefined, pools) || (!hasLiveAccounts && unconnected.length > 0);
  return (
    <>
      <UsageUnconnectedLoader accounts={accounts} onChange={setUnconnected} />
      {shown && <UsageBars accounts={accounts} unread={unread} unconnected={unconnected} attentionOnly={!always} variant={variant} />}
    </>
  );
}
