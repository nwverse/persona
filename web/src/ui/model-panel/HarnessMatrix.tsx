// A gateway's engines × models (docs/integrations/launchers.md "The matrix"): a row an engine, a column a model; a cell
// picks both. The hub judges each cell. One that can't run, or that the hub can't tell, is never pickable and says why
// above the grid when it is pointed at, focused or tapped. The engine column stays put while the models scroll sideways.
import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { formatNumber, t } from "../../i18n";
import { matrixColumns, type GatewayHarness, type GatewayModel, type HarnessCell, type LauncherGateway, type MatrixSort } from "../../lib/launcher-gateways";
import { ago } from "../../lib/format";
import { cx } from "../atoms";
import { Icon } from "../icons";
import { ProviderMark } from "./ProviderMark";
import { onSegmentKey, SegmentedTrack } from "../Segmented";

export interface HarnessMatrixProps {
  gateway: LauncherGateway;
  /** The engine and column that run now. */
  current?: { runtime: string; model: string };
  frozen: boolean;
  /** Why no cell can be picked now (the Agent is working…). */
  busy?: string;
  /** Bring it into view as it opens: a narrow panel lists the launchers above it. */
  reveal?: boolean;
  /** Why an engine can't be picked in this chat though the gateway runs it. */
  blocked: (harness: GatewayHarness) => string | undefined;
  onPick: (harness: GatewayHarness, cell: HarnessCell) => void;
}

const SORTS: readonly MatrixSort[] = ["uses", "aa"];
const at = (row: number, column: number) => `${row}:${column}`;

export function HarnessMatrix({ gateway, current, frozen, busy, reveal, blocked, onPick }: HarnessMatrixProps) {
  const id = useId();
  const [sort, setSort] = useState<MatrixSort>("uses");
  const [query, setQuery] = useState("");
  const grid = useRef<HTMLTableElement>(null);
  const models = useMemo(() => matrixColumns(gateway.models ?? [], sort, query), [gateway.models, sort, query]);
  const [said, setSaid] = useState("");
  const name = (m: GatewayModel) => m.name || m.id;
  const rowWhy = (h: GatewayHarness) => (h.cells ? undefined : h.reason) ?? blocked(h);
  const start = (() => {
    const r = Math.max(0, gateway.harnesses.findIndex((h) => h.runtime === current?.runtime));
    return at(r, rowWhy(gateway.harnesses[r]) ? 0 : Math.max(0, models.findIndex((m) => m.id === current?.model)));
  })();
  const [focus, setFocus] = useState<string>();
  const valid = focus && Number(focus.split(":")[1]) < Math.max(1, models.length);
  const stop = valid ? focus : start;

  const section = useRef<HTMLElement>(null);
  useEffect(() => {
    if (!reveal) return;
    const frame = requestAnimationFrame(() => section.current?.scrollIntoView?.({ block: "start" }));
    return () => cancelAnimationFrame(frame);
  }, [reveal, gateway.id]);

  const move = (e: KeyboardEvent) => {
    const cell = (e.target as HTMLElement).closest<HTMLElement>("[data-matrix-at]");
    if (!cell) return;
    let [r, c] = cell.dataset.matrixAt!.split(":").map(Number);
    if (e.key === "ArrowUp") r--;
    else if (e.key === "ArrowDown") r++;
    else if (e.key === "ArrowLeft") c--;
    else if (e.key === "ArrowRight") c++;
    else if (e.key === "Home") c = 0;
    else if (e.key === "End") c = models.length - 1;
    else return;
    e.preventDefault();
    e.stopPropagation();
    const find = (row: number, column: number) => grid.current?.querySelector<HTMLElement>(`[data-matrix-at="${at(row, column)}"]`);
    const next = find(r, c) ?? (r !== Number(cell.dataset.matrixAt!.split(":")[0]) ? find(r, 0) : null); // a row that can't run is one cell
    next?.focus();
    next?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  };

  const metric = (m: GatewayModel) => {
    const value = sort === "uses" ? m.uses : m.aa_index;
    if (value === undefined || value === null) return t("ui-modelpanel.matrix_no_data");
    return sort === "uses" ? t("ui-modelpanel.matrix_uses", { count: value }) : formatNumber(value, { maximumFractionDigits: 1 });
  };
  const scope = sort === "uses" ? [t("ui-modelpanel.matrix_uses_scope", { days: gateway.use_days ?? 30 }), gateway.uses_at && t("ui-modelpanel.matrix_updated", { when: ago(gateway.uses_at) })].filter(Boolean).join(" · ")
    : (gateway.models ?? []).some((m) => m.aa_index != null) ? t("ui-modelpanel.matrix_aa_scope") : t("ui-modelpanel.matrix_aa_none");

  return (
    <section ref={section} data-harness-matrix={gateway.id} aria-label={t("ui-modelpanel.matrix_label", { gateway: gateway.name })} className="flex w-0 min-w-full flex-col gap-1.5 pb-1.5">
      <div className="flex min-w-0 flex-wrap items-center gap-2 px-1 pt-1">
        <label className="flex min-h-8 min-w-[120px] flex-1 items-center gap-1.5 rounded-control border border-line px-2 text-ink-3 focus-within:border-accent">
          <Icon name="search" size={12} className="shrink-0" />
          <input type="search" value={query} data-matrix-search onChange={(e) => setQuery(e.target.value)} placeholder={t("ui-modelpanel.matrix_search")} aria-label={t("ui-modelpanel.matrix_search")}
            spellCheck={false} autoComplete="off" className="min-w-0 flex-1 bg-transparent text-label text-ink outline-none placeholder:text-ink-3" />
        </label>
        <SegmentedTrack role="radiogroup" label={t("ui-modelpanel.matrix_sort")} className="flex gap-0.5 rounded-control p-0.5" thumbClassName="rounded-chip">
          {SORTS.map((v, i) => (
            <button key={v} type="button" role="radio" tabIndex={sort === v ? 0 : -1} aria-checked={sort === v} data-selected={sort === v} data-matrix-sort={v}
              onClick={() => setSort(v)} onKeyDown={(e) => { e.stopPropagation(); onSegmentKey(e, i, SORTS.length, (n) => setSort(SORTS[n]!)); }}
              className={cx("relative z-[1] min-h-7 rounded-chip px-2.5 py-1 text-label whitespace-nowrap transition-colors duration-150 [@media(pointer:coarse)]:min-h-9", sort === v ? "font-medium text-ink" : "text-ink-3 hover:text-ink-2")}>
              {t(v === "uses" ? "ui-modelpanel.matrix_sort_uses" : "ui-modelpanel.matrix_sort_aa")}
            </button>
          ))}
        </SegmentedTrack>
      </div>
      <p id={`${id}-scope`} className="px-1 text-submeta leading-[1.4] text-ink-3">{scope}</p>
      <p role="status" aria-live="polite" data-matrix-said className="min-h-[1.4em] px-1 text-label leading-[1.4] break-words text-ink-2">{said || t("ui-modelpanel.matrix_hint")}</p>
      {models.length === 0 ? (
        <p role="status" className="px-3 py-5 text-center text-meta text-ink-3">{t("ui-modelpanel.no_match")}</p>
      ) : (
        <div data-matrix-scroll className="overflow-x-auto overscroll-x-contain rounded-control border border-line [scroll-padding-left:132px] max-sm:[scroll-padding-left:104px]">
          <table ref={grid} role="grid" aria-label={t("ui-modelpanel.matrix_label", { gateway: gateway.name })} aria-describedby={`${id}-scope`} onKeyDown={move} className="border-separate border-spacing-0 text-label">
            <thead>
              <tr>
                <th scope="col" className="sticky left-0 z-[2] w-[128px] min-w-[128px] border-r border-b border-line bg-surface px-2 py-1.5 text-left align-bottom text-submeta font-normal text-ink-3 max-sm:w-[100px] max-sm:min-w-[100px]">
                  {t("ui-modelpanel.axis_runtime")}
                </th>
                {models.map((m) => {
                  const on = current?.model === m.id;
                  return (
                    <th key={m.id} scope="col" data-matrix-model={m.id} title={m.id} className={cx("w-[84px] min-w-[84px] border-b border-line px-1.5 py-1.5 text-center align-bottom font-medium", on ? "bg-accent-tint text-accent-ink" : "text-ink")}>
                      <span className="line-clamp-3 leading-[1.3] break-words">{name(m)}</span>
                      <span className="mt-0.5 block text-submeta font-normal text-ink-3 tabular-nums">{metric(m)}</span>
                    </th>
                  );
                })}
              </tr>
            </thead>
            <tbody>
              {gateway.harnesses.map((h, r) => {
                const why = rowWhy(h);
                const running = current?.runtime === h.runtime;
                return (
                  <tr key={h.runtime} data-matrix-row={h.runtime}>
                    <th scope="row" className={cx("sticky left-0 z-[1] border-r border-line px-2 py-1 text-left font-medium", r > 0 && "border-t", running ? "bg-accent-tint text-accent-ink" : "bg-surface text-ink")}>
                      <span className="flex min-w-0 items-center gap-1.5">
                        <ProviderMark engine={h.runtime} size={16} />
                        <span className="min-w-0 leading-[1.25] break-words">{h.name}</span>
                      </span>
                    </th>
                    {why ? (
                      <td role="gridcell" colSpan={models.length} className={cx("p-0", r > 0 && "border-t border-line")}>
                        <div data-matrix-at={at(r, 0)} tabIndex={stop === at(r, 0) ? 0 : -1} onFocus={() => { setFocus(at(r, 0)); setSaid(why); }}
                          className="sticky left-[128px] flex min-h-11 w-max max-w-[min(300px,calc(100vw-180px))] items-center px-2 text-submeta leading-[1.35] text-ink-3 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent max-sm:left-[100px]">
                          {why}
                        </div>
                      </td>
                    ) : (
                      models.map((m, c) => {
                        const cell: HarnessCell = h.cells?.[m.id] ?? { state: "unknown", model: m.id, reason: t("ui-modelpanel.matrix_unknown") };
                        const chosen = running && current?.model === m.id;
                        const ready = cell.state === "ready" && !busy;
                        const state = t(chosen ? "ui-modelpanel.matrix_current" : cell.state === "ready" ? "ui-modelpanel.matrix_ready" : cell.state === "unknown" ? "ui-modelpanel.matrix_unknown" : "ui-modelpanel.matrix_off");
                        const reason = cell.reason || busy;
                        const label = [`${h.name} · ${name(m)}`, state, reason !== state && reason].filter(Boolean).join(". ");
                        return (
                          <td key={m.id} role="gridcell" aria-selected={chosen} className={cx("p-0.5 text-center", r > 0 && "border-t border-line", !chosen && (running || current?.model === m.id) && "bg-hover-2/60")}>
                            <button
                              type="button"
                              data-matrix-at={at(r, c)}
                              data-matrix-cell={`${h.runtime}:${m.id}`}
                              data-state={chosen ? "current" : cell.state}
                              tabIndex={stop === at(r, c) ? 0 : -1}
                              aria-label={label}
                              aria-disabled={!ready || undefined}
                              disabled={frozen}
                              onFocus={() => { setFocus(at(r, c)); setSaid(label); }}
                              onPointerEnter={() => setSaid(label)}
                              onClick={() => { setSaid(label); if (ready && !chosen) onPick(h, cell); }}
                              className={cx(
                                "inline-flex h-10 w-full min-w-11 items-center justify-center rounded-control outline-none transition-colors duration-150 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent",
                                chosen ? "bg-accent-ink text-surface" : ready ? "text-ink hover:bg-hover-2" : "cursor-not-allowed text-ink-3",
                              )}
                            >
                              <Mark state={chosen ? "current" : cell.state} />
                            </button>
                          </td>
                        );
                      })
                    )}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      <div aria-hidden className="flex flex-wrap gap-x-3 gap-y-1 px-1 text-submeta text-ink-3">
        {(["current", "ready", "unavailable", "unknown"] as const).map((s) => (
          <span key={s} className="inline-flex items-center gap-1">
            <span className={cx("inline-flex size-4 items-center justify-center rounded-chip", s === "current" && "bg-accent-ink text-surface")}><Mark state={s} small /></span>
            {t(s === "current" ? "ui-modelpanel.matrix_current" : s === "ready" ? "ui-modelpanel.matrix_ready" : s === "unknown" ? "ui-modelpanel.matrix_unknown" : "ui-modelpanel.matrix_off")}
          </span>
        ))}
      </div>
    </section>
  );
}

/** Told apart by shape, not by colour alone. */
function Mark({ state, small }: { state: HarnessCell["state"] | "current" | "off"; small?: boolean }) {
  if (state === "current") return <Icon name="check" size={small ? 11 : 16} stroke={2.6} />;
  if (state === "ready") return <span className={cx("rounded-full border-2 border-accent", small ? "size-2.5" : "size-3.5")} />;
  if (state === "unknown") return <span className="font-medium">?</span>;
  return <span>–</span>;
}
