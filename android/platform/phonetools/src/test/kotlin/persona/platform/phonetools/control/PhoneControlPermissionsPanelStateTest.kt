package persona.platform.phonetools.control

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneControlPermissionsPanelStateTest {

    @Test
    fun masterOffAlwaysHidesPermissionsSubArea() {
        val states = listOf(
            resolveControlPermissionsPanelState(
                remoteControlEnabled = false,
                accessibilityGranted = false,
                notificationListenerGranted = false,
                overlayGranted = false,
                postNotificationsGranted = false,
                safePaused = false,
            ),
            resolveControlPermissionsPanelState(
                remoteControlEnabled = false,
                accessibilityGranted = true,
                notificationListenerGranted = true,
                overlayGranted = true,
                postNotificationsGranted = true,
                safePaused = true,
                userExpandedOverride = true,
            ),
        )
        for (state in states) {
            assertEquals(ControlPermissionsPanelMode.Hidden, state.mode)
        }
    }

    @Test
    fun masterOnWithMissingPermissionOrSafePauseAutoExpands() {
        val missingOne = resolveControlPermissionsPanelState(
            remoteControlEnabled = true,
            accessibilityGranted = true,
            notificationListenerGranted = true,
            overlayGranted = true,
            postNotificationsGranted = false,
            safePaused = false,
        )
        assertEquals(ControlPermissionsPanelMode.Expanded, missingOne.mode)
        assertEquals(3, missingOne.grantedCount)
        assertFalse(missingOne.allGranted)

        val safePausedAllGranted = resolveControlPermissionsPanelState(
            remoteControlEnabled = true,
            accessibilityGranted = true,
            notificationListenerGranted = true,
            overlayGranted = true,
            postNotificationsGranted = true,
            safePaused = true,
        )
        assertEquals(ControlPermissionsPanelMode.Expanded, safePausedAllGranted.mode)
        assertEquals(4, safePausedAllGranted.grantedCount)
        assertTrue(safePausedAllGranted.allGranted)
    }

    @Test
    fun masterOnWithAllFourPermissionsReadyAndNotPausedDefaultsToCollapsedSummary() {
        val ready = resolveControlPermissionsPanelState(
            remoteControlEnabled = true,
            accessibilityGranted = true,
            notificationListenerGranted = true,
            overlayGranted = true,
            postNotificationsGranted = true,
            safePaused = false,
        )
        assertEquals(ControlPermissionsPanelMode.CollapsedSummary, ready.mode)
        assertEquals(4, ready.grantedCount)
        assertEquals(4, ready.totalCount)
        assertTrue(ready.allGranted)

        // User can manually expand and collapse the ready summary row.
        val expandedByUser = resolveControlPermissionsPanelState(
            remoteControlEnabled = true,
            accessibilityGranted = true,
            notificationListenerGranted = true,
            overlayGranted = true,
            postNotificationsGranted = true,
            safePaused = false,
            userExpandedOverride = true,
        )
        assertEquals(ControlPermissionsPanelMode.Expanded, expandedByUser.mode)

        val collapsedByUser = resolveControlPermissionsPanelState(
            remoteControlEnabled = true,
            accessibilityGranted = false,
            notificationListenerGranted = false,
            overlayGranted = false,
            postNotificationsGranted = false,
            safePaused = false,
            userExpandedOverride = false,
        )
        assertEquals(ControlPermissionsPanelMode.CollapsedSummary, collapsedByUser.mode)
    }
}
