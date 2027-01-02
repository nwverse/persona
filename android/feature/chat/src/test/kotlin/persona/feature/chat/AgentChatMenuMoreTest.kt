package persona.feature.chat

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionTodo
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.SessionLinkLookup
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JAction
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.SideRollup
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion

/**
 * Verifies single-Agent chat header menu folding into More (DESIGN_SYSTEM.md §3.4, #13396):
 * - Top level has at most 7 items: frequent actions (Interrupt, Rename), More, and one destructive action last.
 * - Share conversation is first in More, and every other action (including Developer submenu) stays reachable.
 * - Persona (assistant = true) conversation menus remain untouched.
 * - Existing user HeaderAction and HeaderOverflow placement choices are preserved.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class AgentChatMenuMoreTest {
    @get:Rule val rule = createComposeRule()

    private val machine = Machine("mac-demo", "Workstation", online = true)

    private fun richAgentSession(
        status: String = "working",
        state: String = "working",
        assistant: Boolean = false,
        canClose: Boolean = true,
        canRename: Boolean = true,
    ) = Session(
        machineId = "mac-demo",
        sessionId = "sess-1",
        title = "Refactor sync layer",
        cwd = "/workspace/demo",
        status = status,
        state = state,
        paneId = "w1:p1",
        agent = "claude",
        assistant = assistant,
        spaceKind = "herdr",
        todo = SessionTodo(id = "todo-1", title = "Release checklist"),
        capabilities = SessionCapabilities(
            read = true,
            send = true,
            attach = true,
            interrupt = true,
            rename = canRename,
            close = canClose,
            terminal = true,
        ),
    )

    private val stubActions = object : ChatActions {
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun lookupLink(session: Session) = SessionLinkLookup(session)
    }

    private fun dialogActionLabels(sheetTitle: String): List<String> {
        rule.waitForIdle()
        val subtitles = setOf("Wait for the current turn to finish", "A side session needs you")
        return rule.onAllNodes(hasAnyAncestor(isDialog()), useUnmergedTree = false)
            .fetchSemanticsNodes()
            .mapNotNull { node ->
                node.config.getOrNull(SemanticsProperties.Text)?.firstOrNull()?.text
            }
            .filter { it.isNotBlank() && it != sheetTitle && it !in subtitles }
    }

    @Test fun singleAgentChatMenuCapsTopLevelOrdersFrequentItemsAndPutsShareFirstInMore() {
        var filesOpened = 0
        var todoOpened: String? = null
        var terminalOpened = 0
        var detailsOpened = 0
        val menuOpen = mutableStateOf(false)
        val session = richAgentSession()

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                val scope = rememberCoroutineScope()
                val resources = LocalResources.current
                val chrome = remember { ChatChromeState(resources, stubActions, scope, {}, {}) }
                ChatHeader(
                    session = session,
                    machine = machine,
                    sessions = listOf(session),
                    state = chrome,
                    connection = ConnectionState.Online,
                    readOnly = false,
                    onBack = {},
                    onOpenSession = {},
                    onConnectionDetails = {},
                    onOverlay = {},
                    onFiles = { filesOpened++ },
                    onGit = {},
                    onSearch = {},
                    onDetails = { detailsOpened++ },
                    onBackgroundTasks = {},
                    onOpenTodo = { todoOpened = it },
                    agentShares = { ShareModelApi() },
                    onTerminal = { terminalOpened++ },
                    sideRollup = SideRollup(count = 2, needsYou = true),
                    onOpenSide = {},
                    onForkSession = {},
                    menuOpen = menuOpen,
                )
            }
        }

        rule.onNodeWithContentDescription("More actions").performClick()
        val topLabels = dialogActionLabels("Session actions")
        assertTrue("Top-level menu must have at most 7 items, got ${topLabels.size}: $topLabels", topLabels.size <= 7)
        assertEquals(listOf("Interrupt", "Rename", "More", "Close agent"), topLabels)
        rule.onNodeWithText("Share conversation").assertDoesNotExist()
        rule.onNodeWithText("Files").assertDoesNotExist()

        // Tap More -> Share conversation must be first, and every other action reachable.
        rule.onNodeWithText("More").performClick()
        val moreLabels = dialogActionLabels("More")
        assertEquals("Share conversation must be first in More: $moreLabels", "Share conversation", moreLabels.first())
        for (expected in listOf(
            "Share conversation",
            "To-do · Release checklist",
            "Terminal",
            "Search",
            "Files",
            "Git",
            "Background tasks",
            "Session overview",
            "0 peers",
            "Side sessions (2)",
            "Branch to new chat",
            "Mute notifications",
            "Developer",
        )) {
            assertTrue("Expected '$expected' in More: $moreLabels", expected in moreLabels)
        }
        assertFalse("Interrupt must not duplicate in More", "Interrupt" in moreLabels)
        assertFalse("Rename must not duplicate in More", "Rename" in moreLabels)
        assertFalse("Close agent must not duplicate in More", "Close agent" in moreLabels)

        // Verify actions inside More execute cleanly.
        rule.onNodeWithText("Files").performClick()
        rule.waitForIdle()
        assertEquals(1, filesOpened)

        // Reopen -> More -> Developer submenu still works.
        rule.onNodeWithContentDescription("More actions").performClick()
        rule.onNodeWithText("More").performClick()
        rule.onNodeWithText("Developer").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Session details").performClick()
        rule.waitForIdle()
        assertEquals(1, detailsOpened)

        // Reopen -> More -> To-do and Terminal actions work.
        rule.onNodeWithContentDescription("More actions").performClick()
        rule.onNodeWithText("More").performClick()
        rule.onNodeWithText("To-do · Release checklist").performClick()
        rule.waitForIdle()
        assertEquals("todo-1", todoOpened)

        rule.onNodeWithContentDescription("More actions").performClick()
        rule.onNodeWithText("More").performClick()
        rule.onNodeWithText("Terminal").performClick()
        rule.waitForIdle()
        assertEquals(1, terminalOpened)
    }

    @Test fun stoppedAgentChatUsesDeleteChatAsLastDestructiveAction() {
        val stopped = richAgentSession(status = "offline", state = "offline", canClose = false)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                val scope = rememberCoroutineScope()
                val resources = LocalResources.current
                val chrome = remember { ChatChromeState(resources, stubActions, scope, {}, {}) }
                ChatHeader(
                    session = stopped,
                    machine = machine,
                    sessions = listOf(stopped),
                    state = chrome,
                    connection = ConnectionState.Online,
                    readOnly = false,
                    onBack = {},
                    onOpenSession = {},
                    onConnectionDetails = {},
                    onOverlay = {},
                    onFiles = {},
                    agentShares = { ShareModelApi() },
                )
            }
        }
        rule.onNodeWithContentDescription("More actions").performClick()
        val topLabels = dialogActionLabels("Session actions")
        assertTrue("Expected <= 7 top items: $topLabels", topLabels.size <= 7)
        assertEquals("Delete chat", topLabels.last())
        assertTrue("More" in topLabels)
        rule.onNodeWithText("More").performClick()
        val moreLabels = dialogActionLabels("More")
        assertEquals("Share conversation", moreLabels.first())
        assertFalse("Delete chat must not duplicate in More", "Delete chat" in moreLabels)
    }

    @Test fun personaAssistantChatMenuRemainsUnchanged() {
        val assistant = richAgentSession(assistant = true, status = "idle", state = "idle")
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                val scope = rememberCoroutineScope()
                val resources = LocalResources.current
                val chrome = remember { ChatChromeState(resources, stubActions, scope, {}, {}) }
                ChatHeader(
                    session = assistant,
                    machine = machine,
                    sessions = listOf(assistant),
                    state = chrome,
                    connection = ConnectionState.Online,
                    readOnly = false,
                    onBack = {},
                    onOpenSession = {},
                    onConnectionDetails = {},
                    onOverlay = {},
                    onFiles = {},
                    onGit = {},
                    agentShares = { ShareModelApi() },
                )
            }
        }
        rule.onNodeWithContentDescription("More actions").performClick()
        val labels = dialogActionLabels("Session actions")
        assertEquals("Persona chat must keep Share first without More folding", "Share conversation", labels.first())
        assertTrue("Git" in labels)
        assertTrue("Developer" in labels)
        assertFalse("Persona chat must not gain a nested More row", "More" in labels)
    }

    @Test fun chatMenuPreservesUserHeaderAndOverflowPlacementsWithoutExceedingSeven() {
        val host = UIPlacementBinding(hosts = listOf("android"))
        val headerBaseline = UIPlacementBucket(
            UIPlacementScope("global"),
            conversationHeader.id,
            ConversationHeaderAction.entries.map { UIPlacementEntry(it.id, host, it.defaultVisibility) },
        )
        val overflowBaseline = UIPlacementBucket(
            UIPlacementScope("global"),
            SecondaryPlacementRegion.HeaderOverflow.region.id,
            SecondaryPlacementRegion.HeaderOverflow.actions.map { UIPlacementEntry(it.id, host, it.defaultVisibility) },
        )
        val overrides = listOf(
            UIPlacementBucket(
                UIPlacementScope("android:compact"),
                conversationHeader.id,
                listOf(
                    UIPlacementEntry(ConversationHeaderAction.Share.id, visibility = UIPlacementVisibility.Pinned),
                    UIPlacementEntry(ConversationHeaderAction.Rename.id, visibility = UIPlacementVisibility.Hidden),
                ),
            ),
            UIPlacementBucket(
                UIPlacementScope("android:compact"),
                SecondaryPlacementRegion.HeaderOverflow.region.id,
                listOf(
                    UIPlacementEntry(SecondaryAction.ForkSession.id, visibility = UIPlacementVisibility.Pinned),
                    UIPlacementEntry(SecondaryAction.OverflowTodo.id, visibility = UIPlacementVisibility.Pinned),
                    UIPlacementEntry(SecondaryAction.SideSessionsMenu.id, visibility = UIPlacementVisibility.Pinned),
                    UIPlacementEntry(SecondaryAction.Peers.id, visibility = UIPlacementVisibility.Pinned),
                    UIPlacementEntry(SecondaryAction.AttachLive.id, visibility = UIPlacementVisibility.Pinned),
                    UIPlacementEntry(SecondaryAction.ResumeTerminal.id, visibility = UIPlacementVisibility.Hidden),
                ),
            ),
        )
        val placements = MutableStateFlow(
            UIPlacementEditorState(
                UIPlacementSnapshot(
                    UIPlacementLayout(baseline = listOf(headerBaseline, overflowBaseline), overrides = overrides),
                    UIPlacementRecommendation("layout", listOf(headerBaseline, overflowBaseline)),
                ),
                UIPlacementAccess.Ready,
            ),
        )
        val session = richAgentSession()

        rule.setContent {
            CompositionLocalProvider(LocalUIPlacementState provides placements) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    val scope = rememberCoroutineScope()
                    val resources = LocalResources.current
                    val chrome = remember { ChatChromeState(resources, stubActions, scope, {}, {}) }
                    ChatHeader(
                        session = session,
                        machine = machine,
                        sessions = listOf(session),
                        state = chrome,
                        connection = ConnectionState.Online,
                        readOnly = false,
                        onBack = {},
                        onOpenSession = {},
                        onConnectionDetails = {},
                        onOverlay = {},
                        onFiles = {},
                        onGit = {},
                        onOpenTodo = {},
                        agentShares = { ShareModelApi() },
                        onTerminal = {},
                        sideRollup = SideRollup(count = 2, needsYou = false),
                        onOpenSide = {},
                        onForkSession = {},
                    )
                }
            }
        }

        // Share is pinned to the top bar, not inside More.
        rule.onNodeWithContentDescription("Share conversation").assertExists()

        rule.onNodeWithContentDescription("More actions").performClick()
        val topLabels = dialogActionLabels("Session actions")
        assertTrue("Top-level menu must never exceed 7 items even with many pinned overrides: $topLabels", topLabels.size <= 7)
        assertFalse("Hidden Rename must stay hidden", "Rename" in topLabels)
        assertTrue("Interrupt stays on top", "Interrupt" in topLabels)
        assertTrue("More stays on top", "More" in topLabels)
        assertEquals("Close agent stays last", "Close agent", topLabels.last())
        assertTrue("Explicitly pinned overflow item promotes into spare top slot", "To-do · Release checklist" in topLabels)

        rule.onNodeWithText("More").performClick()
        val moreLabels = dialogActionLabels("More")
        assertFalse("Pinned Share must not duplicate in More", "Share conversation" in moreLabels)
        assertFalse("Hidden Rename must not appear in More", "Rename" in moreLabels)
        // Top-level promoted items must not duplicate in More, while overflow pinned items remain reachable.
        for (promoted in topLabels - setOf("More")) {
            assertFalse("'$promoted' must not duplicate in More", promoted in moreLabels)
        }
        assertTrue("Files remains reachable in More", "Files" in moreLabels)
        assertTrue("Branch to new chat remains reachable (top or More)", "Branch to new chat" in topLabels || "Branch to new chat" in moreLabels)
    }

    @Test fun personaChatActionsSheetDrawsNoExtraDividerForSeparatorBefore() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                ChatActionsSheet(
                    title = "Session actions",
                    onDismiss = {},
                    agentMenu = null,
                    actions = listOf(
                        JAction("First action") {},
                        JAction("Module action", separatorBefore = true) {},
                    ),
                )
            }
        }
        rule.waitForIdle()
        val firstBounds = rule.onNodeWithText("First action").fetchSemanticsNode().boundsInRoot
        val secondBounds = rule.onNodeWithText("Module action").fetchSemanticsNode().boundsInRoot
        assertEquals(
            "Persona ChatActionsSheet (agentMenu = null) must draw zero extra divider pixels for separatorBefore",
            0f,
            secondBounds.top - firstBounds.bottom,
            0.5f,
        )
    }

    @Test fun singleAgentChatSheetResetsMoreStateWhenMoreBecomesEmpty() {
        var menu by mutableStateOf(true)
        var moreMenu by mutableStateOf(false)
        var moreEmpty by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                if (menu || moreMenu) {
                    val config = AgentChatMenuConfig(
                        moreTitle = "More",
                        showMoreSheet = moreMenu,
                        onExpand = { moreMenu = true },
                        shareLabel = "Share conversation",
                        interruptLabel = "Interrupt",
                        renameLabel = "Rename",
                        closeLabel = "Close agent",
                        deleteLabel = "Delete chat",
                    )
                    ChatActionsSheet(
                        title = if (moreMenu) "More" else "Session actions",
                        onDismiss = { menu = false; moreMenu = false },
                        agentMenu = config,
                        actions = buildList {
                            add(JAction("Interrupt") {})
                            if (!moreEmpty) add(JAction("Share conversation") {})
                            add(JAction("Close agent", destructive = true) {})
                        },
                    )
                }
            }
        }
        rule.onNodeWithText("More").performClick()
        rule.onNodeWithText("Share conversation").assertExists()

        // More empties while open -> sheet must dismiss and reset moreMenu so reopening shows top level.
        rule.runOnIdle { moreEmpty = true }
        rule.waitForIdle()
        assertFalse("moreMenu must reset when More becomes empty", moreMenu)

        rule.runOnIdle { menu = true }
        rule.waitForIdle()
        rule.onNodeWithText("Interrupt").assertExists()
    }
}
