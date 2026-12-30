import { useLayoutEffect, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { composerQuotaTarget, type ComposerQuotaTarget, type QuotaSeat } from "../../lib/composer-quota-target";
import { pickComposerQuotaWindow, useComposerQuotaWindow } from "../../lib/composer-quota-window";
import { queryAGYQuota } from "../../lib/manual-quota";
import { antigravityPoolFamily } from "../../lib/panel-quotas";
import { assistantLaunchers, machineLauncherList, useModelLists, type PillSetup } from "../../lib/session-models";
import { useUsageAlertAt } from "../../lib/sidebar-usage";
import { useStore } from "../../lib/store";
import { refreshUsageWindows } from "../../lib/usage-refresh";
import { canonicalUsageProvider, displayUsageAccounts, protectReserve, remainingPercent, remainingTone, resetLabel, sampleAge, usageCanRefresh, useUsageWindows, type RemainingTone, type UsageAccount, type UsageWindow } from "../../lib/usage-windows";
import { countUse } from "../../lib/ui-placement-activation";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { Button, cx } from "../../ui/atoms";
import { placeBeside } from "../../ui/place-beside";
import { useHoverPopover } from "../../ui/useHoverPopover";
import { COMPOSER_QUOTA_RING, projectComposerQuotaRing } from "./composer-quota-ring-placements";
import { TONE_TEXT } from "../UsageBars";

function applicableWindows(account: UsageAccount, model?: string) {
  const plan = account.windows.filter((w) => !w.model);
  if (plan.length) return plan;
  const exact = account.windows.filter((w) => w.model?.toLowerCase() === model?.toLowerCase());
  if (exact.length) return exact;
  const family = antigravityPoolFamily(model);
  return family ? account.windows.filter((w) => antigravityPoolFamily(w.model) === family) : [];
}

function windowReading(window: UsageWindow, alertAt: number) {
  const remaining = remainingPercent(window.used_percent);
  const tone = remainingTone(remaining, protectReserve(window.protect_percent) ?? 0, alertAt);
  return { remaining, tone };
}

function percent(value: number) {
  return value > 0 && value < 1 ? "<1%" : `${Math.round(value)}%`;
}

/** The launchers of the computer that list the session's own one; a Persona chat may have read only its own catalog. */
function sessionLaunchers(machineId: string, launcher: string) {
  return [machineLauncherList(machineId), assistantLaunchers(machineId).info?.launchers].find((list) => list?.some((l) => l.name === launcher));
}

export function ComposerQuotaRing({ machineId, selection }: { machineId: string; selection: PillSetup }) {
  const accounts = displayUsageAccounts(useUsageWindows());
  const machineName = useStore((s) => s.machines.find((m) => m.id === machineId)?.name);
  const windowMode = useComposerQuotaWindow();
  const alertAt = useUsageAlertAt();
  useModelLists();
  const { engine, provider: launcher } = selection;
  // A pending switch names the launcher's default instead of a model.
  const model = selection.model === t("chat-modelpill.default_model") ? undefined : selection.model;
  const target = composerQuotaTarget(
    accounts,
    { machineId, machineName, engine, launcher, model, launchers: sessionLaunchers(machineId, launcher) },
    windowMode,
    (account) => pickComposerQuotaWindow(applicableWindows(account, model), windowMode),
  );
  if (!target) return null;
  return (
    <QuotaDisclosure chip={quotaChip(target, alertAt)}>
      {target.kind === "account" && <AccountList accounts={accounts.filter((a) => a.windows.length)} target={target} alertAt={alertAt} />}
      {target.kind === "pool" && <PoolSeats pool={target} alertAt={alertAt} />}
      {target.kind === "stale" && <StaleReadings accounts={target.accounts} sampledAt={target.sampledAt} machineId={machineId} launcher={launcher} />}
    </QuotaDisclosure>
  );
}

interface QuotaChip {
  label: string;
  text: string;
  /** Share of the ring that is filled; undefined draws the neutral dashed ring of an out-of-date reading. */
  value?: number;
  tone?: RemainingTone;
}

const poolSummary = (pool: Extract<ComposerQuotaTarget, { kind: "pool" }>) =>
  t("usage.composer_pool_summary", { available: pool.available, total: pool.seats.length, percent: percent(pool.headroom) });

function quotaChip(target: ComposerQuotaTarget, alertAt: number): QuotaChip {
  if (target.kind === "stale") {
    return { label: `${t("usage.remaining_quota")} · ${t("usage.stale_age", { age: sampleAge(target.sampledAt) })}`, text: t("usage.composer_stale") };
  }
  if (target.kind === "pool") {
    return {
      label: `${target.gateway || t("usage.remaining_quota")} · ${poolSummary(target)}`,
      text: `${target.available}/${target.seats.length} · ${percent(target.headroom)}`,
      value: target.headroom,
      tone: target.available ? remainingTone(target.headroom, 0, alertAt) : "red",
    };
  }
  const { account, window } = target;
  const { remaining, tone } = windowReading(window, alertAt);
  return {
    label: window.label
      ? t("usage.window_remaining_label", { name: account.name, window: window.label, percent: percent(remaining) })
      : t("usage.remaining_label", { name: account.name, percent: percent(remaining) }),
    text: percent(remaining), value: remaining, tone,
  };
}

function QuotaDisclosure({ chip: { label, text, value, tone }, children }: { chip: QuotaChip; children: ReactNode }) {
  const placements = usePublicUIPlacements();
  const compact = useMedia(PHONE);
  const ring = projectComposerQuotaRing(placements, compact ? "compact" : "regular");
  const pop = useHoverPopover();
  const toggleExpanded = pop.toggle;
  const { open, byKeyboard, anchorRef, popRef } = pop;
  useLayoutEffect(() => {
    const panel = popRef.current;
    const anchor = anchorRef.current;
    if (!open || !panel || !anchor) return;
    const position = () => {
      const { left, bottom, top, maxHeight } = placeBeside(anchor.getBoundingClientRect(), panel.offsetWidth, { prefer: "above" });
      Object.assign(panel.style, {
        left: `${left}px`, maxHeight: `${maxHeight}px`,
        top: top === undefined ? "" : `${top}px`,
        bottom: bottom === undefined ? "" : `${bottom}px`,
      });
    };
    position();
    if (byKeyboard) panel.focus({ preventScroll: true });
    window.addEventListener("resize", position);
    return () => window.removeEventListener("resize", position);
  }, [open, byKeyboard, anchorRef, popRef]);

  return (
    <>
      {ring.showRing && (
        <button type="button" ref={anchorRef} data-ui-placement={COMPOSER_QUOTA_RING} aria-haspopup="dialog" aria-expanded={!!open}
          aria-label={label}
          className={cx("touch-hit inline-flex h-7 min-w-16 shrink-0 items-center justify-center gap-1 whitespace-nowrap rounded-full px-1 text-xs tabular-nums hover:bg-hover", open && "bg-hover", tone ? TONE_TEXT[tone] : "text-ink-3")}
          onPointerEnter={pop.enter} onPointerLeave={pop.leave} onClick={(event) => { if (!open) countUse(COMPOSER_QUOTA_RING, false, compact ? "compact" : "regular"); toggleExpanded(event); }}>
          <svg viewBox="0 0 22 22" className="size-5 -rotate-90" fill="none" strokeWidth="3" aria-hidden="true">
            <circle cx="11" cy="11" r="9" stroke={value === 0 ? "currentColor" : "var(--line-strong)"} pathLength="100" strokeDasharray={value === undefined ? "6 4" : undefined} />
            {!!value && <circle cx="11" cy="11" r="9" stroke="currentColor" strokeLinecap="round" pathLength="100" strokeDasharray={`${value} 100`} />}
          </svg>
          <span className={tone === "green" ? "text-ink-2" : undefined}>{text}</span>
        </button>
      )}
      {open && createPortal(
        <div role="dialog" aria-label={t("usage.remaining_quota")} tabIndex={-1} ref={popRef}
          onPointerEnter={pop.enter} onPointerLeave={pop.leave}
          className="fixed z-50 w-96 max-w-[95vw] space-y-2 overflow-y-auto rounded-card border border-line-strong bg-surface p-3 text-xs text-ink shadow-overlay">
          <strong className="block font-medium">{t("usage.remaining_quota")}</strong>
          {children}
        </div>, document.body)}
    </>
  );
}

function AccountList({ accounts, target: { account: active, window: selected, seat }, alertAt }: {
  accounts: UsageAccount[]; target: Extract<ComposerQuotaTarget, { kind: "account" }>; alertAt: number;
}) {
  return accounts.map((account) => (
    <section key={account.id} aria-current={account === active}
      className={cx("space-y-1 rounded-control px-2 py-1.5", account === active && "bg-green/5 ring-1 ring-green/40")}>
      <div className="break-words font-medium">{account.name} {account.account_label} {account.stale && t("usage.stale_title")}</div>
      {account.windows.map((w) => (
        <WindowRow
          key={[w.model, w.label, w.window_minutes, w.group].join(":")}
          window={w}
          alertAt={alertAt}
          active={account === active && w === selected}
        />
      ))}
      {account === active && seat && <SeatStatus seat={seat} />}
    </section>
  ));
}

function PoolSeats({ pool, alertAt }: { pool: Extract<ComposerQuotaTarget, { kind: "pool" }>; alertAt: number }) {
  return (
    <>
      <div className="space-y-1">
        {pool.gateway && <div className="break-words font-medium">{pool.gateway}</div>}
        <p>{poolSummary(pool)}</p>
        <p className="text-submeta text-ink-2">{t("usage.composer_pool_note")}</p>
      </div>
      <ul className="space-y-1">
        {pool.seats.map((seat) => (
          <li key={seat.account.id} data-quota-seat={seat.cooling ? "cooling" : "available"} className="space-y-1 px-2 py-1.5">
            <div className="break-words font-medium">{seat.account.name} {seat.account.account_label}</div>
            <WindowRow window={{ ...seat.window, resets_at: seat.resetsAt }} alertAt={alertAt} seat={seat} />
            <SeatStatus seat={seat} />
          </li>
        ))}
        {pool.stale.map((account) => <StaleAccount key={account.id} account={account} />)}
      </ul>
    </>
  );
}

/** Says why a seat rests, and what the protection reserve holds back of its quota. */
function SeatStatus({ seat }: { seat: QuotaSeat }) {
  const parts = [
    seat.cooling && t("usage.composer_seat_cooling"),
    seat.headroom !== seat.remaining && t("usage.composer_seat_schedulable", { headroom: percent(seat.headroom), remaining: percent(seat.remaining) }),
  ].filter(Boolean);
  return parts.length ? <div className={cx("text-submeta", seat.cooling ? TONE_TEXT.red : "text-ink-2")}>{parts.join(" · ")}</div> : null;
}

function StaleAccount({ account }: { account: UsageAccount }) {
  return (
    <li data-quota-seat="stale" className="flex flex-wrap justify-between gap-x-2 px-2 py-1.5 text-ink-3">
      <span className="min-w-0 break-words">{account.name} {account.account_label}</span>
      <span className="text-submeta">{t("usage.stale_age", { age: sampleAge(account.sampled_at) })}</span>
    </li>
  );
}

function StaleReadings({ accounts, sampledAt, machineId, launcher }: { accounts: UsageAccount[]; sampledAt: string; machineId: string; launcher: string }) {
  const [status, setStatus] = useState<"loading" | "partial" | "error">();
  // The ordinary refresh cannot make this computer's Antigravity read its quota again (docs/server/usage-windows.md).
  const native = accounts.some((a) => a.local && canonicalUsageProvider(a.provider) === "antigravity");
  // A newer reading replaces this panel, so whoever still sees it afterwards got none.
  const retry = () => {
    setStatus("loading");
    (native ? queryAGYQuota(machineId, launcher) : refreshUsageWindows(() => {})).then(
      () => setStatus("partial"),
      (error: unknown) => setStatus(error instanceof DOMException && error.name === "AbortError" ? undefined : "error"),
    );
  };
  return (
    <>
      <div className="space-y-1 text-ink-2">
        <p>{t("usage.stale_age", { age: sampleAge(sampledAt) })}</p>
        <p className="text-submeta">{t("usage.composer_stale_note")}</p>
      </div>
      <ul>{accounts.map((account) => <StaleAccount key={account.id} account={account} />)}</ul>
      {(native || usageCanRefresh()) && (
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" tone="quiet" icon="retry" busy={status === "loading"} onClick={retry}>{t("usage.refresh_now")}</Button>
          <span role="status" className="min-w-0 text-submeta text-ink-2">
            {status === "loading" ? t("usage.refresh_loading") : status === "partial" ? t("usage.refresh_partial") : status === "error" && t("usage.refresh_error_no_quota")}
          </span>
        </div>
      )}
    </>
  );
}

/** A pool's `seat` draws what the gateway can still schedule, so that its rows add up to the pool's average. */
function WindowRow({ window: w, alertAt, active = false, seat }: { window: UsageWindow; alertAt: number; active?: boolean; seat?: QuotaSeat }) {
  const reading = windowReading(w, alertAt);
  const remaining = seat?.headroom ?? reading.remaining;
  const tone = seat?.cooling ? "red" : reading.tone;
  return (
    <div data-active-window={active || undefined} className="flex items-center gap-2 text-submeta text-ink-2">
      <span className={cx("w-1/4 break-words", active && "font-medium text-ink")}>{w.title || [w.model, w.label].filter(Boolean).join(" ")}</span>
      <span className="h-1.5 flex-1 rounded-full bg-hover">
        <span className={cx("block h-full rounded-full bg-current", TONE_TEXT[tone])} style={{ width: `${remaining}%` }} />
      </span>
      <span className={cx("w-10 text-right tabular-nums", tone !== "green" ? TONE_TEXT[tone] : active && "font-medium text-ink")}>{percent(remaining)}</span>
      <span className="w-1/3 text-right">{resetLabel(w.resets_at)}</span>
    </div>
  );
}
