package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import java.time.Instant
import java.time.ZoneId
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.SpatialOverview
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.OverviewActions
import persona.spacepro.ui.OverviewBody

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w1200dp-h840dp-mdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProOverviewPageUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    @Test fun aVisibleRequestAndWorkItemOpenTheirOwnDestination() {
        val now = Instant.parse("2026-12-20T08:00:00Z")
        val zone = ZoneId.of("UTC")
        val selected = mutableListOf<String>()
        val request = Interaction(id = "review", sessionId = "a", kind = "plan", sessionTitle = "Choose a hotel")
        val second = request.copy(id = "next", sessionId = "b", kind = "question", sessionTitle = "Confirm dates")
        val agent = Session("computer", "work", state = "working", title = "Updating the map")
        val state = SpatialUiState(
            workspaceMode = WorkspaceMode.Demo, activeWebDestination = HubWebDestination.Overview,
            sessions = listOf(agent), pendingInteractions = listOf(request, second),
        )
        val page = SpatialOverview.from(state, now, zone)
        val actions = OverviewActions(
            navigate = { target, _ -> selected += target.name },
            agent = { selected += it.sessionId },
            review = { selected += it.id },
            refresh = {},
        )
        rule.setContent { OverviewBody(page, state, true, now, zone, actions) }
        rule.onNodeWithText("Good morning").assertIsDisplayed()
        rule.onNodeWithText("Confirm dates").assertIsDisplayed().performClick()
        rule.onNodeWithText("Updating the map").assertIsDisplayed().performClick()
        rule.onNodeWithText("Computers").assertIsDisplayed().performClick()
        rule.onNodeWithText("Knowledge").assertIsDisplayed().performClick()
        assertEquals(listOf("next", "work", "Machines", "Knowledge"), selected)
    }
}
