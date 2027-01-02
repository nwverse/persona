package acceptance

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// MetricColumns renders before/after metric comparisons as Card JSON 2.0 weighted
// column_set rows legal inside a collapsible_panel (where tag="table" is forbidden by Feishu).
func MetricColumns(l i18n.Lang, rows []VisualMetricRow) []map[string]any {
	if len(rows) == 0 {
		return nil
	}
	hasDelta := false
	for _, r := range rows {
		if r.Delta != "" || r.Status != "" {
			hasDelta = true
			break
		}
	}
	headers := []string{
		i18n.T(l, "assistant-reports.decision_visual_col_metric"),
		i18n.T(l, "assistant-reports.decision_visual_col_before"),
		i18n.T(l, "assistant-reports.decision_visual_col_after"),
	}
	weights := []int{2, 1, 1}
	if hasDelta {
		headers = append(headers, i18n.T(l, "assistant-reports.decision_visual_col_delta"))
		weights = append(weights, 1)
	}
	out := make([]map[string]any, 0, len(rows)+1)
	if hdr := botcard.MetricColumnsRow(headers, weights, true); hdr != nil {
		out = append(out, hdr)
	}
	for _, r := range rows {
		cells := []string{r.Metric, r.Before, r.After}
		if hasDelta {
			cells = append(cells, visualevidence.FormatMetricDelta(r.Delta, r.Status))
		}
		if rowEl := botcard.MetricColumnsRow(cells, weights, false); rowEl != nil {
			out = append(out, rowEl)
		}
	}
	return out
}

// MetricBullets is MetricColumns as a Markdown list, for a card with no room for rows.
func MetricBullets(l i18n.Lang, rows []VisualMetricRow) string {
	if len(rows) == 0 {
		return ""
	}
	lines := []string{i18n.T(l, "assistant-reports.decision_visual_metrics_heading")}
	for _, r := range rows {
		line := "- **" + botcard.EscapeMarkdownSafe(r.Metric) + "**: " +
			botcard.EscapeMarkdownSafe(r.Before) + " → " + botcard.EscapeMarkdownSafe(r.After)
		if d := visualevidence.FormatMetricDelta(r.Delta, r.Status); d != "" {
			line += " (" + botcard.EscapeMarkdownSafe(d) + ")"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
