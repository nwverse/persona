package persona.feature.assistant.health

import androidx.activity.ComponentActivity
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantConversations
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.AssistantSpace
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.ExtensionUiContext
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.ExtensionUiResult
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.RequestManager
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.AppTab
import persona.core.navigation.ExtensionUiRoute
import persona.core.navigation.Navigator
import persona.feature.assistant.AssistantScreen
import persona.feature.assistant.AssistantSidebarAction
import persona.feature.assistant.AssistantSidebarContent
import persona.feature.assistant.AssistantSidebarHost
import persona.feature.assistant.LocalAssistantSidebarHost

/**
 * Verifies off-state Health history & permanent read-only records/export, sidebar decoupling from `isOptInActive`,
 * Health extension-home routing (`health/home`), and automatic fallback for older/unmigrated Managers (#41744).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class HealthEntryRouteAndOffStateScreenTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val main = SessionKey("mac", "main")

    @Before fun setup() = AssistantManagerChoice.choose("hub", null, "assistant")
    @After fun cleanup() = AssistantManagerChoice.reset()

    private class RecordingNavigator : Navigator {
        val navigated = mutableListOf<NavKey>()
        override fun navigate(key: NavKey) { navigated += key }
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    private inner class FakeHub(val healthChats: List<Session>) :
        AssistantConversations, MessageSender, MainConversationSender {
        override val assistant = MutableStateFlow(AssistantSnapshot(mainSession = main))
        override val pinned = MutableStateFlow(emptySet<SessionKey>())
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        override suspend fun refresh() = Unit
        override suspend fun startConversation(): SessionKey = SessionKey("mac", "new-1")
        override suspend fun spaceConversations(space: String): List<Session> = healthChats
        override suspend fun startConversationIn(space: String): SessionKey = SessionKey("mac", "h-1")
        override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
    }

    private class FakeHistoryApi : HealthReadOnlyHistoryApi {
        val readQueries = mutableListOf<Pair<HealthHistoryDataset, HealthHistoryQuery>>()
        val exportQueries = mutableListOf<Pair<HealthHistoryDataset, HealthHistoryQuery>>()

        override suspend fun readPage(
            dataset: HealthHistoryDataset,
            query: HealthHistoryQuery,
        ): HealthHistoryPage<HealthHistoryRow> {
            readQueries += dataset to query
            return when (dataset) {
                HealthHistoryDataset.Intake -> if (query.after == null) {
                    HealthHistoryPage(
                        changes = listOf(
                            HealthIntakeHistoryRow("i1", "water", 250.0, "2026-12-25T08:00:00Z", "Morning glass", 1L, "2026-12-25T08:00:00Z"),
                        ),
                        next = "1",
                        hasMore = true,
                    )
                } else {
                    HealthHistoryPage(
                        changes = listOf(
                            HealthIntakeHistoryRow("i2", "water", 500.0, "2026-12-25T12:00:00Z", "Lunch refill", 2L, "2026-12-25T12:00:00Z"),
                        ),
                        next = "2",
                        hasMore = false,
                    )
                }

                HealthHistoryDataset.Strength -> HealthHistoryPage(
                    changes = listOf(
                        HealthStrengthHistoryRow("s1", "bench", "Bench Press", 80.0, 8, false, "2026-12-25T09:00:00Z", seq = 5L, createdAt = "2026-12-25T09:00:00Z"),
                    ),
                    next = "5",
                    hasMore = false,
                )

                HealthHistoryDataset.Samples -> HealthHistoryPage(
                    changes = listOf(
                        HealthArchiveSampleHistoryRow(seq = 9L, op = "upsert", uuid = "u-9", revision = 1, type = "heart_rate", value = 64.0, unit = "bpm", sourceName = "Phone"),
                    ),
                    next = "9",
                    hasMore = false,
                )
            }
        }

        override suspend fun exportNdjson(
            dataset: HealthHistoryDataset,
            query: HealthHistoryQuery,
        ): HealthHistoryExportResult {
            exportQueries += dataset to query
            val line = """{"dataset":"${dataset.slug}","seq":1}"""
            return HealthHistoryExportResult(
                dataset = dataset,
                filename = "health-${dataset.slug}-history.ndjson",
                ndjson = "$line\n",
                recordCount = 1,
                bytes = line.length + 1,
            )
        }
    }

    private class FakeExtensions(private val places: List<ExtensionUiPlace>) : ExtensionManagement {
        val probedManagers = mutableListOf<String?>()
        override val available: Flow<Boolean> = flowOf(true)
        override val slotsAvailable: Flow<Boolean> = flowOf(true)
        override suspend fun uiPlaces(placement: String, launcher: String?, machine: String?): List<ExtensionUiPlace> {
            probedManagers += currentCoroutineContext()[RequestManager]?.id
            return places
        }
        override suspend fun renderUi(extension: String, ui: String, context: ExtensionUiContext?, state: String?) = ExtensionView()
        override suspend fun uiAction(extension: String, ui: String, action: String, context: ExtensionUiContext?, state: String?, values: Map<String, String>?) = ExtensionUiResult()
        override suspend fun extensions(): List<HubExtension> = emptyList()
        override suspend fun extension(id: String): ExtensionDetail = error("unused")
        override suspend fun setEnabled(id: String, enabled: Boolean, cascade: Boolean): ExtensionDetail = error("unused")
        override suspend fun setConfig(id: String, config: kotlinx.serialization.json.JsonObject): ExtensionDetail = error("unused")
        override suspend fun setSecret(id: String, name: String, value: String): ExtensionDetail = error("unused")
        override suspend fun clearSecret(id: String, name: String): ExtensionDetail = error("unused")
        override suspend fun markets() = emptyList<persona.core.contracts.api.ExtensionMarket>()
        override suspend fun addMarket(spec: String, token: String?) = error("unused")
        override suspend fun removeMarket(id: String) = Unit
        override suspend fun refreshMarket(id: String) = error("unused")
        override suspend fun setMarketToken(id: String, token: String) = error("unused")
        override suspend fun catalog(query: String, market: String?, refresh: Boolean) = error("unused")
        override suspend fun previewFromMarket(market: String, extension: String): ExtensionPreview = error("unused")
        override suspend fun install(preview: ExtensionPreview): ExtensionDetail = error("unused")
        override suspend fun upgrade(id: String, preview: ExtensionPreview): ExtensionDetail = error("unused")
        override suspend fun uninstall(id: String, keepData: Boolean, cascade: Boolean, members: Boolean): persona.core.contracts.api.ExtensionRemoval = error("unused")
    }

    @Test fun modeResolverCoversExtensionHomeOffStateAndLegacyFallback() {
        assertEquals(
            HealthEntryRouteMode.ExtensionHome,
            HealthEntryModeResolver.resolve(
                HealthEntryModeInput(
                    demo = false,
                    connected = true,
                    features = setOf("modules", "extension_ui_slots"),
                    builtinHealthActive = false,
                    hasExtensionHome = true,
                    extensionSlotsReady = true,
                ),
            ),
        )
        assertEquals(
            HealthEntryRouteMode.Legacy,
            HealthEntryModeResolver.resolve(
                HealthEntryModeInput(
                    demo = false,
                    connected = true,
                    features = setOf("modules", "module.health", "extension_ui_slots"),
                    builtinHealthActive = true,
                    hasExtensionHome = false,
                    extensionSlotsReady = true,
                ),
            ),
        )
        assertEquals(
            HealthEntryRouteMode.ReadOnlyHistory,
            HealthEntryModeResolver.resolve(
                HealthEntryModeInput(
                    demo = false,
                    connected = true,
                    features = setOf("modules"),
                    builtinHealthActive = false,
                    hasExtensionHome = false,
                    extensionSlotsReady = false,
                ),
            ),
        )
        assertFalse(
            HealthEntryModeResolver.hasHealthExtensionHomeSlot(
                listOf(ExtensionUiPlace(extension = "health", id = "home", placement = "nav_page", manager = "work")),
                defaultManagerId = "assistant",
            ),
        )
        assertTrue(
            HealthEntryModeResolver.hasHealthExtensionHomeSlot(
                listOf(ExtensionUiPlace(extension = "health", id = "home", placement = "nav_page", manager = null)),
                defaultManagerId = "assistant",
            ),
        )
    }

    @Test fun sidebarKeepsHealthEntryVisibleWhenModuleDisabledOrDisconnected() {
        val hub = FakeHub(emptyList())
        val triggered = mutableListOf<AssistantSidebarAction>()
        rule.setContent {
            val scope = rememberCoroutineScope()
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalHubFeatures provides setOf("modules")) {
                    AssistantSidebarContent(
                        snapshot = hub.assistant.value,
                        repository = hub,
                        active = null,
                        operationScope = scope,
                        demo = false,
                        onOpen = {},
                        onAction = { triggered += it },
                        onSettings = {},
                        onInbox = {},
                        onKnowledge = {},
                        onTodos = null,
                        todoCount = 0,
                        showTodos = false,
                        inboxCount = 0,
                        settingsCount = 0,
                        settingsDot = false,
                        settingsBadge = null,
                        pages = emptyList(),
                        onPage = {},
                        onRetired = {},
                        management = null,
                        hubConnected = false,
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("sidebar-more-item-health").assertExists().performClick()
        rule.waitForIdle()
        assertEquals(listOf(AssistantSidebarAction.Health), triggered)
    }

    @Test fun disabledHealthModuleKeepsHistoryChatsAndPermanentReadOnlyRecordsAndExportAccessible() {
        // Even with a secondary assistant selected in the sidebar, Health history must query default Manager (manager = null).
        AssistantManagerChoice.choose("hub", "work", "work")
        val hub = FakeHub(
            listOf(
                Session(
                    machineId = "mac",
                    sessionId = "h-saved",
                    title = "Sleep check-in",
                    updatedAt = "2026-12-24T08:00:00Z",
                    assistant = true,
                    space = AssistantSpace.HEALTH,
                ),
            ),
        )
        val historyApi = FakeHistoryApi()
        val exported = mutableListOf<HealthHistoryExportResult>()
        val sidebar = AssistantSidebarHost()
        val navigator = RecordingNavigator()

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantSidebarHost provides sidebar,
                    // `modules` present without `module.health` => Health module is disabled / uninstalled-retained.
                    LocalHubFeatures provides setOf("modules"),
                    LocalHealthReadOnlyHistoryApi provides historyApi,
                    LocalHealthHistoryExportSaver provides { exported += it },
                ) {
                    AssistantScreen(
                        navigator = navigator,
                        repository = hub,
                        messageSender = hub,
                        startConversation = hub::startConversation,
                        composerService = null,
                        mainConversationSender = hub,
                        connection = ConnectionState.Online,
                        assistantChatContent = { key, _ -> Text("chat:${key.sessionId}") },
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.runOnIdle { sidebar.action = AssistantSidebarAction.Health }
        rule.waitForIdle()

        // 1. Off-state banner, historical chat, disabled composer, and permanent intake records all show.
        rule.waitUntil(5_000) { rule.onAllNodesWithTag("health-readonly-banner").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithText("Sleep check-in").assertExists()
        // Composer is disabled in off-state read-only mode (no editable SetText action).
        rule.onAllNodes(hasSetTextAction()).assertCountEquals(0)
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Morning glass").fetchSemanticsNodes().isNotEmpty() }
        assertNull(historyApi.readQueries.first().second.manager)

        // 2. Pagination loads the next page.
        rule.onNodeWithTag("health-space-body").performScrollToNode(androidx.compose.ui.test.hasTestTag("health-records-load-more"))
        rule.onNodeWithTag("health-records-load-more").performClick()
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Lunch refill").fetchSemanticsNodes().isNotEmpty() }
        assertEquals("1", historyApi.readQueries.last().second.after)

        // 3. Switching datasets loads Strength and Samples.
        rule.onNodeWithTag("health-space-body").performScrollToNode(androidx.compose.ui.test.hasTestTag("health-records-dataset-tabs"))
        rule.onNodeWithText("Strength").performClick()
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Bench Press").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithText("Samples").performClick()
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Heart rate").fetchSemanticsNodes().isNotEmpty() }

        // 4. Exporting triggers the permanent NDJSON export route for the active dataset.
        rule.onNodeWithTag("health-records-export").performClick()
        rule.waitUntil(5_000) { exported.isNotEmpty() }
        assertEquals(HealthHistoryDataset.Samples, exported.single().dataset)
        assertEquals("health-samples-history.ndjson", exported.single().filename)
        assertNull(historyApi.exportQueries.single().second.manager)

        // 5. Historical Health conversation remains clickable and opens in read-only mode.
        rule.onNodeWithTag("health-space-body").performScrollToNode(androidx.compose.ui.test.hasText("Sleep check-in"))
        rule.onNodeWithText("Sleep check-in").performClick()
        rule.waitUntil(5_000) { rule.onAllNodesWithText("chat:h-saved").fetchSemanticsNodes().isNotEmpty() }
    }

    @Test fun healthEntrySwitchesToExtensionHomeOnMigratedManagerAndFallsBackOnOlderManager() {
        val hub = FakeHub(emptyList())
        val migratedExtensions = FakeExtensions(
            listOf(ExtensionUiPlace(extension = "health", id = "home", title = "Health", placement = "nav_page")),
        )
        val navigator = RecordingNavigator()
        val sidebar = AssistantSidebarHost()

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantSidebarHost provides sidebar,
                    LocalHubFeatures provides setOf("modules", "extension_ui_slots"),
                    LocalHealthExtensionManagement provides migratedExtensions,
                ) {
                    AssistantScreen(
                        navigator = navigator,
                        repository = hub,
                        messageSender = hub,
                        startConversation = hub::startConversation,
                        composerService = null,
                        mainConversationSender = hub,
                        connection = ConnectionState.Online,
                        assistantChatContent = { key, _ -> Text("chat:${key.sessionId}") },
                    )
                }
            }
        }
        rule.waitUntil(5_000) { migratedExtensions.probedManagers.isNotEmpty() }
        assertEquals("", migratedExtensions.probedManagers.first())

        rule.runOnIdle { sidebar.action = AssistantSidebarAction.Health }
        rule.waitForIdle()
        assertEquals(
            listOf(ExtensionUiRoute(extensionId = "health", uiId = "home", title = "Health", manager = null)),
            navigator.navigated,
        )
        // Underlying HealthSpaceBody stays mounted with an explicit extension-home switcher card.
        rule.onNodeWithTag("health-extension-home-card").assertExists()
    }

    @Test fun olderManagerWithoutHealthExtensionSlotFallsBackAutomaticallyToLegacyHealthHome() {
        val hub = FakeHub(emptyList())
        val legacyExtensions = FakeExtensions(emptyList())
        val navigator = RecordingNavigator()
        val sidebar = AssistantSidebarHost()

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(
                    LocalAssistantSidebarHost provides sidebar,
                    LocalHubFeatures provides setOf("modules", "module.health", "extension_ui_slots"),
                    LocalHealthExtensionManagement provides legacyExtensions,
                ) {
                    AssistantScreen(
                        navigator = navigator,
                        repository = hub,
                        messageSender = hub,
                        startConversation = hub::startConversation,
                        composerService = null,
                        mainConversationSender = hub,
                        connection = ConnectionState.Online,
                        assistantChatContent = { key, _ -> Text("chat:${key.sessionId}") },
                    )
                }
            }
        }
        rule.waitUntil(5_000) { legacyExtensions.probedManagers.isNotEmpty() }
        rule.runOnIdle { sidebar.action = AssistantSidebarAction.Health }
        rule.waitForIdle()

        assertTrue("Older Manager must not push ExtensionUiRoute(health/home)", navigator.navigated.isEmpty())
        rule.onNodeWithText("Ask about your health").assertExists()
        rule.onAllNodesWithTag("health-extension-home-card").assertCountEquals(0)
        rule.onAllNodesWithTag("health-readonly-banner").assertCountEquals(0)
    }
}
