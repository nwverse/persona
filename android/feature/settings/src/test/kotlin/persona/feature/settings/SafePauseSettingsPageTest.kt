package persona.feature.settings

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.performScrollToNode
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.core.contracts.api.SafePauseController
import persona.core.contracts.api.SafePauseStatus
import persona.core.contracts.api.WirelessAdbPauseOutcome
import persona.core.designsystem.PersonaTheme

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SafePauseSettingsPageTest {
    @get:Rule
    val rule = createComposeRule()

    private class FakeSafePauseController(initial: SafePauseStatus) : SafePauseController {
        private val state = MutableStateFlow(initial)
        override val status: StateFlow<SafePauseStatus> = state
        var pauseCalls = 0
        var restoreCalls = 0
        var refreshCalls = 0
        var devOptionsCalls = 0

        override fun refresh(): SafePauseStatus {
            refreshCalls += 1
            return state.value
        }

        override fun pause(): SafePauseStatus {
            pauseCalls += 1
            val next = state.value.copy(
                paused = true,
                pausedAtMillis = 1234L,
                phoneControlAccessibilityEnabled = false,
                capsuleKeeperAccessibilityEnabled = false,
                wirelessAdbOutcome = if (state.value.disableWirelessAdbOnPause) {
                    WirelessAdbPauseOutcome.DisabledViaLoopbackAdb
                } else {
                    WirelessAdbPauseOutcome.NotAttempted
                },
            )
            state.value = next
            return next
        }

        override fun clearPauseState(): SafePauseStatus {
            val next = state.value.copy(
                paused = false,
                pausedAtMillis = 0L,
                wirelessAdbOutcome = WirelessAdbPauseOutcome.NotAttempted,
            )
            state.value = next
            return next
        }

        override fun resumeAndOpenAccessibilitySettings(): SafePauseStatus {
            restoreCalls += 1
            return clearPauseState()
        }

        override fun setDisableWirelessAdbOnPause(enabled: Boolean): SafePauseStatus {
            val next = state.value.copy(disableWirelessAdbOnPause = enabled)
            state.value = next
            return next
        }

        override fun openDeveloperOptions() {
            devOptionsCalls += 1
        }
    }

    @Test
    fun pauseRestoreWirelessAdbToggleAndDevOptionsDriveControllerState() {
        val fake = FakeSafePauseController(
            SafePauseStatus(
                paused = false,
                phoneControlAccessibilityEnabled = true,
                capsuleKeeperAccessibilityEnabled = false,
                disableWirelessAdbOnPause = true,
            ),
        )
        rule.setContent {
            PersonaTheme {
                SafePauseSettingsPage(controller = fake, onBack = {})
            }
        }

        fun scrollTo(tag: String) {
            rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag(tag))
        }

        scrollTo("safe-pause-adb-toggle")
        rule.onNodeWithTag("safe-pause-adb-toggle").assertIsDisplayed()

        scrollTo("safe-pause-button")
        rule.onNodeWithTag("safe-pause-button").assertIsDisplayed().performClick()
        assertEquals(1, fake.pauseCalls)

        scrollTo("safe-pause-adb-hint")
        rule.onNodeWithTag("safe-pause-adb-hint").assertIsDisplayed()

        scrollTo("safe-pause-dev-options-button")
        rule.onNodeWithTag("safe-pause-dev-options-button").assertIsDisplayed().performClick()
        assertEquals(1, fake.devOptionsCalls)

        scrollTo("safe-pause-restore-button")
        rule.onNodeWithTag("safe-pause-restore-button").assertIsDisplayed().performClick()
        assertEquals(1, fake.restoreCalls)

        scrollTo("safe-pause-adb-toggle")
        rule.onNodeWithTag("safe-pause-adb-toggle").performClick()
        assertFalse(fake.status.value.disableWirelessAdbOnPause)
    }
}
