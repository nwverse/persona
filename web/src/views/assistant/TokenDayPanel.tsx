// One day of the Resources page's calendar in depth (#29410): the day picked on Each day (the last one until another
// is): its tokens with the four kinds, its requests and cache hits; by the hour when it is one of the last 7 days (the
// page's hours, GET /usage/hours); by computer or by model, one switch (GET /usage/day?date=, the hub's `usage_day`;
// neither from a hub without it, which answers 404). Beside the squares on a wide card, under them on a narrow one (token-usage.css `tc-panel`). Every
// number is the hub's; this only draws them. Its strings are the calendar's namespace.
import { useEffect, useMemo, useState } from "react";
import { formatDate, formatNumber, t } from "../../i18n";
import { modelLabel } from "../../lib/session-models";
import { ApiError } from "../../lib/api";
import { formatTokens, hitRate, USAGE_COLOR, type UsageKind } from "../../lib/tokens";
import { dayTotal, fetchUsageDay, type UsageDay, type UsageDayPart, type UsageDayParts, type UsageHours } from "../../lib/usage-history";

const KINDS: UsageKind[] = ["cache_read", "cache_write", "out", "in"];
/** How many computers and models the panel lists. */
const PARTS = 4;

const utc = (date: string) => new Date(`${date}T00:00:00Z`);
const hourName = (h: number) => formatDate(Date.UTC(2024, 0, 1, h), { hour: "numeric", timeZone: "UTC" });
const partTotal = (p: UsageDayPart) => dayTotal({ date: "", ...p.tokens });

/** A day's computers and models, read when it is shown and kept for the page's life (a day past does not change; today
 *  is read again each time it is shown). A hub without them answers 404: the panel then asks no more while it is up. */
const partsCache = new Map<string, UsageDayParts>();

function useDayParts(date: string, today: boolean): { has: boolean; parts: UsageDayParts | null; failed: boolean; retry: () => void } {
  const [has, setHas] = useState(true);
  const [parts, setParts] = useState<UsageDayParts | null>(() => partsCache.get(date) ?? null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!has) return;
    let live = true;
    const kept = partsCache.get(date);
    setParts(kept ?? null);
    setFailed(false);
    if (kept && !today) return;
    fetchUsageDay(date).then(
      (p) => {
        partsCache.set(date, p);
        if (live) setParts(p);
      },
      (e) => {
        if (!live) return;
        if (e instanceof ApiError && e.status === 404) setHas(false);
        else setFailed(true);
      },
    );
    return () => {
      live = false;
    };
  }, [has, date, today, attempt]);
  return { has, parts: has ? parts : null, failed: has && failed, retry: () => setAttempt((n) => n + 1) };
}

/** Names with a bar against the largest and the tokens, the bars lined up (the page's Shares, smaller). */
function PartRows({ rows }: { rows: { key: string; name: string; title?: string; total: number }[] }) {
  const top = Math.max(1, ...rows.map((r) => r.total));
  return (
    <div className="tc-part-rows">
      {rows.map((r) => (
        <div key={r.key} className="contents">
          <span className="truncate text-ink" title={r.title}>{r.name}</span>
          <span className="tc-part-bar"><i style={{ width: `${(100 * r.total) / top}%` }} /></span>
          <span className="tc-part-value">{formatTokens(r.total)}</span>
        </div>
      ))}
    </div>
  );
}

/** The day's 24 hours as columns against its busiest, the hour under the pointer named over them. */
function DayHours({ hours }: { hours: { hour: number; total: number }[] }) {
  const [on, setOn] = useState<number | null>(null);
  const by = new Map(hours.map((h) => [h.hour, h.total]));
  const top = Math.max(1, ...hours.map((h) => h.total));
  const peak = hours.reduce<{ hour: number; total: number } | undefined>((a, h) => (!a || h.total > a.total ? h : a), undefined);
  const shown = on !== null ? { hour: on, total: by.get(on) ?? 0 } : peak;
  return (
    <div>
      <div className="tc-panel-line" aria-live="polite">
        {shown && shown.total > 0 && t("tokencalendar.day_hour_line", { hour: hourName(shown.hour), tokens: formatTokens(shown.total) })}
      </div>
      <div className="tc-hours" onMouseLeave={() => setOn(null)}>
        {Array.from({ length: 24 }, (_, h) => {
          const v = by.get(h);
          return (
            <span
              key={h}
              data-day-hour={h}
              onMouseEnter={() => setOn(v === undefined ? null : h)}
              className={!v ? "tc-hour tc-hour-none" : "tc-hour"}
              style={{ height: !v ? undefined : `${Math.max(6, (100 * v) / top)}%`, opacity: shown?.hour === h || on === null ? 1 : 0.55 }}
            />
          );
        })}
      </div>
      <div aria-hidden className="tc-hours-axis">
        {[0, 6, 12, 18].map((h) => (
          <span key={h} style={{ left: `${(100 * h) / 24}%` }}>{hourName(h)}</span>
        ))}
      </div>
    </div>
  );
}

export function TokenDayPanel({ date, day, hours, today }: { date: string; day: UsageDay; hours?: UsageHours | null; today: boolean }) {
  const { has, parts, failed, retry } = useDayParts(date, today);
  const [by, setBy] = useState<"machines" | "models">("machines");
  const total = dayTotal(day);
  const all = Math.max(1, total);
  const hits = hitRate(day);
  const dayHours = useMemo(
    () => (hours?.hours ?? []).filter((h) => h.date === date).map((h) => ({ hour: h.hour, total: dayTotal({ ...h, date }) })),
    [hours, date],
  );
  const name = today ? t("tokencalendar.today") : formatDate(utc(date), { month: "short", day: "numeric", weekday: "short", timeZone: "UTC" });
  const machines = (parts?.machines ?? []).filter((m) => partTotal(m) > 0).slice(0, PARTS);
  const models = (parts?.models ?? []).filter((m) => partTotal(m) > 0).slice(0, PARTS);
  return (
    <aside className="tc-panel" data-tc-panel={date} aria-label={name}>
      <div className="tc-panel-sum">
      <div className="tc-panel-head">
        <div className="tc-day-name">{name}</div>
        <div className="tc-panel-total">{formatTokens(total)}</div>
        <div className="tc-panel-meta">
          {[
            day.req ? t("tokencalendar.day_requests", { count: day.req, n: formatNumber(day.req) }) : "",
            hits === undefined ? "" : t("tokencalendar.day_cache_hit", { percent: formatNumber(hits, { style: "percent" }) }),
          ]
            .filter(Boolean)
            .join(" · ")}
        </div>
      </div>
      {total > 0 && (
        <div className="tc-panel-kinds">
          <div className="tc-kinds-bar">
            {KINDS.map((k) => (
              <span key={k} style={{ width: `${(100 * (day[k] ?? 0)) / all}%`, background: USAGE_COLOR[k] }} />
            ))}
          </div>
          <div className="tc-kinds">
            {KINDS.map((k) => (
              <span key={k}>
                <i aria-hidden style={{ background: USAGE_COLOR[k] }} />
                {t(`machines-usage.kind_${k}`)}
                <b>{formatTokens(day[k] ?? 0)}</b>
              </span>
            ))}
          </div>
        </div>
      )}
      </div>
      <div className="tc-panel-parts">
        {dayHours.length > 0 && total > 0 && (
          <section>
            <h3>{t("tokencalendar.by_hour_plain")}</h3>
            <DayHours hours={dayHours} />
          </section>
        )}
        {(machines.length > 0 || models.length > 0) && (
          <section data-tc-panel-parts={by}>
            <div className="tc-panel-tabs">
              {(["machines", "models"] as const).map((k) => (
                <button key={k} type="button" aria-pressed={by === k} onClick={() => setBy(k)}>
                  {t(k === "machines" ? "tokencalendar.by_computer_plain" : "tokencalendar.by_model")}
                </button>
              ))}
            </div>
            {by === "machines" ? (
              <PartRows rows={machines.map((m) => ({ key: m.key, name: m.name || t("tokencalendar.removed_computer"), total: partTotal(m) }))} />
            ) : (
              <PartRows rows={models.map((m) => ({ key: m.key || "-", name: m.key ? modelLabel(m.key) : t("tokencalendar.project_unknown_model"), title: m.key || undefined, total: partTotal(m) }))} />
            )}
          </section>
        )}
        {has && total > 0 && !parts && !failed && (
          <section aria-hidden className="tc-panel-wait">
            <span className="animate-pulse busy-motion" />
            <span className="animate-pulse busy-motion" style={{ width: "80%" }} />
            <span className="animate-pulse busy-motion" style={{ width: "60%" }} />
          </section>
        )}
        {failed && (
          <p className="tc-panel-failed">
            {t("tokencalendar.day_failed")}{" "}
            <button type="button" onClick={retry}>{t("tokencalendar.retry")}</button>
          </p>
        )}
      </div>
    </aside>
  );
}
