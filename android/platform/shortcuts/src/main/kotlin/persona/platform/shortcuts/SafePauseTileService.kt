package persona.platform.shortcuts

import android.app.PendingIntent
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.graphics.drawable.Icon
import android.os.Build
import android.provider.Settings
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService
import androidx.annotation.StringRes
import persona.core.contracts.api.SafePauseStatus

internal enum class SafePauseTileAction {
    Pause,
    ResumeAndOpenSettings,
}

internal data class SafePauseTilePresentation(
    val tileState: Int,
    @param:StringRes val subtitleRes: Int,
    val action: SafePauseTileAction,
)

/**
 * Pure state mapping for [SafePauseTileService]:
 * - Any Persona accessibility service enabled -> STATE_INACTIVE ("Tap to pause for banking") -> Pause.
 * - Both services disabled & paused == true -> STATE_ACTIVE ("Accessibility off · Tap to restore") -> Resume + Settings.
 * - Both services disabled & paused == false -> STATE_INACTIVE ("Accessibility off · Tap to enable") -> Resume + Settings.
 */
internal fun resolveSafePauseTilePresentation(status: SafePauseStatus): SafePauseTilePresentation = when {
    status.anyAccessibilityEnabled -> SafePauseTilePresentation(
        tileState = Tile.STATE_INACTIVE,
        subtitleRes = R.string.shortcuts_safe_pause_subtitle_tap_to_pause,
        action = SafePauseTileAction.Pause,
    )
    status.paused -> SafePauseTilePresentation(
        tileState = Tile.STATE_ACTIVE,
        subtitleRes = R.string.shortcuts_safe_pause_subtitle_paused,
        action = SafePauseTileAction.ResumeAndOpenSettings,
    )
    else -> SafePauseTilePresentation(
        tileState = Tile.STATE_INACTIVE,
        subtitleRes = R.string.shortcuts_safe_pause_subtitle_off,
        action = SafePauseTileAction.ResumeAndOpenSettings,
    )
}

/**
 * Compliant Quick Settings tile for Banking Safe Pause.
 * - Tap while Persona accessibility is enabled: calls official AccessibilityService.disableSelf()
 *   on both Persona accessibility services, hides overlays, and suppresses auto-recovery.
 * - Tap while accessibility is off: clears the pause flag and opens Android's standard
 *   Settings.ACTION_ACCESSIBILITY_SETTINGS so the user can manually re-enable accessibility.
 */
class SafePauseTileService : TileService() {

    override fun onStartListening() {
        super.onStartListening()
        val status = SurfacesDependencies.of(this).safePause().refresh()
        render(resolveSafePauseTilePresentation(status))
    }

    override fun onClick() {
        super.onClick()
        val controller = SurfacesDependencies.of(this).safePause()
        val current = controller.refresh()
        when (resolveSafePauseTilePresentation(current).action) {
            SafePauseTileAction.Pause -> {
                val pausedStatus = controller.pause()
                render(resolveSafePauseTilePresentation(pausedStatus))
            }
            SafePauseTileAction.ResumeAndOpenSettings -> {
                val clearedStatus = controller.clearPauseState()
                render(resolveSafePauseTilePresentation(clearedStatus))
                val intent = Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS)
                    .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                if (Build.VERSION.SDK_INT >= 34) {
                    startActivityAndCollapse(
                        PendingIntent.getActivity(
                            applicationContext,
                            REQUEST_ACCESSIBILITY_SETTINGS,
                            intent,
                            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
                        ),
                    )
                } else {
                    @Suppress("DEPRECATION", "StartActivityAndCollapseDeprecated")
                    startActivityAndCollapse(intent)
                }
            }
        }
    }

    private fun render(presentation: SafePauseTilePresentation) {
        val tile = qsTile ?: return
        val subtitle = getString(presentation.subtitleRes)
        tile.label = getString(R.string.shortcuts_safe_pause_tile_label)
        tile.subtitle = subtitle
        tile.icon = Icon.createWithResource(this, R.drawable.ic_tile_safe_pause)
        tile.state = presentation.tileState
        tile.contentDescription = getString(R.string.shortcuts_safe_pause_description, subtitle)
        tile.updateTile()
    }

    companion object {
        private const val REQUEST_ACCESSIBILITY_SETTINGS = 0x7410

        /** Asks the system to redraw the Safe Pause tile when the shade shows it. */
        fun refresh(context: Context) {
            val _ = runCatching {
                requestListeningState(context, ComponentName(context, SafePauseTileService::class.java))
            }
        }
    }
}
