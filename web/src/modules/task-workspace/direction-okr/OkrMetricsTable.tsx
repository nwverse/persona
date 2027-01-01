// Optional manually maintained table attached to the independent metrics board. It is plain data, not a
// collection of points, and never binds to key results. Rows are padded to the column count so the grid stays
// rectangular even if an older import omitted trailing cells.
import { t } from "../../../i18n";
import type { OkrMetricTable } from "../api";

export interface OkrMetricsTableProps {
  table: OkrMetricTable;
}

export function OkrMetricsTable({ table }: OkrMetricsTableProps) {
  const columns = Array.isArray(table.columns) ? table.columns : [];
  const rows = Array.isArray(table.rows) ? table.rows : [];
  if (columns.length === 0 && rows.length === 0) return null;

  return (
    <section className="flex min-w-0 flex-col gap-1.5 rounded-card border border-line bg-surface p-3" data-testid="tw-okr-metrics-table">
      {table.title?.trim() && (
        <h4 className="text-card-title font-semibold text-ink" data-testid="tw-okr-metrics-table-title">
          {table.title}
        </h4>
      )}
      <div className="overflow-x-auto">
        <table className="w-full border-collapse text-meta" aria-label={t("task-workspace.okr_table_label")}>
          <thead>
            <tr>
              {columns.map((column, index) => (
                <th
                  key={`col-${index}`}
                  scope="col"
                  className="border-b border-line px-2 py-1 text-left text-submeta font-semibold text-ink-3"
                >
                  {column}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((row, rowIndex) => (
              <tr key={`row-${rowIndex}`} data-testid={`tw-okr-table-row-${rowIndex}`}>
                {columns.map((_, columnIndex) => (
                  <td
                    key={`cell-${rowIndex}-${columnIndex}`}
                    className="border-b border-line px-2 py-1 align-top text-ink-2"
                  >
                    {row[columnIndex] ?? ""}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}
