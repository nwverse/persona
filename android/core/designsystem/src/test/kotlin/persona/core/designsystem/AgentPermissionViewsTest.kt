package persona.core.designsystem

import android.content.Context
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/**
 * B4c follow-up (#40625) Android permission view coverage:
 *
 * - A confirmed owner-confirmable unverified row shows its requested mode in the header, description and
 *   confirmation line (and returns to the blocked display on undo; blank requested modes stay fail-closed).
 * - Unverified causes route to surface-specific plain copy: decision cards never fall back to the plan-only
 *   "Use Edit" instructions, and unknown or blank causes omit the decision recovery line.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1600dp-xhdpi")
class AgentPermissionViewsTest {
    @get:Rule val rule = createComposeRule()
    private val res get() = ApplicationProvider.getApplicationContext<Context>().resources

    private fun choice(
        effectiveMode: String = "",
        requestedMode: String = "auto",
        reason: String? = "unverified",
        overrideMode: String? = null,
        allowedModes: List<String> = listOf("default", "auto"),
        unverifiedCause: String? = "agent_unknown",
        ownerConfirmable: Boolean = false,
        ownerConfirmed: Boolean = false,
        surface: ExecutionPermissionSurface = ExecutionPermissionSurface.Plan,
        machineName: String? = "Mac Studio",
        launcher: String? = "cc-wrap",
    ): ExecutionPermissionChoice = ExecutionPermissionChoice(
        effectiveMode = effectiveMode,
        source = "launcher",
        roleLabel = null,
        runtimeLine = null,
        workspace = null,
        allowedModes = allowedModes,
        reason = reason,
        overrideMode = overrideMode,
        revision = "rev-1",
        requestedMode = requestedMode,
        machineName = machineName,
        launcher = launcher,
        unverifiedCause = unverifiedCause,
        ownerConfirmable = ownerConfirmable,
        ownerConfirmed = ownerConfirmed,
        surface = surface,
    )

    private val decisionReasons = mapOf(
        "agent_unknown" to "Persona can’t tell which Agent the launcher “cc-wrap” runs, so it can’t check this permission for you.",
        "agent_settings" to "This Agent’s own settings decide its permission, so Persona can’t allow it here.",
        "computer_offline" to "Mac Studio isn’t connected right now.",
        "target_unresolved" to "Persona couldn’t settle ahead of time the computer, folder or launcher this task needs.",
        "card_outdated" to "This card no longer matches the task’s current conversation or folder.",
    )

    private val decisionNexts = mapOf(
        "agent_unknown" to "To go on: have Persona close this read-only task and start a new one, and confirm the permission yourself on its Start card. Or switch to a launcher it recognizes, such as Claude Code.",
        "agent_settings" to "To go on: have Persona close this read-only task and start a new one.",
        "computer_offline" to "Choose this once the computer is back. To use another one, have Persona start a new task.",
        "target_unresolved" to "To go on: have Persona close this read-only task and start a new one that names the computer and folder.",
        "card_outdated" to "If it still says this after a refresh, ask Persona for a new card.",
    )

    private val planNexts = mapOf(
        "agent_unknown" to "Ask Persona to switch to a launcher it recognizes, such as Claude Code or Codex, or use Edit to pick another computer.",
        "computer_offline" to "Start it once the computer is back, or use Edit to pick another one.",
        "target_unresolved" to "Use Edit to pick a computer, or tell Persona what to change.",
    )

    private val refreshReason = "Couldn’t verify permissions. Refresh and try again."

    @Test fun ownerConfirmedUnverifiedRowSelectsRequestedModeAndTransitions() {
        for (requested in listOf("auto", "bypassPermissions", "acceptEdits")) {
            val unconfirmed = choice(requestedMode = requested, ownerConfirmable = true, ownerConfirmed = false)
            assertTrue("$requested: unconfirmed stays blocked", unconfirmed.isBlocked)
            assertTrue(unconfirmed.isOwnerConfirmableRow)
            assertFalse(unconfirmed.isOwnerConfirmedRow)
            assertEquals("default", unconfirmed.selectedMode)

            val confirmed = unconfirmed.copy(ownerConfirmed = true)
            assertTrue("$requested: confirmed row is owner-confirmed", confirmed.isOwnerConfirmedRow)
            assertFalse("$requested: confirmed row is not blocked", confirmed.isBlocked)
            assertEquals("$requested mode is selected once confirmed", requested, confirmed.selectedMode)
            assertFalse("$requested: no adjustment is shown", confirmed.isAdjusted)

            // Undo restores the blocked default display while the requested mode stays named.
            val undone = confirmed.copy(ownerConfirmed = false)
            assertTrue("$requested: undo is blocked again", undone.isBlocked)
            assertFalse(undone.isOwnerConfirmedRow)
            assertEquals("default", undone.selectedMode)
        }

        // A one-time override still wins over the effective mode and marks the row adjusted.
        val adjusted = choice(effectiveMode = "auto", overrideMode = "default")
        assertTrue(adjusted.isAdjusted)
        assertEquals("default", adjusted.selectedMode)
        val unchanged = choice(effectiveMode = "auto", overrideMode = "auto")
        assertFalse(unchanged.isAdjusted)
        assertEquals("auto", unchanged.selectedMode)
        assertTrue(choice(allowedModes = listOf("default", "auto")).canAdjust)
        assertFalse(choice(allowedModes = listOf("auto", "auto")).canAdjust)
    }

    @Test fun confirmedOwnerRowBoxShowsRequestedModeAcrossHeaderDescriptionAndConfirmedLine() {
        var confirmed by mutableStateOf(false)
        var requested by mutableStateOf("auto")
        rule.setContent {
            val current = choice(
                requestedMode = requested,
                ownerConfirmable = true,
                ownerConfirmed = confirmed,
            ).copy(revision = "rev-$requested")
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    ExecutionPermissionBox(
                        choice = current,
                        enabled = true,
                        onSelectMode = {},
                        testTagPrefix = "perm-p1",
                        onConfirm = { confirmed = true },
                        onCancel = { confirmed = false },
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-p1-mode", useUnmergedTree = true).assertTextEquals("Ask per request")
        rule.onNodeWithTag("perm-p1-confirmed", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("I confirm — start with Auto", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("perm-p1-confirm", useUnmergedTree = true).performClick()
        rule.waitForIdle()

        rule.onNodeWithTag("perm-p1-mode", useUnmergedTree = true).assertTextEquals("Auto")
        rule.onNodeWithTag("perm-p1-confirmed", useUnmergedTree = true).assertTextEquals("Confirmed: starts with Auto")
        rule.onNodeWithText("Follows the Agent's built-in automatic approval mode.", useUnmergedTree = true).assertExists()
        assertTrue(
            "confirmed header and description never fall back to Ask per request",
            rule.onAllNodesWithText("Ask per request", substring = true, useUnmergedTree = true)
                .fetchSemanticsNodes().isEmpty(),
        )
        rule.onNodeWithTag("perm-p1-confirm", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("perm-p1-blocked", useUnmergedTree = true).assertDoesNotExist()

        // Undo returns to the blocked unconfirmed display and names the requested mode again.
        rule.onNodeWithTag("perm-p1-confirm-undo", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("perm-p1-mode", useUnmergedTree = true).assertTextEquals("Ask per request")
        rule.onNodeWithTag("perm-p1-confirmed", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("perm-p1-confirm", useUnmergedTree = true).assertExists()

        // Requesting bypassPermissions shows Full access in header, description and confirmation line.
        rule.runOnIdle { requested = "bypassPermissions" }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-p1-mode", useUnmergedTree = true).assertTextEquals("Ask per request")
        rule.onNodeWithTag("perm-p1-confirm", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("perm-p1-mode", useUnmergedTree = true).assertTextEquals("Full access")
        rule.onNodeWithTag("perm-p1-confirmed", useUnmergedTree = true)
            .assertTextEquals("Confirmed: starts with Full access")
        rule.onNodeWithText("Follows the Agent's built-in full-access mode without asking.", useUnmergedTree = true)
            .assertExists()
        assertTrue(
            "confirmed bypass row never shows Ask per request",
            rule.onAllNodesWithText("Ask per request", substring = true, useUnmergedTree = true)
                .fetchSemanticsNodes().isEmpty(),
        )
    }

    @Test fun blankRequestedModeFailsClosedEvenIfFlagsClaimConfirmed() {
        val blank = choice(requestedMode = "   ", ownerConfirmable = true, ownerConfirmed = true)
        assertFalse(blank.isOwnerConfirmableRow)
        assertFalse(blank.isOwnerConfirmedRow)
        assertTrue("a blank requested mode stays blocked", blank.isBlocked)
        assertEquals("default", blank.selectedMode)

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    ExecutionPermissionBox(
                        choice = blank,
                        enabled = true,
                        onSelectMode = {},
                        testTagPrefix = "perm-blank",
                        onConfirm = {},
                        onCancel = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-blank-mode", useUnmergedTree = true).assertTextEquals("Ask per request")
        rule.onNodeWithTag("perm-blank-confirmed", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("perm-blank-confirm", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("perm-blank-blocked", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("perm-blank-next", useUnmergedTree = true).assertExists()
    }

    @Test fun decisionSurfaceUsesDecisionCopyForEveryCauseWithoutPlanEditHints() {
        for ((cause, why) in decisionReasons) {
            val reason = AgentPermissionCopy.unverifiedReasonText(
                cause, "Mac Studio", "cc-wrap", res, ExecutionPermissionSurface.Decision,
            )
            val next = AgentPermissionCopy.unverifiedNextText(cause, res, ExecutionPermissionSurface.Decision)
            assertEquals(cause, why, reason)
            assertEquals(cause, decisionNexts.getValue(cause), next)
            assertFalse("$cause decision reason leaks Edit", reason.contains("Edit", ignoreCase = true))
            assertFalse("$cause decision next leaks Edit", next!!.contains("Edit", ignoreCase = true))
            assertEquals(
                cause,
                why,
                AgentPermissionCopy.blockedReasonText(
                    "unverified", res, cause, "Mac Studio", "cc-wrap", ExecutionPermissionSurface.Decision,
                ),
            )
        }
        assertEquals(
            "no launcher: decision agent_unknown copy",
            "Persona can’t tell which Agent this task’s launcher runs, so it can’t check this permission for you.",
            AgentPermissionCopy.unverifiedReasonText(
                "agent_unknown", null, null, res, ExecutionPermissionSurface.Decision,
            ),
        )
        for (cause in listOf("future_unknown", "from_a_newer_server", "", "   ", null)) {
            assertEquals(
                "$cause decision fallback reason",
                refreshReason,
                AgentPermissionCopy.unverifiedReasonText(
                    cause, "Mac Studio", "cc-wrap", res, ExecutionPermissionSurface.Decision,
                ),
            )
            assertNull(
                "$cause decision next is omitted",
                AgentPermissionCopy.unverifiedNextText(cause, res, ExecutionPermissionSurface.Decision),
            )
        }
    }

    @Test fun planSurfaceKeepsEditHintsExceptAgentSettingsAndCardOutdated() {
        for ((cause, next) in planNexts) {
            assertEquals(cause, next, AgentPermissionCopy.unverifiedNextText(cause, res, ExecutionPermissionSurface.Plan))
            assertTrue("$cause plan next keeps the Edit hint", next.contains("Edit"))
        }
        for (cause in listOf("future_unknown", "from_a_newer_server", "", "  ", null)) {
            assertEquals(
                "$cause plan unknown next keeps the Edit hint",
                "Use Edit to pick a computer, or tell Persona what to change.",
                AgentPermissionCopy.unverifiedNextText(cause, res, ExecutionPermissionSurface.Plan),
            )
            assertEquals(
                "$cause plan unknown reason names the computer",
                "Couldn’t verify the requested permissions on Mac Studio.",
                AgentPermissionCopy.unverifiedReasonText(
                    cause, "Mac Studio", "cc-wrap", res, ExecutionPermissionSurface.Plan,
                ),
            )
            assertEquals(
                "$cause plan unknown reason without a computer",
                "Persona couldn’t verify the requested permissions for this task.",
                AgentPermissionCopy.unverifiedReasonText(cause, null, null, res, ExecutionPermissionSurface.Plan),
            )
        }
        for (cause in listOf("agent_settings", "card_outdated")) {
            val reason = AgentPermissionCopy.unverifiedReasonText(
                cause, "Mac Studio", "cc-wrap", res, ExecutionPermissionSurface.Plan,
            )
            val next = AgentPermissionCopy.unverifiedNextText(cause, res, ExecutionPermissionSurface.Plan)
            assertEquals(cause, decisionReasons.getValue(cause), reason)
            assertEquals(cause, decisionNexts.getValue(cause), next)
            assertFalse("$cause plan copy never falls back to Edit", reason.contains("Edit") || next!!.contains("Edit"))
            assertEquals(
                cause,
                reason,
                AgentPermissionCopy.blockedReasonText(
                    "unverified", res, cause, "Mac Studio", "cc-wrap", ExecutionPermissionSurface.Plan,
                ),
            )
        }
    }

    @Test fun permissionBoxRoutesRecoveryCopyBySurfaceAndOmitsUnknownDecisionNext() {
        var current by mutableStateOf(
            choice(unverifiedCause = "agent_settings", surface = ExecutionPermissionSurface.Decision),
        )
        rule.setContent {
            val snapshot = current
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    ExecutionPermissionBox(
                        choice = snapshot,
                        enabled = true,
                        onSelectMode = {},
                        testTagPrefix = "perm-surface",
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-surface-blocked", useUnmergedTree = true)
            .assertTextEquals(decisionReasons.getValue("agent_settings"))
        rule.onNodeWithTag("perm-surface-next", useUnmergedTree = true)
            .assertTextEquals(decisionNexts.getValue("agent_settings"))
        assertTrue(noEditRendered())

        rule.runOnIdle { current = choice(unverifiedCause = "card_outdated", surface = ExecutionPermissionSurface.Plan) }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-surface-blocked", useUnmergedTree = true)
            .assertTextEquals(decisionReasons.getValue("card_outdated"))
        rule.onNodeWithTag("perm-surface-next", useUnmergedTree = true)
            .assertTextEquals(decisionNexts.getValue("card_outdated"))
        assertTrue(noEditRendered())

        rule.runOnIdle { current = choice(unverifiedCause = "agent_unknown", surface = ExecutionPermissionSurface.Decision) }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-surface-next", useUnmergedTree = true)
            .assertTextEquals(decisionNexts.getValue("agent_unknown"))
        assertTrue(noEditRendered())

        rule.runOnIdle { current = choice(unverifiedCause = "agent_unknown", surface = ExecutionPermissionSurface.Plan) }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-surface-next", useUnmergedTree = true)
            .assertTextEquals(planNexts.getValue("agent_unknown"))
        assertTrue(
            "plan agent_unknown keeps its Edit hint",
            rule.onAllNodesWithText("use Edit to pick another computer", substring = true, useUnmergedTree = true)
                .fetchSemanticsNodes().isNotEmpty(),
        )

        for (cause in listOf("future_unknown", null)) {
            rule.runOnIdle {
                current = choice(unverifiedCause = cause, surface = ExecutionPermissionSurface.Decision)
            }
            rule.waitForIdle()
            rule.onNodeWithTag("perm-surface-blocked", useUnmergedTree = true).assertTextEquals(refreshReason)
            rule.onNodeWithTag("perm-surface-next", useUnmergedTree = true).assertDoesNotExist()
            assertTrue("$cause decision never renders Edit", noEditRendered())
        }

        rule.runOnIdle { current = choice(unverifiedCause = null, surface = ExecutionPermissionSurface.Plan) }
        rule.waitForIdle()
        rule.onNodeWithTag("perm-surface-next", useUnmergedTree = true)
            .assertTextEquals("Use Edit to pick a computer, or tell Persona what to change.")
    }

    private fun noEditRendered(): Boolean =
        rule.onAllNodesWithText("Edit", substring = true, useUnmergedTree = true).fetchSemanticsNodes().isEmpty()
}
