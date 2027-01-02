package persona.feature.settings

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsOff
import androidx.compose.ui.test.assertIsOn
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.flowOf
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.ExtensionViewBadge
import persona.core.contracts.api.HubExtension
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure

/** "Show badge in navigation" on the real settings page, in a shell that shows notices: where a refused change is told (#53043). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "w400dp-h2400dp")
class ExtensionNavBadgeSwitchTest {
    @get:Rule val rule = createComposeRule()

    private fun detail(id: String, badges: Boolean = true) = ExtensionDetail(
        HubExtension(id, id, "connectors", "running", version = "1.0.0", source = "installed", enabled = true, navBadge = badges),
        origin = "market:example/$id")
    private val answer = CompletableDeferred<ExtensionDetail>()
    private val catalog = CompletableDeferred<ExtensionCatalog>()
    private var places = listOf(ExtensionUiPlace("calendar", "agenda", "Agenda", "nav_page", badge = ExtensionViewBadge("12")))
    private val hub = object : ExtensionApiStub() {
        override suspend fun extension(id: String) = detail(id)
        override suspend fun setNavBadge(id: String, enabled: Boolean) = answer.await()
        override suspend fun uiPlaces(placement: String, launcher: String?, machine: String?) = if (placement.isEmpty()) places else emptyList()
        override suspend fun catalog(query: String, market: String?, refresh: Boolean) = catalog.await()
    }
    private val slots = ExtensionSlots(hub, flowOf(true), MutableSharedFlow())

    private val told = mutableListOf<Pair<String, FeedbackStyle>>()
    private val refusal = "Couldn't turn off the navigation badge: hub busy"
    private val toldOnce = listOf(refusal to FeedbackStyle.Error)

    /** What is on screen: the hub's shell, the page in it (null: closed) and whether its tab is the one shown. */
    private var shell by mutableStateOf(true)
    private var page by mutableStateOf<String?>("calendar")
    private var tabShown by mutableStateOf(true)

    // A save goes on without its page, so one left waiting would keep the test from ending.
    @After fun release() { answer.cancel(); catalog.cancel() }

    private fun start() {
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean) = throw AssertionError("told another way", error)
            override fun notice(message: String) = notice(message, FeedbackStyle.Info)
            override fun notice(message: String, style: FeedbackStyle): Boolean { told += message to style; return true }
        }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalAppFeedback provides feedback, LocalExtensionPageVisible provides tabShown) {
                    if (shell) {
                        LaunchedEffect(slots) { slots.run(flowOf(true)) }
                        page?.let { ExtensionPage(hub, it, onBack = {}, slots = slots) }
                    }
                }
            }
        }
        awaitPage()
        rule.waitUntil { slots.state.value.available }
    }

    private fun awaitPage() = rule.waitUntil { rule.onAllNodesWithText("Show badge in navigation").fetchSemanticsNodes().isNotEmpty() }
    private fun switch() = rule.onNodeWithText("Show badge in navigation").performScrollTo()
    private fun change(block: () -> Unit) { rule.runOnIdle(block); rule.waitForIdle() }

    private fun turnOff() {
        switch().assertIsOn().performClick()
        switch().assertIsOff()
        assertEquals(SlotBadge(0), slots.state.value.tabBadge)
    }

    private fun refuse() {
        change { answer.completeExceptionally(HubFailure(HubError.Server, "hub busy", status = 503)) }
        assertEquals("the number is back", SlotBadge(12), slots.state.value.tabBadge)
    }

    @Test fun refusedAfterThePageIsLeftItIsToldAppWideOnce() {
        start()
        turnOff()
        change { page = null }
        refuse()
        assertEquals(toldOnce, told)
        change { page = "calendar" }
        awaitPage()
        switch().assertIsOn()
        rule.onNodeWithText(refusal).assertDoesNotExist()
        assertEquals(toldOnce, told)
    }

    @Test fun refusedWithThePageOpenedAgainMeanwhileItIsToldAppWideOnce() {
        start()
        turnOff()
        change { page = null }
        change { page = "calendar" }
        awaitPage()
        switch().assertIsOff().assertIsNotEnabled()
        refuse()
        switch().assertIsOn().assertIsEnabled()
        rule.onNodeWithText(refusal).assertDoesNotExist()
        assertEquals(toldOnce, told)
    }

    @Test fun refusedWithThePageOnAnotherExtensionItIsToldAppWideOnce() {
        start()
        turnOff()
        change { page = "tracker" }
        awaitPage()
        refuse()
        rule.onNodeWithText(refusal).assertDoesNotExist()
        assertEquals(toldOnce, told)
    }

    // The shell keeps another tab's pages composed while they are hidden.
    @Test fun refusedWhileAnotherTabIsShownItIsToldAppWideAndNotAgainOnThePage() {
        start()
        turnOff()
        change { tabShown = false }
        refuse()
        assertEquals(toldOnce, told)
        change { tabShown = true }
        switch().assertIsOn()
        rule.onNodeWithText(refusal).assertDoesNotExist()
    }

    @Test fun refusedWithThePageStillThereOnlyThePageShowsIt() {
        start()
        turnOff()
        refuse()
        rule.onNodeWithText(refusal).assertExists()
        change { page = null }
        assertEquals(emptyList<Any>(), told)
    }

    @Test fun savedAfterThePageIsLeftNothingIsTold() {
        start()
        turnOff()
        change { page = null }
        places = places.map { it.copy(badgeOff = true) }
        change { answer.complete(detail("calendar", badges = false)) }
        assertEquals(SlotBadge(0), slots.state.value.tabBadge)
        assertEquals(emptyList<Any>(), told)
    }

    @Test fun refusedAfterAnotherServerWasChosenNothingIsTold() {
        start()
        turnOff()
        change { shell = false }
        refuse()
        assertEquals(emptyList<Any>(), told)
    }

    @Test fun theSwitchWaitsForAnUpdateCheck() {
        start()
        rule.onNodeWithText("Check for updates").performScrollTo().performClick()
        switch().assertIsOn().assertIsNotEnabled()
        change { catalog.complete(ExtensionCatalog()) }
        switch().assertIsOn().assertIsEnabled()
    }
}
