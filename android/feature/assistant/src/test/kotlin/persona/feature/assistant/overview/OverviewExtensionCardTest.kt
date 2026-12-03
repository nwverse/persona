package persona.feature.assistant.overview

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.ExtensionUiEvent
import persona.core.contracts.api.ExtensionStat
import persona.core.contracts.api.ExtensionUi
import persona.core.contracts.api.ExtensionUiContext
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.ExtensionUiResult
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.ExtensionViewAction
import persona.core.contracts.api.ExtensionViewItem
import persona.core.contracts.api.ExtensionViewSection
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ViewBlocks
import persona.core.navigation.ExtensionUiRoute

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class OverviewExtensionCardTest {
    @get:Rule val rule = createComposeRule()

    private class FakeExtensionUi(
        var onRender: () -> ExtensionView,
        var onAction: (String, Map<String, String>?) -> ExtensionUiResult = { _, _ -> ExtensionUiResult() },
    ) : ExtensionUi {
        var renderCalls = 0
        val actionCalls = mutableListOf<Pair<String, Map<String, String>?>>()
        override suspend fun uiPlaces(placement: String, launcher: String?, machine: String?): List<ExtensionUiPlace> = emptyList()
        override suspend fun renderUi(extension: String, ui: String, context: ExtensionUiContext?, state: String?): ExtensionView {
            renderCalls++
            return onRender()
        }
        override suspend fun uiAction(
            extension: String,
            ui: String,
            action: String,
            context: ExtensionUiContext?,
            state: String?,
            values: Map<String, String>?,
        ): ExtensionUiResult {
            actionCalls += action to values
            return onAction(action, values)
        }
    }

    @Test fun rendersDeclarativeCardViaViewBlocksAndExecutesInteractiveActionsWithConfirm() {
        var toolViewCalls = 0
        var openedRoute: ExtensionUiRoute? = null
        val invalidations = MutableSharedFlow<ExtensionUiEvent>(extraBufferCapacity = 4)
        var slotsText = "3 / 5 active"

        val api = FakeExtensionUi(
            onRender = {
                ExtensionView(
                    title = "Colab Pool",
                    sections = listOf(
                        ExtensionViewSection(
                            items = listOf(
                                ExtensionViewItem(
                                    type = "stat_grid",
                                    stats = listOf(ExtensionStat(label = "Slots", value = slotsText)),
                                ),
                                ExtensionViewItem(
                                    type = "button",
                                    title = "Reclaim Idle",
                                    role = "destructive",
                                    action = ExtensionViewAction(id = "reclaim", confirm = "Reclaim idle elastic slots?"),
                                ),
                            ),
                        ),
                    ),
                )
            },
            onAction = { action, _ ->
                if (action == "reclaim") {
                    slotsText = "1 / 5 active"
                    ExtensionUiResult(
                        view = ExtensionView(
                            title = "Colab Pool",
                            sections = listOf(
                                ExtensionViewSection(
                                    items = listOf(
                                        ExtensionViewItem(type = "text", text = "Reclaimed: $slotsText"),
                                    ),
                                ),
                            ),
                        ),
                    )
                } else ExtensionUiResult()
            },
        )

        val place = ExtensionUiPlace(
            extension = "colab-pool",
            id = "status",
            title = "Colab Pool",
            extensionName = "Colab Pool",
            placement = "overview_card",
            opens = "dashboard",
        )

        val spyBlocks = ViewBlocks(
            parse = { _, _ -> null },
            draw = {},
            toolView = { view ->
                toolViewCalls++
                val text = view.sections.firstOrNull()?.items?.firstOrNull()?.let { it.text ?: it.stats?.firstOrNull()?.value }.orEmpty()
                androidx.compose.material3.Text(text)
            },
        )

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalViewBlocks provides spyBlocks) {
                    OverviewExtensionCard(
                        api = api,
                        place = place,
                        onOpenRoute = { openedRoute = it },
                        invalidations = invalidations,
                    )
                }
            }
        }

        rule.waitForIdle()
        assertTrue(toolViewCalls > 0)
        rule.onNodeWithText("Colab Pool").assertExists()
        rule.onNodeWithText("3 / 5 active").assertExists()

        // Tapping header opens the extension's full page via `opens`.
        rule.onNodeWithText("Colab Pool").performClick()
        assertEquals(ExtensionUiRoute("colab-pool", "dashboard", "Colab Pool"), openedRoute)

        // Destructive button asks for confirmation before dispatching uiAction.
        rule.onNodeWithText("Reclaim Idle").performClick()
        rule.onNodeWithText("Reclaim idle elastic slots?").assertExists()
        assertTrue(api.actionCalls.isEmpty())

        rule.onNodeWithText("Continue").performClick()
        rule.waitForIdle()
        assertEquals(listOf("reclaim" to null), api.actionCalls)
        rule.onNodeWithText("Reclaimed: 1 / 5 active").assertExists()

        // Live invalidation reloads the card from the extension API.
        val beforeReload = api.renderCalls
        invalidations.tryEmit(ExtensionUiEvent(extension = "colab-pool", id = "status", invalidate = true))
        rule.waitForIdle()
        assertTrue(api.renderCalls > beforeReload)
    }

    @Test fun errorStateAllowsRetry() {
        var fail = true
        val api = FakeExtensionUi(
            onRender = {
                if (fail) throw IllegalStateException("hub unreachable")
                ExtensionView(
                    title = "Usage",
                    sections = listOf(ExtensionViewSection(items = listOf(ExtensionViewItem(type = "text", text = "Recovered")))),
                )
            },
        )
        val place = ExtensionUiPlace(extension = "usage", id = "card", title = "Usage", placement = "overview_card")

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                OverviewExtensionCard(api = api, place = place, onOpenRoute = {})
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("hub unreachable").assertExists()
        rule.onAllNodesWithText("Recovered").assertCountEquals(0)

        fail = false
        rule.onNodeWithText("Retry").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Recovered").assertExists()
    }
}
