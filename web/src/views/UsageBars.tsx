// The sidebar's bottom (#2432, #19348, docs/server/usage-windows.md): a compact strip showing the tightest live
// accounts or pinned windows (without appending unconnected rows once live data exists, so the sidebar never clips).
// Clicking toggles Persona's native right-hand SidePanel (`{ kind: "usage" }`), keeping the chat unobstructed on desktop.
import { useState } from "react";
import { t as tr } from "../i18n";
import { togglePanel, usePanel } from "../lib/panel";
import { useSidebarUsageMode, useUsageAlertAt } from "../lib/sidebar-usage";
import { isBalanceAccount, isHistoricalCodexReading, liveAccounts, protectReserve, remainingPercent, remainingTone, selectSidebarUsageItems, sidebarUsageNeedsAttention, sidebarWindowTitle, sourceNames, tightestRemaining, usePinnedUsageAccounts, useUsageWindows, type RemainingTone, type UnconnectedProvider, type UsageAccount } from "../lib/usage-windows";
import { cx } from "../ui/atoms";
import { UsageUnconnectedLoader } from "./UsageUnconnectedLoader";

const percent = (p: number) => Math.min(100, Math.max(0, p));
const shown = (p: number) => `${Math.round(p)}%`;
export const TONE_BG: Record<RemainingTone, string> = { green: "bg-green", orange: "bg-orange", red: "bg-red" };
export const TONE_TEXT: Record<RemainingTone, string> = { green: "text-green", orange: "text-orange", red: "text-red" };
// The strip's row text: one place for the named secondary-meta size.
const ROW_NAME = "min-w-0 flex-1 truncate text-submeta text-ink-2";
const ROW_VALUE = "shrink-0 text-submeta tabular-nums";

/** Inline compact remaining-quota progress bar for the collapsed sidebar strip. Popover/panel overlays (protection
 *  zone/line/flag and expected-pace tick) live inside the lazy UsagePopover chunk so they add zero bytes to FIRST_SCREEN_BUDGET. */
function StripMeter({ remaining, barClass, label }: { remaining: number; barClass: string; label: string }) {
  const r = percent(remaining);
  return (
    <span role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(r)} className="relative block h-1 w-10 shrink-0 rounded-full bg-inset">
      <span className={cx("block h-full rounded-full transition-[width] duration-300", barClass)} style={{ width: `${r}%` }} />
    </span>
  );
}

const EMPTY_UNCONNECTED: readonly UnconnectedProvider[] = [];

/** The sidebar's compact bottom strip. `accounts` as the hub gave them; `unconnected` only renders here when no live
 *  readings, notices, or historical samples exist so the sidebar stays compact and never clips. */
export function UsageBars({ accounts, unconnected = EMPTY_UNCONNECTED, now = Date.now(), attentionOnly = false }: { accounts: UsageAccount[]; unconnected?: readonly UnconnectedProvider[]; now?: number; attentionOnly?: boolean }) {
  const open = usePanel()?.kind === "usage";
  const pinnedIds = usePinnedUsageAccounts();
  const live = liveAccounts(accounts, now);
  const { items } = selectSidebarUsageItems(live, pinnedIds, attentionOnly);
  const notices = live.filter((a) => !isBalanceAccount(a) && a.windows.length === 0 && Boolean(a.notice?.trim() || a.headline?.trim())).slice(0, 2);

  const showHistorical = !items.length && live.some(isHistoricalCodexReading);
  const showUnconnected = !items.length && !notices.length && !showHistorical && unconnected.length > 0;
  if (!items.length && !notices.length && !showUnconnected && !showHistorical) return null;
  return (
    <div className="relative shrink-0 px-2.5 pb-2 pt-1" data-usage-bars>
      <button
        type="button"
        onClick={() => togglePanel({ kind: "usage" })}
        aria-expanded={open}
        title={tr("usage.title")}
        className={cx(
          "touch-hit flex w-full flex-col gap-1 rounded-control px-2.5 py-1.5 text-left shadow-hairline transition-colors hover:bg-hover",
          open ? "bg-hover/80 ring-1 ring-accent" : "bg-surface",
        )}
      >
        {items.map((item) => {
          if (item.kind === "balance") return <BalanceRow key={item.key} a={item.account} />;
          const a = item.account;
          const w = item.kind === "window" ? item.window : undefined;
          const { remaining, reserve } = w
            ? { remaining: remainingPercent(w.used_percent), reserve: protectReserve(w.protect_percent) ?? 0 }
            : tightestRemaining(a);
          const tone = remainingTone(remaining, reserve);
          const name = w ? sidebarWindowTitle(a, w) : a.name;
          const fullName = w ? `${name} ${w.label}` : a.name;
          const from = sourceNames(a);
          const title = [w ? fullName : "", from.length ? tr("usage.sources_title", { sources: from.join(" · ") }) : "", a.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
          return (
            // one line: the name, the bar and what is left, each in its own column, so every row's bar starts and its
            // number ends at the same edge
            <span key={item.key} data-usage-window={w ? item.key : undefined} className={cx("flex items-center gap-2", a.stale && "opacity-60")} title={title || undefined}>
              <span className="flex w-20 shrink-0 items-baseline gap-1">
                <span className={ROW_NAME}>{name}</span>
                {w && <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">{w.label}</span>}
              </span>
              <span className="min-w-0 flex-1"><StripMeter remaining={remaining} barClass={TONE_BG[tone]} label={tr("usage.remaining_label", { name: fullName, percent: shown(remaining) })} /></span>
              <span className={cx(ROW_VALUE, "font-medium", a.stale ? "text-ink-2" : TONE_TEXT[tone])}>{tr("usage.left_short", { percent: shown(remaining) })}</span>
            </span>
          );
        })}
        {showHistorical && <span className="truncate text-left text-submeta text-ink-2">{tr("usage.codex_local_reading")}</span>}
        {notices.map((a) => (
          <span key={a.id} data-usage-notice-strip={a.id} className={cx("flex items-baseline gap-2", a.stale && "opacity-60")}>
            <span className={ROW_NAME}>{a.name}</span>
            <span className="min-w-0 max-w-[55%] truncate text-submeta text-ink-3">{a.notice?.trim() || a.headline?.trim()}</span>
          </span>
        ))}
        {showUnconnected && unconnected.slice(0, 2).map((p) => (
          <span key={`_${p.id}`} data-usage-unconnected={p.id} className="flex items-baseline gap-2 text-submeta">
            <span className="min-w-0 flex-1 truncate text-ink-2">{p.title}</span>
            <span className="shrink-0 text-ink-3">{tr("usage.not_connected")}</span>
          </span>
        ))}
      </button>
    </div>
  );
}

/** A prepaid account's row: the amount and currency, no bar. A genuine zero and an unreadable balance are both
 *  caution-coloured, but only the first shows an amount. */
function BalanceRow({ a }: { a: UsageAccount }) {
  // Why a balance is missing or old is the popover's detail (progressive disclosure); the strip only fades a stale one.
  return (
    <span className={cx("flex items-baseline gap-2", a.stale && "opacity-60")}>
      <span className={ROW_NAME}>{a.name}</span>
      <span className={cx(ROW_VALUE, !a.balance || Number(a.balance.amount) === 0 ? "text-orange" : "text-ink-2")}>
        {a.balance ? `${a.balance.currency} ${a.balance.amount}`.trim() : "—"}
      </span>
    </span>
  );
}

/** The sidebar mounts. */
export function SidebarUsage() {
  // Off in Settings (lib/sidebar-usage.ts): nothing mounts, so the usage windows are not even read.
  const mode = useSidebarUsageMode();
  return mode === "off" ? null : <SidebarUsageShown always={mode === "always"} />;
}

/** `always`: the card shows the tightest accounts whenever there is a reading, not only once one needs attention. */
function SidebarUsageShown({ always }: { always: boolean }) {
  useUsageAlertAt(); // draws again when the alert level changes: it decides the tones and whether the card shows
  const accounts = useUsageWindows();
  const pinned = usePinnedUsageAccounts();
  const [unconnected, setUnconnected] = useState(EMPTY_UNCONNECTED);
  const hasLiveAccounts = liveAccounts(accounts).length > 0;
  const shown = (always && hasLiveAccounts) || sidebarUsageNeedsAttention(accounts, pinned) || (!hasLiveAccounts && unconnected.length > 0);
  return (
    <>
      <UsageUnconnectedLoader accounts={accounts} onChange={setUnconnected} />
      {shown && <UsageBars accounts={accounts} unconnected={unconnected} attentionOnly={!always} />}
    </>
  );
}
