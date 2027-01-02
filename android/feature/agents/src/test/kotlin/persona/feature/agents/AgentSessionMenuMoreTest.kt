package persona.feature.agents

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.LoopInfo
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionTodo
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementResolvedBucket
import persona.core.contracts.generated.UIPlacementResolvedEntry
import persona.core.contracts.generated.UIPlacementResolvedSource
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentSession
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.feature.chat.AGENT_MENU_TOP_LIMIT
import persona.feature.chat.AgentMenuPartition

/**
 * Verifies single-Agent row menu folding into More (DESIGN_SYSTEM.md §3.4, #13396):
 * - Top level has at most 7 items, keeping frequent actions in canonical order, More, and one destructive item last.
 * - Share conversation is first in More, and every non-top action stays reachable with working callbacks.
 * - No action is lost or duplicated across all session states.
 * - Existing user AgentRow placement choices (hide, pin, explicit reorder) are preserved.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class AgentSessionMenuMoreTest {
    @get:Rule val rule = createComposeRule()

    private fun richSession(
        status: String = "working",
        state: String = "working",
        canClose: Boolean = true,
        canRename: Boolean = true,
        withLoop: Boolean = true,
        withTodo: Boolean = true,
    ) = Session(
        machineId = "mac-demo",
        sessionId = "sess-1",
        title = "Refactor sync layer",
        cwd = "/workspace/demo",
        status = status,
        state = state,
        paneId = "w1:p1",
        agent = "claude",
        spaceKind = "herdr",
        todo = if (withTodo) SessionTodo(id = "todo-1", title = "Release checklist") else null,
        loop = if (withLoop) LoopInfo(intervalSeconds = 300) else null,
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

    private fun sheetLabels(title: String): List<String> {
        rule.waitForIdle()
        val subtitles = setOf("Wait for the current turn to finish")
        return rule.onAllNodes(hasAnyAncestor(isDialog()), useUnmergedTree = false)
            .fetchSemanticsNodes()
            .mapNotNull { it.config.getOrNull(SemanticsProperties.Text)?.firstOrNull()?.text }
            .filter { it.isNotBlank() && it != title && it !in subtitles }
    }

    @Test fun slotRowLongPressCapsTopLevelAndOpensMoreWithShareFirst() {
        val row = AgentSession(richSession())
        var shareClicks = 0
        var handoffClicks = 0
        var openClicks = 0
        var interruptClicks = 0
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                SlotRow(
                    row = row,
                    machine = "Workstation",
                    metadata = AgentRowMetadata(),
                    now = Instant.parse("2026-12-01T10:00:00Z"),
                    compact = false,
                    pinned = false,
                    muted = false,
                    depth = 0,
                    position = GroupPosition.Single,
                    located = false,
                    onOpen = { openClicks++ },
                    menuItems = null,
                    menuLayout = {
                        AgentSessionMenuItems(
                            row = row,
                            pinned = false,
                            muted = false,
                            busy = false,
                            onOpen = { openClicks++ },
                            onPin = {},
                            onMute = {},
                            onRead = {},
                            onRename = {},
                            onStopLoop = {},
                            onHandoff = { handoffClicks++ },
                            onClose = {},
                            onAttach = {},
                            onShare = { shareClicks++ },
                            onFork = {},
                            onInterrupt = { interruptClicks++ },
                            onLinkTodo = {},
                            onUnlinkTodo = {},
                            onDelete = {},
                            archive = JAction("Archive session") {},
                        )
                    },
                )
            }
        }

        rule.onNodeWithText("Refactor sync layer").performTouchInput { longClick() }
        val topLabels = sheetLabels("Refactor sync layer")
        assertTrue("Top-level row menu must have at most 7 items, got ${topLabels.size}: $topLabels", topLabels.size <= AGENT_MENU_TOP_LIMIT)
        assertEquals(listOf("Interrupt", "Rename", "Pin", "More", "Close agent"), topLabels)

        // Tap Interrupt directly from top level.
        rule.onNodeWithText("Interrupt").performClick()
        rule.waitForIdle()
        assertEquals(1, interruptClicks)

        // Reopen -> tap More -> Share conversation is first and every remaining action is reachable.
        rule.onNodeWithText("Refactor sync layer").performTouchInput { longClick() }
        rule.onNodeWithText("More").performClick()
        val moreLabels = sheetLabels("More")
        assertEquals("Share conversation must be first in More: $moreLabels", "Share conversation", moreLabels.first())
        for (expected in listOf(
            "Share conversation",
            "Mute",
            "Move to another to-do…",
            "Unlink from to-do",
            "Join live",
            "Branch to new chat",
            "Stop loop",
            "Hand to Persona",
            "Copy resume command",
            "Copy directory",
            "Open session",
            "Archive session",
        )) {
            assertTrue("Expected '$expected' in More: $moreLabels", expected in moreLabels)
        }
        rule.onNodeWithText("Share conversation").performClick()
        rule.waitForIdle()
        assertEquals(1, shareClicks)

        rule.onNodeWithText("Refactor sync layer").performTouchInput { longClick() }
        rule.onNodeWithText("More").performClick()
        rule.onNodeWithText("Hand to Persona").performClick()
        rule.waitForIdle()
        assertEquals(1, handoffClicks)
    }

    @Test fun everyStateCombinationStaysWithinSevenTopItemsWithoutLosingOrDuplicatingActions() {
        val layouts = mutableListOf<Triple<String, Set<String>, AgentMenuPartition>>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                for (state in listOf("working", "needs_you", "unread", "idle")) {
                    for (canClose in listOf(true, false)) {
                        for (nested in listOf(false, true)) {
                            val session = richSession(
                                status = if (state == "working") "working" else "idle",
                                state = state,
                                canClose = canClose,
                            )
                            val expected = buildSet {
                                if (state == "working" || state == "needs_you") add("Interrupt")
                                if (state == "unread") add("Mark as read")
                                add("Rename")
                                if (!nested) add("Pin")
                                add("Share conversation")
                                add("Mute")
                                add("Move to another to-do…")
                                add("Unlink from to-do")
                                add("Join live")
                                add("Branch to new chat")
                                add("Stop loop")
                                add("Hand to Persona")
                                add("Copy resume command")
                                add("Copy directory")
                                add("Open session")
                                add("Archive session")
                                if (canClose) add("Close agent")
                                if (session.canDelete) add("Delete chat")
                            }
                            val layout = AgentSessionMenuItems(
                                row = AgentSession(session),
                                pinned = false,
                                muted = false,
                                busy = false,
                                onOpen = {},
                                onPin = {},
                                onMute = {},
                                onRead = {},
                                onRename = {},
                                onStopLoop = {},
                                onHandoff = {},
                                onClose = {},
                                onAttach = {},
                                onShare = {},
                                onFork = {},
                                onInterrupt = {},
                                onLinkTodo = {},
                                onUnlinkTodo = {},
                                onDelete = {},
                                nested = nested,
                                archive = JAction("Archive session") {},
                            )
                            layouts += Triple("$state/close=$canClose/nested=$nested", expected, layout)
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
        assertEquals(16, layouts.size)
        for ((desc, expected, layout) in layouts) {
            assertTrue("$desc exceeded top limit: ${layout.topLevelCount}", layout.topLevelCount <= AGENT_MENU_TOP_LIMIT)
            val allLabels = layout.top.map { it.label } + layout.more.map { it.label } + listOfNotNull(layout.last?.label)
            assertEquals("$desc had duplicate actions: $allLabels", allLabels.size, allLabels.distinct().size)
            assertEquals("$desc lost or added actions", expected, allLabels.toSet())
            assertEquals("$desc must keep Share first in More", "Share conversation", layout.more.first().label)
            if (desc.contains("close=true")) {
                assertEquals("$desc must end with Close agent", "Close agent", layout.last?.label)
                assertFalse("$desc must not duplicate Close agent in More", layout.more.any { it.label == "Close agent" })
                if ("Delete chat" in expected) {
                    val moreLabels = layout.more.map { it.label }
                    assertEquals("$desc must keep Delete chat last in More: $moreLabels", "Delete chat", moreLabels.last())
                    assertTrue(
                        "$desc must place Archive session before Delete chat in More: $moreLabels",
                        moreLabels.indexOf("Archive session") < moreLabels.indexOf("Delete chat"),
                    )
                    assertTrue(
                        "$desc must separate trailing Delete chat in More",
                        layout.more.last().separatorBefore,
                    )
                }
            } else if ("Delete chat" in expected) {
                assertEquals("$desc must fall back to Delete chat last", "Delete chat", layout.last?.label)
            }
        }
    }

    @Test fun unreadRowUsesCanonicalOrderAndNonClosableRowUsesDeleteChatLast() {
        val unreadSession = richSession(status = "idle", state = "unread", canClose = false).copy(
            sourceKind = "runtime",
            paneId = null,
            capabilities = SessionCapabilities(read = true, send = true, interrupt = false, rename = true, close = false),
        )
        var layout = AgentMenuPartition.Empty
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                layout = AgentSessionMenuItems(
                    row = AgentSession(unreadSession),
                    pinned = false,
                    muted = false,
                    busy = false,
                    onOpen = {},
                    onPin = {},
                    onMute = {},
                    onRead = {},
                    onRename = {},
                    onStopLoop = {},
                    onHandoff = {},
                    onClose = {},
                    onShare = {},
                    onDelete = {},
                )
            }
        }
        rule.waitForIdle()
        assertEquals(listOf("Mark as read", "Rename", "Pin"), layout.top.map { it.label })
        assertEquals("Delete chat", layout.last?.label)
        assertEquals("Share conversation", layout.more.first().label)
        assertFalse("Delete chat must not duplicate in More", layout.more.any { it.label == "Delete chat" })
        assertTrue(layout.topLevelCount <= AGENT_MENU_TOP_LIMIT)
    }

    @Test fun agentRowPlacementChoicesHidePinAndReorderArePreservedWithinCap() {
        val regionId = SecondaryPlacementRegion.AgentRow.region.id
        val host = UIPlacementBinding(hosts = listOf("android"))
        val baseline = listOf(
            UIPlacementBucket(
                UIPlacementScope("global"),
                regionId,
                SecondaryPlacementRegion.AgentRow.actions.map { UIPlacementEntry(it.id, host, it.defaultVisibility) },
            ),
        )
        // Pin several secondary items, hide Close (so Delete steps up), and reorder Pin before Rename & Archive before Mute.
        val overrideEntries = listOf(
            UIPlacementEntry(SecondaryAction.AgentClose.id, visibility = UIPlacementVisibility.Hidden),
            UIPlacementEntry(SecondaryAction.AgentMute.id, visibility = UIPlacementVisibility.Pinned),
            UIPlacementEntry(SecondaryAction.AgentCopyFolder.id, visibility = UIPlacementVisibility.Pinned),
            UIPlacementEntry(SecondaryAction.AgentHandOff.id, visibility = UIPlacementVisibility.Pinned),
            UIPlacementEntry(SecondaryAction.AgentFork.id, visibility = UIPlacementVisibility.Pinned),
            UIPlacementEntry(SecondaryAction.AgentAttach.id, visibility = UIPlacementVisibility.Pinned),
        )
        val explicitOrder = listOf(
            SecondaryAction.AgentPin.id,
            SecondaryAction.AgentRename.id,
            SecondaryAction.AgentArchive.id,
            SecondaryAction.AgentCopyResume.id,
        )
        val overrideBucket = UIPlacementBucket(
            scope = UIPlacementScope("android:compact"),
            regionId = regionId,
            entries = overrideEntries,
            order = explicitOrder,
        )
        val resolvedEntries = SecondaryPlacementRegion.AgentRow.actions.map { action ->
            val override = overrideEntries.firstOrNull { it.id == action.id }
            val ordered = action.id in explicitOrder
            UIPlacementResolvedEntry(
                id = action.id,
                visibility = override?.visibility ?: action.defaultVisibility,
                source = when {
                    override != null -> UIPlacementResolvedSource.Override
                    ordered -> UIPlacementResolvedSource.Adopted
                    else -> UIPlacementResolvedSource.Released
                },
            )
        }
        val placements = MutableStateFlow(
            UIPlacementEditorState(
                UIPlacementSnapshot(
                    layout = UIPlacementLayout(baseline = baseline, overrides = listOf(overrideBucket)),
                    recommendation = UIPlacementRecommendation("layout", baseline),
                    resolved = listOf(
                        UIPlacementResolvedBucket(
                            scope = UIPlacementScope("android:compact"),
                            regionId = regionId,
                            entries = resolvedEntries,
                        ),
                    ),
                ),
                UIPlacementAccess.Ready,
            ),
        )
        val session = richSession(status = "idle", state = "working").copy(
            capabilities = SessionCapabilities(read = true, send = true, attach = true, interrupt = true, rename = true, close = true, terminal = true),
        )
        var layout = AgentMenuPartition.Empty
        rule.setContent {
            CompositionLocalProvider(LocalUIPlacementState provides placements) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    layout = AgentSessionMenuItems(
                        row = AgentSession(session),
                        pinned = false,
                        muted = false,
                        busy = false,
                        onOpen = {},
                        onPin = {},
                        onMute = {},
                        onRead = {},
                        onRename = {},
                        onStopLoop = {},
                        onHandoff = {},
                        onClose = {},
                        onAttach = {},
                        onShare = {},
                        onFork = {},
                        onInterrupt = {},
                        onLinkTodo = {},
                        onUnlinkTodo = {},
                        onDelete = {},
                        archive = JAction("Archive session") {},
                    )
                }
            }
        }
        rule.waitForIdle()
        assertTrue("Top level must stay <= 7 even with 5 extra pinned actions: ${layout.top.map { it.label }}", layout.topLevelCount <= AGENT_MENU_TOP_LIMIT)
        val topLabels = layout.top.map { it.label }
        val moreLabels = layout.more.map { it.label }
        // User hid Close -> Delete chat becomes the trailing destructive action.
        assertEquals("Delete chat", layout.last?.label)
        assertFalse("Close agent" in topLabels || "Close agent" in moreLabels)
        // User explicitly reordered Pin before Rename -> preserved on top level!
        assertTrue("Expected Pin before Rename in $topLabels", topLabels.indexOf("Pin") < topLabels.indexOf("Rename"))
        // User explicitly pinned Mute -> promoted into spare top slot (and not duplicated in More).
        assertTrue("Mute" in topLabels)
        assertFalse("Mute" in moreLabels)
        // Overflow pinned actions remain reachable in More (no action lost).
        assertTrue("Hand to Persona" in topLabels || "Hand to Persona" in moreLabels)
        assertTrue("Copy directory" in topLabels || "Copy directory" in moreLabels)
        // User explicitly reordered Archive before Copy resume command -> preserved inside More!
        assertTrue(
            "Expected Archive session before Copy resume command in $moreLabels",
            moreLabels.indexOf("Archive session") < moreLabels.indexOf("Copy resume command"),
        )
    }

    @Test fun stoppedAgentRowPutsShareFirstInMoreAndDeleteLast() {
        val stopped = richSession(status = "offline", state = "offline", canClose = false).copy(
            paneId = null,
            capabilities = SessionCapabilities(read = true),
        )
        var layout = AgentMenuPartition.Empty
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                layout = agentStoppedSessionMenuItems(
                    row = AgentSession(stopped),
                    shareAction = {},
                    hubOnline = true,
                    forkOnline = true,
                    busy = false,
                    takeoverActions = emptyList(),
                    forkAction = {},
                    archiveAction = JAction("Archive session") {},
                    showDelete = true,
                    onOpen = {},
                    onDelete = {},
                )
            }
        }
        rule.waitForIdle()
        assertTrue(layout.topLevelCount <= AGENT_MENU_TOP_LIMIT)
        assertEquals("Delete chat", layout.last?.label)
        assertEquals("Share conversation", layout.more.first().label)
        assertTrue("Open read-only" in layout.more.map { it.label })
        assertTrue("Branch to new chat" in layout.more.map { it.label })
        assertTrue("Archive session" in layout.more.map { it.label })
    }

    @Test fun userExplicitMoveToMoreOverrideMovesFrequentAndDestructiveItemsIntoMore() {
        val regionId = SecondaryPlacementRegion.AgentRow.region.id
        val host = UIPlacementBinding(hosts = listOf("android"))
        val baseline = listOf(
            UIPlacementBucket(
                UIPlacementScope("global"),
                regionId,
                SecondaryPlacementRegion.AgentRow.actions.map { UIPlacementEntry(it.id, host, it.defaultVisibility) },
            ),
        )
        // 1. Local override without server resolved bucket: user explicitly moves Rename to More.
        val localOverride = UIPlacementBucket(
            scope = UIPlacementScope("android:compact"),
            regionId = regionId,
            entries = listOf(UIPlacementEntry(SecondaryAction.AgentRename.id, visibility = UIPlacementVisibility.More)),
        )
        val placements = MutableStateFlow(
            UIPlacementEditorState(
                UIPlacementSnapshot(
                    layout = UIPlacementLayout(baseline = baseline, overrides = listOf(localOverride)),
                    recommendation = UIPlacementRecommendation("layout", baseline),
                ),
                UIPlacementAccess.Ready,
            ),
        )
        val idleSession = richSession(status = "idle", state = "unread", canClose = true)
        var layout = AgentMenuPartition.Empty
        rule.setContent {
            CompositionLocalProvider(LocalUIPlacementState provides placements) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    layout = AgentSessionMenuItems(
                        row = AgentSession(idleSession),
                        pinned = false,
                        muted = false,
                        busy = false,
                        onOpen = {},
                        onPin = {},
                        onMute = {},
                        onRead = {},
                        onRename = {},
                        onStopLoop = {},
                        onHandoff = {},
                        onClose = {},
                        onShare = {},
                        onDelete = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        assertFalse("Explicitly relegated Rename must leave top level: ${layout.top.map { it.label }}", "Rename" in layout.top.map { it.label })
        assertTrue("Explicitly relegated Rename must move into More: ${layout.more.map { it.label }}", "Rename" in layout.more.map { it.label })
        // Non-overridden frequent items stay on top.
        assertTrue("Mark as read" in layout.top.map { it.label })
        assertTrue("Pin" in layout.top.map { it.label })

        // 2. Server-resolved overrides: user moves Pin and Close to More; Adopted/Released entries stay on top.
        val resolvedEntries = SecondaryPlacementRegion.AgentRow.actions.map { action ->
            val overridden = action == SecondaryAction.AgentPin || action == SecondaryAction.AgentClose
            UIPlacementResolvedEntry(
                id = action.id,
                visibility = UIPlacementVisibility.More,
                source = if (overridden) UIPlacementResolvedSource.Override else UIPlacementResolvedSource.Adopted,
            )
        }
        rule.runOnIdle {
            placements.value = UIPlacementEditorState(
                UIPlacementSnapshot(
                    layout = UIPlacementLayout(baseline = baseline),
                    recommendation = UIPlacementRecommendation("layout", baseline),
                    resolved = listOf(
                        UIPlacementResolvedBucket(
                            scope = UIPlacementScope("android:compact"),
                            regionId = regionId,
                            entries = resolvedEntries,
                        ),
                    ),
                ),
                UIPlacementAccess.Ready,
            )
        }
        rule.waitForIdle()
        assertFalse("Explicitly relegated Pin must leave top level", "Pin" in layout.top.map { it.label })
        assertTrue("Explicitly relegated Pin must move into More", "Pin" in layout.more.map { it.label })
        assertEquals("Delete chat steps up as trailing destructive action when Close is moved to More", "Delete chat", layout.last?.label)
        assertTrue("Close agent must remain reachable in More", "Close agent" in layout.more.map { it.label })
        // Adopted (non-override) Rename and Mark as read remain on top.
        assertTrue("Rename" in layout.top.map { it.label })
        assertTrue("Mark as read" in layout.top.map { it.label })
    }

    @Test fun slotRowReopensTopLevelMenuAfterMoreBecomesEmptyWhileOpen() {
        var moreEmpty by mutableStateOf(false)
        val row = AgentSession(richSession(status = "idle", state = "idle"))
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                SlotRow(
                    row = row,
                    machine = "Workstation",
                    metadata = AgentRowMetadata(),
                    now = Instant.parse("2026-12-01T10:00:00Z"),
                    compact = false,
                    pinned = false,
                    muted = false,
                    depth = 0,
                    position = GroupPosition.Single,
                    located = false,
                    onOpen = {},
                    menuItems = null,
                    menuLayout = {
                        AgentMenuPartition(
                            top = listOf(JAction("Top one") {}),
                            more = if (moreEmpty) emptyList() else listOf(JAction("In more") {}),
                        )
                    },
                )
            }
        }
        rule.onNodeWithText("Refactor sync layer").performTouchInput { longClick() }
        rule.onNodeWithText("More").performClick()
        rule.onNodeWithText("In more").assertExists()

        // More empties while open -> sheet must reset its moreMenu state instead of wedging the row menu.
        rule.runOnIdle { moreEmpty = true }
        rule.waitForIdle()
        rule.onNodeWithText("Refactor sync layer").performTouchInput { longClick() }
        rule.waitForIdle()
        rule.onNodeWithText("Top one").assertExists()
    }
}
