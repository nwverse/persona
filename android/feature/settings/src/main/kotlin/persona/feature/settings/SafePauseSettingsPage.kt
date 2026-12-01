package persona.feature.settings

import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LifecycleEventEffect
import persona.core.contracts.api.SafePauseController
import persona.core.contracts.api.SafePauseStatus
import persona.core.contracts.api.WirelessAdbPauseOutcome
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JListPage
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSwitchRow
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rowPadding
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens

/**
 * Banking / Privacy Safe Pause settings page.
 *
 * Shows live status of both Persona accessibility services and lets the user trigger compliant
 * one-tap Safe Pause (official disableSelf + hide overlays + optional wireless debugging off +
 * suppress auto-recovery) or jump to Android's standard Accessibility Settings / Developer Options
 * to restore manually.
 */
@Composable
internal fun SafePauseSettingsPage(
    controller: SafePauseController?,
    onBack: () -> Unit,
) {
    val status by (controller?.status ?: kotlinx.coroutines.flow.MutableStateFlow(SafePauseStatus()))
        .collectAsState()
    LifecycleEventEffect(Lifecycle.Event.ON_RESUME) {
        controller?.refresh()
    }

    JListPage(title = stringResource(R.string.settings_safe_pause_title), onBack = onBack) {
        item("safe-pause-notice") {
            if (!status.anyAccessibilityEnabled && status.paused) {
                JNotice(
                    text = stringResource(R.string.settings_safe_pause_paused_banner),
                    title = stringResource(R.string.settings_safe_pause_status_paused),
                    status = Status.Idle,
                    icon = PersonaIcons.privacy,
                )
            } else {
                JNotice(
                    text = stringResource(R.string.settings_safe_pause_intro),
                    icon = PersonaIcons.privacy,
                )
            }
        }
        item("safe-pause-services-header") {
            JSectionHeader(stringResource(R.string.settings_safe_pause_services_header))
        }
        item("safe-pause-phone-control") {
            JGroupItem(GroupPosition.of(0, 3)) {
                JRow(
                    title = stringResource(R.string.settings_safe_pause_service_phone_control),
                    subtitle = stringResource(R.string.settings_safe_pause_service_phone_control_subtitle),
                    leadingIcon = PersonaIcons.privacy,
                    value = stringResource(
                        if (status.phoneControlAccessibilityEnabled) R.string.settings_safe_pause_service_on
                        else R.string.settings_safe_pause_service_off,
                    ),
                    chevron = false,
                )
            }
        }
        item("safe-pause-capsule-keeper") {
            JGroupItem(GroupPosition.of(1, 3)) {
                JRow(
                    title = stringResource(R.string.settings_safe_pause_service_capsule_keeper),
                    subtitle = stringResource(R.string.settings_safe_pause_service_capsule_keeper_subtitle),
                    leadingIcon = PersonaIcons.backgroundMonitor,
                    value = stringResource(
                        if (status.capsuleKeeperAccessibilityEnabled) R.string.settings_safe_pause_service_on
                        else R.string.settings_safe_pause_service_off,
                    ),
                    chevron = false,
                )
            }
        }
        item("safe-pause-wireless-adb-toggle") {
            JGroupItem(GroupPosition.of(2, 3)) {
                JSwitchRow(
                    title = stringResource(R.string.settings_safe_pause_adb_toggle_title),
                    subtitle = stringResource(R.string.settings_safe_pause_adb_toggle_subtitle),
                    checked = status.disableWirelessAdbOnPause,
                    onCheckedChange = { enabled ->
                        controller?.setDisableWirelessAdbOnPause(enabled)
                    },
                    modifier = Modifier.testTag("safe-pause-adb-toggle"),
                    subtitleLines = Int.MAX_VALUE,
                    titleLines = 2,
                )
            }
        }
        if (!status.anyAccessibilityEnabled && status.paused) {
            val adbHintRes = when (status.wirelessAdbOutcome) {
                WirelessAdbPauseOutcome.DisabledViaSecureSettings,
                WirelessAdbPauseOutcome.DisabledViaLoopbackAdb,
                -> R.string.settings_safe_pause_adb_hint_disabled
                WirelessAdbPauseOutcome.ManualRequired ->
                    R.string.settings_safe_pause_adb_hint_manual
                WirelessAdbPauseOutcome.AlreadyOff,
                WirelessAdbPauseOutcome.NotAttempted,
                -> null
            }
            if (adbHintRes != null) {
                item("safe-pause-adb-hint") {
                    JNotice(
                        text = stringResource(adbHintRes),
                        status = if (status.wirelessAdbOutcome == WirelessAdbPauseOutcome.ManualRequired) {
                            Status.NeedsYou
                        } else {
                            Status.Idle
                        },
                        modifier = Modifier
                            .padding(top = Tokens.Space.s)
                            .testTag("safe-pause-adb-hint"),
                    )
                }
            }
        }
        item("safe-pause-action") {
            if (status.anyAccessibilityEnabled) {
                JButton(
                    text = stringResource(R.string.settings_safe_pause_action_pause),
                    onClick = { controller?.pause() },
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Tokens.Space.m)
                        .testTag("safe-pause-button"),
                    enabled = controller != null,
                    icon = PersonaIcons.privacy,
                )
            } else {
                JButton(
                    text = stringResource(R.string.settings_safe_pause_action_restore),
                    onClick = { controller?.resumeAndOpenAccessibilitySettings() },
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Tokens.Space.m)
                        .testTag("safe-pause-restore-button"),
                    kind = JButtonKind.Secondary,
                    enabled = controller != null,
                    icon = PersonaIcons.privacy,
                )
            }
        }
        if (!status.anyAccessibilityEnabled && status.paused) {
            item("safe-pause-dev-options") {
                JButton(
                    text = stringResource(R.string.settings_safe_pause_action_dev_options),
                    onClick = { controller?.openDeveloperOptions() },
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Tokens.Space.s)
                        .testTag("safe-pause-dev-options-button"),
                    kind = JButtonKind.Secondary,
                    enabled = controller != null,
                )
            }
        }
        item("safe-pause-tile-tip") {
            SettingsCaption(
                stringResource(R.string.settings_safe_pause_tile_tip),
                Modifier.padding(horizontal = rowPadding, vertical = Tokens.Space.m),
            )
        }
    }
}
