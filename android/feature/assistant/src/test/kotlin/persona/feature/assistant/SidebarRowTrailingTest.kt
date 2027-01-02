package persona.feature.assistant

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Session
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.HubChannel
import persona.core.contracts.api.LeaderCounts
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalChannels
import persona.core.designsystem.LocalHomeDrawer
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction

/** The state of a hub that offers [action] hidden, with the user's own [choice] for a compact window over it. */
internal fun sidebarPlacementState(action: SecondaryAction, choice: UIPlacementVisibility): UIPlacementEditorState {
    val offered = UIPlacementBucket(UIPlacementScope("global"), action.surface.region.id, entries = listOf(
        UIPlacementEntry(action.id, UIPlacementBinding(hosts = listOf("web", "android")), UIPlacementVisibility.Hidden),
    ))
    val chosen = offered.copy(scope = UIPlacementScope("android:compact"), entries = listOf(UIPlacementEntry(action.id, visibility = choice)))
    val layout = UIPlacementLayout(revision = UIPlacementRevision("edited"), baseline = listOf(offered), overrides = listOf(chosen))
    return UIPlacementEditorState(UIPlacementSnapshot(layout, UIPlacementRecommendation("current", listOf(offered))), UIPlacementAccess.Ready)
}

/** The user's own choice to show what opened a chat, over the default that hides it. */
internal fun shownOriginMarks() =
    MutableStateFlow(sidebarPlacementState(SecondaryAction.ConversationOriginMark, UIPlacementVisibility.Pinned))

/** What ends a chat's row in the phone drawer, and the room it leaves the title (#50400). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w480dp-h800dp-xhdpi") // wide enough for every drawer width below
class SidebarRowTrailingTest {
    @get:Rule val rule = createComposeRule()

    private val now = Instant.now()

    private fun chat(id: String, title: String, minutes: Long, origin: String? = null, channels: List<String> = emptyList()) = Session(
        machineId = "hub", sessionId = id, title = title, origin = origin, channels = channels, status = "idle",
        updatedAt = now.minusSeconds(minutes * 60 + 5).toString(),
    )

    private val waiting = chat("waiting", "知识大王", 26, origin = "spawned")
    private val deferred = chat("deferred", "周报整理", 31, origin = "spawned")
    private val both = chat("both", "产品研发", 36, origin = "spawned")
    private val idle = chat("idle", "旅行计划", 41, origin = "spawned")
    private val larkAgent = chat("lark", "群里提问", 46, origin = "lark_agent", channels = listOf("feishu"))
    private val own = chat("own", "自己的对话", 51, origin = "user", channels = listOf("feishu"))

    private val groups = ConversationGroups(
        main = chat("main", "主对话", 1),
        directions = listOf(waiting, deferred, both, idle),
        others = listOf(larkAgent, own), recent = listOf(larkAgent, own),
        names = listOf(waiting, deferred, both, idle).associate { it.sessionId to it.title.orEmpty() },
        counts = mapOf(
            "waiting" to LeaderCounts(needsYou = 1),
            "deferred" to LeaderCounts(canWait = 2),
            "both" to LeaderCounts(needsYou = 1, canWait = 2),
        ),
    )

    private val placements = MutableStateFlow(UIPlacementEditorState())
    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)
    private var width by mutableStateOf(DrawerWidth)
    private var fontScale by mutableFloatStateOf(1f)

    private fun showDrawer() {
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalHomeDrawer provides (style == AppStyle.Glass),
                    LocalUIPlacementState provides placements,
                    LocalChannels provides listOf(HubChannel(id = "feishu", name = "Feishu channel")),
                    LocalDensity provides Density(LocalDensity.current.density, fontScale),
                ) {
                    Box(Modifier.testTag("shot").width(width).height(700.dp).background(PersonaTheme.palette.background)) {
                        AssistantDrawer("", {}, groups, active = null, hasMain = true, onEnd = null,
                            onMain = {}, onOpen = {}, onInfo = {}, onNew = {}, onSettings = {})
                    }
                }
            }
        }
    }

    private fun inRow(session: Session) = hasAnyAncestor(hasTestTag("sidebar-compact-row-${session.key.path}"))

    private fun words(session: Session, text: String, count: Int) =
        rule.onAllNodes(hasText(text) and inRow(session), useUnmergedTree = true).assertCountEquals(count)

    private fun mark(session: Session, label: String, count: Int) =
        rule.onAllNodes(hasContentDescription(label) and inRow(session), useUnmergedTree = true).assertCountEquals(count)

    private fun SemanticsNodeInteraction.layout(): TextLayoutResult {
        val results = mutableListOf<TextLayoutResult>()
        assertTrue(fetchSemanticsNode().config[SemanticsActions.GetTextLayoutResult].action!!.invoke(results))
        return results.single()
    }

    private fun assertTitleInFull(session: Session) {
        val title = session.title.orEmpty()
        val layout = rule.onNode(hasText(title) and inRow(session), useUnmergedTree = true).layout()
        assertFalse("$title is cut short in $style", layout.isLineEllipsized(0))
        assertEquals("$title in $style", title.length, layout.getLineEnd(0, visibleEnd = true))
    }

    private fun eachStyle(check: () -> Unit) = AppStyle.entries.forEach { s ->
        rule.runOnIdle { style = s }
        rule.waitForIdle()
        check()
    }

    @Test fun aWaitingBadgeTakesThePlaceOfTheTime() {
        showDrawer()
        eachStyle {
            words(waiting, "待处理 1", 1)
            words(waiting, "26 分钟前", 0)
            words(deferred, "31 分钟前", 0)
            words(both, "待处理 1", 1)
            words(both, "36 分钟前", 0)
        }
    }

    @Test fun anIdleRowStillSaysWhenItLastMoved() {
        showDrawer()
        eachStyle {
            words(idle, "41 分钟前", 1)
            words(own, "51 分钟前", 1)
        }
    }

    @Test fun aFourCharacterTitleStaysWholeBesideItsBadge() {
        showDrawer()
        eachStyle { listOf(waiting, deferred, both, idle).forEach(::assertTitleInFull) }
    }

    @Test fun whatCanWaitStepsAsideOnlyWhereTheTitleNeedsTheRoom() {
        showDrawer()
        eachStyle {
            words(deferred, "已暂缓 2", 1)
            words(both, "待处理 1", 1)
            rule.onNode(hasText("已暂缓 2") and inRow(both), useUnmergedTree = true).assertIsNotDisplayed()
        }
        rule.runOnIdle { width = WidestDrawer }
        eachStyle {
            words(both, "待处理 1", 1)
            rule.onNode(hasText("已暂缓 2") and inRow(both), useUnmergedTree = true).assertIsDisplayed()
            assertTitleInFull(both)
        }
    }

    /** Large text on a large phone, with the source mark hidden as it is by default and turned on. */
    @Test fun largeTextKeepsTheTitleWholeBesideBothCounts() {
        width = LargePhoneDrawer
        showDrawer()
        for ((marks, scale) in listOf(UIPlacementEditorState() to 1.3f, shownOriginMarks().value to 1.15f)) {
            placements.value = marks
            rule.runOnIdle { fontScale = scale }
            eachStyle {
                assertTitleInFull(both)
                rule.onNode(hasText("待处理 1") and inRow(both), useUnmergedTree = true).assertIsDisplayed()
                rule.onNode(hasText("已暂缓 2") and inRow(both), useUnmergedTree = true).assertIsNotDisplayed()
            }
        }
    }

    /**
     * The deferred count shows exactly where the title keeps its four characters after the mark, the urgent count and the gaps,
     * at every text size. Android scales large text less than small, so the floor has to follow the title's own size.
     */
    @Test fun theDeferredCountLeavesTheTitleItsFloorAtEveryTextSize() {
        val title = "产品研发"
        var counts by mutableStateOf("" to "")
        var marked by mutableStateOf(false)
        var em = 0f
        var gap = 0f
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale)) {
                    with(LocalDensity.current) { em = PersonaTheme.type.body.fontSize.toPx(); gap = Tokens.Space.s.toPx() }
                    Box(Modifier.width(width)) {
                        SidebarCompactConversationRow(
                            CompactConversationRowData(both, titleLead = null, titleTopic = title, dotStatus = Status.Idle, emphasized = false,
                                muted = false, selected = false, compactHint = counts.first, compactDeferredHint = counts.second),
                            onOpen = {}, openMenu = {}, swipe = null,
                            accessory = if (marked) ({ Box(Modifier.size(Tokens.Size.markS)) }) else null,
                        )
                    }
                }
            }
        }
        for (words in listOf("待处理 1" to "已暂缓 2", "Needs you 128" to "Can wait 128")) for (scale in listOf(1f, 1.15f, 1.3f, 2f)) {
            for (mark in listOf(false, true)) {
                val shown = (240..440 step 2).map { dp ->
                    rule.runOnIdle { counts = words; fontScale = scale; marked = mark; width = dp.dp }
                    rule.waitForIdle()
                    fun size(text: String) = rule.onNodeWithText(text, useUnmergedTree = true).fetchSemanticsNode()
                    val (name, second) = size(title) to size(words.second)
                    val case = "$words at ${scale}x, mark $mark, ${dp}dp"
                    rule.onNodeWithText(words.first, useUnmergedTree = true).assertIsDisplayed()
                    val room = name.size.width - if (second.layoutInfo.isPlaced) 0f else second.size.width + gap
                    if (second.layoutInfo.isPlaced) assertTrue("$case: the title keeps $room of ${4 * em}", room >= 4 * em)
                    else assertTrue("$case: the title would have kept $room of ${4 * em}", room < 4 * em + 1)
                    second.layoutInfo.isPlaced
                }
                assertTrue("$words at ${scale}x, mark $mark covers both outcomes", true in shown && false in shown)
            }
        }
    }

    @Test fun whatOpenedAChatFollowsTheSharedPlacement() {
        showDrawer()
        // No hub layout yet, then one that offers the mark: hidden in both, and no channel mark steps in for it.
        listOf(UIPlacementEditorState(), sidebarPlacementState(SecondaryAction.ConversationOriginMark, UIPlacementVisibility.Hidden)).forEach {
            placements.value = it
            eachStyle {
                listOf(waiting, idle).forEach { row -> mark(row, "对话派生", 0) }
                mark(larkAgent, "来自 飞书 /agent", 0)
                mark(larkAgent, "Feishu channel", 0)
                mark(own, "Feishu channel", 1)
            }
        }
        placements.value = shownOriginMarks().value
        eachStyle {
            listOf(waiting, idle).forEach { row -> mark(row, "对话派生", 1) }
            mark(larkAgent, "来自 飞书 /agent", 1)
            mark(own, "Feishu channel", 1)
            // Shown on purpose, the mark still leaves the waiting row its name.
            assertTitleInFull(waiting)
        }
    }

    @Test fun drawsTheRowsInEveryStyle() {
        showDrawer()
        val out = File(System.getProperty("persona.shots") ?: "build/sidebar-row-trailing-shots").also { it.mkdirs() }
        for (d in listOf(false, true)) eachStyle {
            rule.runOnIdle { dark = d }
            rule.waitForIdle()
            File(out, "sidebar-row-${style.name.lowercase()}-${if (d) "dark" else "light"}.png").outputStream().use {
                rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                    .compress(android.graphics.Bitmap.CompressFormat.PNG, 100, it)
            }
        }
    }

    private companion object {
        /** `JShellDrawer` on a 360dp phone (`HomeTokens.drawerFraction`). */
        val DrawerWidth = 295.dp

        /** The same drawer on a 430dp phone. */
        val LargePhoneDrawer = 352.dp

        /** The widest it gets (`HomeTokens.drawerMaximum`). */
        val WidestDrawer = 380.dp
    }
}
