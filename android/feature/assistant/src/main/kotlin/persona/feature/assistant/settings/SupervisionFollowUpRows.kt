package persona.feature.assistant.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AutoSupervisionMode
import persona.core.contracts.api.SupervisionFrequency
import persona.core.contracts.api.SupervisionIntensity
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JRadio
import persona.core.designsystem.JRow
import persona.core.designsystem.JSheet
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.feature.assistant.R

/** The frequency by its name; a custom one with [minutes], unless older digest settings alone make it custom. */
@Composable
internal fun supervisionFrequencyLabel(frequency: SupervisionFrequency, minutes: Int): String = when (frequency) {
    SupervisionFrequency.Immediate -> stringResource(R.string.assistant_settings_supervision_frequency_immediate)
    SupervisionFrequency.Every10 -> stringResource(R.string.assistant_settings_supervision_frequency_every_10)
    SupervisionFrequency.Every30 -> stringResource(R.string.assistant_settings_supervision_frequency_every_30)
    SupervisionFrequency.Every60 -> stringResource(R.string.assistant_settings_supervision_frequency_every_60)
    SupervisionFrequency.Custom ->
        if (minutes > 0) stringResource(R.string.assistant_settings_supervision_follow_up_custom_minutes, minutes)
        else stringResource(R.string.assistant_settings_supervision_follow_up_custom)
    is SupervisionFrequency.Unknown -> frequency.wire
}

@Composable
internal fun supervisionIntensityLabel(intensity: SupervisionIntensity): String = when (intensity) {
    SupervisionIntensity.Light -> stringResource(R.string.assistant_settings_supervision_intensity_light)
    SupervisionIntensity.Standard -> stringResource(R.string.assistant_settings_supervision_intensity_standard)
    SupervisionIntensity.Close -> stringResource(R.string.assistant_settings_supervision_intensity_close)
    SupervisionIntensity.Custom -> stringResource(R.string.assistant_settings_supervision_follow_up_custom)
    is SupervisionIntensity.Unknown -> intensity.wire
}

/** How often and how closely to follow up (#52161), each a row only when the hub reports it; none from an older hub. */
internal fun supervisionFollowUpRows(
    config: AssistantConfig,
    enabled: Boolean,
    onFrequency: (SupervisionFrequency) -> Unit,
    onIntensity: (SupervisionIntensity) -> Unit,
): List<@Composable () -> Unit> {
    val rows = mutableListOf<@Composable () -> Unit>()
    config.effectiveSupervisionFrequency?.let { frequency ->
        rows += {
            SupervisionChoiceRow(
                title = stringResource(R.string.assistant_settings_supervision_frequency),
                tag = "assistant-supervision-frequency",
                icon = PersonaIcons.schedule,
                current = frequency,
                choices = SupervisionFrequency.CHOICES,
                wire = { it.wire },
                label = { supervisionFrequencyLabel(it, config.supervisionIntervalMinutes ?: 0) },
                enabled = enabled,
                onPick = onFrequency,
            )
        }
    }
    config.effectiveSupervisionIntensity?.let { intensity ->
        rows += {
            SupervisionChoiceRow(
                title = stringResource(R.string.assistant_settings_supervision_intensity),
                tag = "assistant-supervision-intensity",
                icon = PersonaIcons.search,
                current = intensity,
                choices = SupervisionIntensity.CHOICES,
                wire = { it.wire },
                label = { supervisionIntensityLabel(it) },
                enabled = enabled,
                onPick = onIntensity,
            )
        }
    }
    return rows
}

/** What the rows the hub reports do, or that they do nothing while automatic supervision messages are off. */
@Composable
internal fun SupervisionFollowUpCaption(config: AssistantConfig) {
    if (config.effectiveSupervisionMode == AutoSupervisionMode.Off) {
        Caption(stringResource(R.string.assistant_settings_supervision_follow_up_off))
        return
    }
    Column {
        if (config.effectiveSupervisionFrequency != null) {
            Caption(stringResource(R.string.assistant_settings_supervision_frequency_caption))
        }
        if (config.effectiveSupervisionIntensity != null) {
            Caption(stringResource(R.string.assistant_settings_supervision_intensity_caption))
        }
    }
}

/** A row that opens its choices. A [current] outside [choices], such as Custom, is listed first and cannot be picked. */
@Composable
private fun <T : Any> SupervisionChoiceRow(
    title: String,
    tag: String,
    icon: PhIcon,
    current: T,
    choices: List<T>,
    wire: (T) -> String,
    label: @Composable (T) -> String,
    enabled: Boolean,
    onPick: (T) -> Unit,
) {
    var choosing by remember { mutableStateOf(false) }
    JRow(
        title = title,
        modifier = Modifier.testTag(tag),
        leadingIcon = icon,
        value = label(current),
        enabled = enabled,
        titleLines = 3,
        onClick = { choosing = true },
    )
    if (choosing && enabled) {
        val items = if (current in choices) choices else listOf(current) + choices
        JSheet(onDismiss = { choosing = false }, title = title) {
            LazyColumn {
                itemsIndexed(items, key = { _, it -> wire(it) }) { index, option ->
                    val pickable = option in choices
                    JGroupItem(GroupPosition.of(index, items.size)) {
                        JRow(
                            title = label(option),
                            leading = { JRadio(current == option, null, enabled = pickable) },
                            chevron = false,
                            enabled = pickable,
                            onClick = if (pickable) ({ choosing = false; onPick(option) }) else null,
                        )
                    }
                }
            }
        }
    }
}
