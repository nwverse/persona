package persona.feature.settings

import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performTextReplacement
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.api.AppUpdate
import persona.core.contracts.api.AppUpdates
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.NavigationSyncStatus
import persona.core.contracts.api.PairingRequest
import persona.core.contracts.api.PairingService
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.icons.PersonaIcons
import persona.core.navigation.SettingsPage

// Robolectric's own screen size: under custom w/h qualifiers a Compose dialog with a text field never idles.
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-xhdpi")
class SidebarPagesSettingsPageTest {
    @get:Rule val rule = createComposeRule()

    private class FakeStore(
        initial: SidebarNavigationState = SidebarNavigationState(syncStatus = NavigationSyncStatus.Synced),
    ) : SidebarNavigationStore {
        private val mutable = MutableStateFlow(initial)
        override val state: StateFlow<SidebarNavigationState> = mutable.asStateFlow()
        val updates = mutableListOf<SidebarPrefs>()
        var refreshes = 0
        override suspend fun refresh() { refreshes++ }
        override suspend fun update(prefs: SidebarPrefs): Boolean {
            updates += prefs
            mutable.value = mutable.value.copy(prefs = prefs)
            return true
        }
        override fun clearError() {
            mutable.value = mutable.value.copy(errorMessage = null)
        }
    }

    private fun samplePages() = listOf(
        SidebarOrganizerPage("inbox", "Inbox", PersonaIcons.inbox),
        SidebarOrganizerPage("todos", "To-dos", PersonaIcons.todo),
        SidebarOrganizerPage("routines", "Scheduled tasks", PersonaIcons.schedule),
        SidebarOrganizerPage("settings", "Settings", PersonaIcons.settings, locked = true),
    )

    @Test fun reorderToggleGroupCreateAndResetPersistThroughStore() {
        val store = FakeStore()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = samplePages(), onBack = {})
            }
        }
        rule.waitForIdle()
        assertEquals(1, store.refreshes)

        // Settings switch is locked and disabled.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-settings"))
        rule.onNodeWithText("Always in the sidebar").assertExists()
        rule.onNodeWithTag("sidebar-organizer-toggle-settings").assertIsNotEnabled()

        // Toggle routines off -> moves under More.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-routines"))
        rule.onNodeWithTag("sidebar-organizer-toggle-routines").performClick()
        rule.waitForIdle()
        assertEquals(listOf("routines"), store.state.value.prefs.hidden)
        rule.onNodeWithText("Under More").assertExists()

        // Move To-dos up -> swaps with Inbox.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-todos"))
        rule.onNodeWithTag("sidebar-organizer-up-todos").performClick()
        rule.waitForIdle()
        assertEquals(listOf("todos", "inbox", "routines", "settings"), store.state.value.prefs.order)

        // Create a custom group.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-new-group"))
        rule.onNodeWithTag("sidebar-organizer-new-group").performClick()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("sidebar-organizer-group-name-input")))
            .performTextReplacement("Work")
        rule.onNodeWithText("Save").performClick()
        rule.waitForIdle()
        assertTrue(store.state.value.prefs.groups.any { it.id.startsWith("u:") && it.title == "Work" })
        rule.onNodeWithText("Work").assertExists()

        // Reset restores defaults.
        rule.onNodeWithTag("sidebar-organizer-reset").performClick()
        rule.waitForIdle()
        assertEquals(SidebarPrefs.Empty, store.state.value.prefs)
    }

    @Test fun readOnlyDeviceShowsNoticeAndDisablesEdits() {
        val store = FakeStore(
            SidebarNavigationState(
                prefs = SidebarPrefs(hidden = listOf("routines")),
                syncStatus = NavigationSyncStatus.ReadOnly,
            ),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = samplePages(), onBack = {})
            }
        }
        rule.onNodeWithTag("sidebar-organizer-readonly").assertExists()
        rule.onNodeWithText("Read-only device").assertExists()
        rule.onNodeWithTag("sidebar-organizer-toggle-inbox").assertIsNotEnabled()
        rule.onAllNodesWithTag("sidebar-organizer-reset").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-organizer-new-group").assertCountEquals(0)
    }

    @Test fun localOnlyHubShowsLocalOnlyCaption() {
        val store = FakeStore(SidebarNavigationState(syncStatus = NavigationSyncStatus.LocalOnly))
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = samplePages(), onBack = {})
            }
        }
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-sync-note"))
        rule.onNodeWithText("Saved on this device only. Update your Hub to sync across devices.").assertExists()
    }

    @Test fun settingsHomeShowsOrganizeSidebarEntryAndOpensIt() {
        val store = FakeStore()
        val opened = mutableListOf<SettingsPage>()
        val services = SettingsServices(
            pairing = object : PairingService {
                override val isPaired = MutableStateFlow(true)
                override suspend fun pair(request: PairingRequest) = Unit
                override suspend fun unpair() = Unit
            },
            connection = object : HubConnection {
                override val state = MutableStateFlow(ConnectionState.Online)
                override val events = MutableSharedFlow<ServerEvent>()
                override fun reconnect() = Unit
                override fun send(message: JsonObject) = false
            },
            sessions = object : SessionsRepository {
                override val machines = MutableStateFlow(emptyList<Machine>())
                override val sessions = MutableStateFlow(emptyList<Session>())
                override suspend fun refresh() = Unit
            },
            updates = object : AppUpdates { override suspend fun check(): AppUpdate? = null },
            sidebarNavigation = store,
            sidebarOrganizerPages = samplePages(),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SettingsHomePage(
                    services = services, query = "sidebar", onQuery = {},
                    extensionsAvailable = false, inboxSources = false, extensionSummary = null,
                    channelsAvailable = false, channelList = null, knowledgeSelectionAvailable = false,
                    connection = ConnectionState.Online, translationValue = null, hubUpdateStatus = null, updateValue = null,
                    selected = null, onOpen = { opened += it }, onNavigate = null, onClose = null,
                    onDemo = null, onExitDemo = null, footer = {},
                )
            }
        }
        rule.onNodeWithText("Organize sidebar").assertExists().performClick()
        assertEquals(listOf(SettingsPage.SidebarPages), opened)
    }
}
