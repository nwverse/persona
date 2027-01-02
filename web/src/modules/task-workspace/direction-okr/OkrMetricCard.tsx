// Independent observation card for one metric: title/unit, baseline/target, latest reading and trend.
// It has no relationship to key results and shows no status, score or target progress.
import { useMemo } from "react";
import { t } from "../../../i18n";
import { Button } from "../../../ui/atoms";
import { When } from "../../../ui/When";
import type { OkrMetric, OkrMetricPoint } from "../api";
import { buildChartPoints, formatOkrValue, latestMetricPoint } from "./okr-model";
import { OkrTrendChart } from "./OkrTrendChart";

export interface OkrMetricCardProps {
  metric: OkrMetric;
  points: readonly OkrMetricPoint[];
  hasMore: boolean;
  loadingMore: boolean;
  onLoadMore: () => void;
}

export function OkrMetricCard({ metric, points, hasMore, loadingMore, onLoadMore }: OkrMetricCardProps) {
  const latest = useMemo(() => latestMetricPoint(points), [points]);
  const chartPoints = useMemo(() => buildChartPoints(points), [points]);

  return (
    <article
      className="tw-okr-metric-body rounded-card border border-line bg-surface p-3"
      data-testid={`tw-okr-metric-${metric.id}`}
      data-has-points={points.length > 0 ? "true" : "false"}
    >
      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
        <span className="text-meta font-semibold text-ink">{metric.title}</span>
        {metric.unit && <span className="tw-okr-stat-chip">{metric.unit}</span>}
      </div>

      <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 tabular-nums">
        <span className="tw-okr-current-val" data-testid={`tw-okr-metric-latest-${metric.id}`}>
          {latest ? formatOkrValue(latest.value, metric.unit) : t("task-workspace.okr_no_data")}
        </span>
        {latest?.at && (
          <span className="text-submeta text-ink-3" data-testid={`tw-okr-metric-latest-time-${metric.id}`}>
            <When at={latest.at} />
          </span>
        )}
      </div>

      <div className="tw-okr-facts-strip tabular-nums">
        <span>
          <span className="text-ink-3">{t("task-workspace.okr_metric_baseline")} </span>
          <span className="font-medium text-ink" data-testid={`tw-okr-metric-baseline-${metric.id}`}>
            {metric.baseline == null ? "—" : formatOkrValue(metric.baseline, metric.unit)}
          </span>
        </span>
        <span>
          <span className="text-ink-3">{t("task-workspace.okr_metric_target")} </span>
          <span className="font-medium text-ink" data-testid={`tw-okr-metric-target-${metric.id}`}>
            {metric.target == null ? "—" : formatOkrValue(metric.target, metric.unit)}
          </span>
        </span>
      </div>

      <OkrTrendChart title={metric.title} unit={metric.unit} points={chartPoints} />

      {hasMore && (
        <div className="flex justify-center">
          <Button
            tone="quiet"
            size="sm"
            icon="chevronDown"
            testId={`tw-okr-metric-loadmore-${metric.id}`}
            disabled={loadingMore}
            onClick={onLoadMore}
          >
            {loadingMore
              ? t("task-workspace.okr_loading_more")
              : t("task-workspace.okr_metric_load_more")}
          </Button>
        </div>
      )}
    </article>
  );
}
