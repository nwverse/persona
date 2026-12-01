package persona.platform.phonetools.control

import android.accessibilityservice.AccessibilityService
import android.app.Application
import android.view.Display
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class AndroidScreenControllerPressGuardTest {

    private fun newController(
        virtualDisplayReady: () -> Boolean = { false },
        foregroundMode: () -> Boolean = { false },
        virtualDisplayId: () -> Int? = { null },
        globalActions: MutableList<Int> = mutableListOf(),
        globalActionResult: Boolean = true,
    ): AndroidScreenController {
        val context = ApplicationProvider.getApplicationContext<Application>()
        return AndroidScreenController(
            context = context,
            virtualDisplay = PhoneControlVirtualDisplay(context),
            notifications = NotificationBuffer(),
            virtualDisplayReadyProvider = virtualDisplayReady,
            foregroundModeProvider = foregroundMode,
            virtualDisplayIdProvider = virtualDisplayId,
            globalActionPerformer = { action ->
                val _ = globalActions.add(action)
                globalActionResult
            },
            globalActionDelayMs = 0L,
        )
    }

    @Test
    fun virtualDisplayReadyBeforeLaunch_guardsPressHomeAndRecents() = runTest {
        val actions = mutableListOf<Int>()
        val controller = newController(
            virtualDisplayReady = { true },
            foregroundMode = { false },
            virtualDisplayId = { null },
            globalActions = actions,
        )

        assertTrue(controller.shouldGuardMainDisplayGlobalAction())

        val home = controller.pressHome()
        val recents = controller.pressRecents()

        assertTrue(actions.isEmpty())
        assertTrue(home is ActionOutcome.Ok)
        assertFalse((home as ActionOutcome.Ok).uiChanged)
        assertTrue(home.detail.contains("launch_app"))

        assertTrue(recents is ActionOutcome.Ok)
        assertFalse((recents as ActionOutcome.Ok).uiChanged)
        assertTrue(recents.detail.contains("launch_app"))
    }

    @Test
    fun activeOnVirtualDisplay_guardsPressHomeAndRecents() = runTest {
        val actions = mutableListOf<Int>()
        val controller = newController(
            virtualDisplayReady = { false },
            foregroundMode = { false },
            virtualDisplayId = { 7 },
            globalActions = actions,
        )
        controller.syncActiveDisplay(7)

        assertTrue(controller.isActuallyUsingVirtualDisplay())
        assertTrue(controller.shouldGuardMainDisplayGlobalAction())

        val home = controller.pressHome()
        val recents = controller.pressRecents()

        assertTrue(actions.isEmpty())
        assertTrue(home is ActionOutcome.Ok)
        assertFalse((home as ActionOutcome.Ok).uiChanged)
        assertTrue(recents is ActionOutcome.Ok)
        assertFalse((recents as ActionOutcome.Ok).uiChanged)
    }

    @Test
    fun explicitForegroundModeProvider_allowsMainDisplayPressHomeAndRecents() = runTest {
        val actions = mutableListOf<Int>()
        val controller = newController(
            virtualDisplayReady = { true },
            foregroundMode = { true },
            virtualDisplayId = { null },
            globalActions = actions,
        )

        assertFalse(controller.shouldGuardMainDisplayGlobalAction())

        val home = controller.pressHome()
        val recents = controller.pressRecents()

        assertEquals(
            listOf(
                AccessibilityService.GLOBAL_ACTION_HOME,
                AccessibilityService.GLOBAL_ACTION_RECENTS,
            ),
            actions,
        )
        assertEquals(ActionOutcome.Ok("Pressed Home", uiChanged = true), home)
        assertEquals(ActionOutcome.Ok("Opened Recents", uiChanged = true), recents)
    }

    @Test
    fun syncActiveDisplayToDefault_allowsGlobalActionsUntilReturnedOrCleanedUp() = runTest {
        val actions = mutableListOf<Int>()
        val controller = newController(
            virtualDisplayReady = { true },
            foregroundMode = { false },
            virtualDisplayId = { 9 },
            globalActions = actions,
        )

        // Start on virtual display -> guarded.
        controller.syncActiveDisplay(9)
        assertTrue(controller.shouldGuardMainDisplayGlobalAction())

        // Explicitly handed over / degraded to main display -> allowed.
        controller.syncActiveDisplay(Display.DEFAULT_DISPLAY)
        assertFalse(controller.shouldGuardMainDisplayGlobalAction())
        assertEquals(ActionOutcome.Ok("Pressed Home"), controller.pressHome())
        assertEquals(ActionOutcome.Ok("Opened Recents"), controller.pressRecents())
        assertEquals(
            listOf(
                AccessibilityService.GLOBAL_ACTION_HOME,
                AccessibilityService.GLOBAL_ACTION_RECENTS,
            ),
            actions,
        )

        // Returned to virtual display -> guarded again.
        controller.syncActiveDisplay(9)
        assertTrue(controller.shouldGuardMainDisplayGlobalAction())
        val guardedHome = controller.pressHome()
        assertTrue(guardedHome is ActionOutcome.Ok && !guardedHome.uiChanged)
        assertEquals(2, actions.size)

        // Back to main display, then task cleanup resets explicit main-display mode.
        controller.syncActiveDisplay(Display.DEFAULT_DISPLAY)
        assertFalse(controller.shouldGuardMainDisplayGlobalAction())
        controller.clearCaches()
        assertTrue(controller.shouldGuardMainDisplayGlobalAction())

        controller.syncActiveDisplay(Display.DEFAULT_DISPLAY)
        assertFalse(controller.shouldGuardMainDisplayGlobalAction())
        controller.releaseVirtualDisplay()
        assertTrue(controller.shouldGuardMainDisplayGlobalAction())
    }

    @Test
    fun noVirtualDisplayCapability_preservesGlobalActionsAndFailureReporting() = runTest {
        val okActions = mutableListOf<Int>()
        val okController = newController(
            virtualDisplayReady = { false },
            foregroundMode = { false },
            virtualDisplayId = { null },
            globalActions = okActions,
            globalActionResult = true,
        )

        assertFalse(okController.shouldGuardMainDisplayGlobalAction())
        assertEquals(ActionOutcome.Ok("Pressed Home"), okController.pressHome())
        assertEquals(ActionOutcome.Ok("Opened Recents"), okController.pressRecents())
        assertEquals(
            listOf(
                AccessibilityService.GLOBAL_ACTION_HOME,
                AccessibilityService.GLOBAL_ACTION_RECENTS,
            ),
            okActions,
        )

        val failActions = mutableListOf<Int>()
        val failController = newController(
            virtualDisplayReady = { false },
            foregroundMode = { false },
            virtualDisplayId = { null },
            globalActions = failActions,
            globalActionResult = false,
        )
        assertEquals(ActionOutcome.Failed("Home action failed"), failController.pressHome())
        assertEquals(ActionOutcome.Failed("Recents action failed"), failController.pressRecents())
        assertEquals(2, failActions.size)
    }
}
