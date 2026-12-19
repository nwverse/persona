package persona.feature.assistant.health

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.HealthTrendMetricKind
import persona.core.contracts.api.HealthTrendSeries
import persona.core.contracts.api.HealthTrendsAccessState
import persona.core.designsystem.ChartMath
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JChart
import persona.core.designsystem.JChartData
import persona.core.designsystem.JChartKind
import persona.core.designsystem.JChartSeries
import persona.core.designsystem.JChip
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.assistant.R
import java.util.Locale

/**
 * On-device Health Connect trends section displaying steps, heart rate, sleep, and weight charts
 * with clear states for missing Health Connect, update required, permission consent, partial access, and empty data.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun HealthTrendsSection(
    state: HealthSpaceState,
    onSelectDays: (Int) -> Unit,
    onRequestPermissions: () -> Unit,
    onOpenHealthConnectInstall: () -> Unit,
) {
    val snapshot = state.trends ?: return
    val palette = PersonaTheme.palette

    Column(
        modifier = Modifier.fillMaxWidth().testTag("health-trends-section"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JSectionHeader(
            title = stringResource(R.string.assistant_health_trends_title),
            count = snapshot.series.size.takeIf { it > 0 },
        )

        if (snapshot.access == HealthTrendsAccessState.AVAILABLE ||
            snapshot.access == HealthTrendsAccessState.PARTIAL_PERMISSION
        ) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JChip(
                    text = stringResource(R.string.assistant_health_trends_range_7d),
                    selected = state.trendsDays == 7,
                    onClick = { onSelectDays(7) },
                    modifier = Modifier.testTag("health-trends-7d"),
                )
                JChip(
                    text = stringResource(R.string.assistant_health_trends_range_30d),
                    selected = state.trendsDays == 30,
                    onClick = { onSelectDays(30) },
                    modifier = Modifier.testTag("health-trends-30d"),
                )
            }
        }

        when (snapshot.access) {
            HealthTrendsAccessState.HEALTH_CONNECT_UNAVAILABLE -> {
                JCard(Modifier.fillMaxWidth().testTag("health-trends-unavailable")) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        Text(
                            text = stringResource(R.string.assistant_health_trends_unavailable_body),
                            style = PersonaTheme.type.callout,
                            color = palette.ink2,
                        )
                        JButton(
                            text = stringResource(R.string.assistant_health_trends_install),
                            onClick = onOpenHealthConnectInstall,
                            kind = JButtonKind.Secondary,
                            size = JButtonSize.Medium,
                            icon = PersonaIcons.open,
                            modifier = Modifier.fillMaxWidth(),
                        )
                    }
                }
            }
            HealthTrendsAccessState.UPDATE_REQUIRED -> {
                JCard(Modifier.fillMaxWidth().testTag("health-trends-update")) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        Text(
                            text = stringResource(R.string.assistant_health_trends_update_body),
                            style = PersonaTheme.type.callout,
                            color = palette.ink2,
                        )
                        JButton(
                            text = stringResource(R.string.assistant_health_trends_update),
                            onClick = onOpenHealthConnectInstall,
                            kind = JButtonKind.Primary,
                            size = JButtonSize.Medium,
                            icon = PersonaIcons.open,
                            modifier = Modifier.fillMaxWidth(),
                        )
                    }
                }
            }
            HealthTrendsAccessState.PERMISSION_REQUIRED -> {
                JCard(Modifier.fillMaxWidth().testTag("health-trends-permission")) {
                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                        Text(
                            text = stringResource(R.string.assistant_health_trends_permission_body),
                            style = PersonaTheme.type.callout,
                            color = palette.ink2,
                        )
                        JButton(
                            text = stringResource(R.string.assistant_health_trends_allow),
                            onClick = onRequestPermissions,
                            kind = JButtonKind.Primary,
                            size = JButtonSize.Large,
                            icon = PersonaIcons.privacy,
                            modifier = Modifier.fillMaxWidth().testTag("health-trends-allow-button"),
                        )
                    }
                }
            }
            HealthTrendsAccessState.PARTIAL_PERMISSION,
            HealthTrendsAccessState.AVAILABLE,
            HealthTrendsAccessState.UNKNOWN -> {
                if (snapshot.access == HealthTrendsAccessState.PARTIAL_PERMISSION) {
                    JNotice(
                        text = stringResource(R.string.assistant_health_trends_partial_body),
                        status = Status.NeedsYou,
                        icon = PersonaIcons.privacy,
                        actionLabel = stringResource(R.string.assistant_health_trends_allow),
                        onAction = onRequestPermissions,
                    )
                }
                if (snapshot.series.isEmpty()) {
                    JCard(Modifier.fillMaxWidth().testTag("health-trends-empty")) {
                        Text(
                            text = stringResource(R.string.assistant_health_trends_empty_body, snapshot.days),
                            style = PersonaTheme.type.callout,
                            color = palette.ink2,
                        )
                    }
                } else {
                    snapshot.series.forEach { series ->
                        TrendSeriesCard(series = series)
                    }
                }
            }
        }
    }
}

@Composable
private fun TrendSeriesCard(series: HealthTrendSeries) {
    val label = healthTrendMetricLabel(series.kind)
    val unit = healthTrendMetricUnit(series.kind)
    val locale = Locale.getDefault()
    val latestText = series.latestValue?.let { "${formatHealthNumber(it, locale)} $unit".trim() } ?: "—"
    val avgText = series.averageValue?.let { "${formatHealthNumber(it, locale)} $unit".trim() } ?: "—"
    val detail = stringResource(R.string.assistant_health_trends_latest_avg, latestText, avgText)

    val chartKind = if (series.kind == HealthTrendMetricKind.STEPS) JChartKind.Bar else JChartKind.Line
    val tone = when (series.kind) {
        HealthTrendMetricKind.STEPS -> Tone.Positive
        HealthTrendMetricKind.HEART_RATE -> Tone.Danger
        HealthTrendMetricKind.SLEEP -> Tone.Neutral
        HealthTrendMetricKind.WEIGHT -> Tone.Caution
        HealthTrendMetricKind.WORKOUT, HealthTrendMetricKind.UNKNOWN -> Tone.Neutral
    }
    val chartData = JChartData(
        kind = chartKind,
        labels = series.points.map { formatShortDayLabel(it.date) },
        series = listOf(
            JChartSeries(
                name = label,
                values = series.points.map { it.value },
                displays = series.points.map { "${formatHealthNumber(it.value, locale)} $unit".trim() },
                tone = tone,
            ),
        ),
        axis = { v -> ChartMath.compact(v, locale) },
    )

    JCard(Modifier.fillMaxWidth().testTag("health-trend-${series.kind.wireName}")) {
        JChart(
            data = chartData,
            compact = true,
            title = label,
            detail = detail,
            modifier = Modifier.fillMaxWidth(),
        )
    }
}
