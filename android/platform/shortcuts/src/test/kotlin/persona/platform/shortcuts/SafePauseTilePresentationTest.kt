package persona.platform.shortcuts

import android.service.quicksettings.Tile
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.api.SafePauseStatus

class SafePauseTilePresentationTest {

    @Test
    fun anyAccessibilityServiceEnabledShowsInactiveTapToPause() {
        val cases = listOf(
            SafePauseStatus(paused = false, phoneControlAccessibilityEnabled = true, capsuleKeeperAccessibilityEnabled = false),
            SafePauseStatus(paused = false, phoneControlAccessibilityEnabled = false, capsuleKeeperAccessibilityEnabled = true),
            SafePauseStatus(paused = true, phoneControlAccessibilityEnabled = true, capsuleKeeperAccessibilityEnabled = true),
        )
        for (status in cases) {
            val presentation = resolveSafePauseTilePresentation(status)
            assertEquals(Tile.STATE_INACTIVE, presentation.tileState)
            assertEquals(R.string.shortcuts_safe_pause_subtitle_tap_to_pause, presentation.subtitleRes)
            assertEquals(SafePauseTileAction.Pause, presentation.action)
        }
    }

    @Test
    fun bothServicesOffAndPausedShowsActiveRestorePrompt() {
        val presentation = resolveSafePauseTilePresentation(
            SafePauseStatus(
                paused = true,
                pausedAtMillis = 1_732_850_000_000L,
                phoneControlAccessibilityEnabled = false,
                capsuleKeeperAccessibilityEnabled = false,
            ),
        )
        assertEquals(Tile.STATE_ACTIVE, presentation.tileState)
        assertEquals(R.string.shortcuts_safe_pause_subtitle_paused, presentation.subtitleRes)
        assertEquals(SafePauseTileAction.ResumeAndOpenSettings, presentation.action)
    }

    @Test
    fun bothServicesOffAndNotPausedShowsInactiveEnablePrompt() {
        val presentation = resolveSafePauseTilePresentation(
            SafePauseStatus(
                paused = false,
                phoneControlAccessibilityEnabled = false,
                capsuleKeeperAccessibilityEnabled = false,
            ),
        )
        assertEquals(Tile.STATE_INACTIVE, presentation.tileState)
        assertEquals(R.string.shortcuts_safe_pause_subtitle_off, presentation.subtitleRes)
        assertEquals(SafePauseTileAction.ResumeAndOpenSettings, presentation.action)
    }
}
