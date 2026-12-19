package persona.feature.assistant.health

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.api.HealthDomain
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthIntakeKindSummary
import persona.core.contracts.api.HealthItemKind
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JDialog
import persona.core.designsystem.JLinearProgress
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.assistant.R

/**
 * Today intake section displaying Water & Protein cards ordered by the user's `health.items` selection,
 * with optimistic logging, Undo/Retry feedback, and an Edit items entry point.
 */
@Composable
internal fun HealthTodaySection(
    state: HealthSpaceState,
    onDrankWater: () -> Unit,
    onOpenCustomIntake: (HealthIntakeKind) -> Unit,
    onEditItems: () -> Unit,
    onRetryLoad: () -> Unit,
) {
    if (!state.intakeFeatureEnabled || !state.intakeSupported) return
    if (state.offline && state.intake == null && state.intakeError == null && state.itemsError == null) return

    val items = state.itemsState
    val shownIntakeKinds: List<HealthIntakeKind> = remember(items, state.itemsFeatureEnabled, state.supportedItemKinds) {
        if (state.itemsFeatureEnabled && items != null) {
            HealthDomain.shownItems(items, state.supportedItemKinds).mapNotNull { id ->
                when (id.kind) {
                    HealthItemKind.WATER -> HealthIntakeKind.WATER
                    HealthItemKind.PROTEIN -> HealthIntakeKind.PROTEIN
                    else -> null
                }
            }
        } else {
            listOf(HealthIntakeKind.WATER, HealthIntakeKind.PROTEIN)
        }
    }

    Column(
        modifier = Modifier.fillMaxWidth().testTag("health-today-section"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JSectionHeader(
            title = stringResource(R.string.assistant_health_today_title),
            trailing = if (state.itemsFeatureEnabled && state.itemsState != null) {
                stringResource(R.string.assistant_health_edit_items)
            } else null,
            onClick = if (state.itemsFeatureEnabled && state.itemsState != null) onEditItems else null,
        )

        when {
            state.intakeError != null && state.intake == null -> {
                JNotice(
                    text = stringResource(R.string.assistant_health_today_load_failed, state.intakeError),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                    actionLabel = stringResource(R.string.assistant_health_today_retry),
                    onAction = onRetryLoad,
                )
            }
            state.itemsError != null && state.itemsState == null && state.itemsFeatureEnabled -> {
                JNotice(
                    text = stringResource(R.string.assistant_health_items_load_failed, state.itemsError),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                    actionLabel = stringResource(R.string.assistant_health_today_retry),
                    onAction = onRetryLoad,
                )
            }
            shownIntakeKinds.isEmpty() -> {
                JCard(Modifier.fillMaxWidth()) {
                    Text(
                        text = stringResource(R.string.assistant_health_items_empty),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink2,
                    )
                }
            }
            state.intake != null -> {
                shownIntakeKinds.forEach { kind ->
                    val summary = if (kind == HealthIntakeKind.WATER) state.intake.water else state.intake.protein
                    IntakeCard(
                        kind = kind,
                        summary = summary,
                        enabled = !state.offline && !state.intakeBusy,
                        onDrankWater = onDrankWater,
                        onCustom = { onOpenCustomIntake(kind) },
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun IntakeCard(
    kind: HealthIntakeKind,
    summary: HealthIntakeKindSummary,
    enabled: Boolean,
    onDrankWater: () -> Unit,
    onCustom: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val title = if (kind == HealthIntakeKind.WATER) {
        stringResource(R.string.assistant_health_today_water)
    } else {
        stringResource(R.string.assistant_health_today_protein)
    }
    val unit = healthIntakeUnit(kind)
    val ratio = HealthDomain.goalRatio(summary.today, summary.goal)
    val tone = if (kind == HealthIntakeKind.WATER) Tone.Positive else Tone.Caution

    JCard(Modifier.fillMaxWidth().testTag("health-today-${kind.wireName}")) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = title,
                    style = PersonaTheme.type.headline,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                Text(
                    text = stringResource(
                        R.string.assistant_health_today_progress,
                        formatHealthNumber(summary.today),
                        formatHealthNumber(summary.goal.toDouble()),
                        unit,
                    ),
                    style = PersonaTheme.type.callout,
                    color = palette.ink2,
                    maxLines = 1,
                )
            }
            JLinearProgress(progress = ratio, tone = tone)
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                if (kind == HealthIntakeKind.WATER) {
                    JButton(
                        text = stringResource(R.string.assistant_health_today_drank),
                        onClick = onDrankWater,
                        kind = JButtonKind.Primary,
                        size = JButtonSize.Medium,
                        icon = PersonaIcons.add,
                        enabled = enabled,
                        modifier = Modifier.testTag("health-water-drank"),
                    )
                    JButton(
                        text = stringResource(R.string.assistant_health_today_other),
                        onClick = onCustom,
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Medium,
                        enabled = enabled,
                        modifier = Modifier.testTag("health-water-other"),
                    )
                } else {
                    JButton(
                        text = stringResource(R.string.assistant_health_today_log_grams),
                        onClick = onCustom,
                        kind = JButtonKind.Primary,
                        size = JButtonSize.Medium,
                        icon = PersonaIcons.add,
                        enabled = enabled,
                        modifier = Modifier.testTag("health-protein-log"),
                    )
                }
            }
        }
    }
}

/** Modal dialog for entering a custom water (ml) or protein (g) amount and optional food note. */
@Composable
internal fun HealthCustomIntakeDialog(
    kind: HealthIntakeKind,
    onDismiss: () -> Unit,
    onSubmit: (Double, String) -> Unit,
) {
    var rawAmount by remember(kind) { mutableStateOf("") }
    var note by remember(kind) { mutableStateOf("") }
    var invalid by remember(kind) { mutableStateOf(false) }

    val cleanNote = HealthDomain.sanitizeIntakeNote(note)
    val noteTooLong = kind == HealthIntakeKind.PROTEIN && !HealthDomain.isValidIntakeNote(cleanNote)

    val unit = healthIntakeUnit(kind)
    val minValue = if (kind == HealthIntakeKind.WATER) HealthDomain.WATER_MIN_ML else HealthDomain.PROTEIN_MIN_G
    val maxValue = if (kind == HealthIntakeKind.WATER) HealthDomain.WATER_MAX_ML else HealthDomain.PROTEIN_MAX_G
    val title = if (kind == HealthIntakeKind.WATER) {
        stringResource(R.string.assistant_health_today_other_title)
    } else {
        stringResource(R.string.assistant_health_today_grams_title)
    }

    JDialog(
        onDismiss = onDismiss,
        title = title,
        confirm = stringResource(R.string.assistant_health_today_log) to {
            val parsed = HealthDomain.parseIntakeAmount(rawAmount, kind)
            if (parsed == null) {
                invalid = true
            } else if (!noteTooLong) {
                onSubmit(parsed, cleanNote)
            }
        },
        dismiss = stringResource(R.string.assistant_health_items_cancel) to onDismiss,
        confirmEnabled = !noteTooLong,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            JTextField(
                value = rawAmount,
                onValueChange = {
                    rawAmount = it
                    invalid = false
                },
                label = stringResource(R.string.assistant_health_today_amount_label, unit),
                supportingText = stringResource(
                    R.string.assistant_health_today_amount_hint,
                    formatHealthNumber(minValue),
                    formatHealthNumber(maxValue),
                    unit,
                ),
                singleLine = true,
                isError = invalid,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Decimal),
                modifier = Modifier.fillMaxWidth().testTag("health-intake-amount-input"),
            )
            if (kind == HealthIntakeKind.PROTEIN) {
                JTextField(
                    value = note,
                    onValueChange = { note = it.replace("\u0000", "") },
                    label = stringResource(R.string.assistant_health_today_note_label),
                    supportingText = if (noteTooLong) stringResource(R.string.assistant_health_today_note_too_long) else null,
                    isError = noteTooLong,
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth().testTag("health-intake-note-input"),
                )
            }
        }
    }
}
