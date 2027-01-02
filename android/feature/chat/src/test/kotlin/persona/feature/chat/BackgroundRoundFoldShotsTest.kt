package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import coil3.ImageLoader
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Fold
import persona.core.contracts.FoldCategoryCount
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.SessionKey
import persona.core.contracts.generated.TimelineAnchor
import persona.core.contracts.generated.TimelineEligibility
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryID
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineSourceKind
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.lines.ChatLine
import persona.core.domain.tasks.AssistantConversation
import persona.core.domain.tasks.BackgroundFoldCategories
import persona.core.domain.tasks.BackgroundFolding
import persona.core.domain.tasks.TimelineReadPolicy
import persona.core.domain.tasks.UnifiedBackgroundGroup
import java.io.File

/**
 * Robolectric Native Graphics verification for Issue #45548 item 3 (Android background round folding) in Light and
 * Dark themes. Exercises the full [ChatTimeline] -> [AssistantConversation.project] -> [ChatLineContent] render path.
 * When `-Dpersona.shots45548.dir=<path>` is provided, exports Light/Dark PNGs outside the repo (never committed).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class BackgroundRoundFoldShotsTest {
    @get:Rule val rule = createComposeRule()
    private val session = SessionKey("computer", "main")
    private fun at(n: Int) = "2026-12-20T10:00:${n.toString().padStart(2, '0')}Z"

    private val adoptedAllInsidePolicy = TimelineReadPolicy(
        scope = UIPlacementScope("android:compact"),
        insideClasses = setOf(
            TimelineEntryClass.Supervision,
            TimelineEntryClass.ConversationRelay,
            TimelineEntryClass.PatrolFollowup,
            TimelineEntryClass.ScheduledTask,
            TimelineEntryClass.SettledDispatch,
            TimelineEntryClass.SettledApproval,
            TimelineEntryClass.InboxAutoForward,
            TimelineEntryClass.ExtensionInfo,
            TimelineEntryClass.TaskDoneNotice,
        ),
        valid = true,
        grouping = UIPlacementTimelineGrouping.Adjacent,
    )

    private fun captureIfConfigured(name: String): Int {
        val bitmap = rule.onNodeWithTag("bg-fold-shot").captureToImage().asAndroidBitmap()
        val dirPath = System.getenv("PERSONA_SHOTS_45548_DIR") ?: System.getProperty("persona.shots45548.dir")
        if (!dirPath.isNullOrBlank()) {
            val phase = System.getenv("PERSONA_SHOTS_45548_PHASE") ?: System.getProperty("persona.shots45548.phase") ?: "after"
            val dir = File(dirPath).also { it.mkdirs() }
            File(dir, "$phase-$name.png").outputStream().use {
                assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
        return bitmap.getPixel(2, 2)
    }

    @Test fun adoptedAllInsideFoldsServerBackgroundFoldsAndScheduledTasksInLightAndDark() {
        val items = listOf(
            Item("u1", 1, ts = at(1), role = "user", kind = "text", text = "Did the nightly release pass?"),
            Item(
                "t2", 2, ts = at(2), role = "assistant", kind = "tool_use",
                toolUseId = "read1", toolName = "Read",
                toolInput = buildJsonObject { put("file_path", "/sample/release.log") },
            ),
            Item("r3", 3, ts = at(3), role = "user", kind = "tool_result", toolUseId = "read1", text = "PASS"),
            Item("a4", 4, ts = at(4), role = "assistant", kind = "text", text = "Yes, all release checks passed."),
            Item(
                "fold:conv5", 5, ts = at(5), role = "assistant", kind = "fold",
                fold = Fold(
                    items = 3, tools = 1, thoughts = 0, throughSeq = 7, throughId = "c7",
                    scope = "background", rounds = 1,
                    categories = listOf(FoldCategoryCount(BackgroundFoldCategories.CONVERSATION, 1)),
                ),
            ),
            Item(
                "fold:sched8", 8, ts = at(8), role = "assistant", kind = "fold",
                fold = Fold(
                    items = 3, tools = 1, thoughts = 0, throughSeq = 10, throughId = "s10",
                    scope = "background", rounds = 1,
                    categories = listOf(FoldCategoryCount(BackgroundFoldCategories.SCHEDULED_TASK, 1)),
                ),
            ),
            Item(
                "s11", 11, ts = at(11), role = "user", kind = "text", text = "Run morning digest",
                source = MessageSource("scheduled_task", title = "Morning digest"),
            ),
            Item("st12", 12, ts = at(12), role = "assistant", kind = "tool_use", toolUseId = "q1", toolName = "mcp__persona__schedule_run_quiet"),
            Item("sr13", 13, ts = at(13), role = "user", kind = "tool_result", toolUseId = "q1", text = """{"quiet":true}"""),
            Item("u14", 14, ts = at(14), role = "user", kind = "text", text = "Great, keep monitoring."),
            Item("a15", 15, ts = at(15), role = "assistant", kind = "text", text = "Will do."),
        )
        val meta = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:conv5"),
                classId = TimelineEntryClass.ConversationRelay,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(TimelineSourceKind.Transcript, 5L, 7L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:sched8"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(TimelineSourceKind.Transcript, 8L, 10L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:s11"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(TimelineSourceKind.Transcript, 11L, 13L),
            ),
        )
        val dark = mutableStateOf(false)
        val opened = mutableStateOf(emptySet<String>())
        var projectedLines: List<ChatLine> = emptyList()
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true) {
                val context = LocalContext.current
                val loader = remember { ImageLoader.Builder(context).build() }
                DisposableEffect(loader) { onDispose { loader.shutdown() } }
                val original = ChatTimeline().lines(items, false, opened.value).lines
                val projected = AssistantConversation.project(
                    lines = original,
                    items = items,
                    folding = BackgroundFolding(
                        open = opened.value,
                        rounds = true,
                        unified = true,
                        timelinePolicy = adoptedAllInsidePolicy,
                        timelineEntries = meta,
                    ),
                    inline = true,
                    supervisingConversation = true,
                )
                projectedLines = projected.foreground
                Column(
                    Modifier
                        .fillMaxSize()
                        .testTag("bg-fold-shot")
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.l),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    projected.foreground.forEach { line ->
                        key(line.contentKey) {
                            Box(Modifier.fillMaxWidth()) {
                                ChatLineContent(
                                    line,
                                    session,
                                    loader,
                                    null,
                                    onToggle = { id ->
                                        opened.value = if (id in opened.value) opened.value - id else opened.value + id
                                    },
                                    onFold = {},
                                    folding = emptySet(),
                                    foldErrors = emptyMap(),
                                    onFullText = {},
                                    style = ChatRenderStyle.Assistant,
                                    supervisionActivity = projected.supervisionActivities[line.id],
                                )
                            }
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
        val captureOnly = (System.getenv("PERSONA_SHOTS_45548_CAPTURE_ONLY") ?: System.getProperty("persona.shots45548.captureOnly")) == "true"
        if (!captureOnly) {
            val groups = projectedLines.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }
            assertEquals("Expected one coalesced unified group for all 3 background items", 1, groups.size)
            assertEquals(3, groups.single().count)
            rule.onNodeWithText("Yes, all release checks passed.").assertExists()
            rule.onNodeWithText("Great, keep monitoring.").assertExists()
            rule.onAllNodesWithText("Run morning digest", substring = true).assertCountEquals(0)
        }
        val lightPixel = captureIfConfigured("adopted-all-inside-light")
        rule.runOnIdle { dark.value = true }
        rule.waitForIdle()
        val darkPixel = captureIfConfigured("adopted-all-inside-dark")
        assertNotEquals("Dark capture must differ from light capture", lightPixel, darkPixel)
    }

    @Test fun defaultUnadoptedModeFoldsQuietScheduledTaskWhileKeepingRefusedNoticeAndOwnerVisible() {
        val items = listOf(
            Item("u1", 1, ts = at(1), role = "user", kind = "text", text = "Summarize today's deploy."),
            Item("a2", 2, ts = at(2), role = "assistant", kind = "text", text = "Deploy completed cleanly."),
            Item(
                "s3", 3, ts = at(3), role = "user", kind = "text", text = "Run hourly health digest",
                source = MessageSource("scheduled_task", title = "Hourly health digest"),
            ),
            Item("st4", 4, ts = at(4), role = "assistant", kind = "tool_use", toolUseId = "q2", toolName = "mcp__persona__schedule_run_quiet"),
            Item("sr5", 5, ts = at(5), role = "user", kind = "tool_result", toolUseId = "q2", text = """{"quiet":true}"""),
            Item(
                "n6", 6, ts = at(6), role = "user", kind = "text", text = "Deploy approval refused",
                injected = Injected("task_notice", "refused", "Deploy"),
            ),
            Item("a7", 7, ts = at(7), role = "assistant", kind = "text", text = "Deploy paused after refusal.", supervisionUser = true),
            Item("u8", 8, ts = at(8), role = "user", kind = "text", text = "Thanks, I will review."),
        )
        val dark = mutableStateOf(false)
        val opened = mutableStateOf(emptySet<String>())
        var projectedLines: List<ChatLine> = emptyList()
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true) {
                val context = LocalContext.current
                val loader = remember { ImageLoader.Builder(context).build() }
                DisposableEffect(loader) { onDispose { loader.shutdown() } }
                val original = ChatTimeline().lines(items, false, opened.value).lines
                val projected = AssistantConversation.project(
                    lines = original,
                    items = items,
                    folding = BackgroundFolding(open = opened.value, rounds = true, unified = true, timelinePolicy = null),
                    inline = true,
                    supervisingConversation = true,
                )
                projectedLines = projected.foreground
                Column(
                    Modifier
                        .fillMaxSize()
                        .testTag("bg-fold-shot")
                        .background(PersonaTheme.palette.background)
                        .padding(Tokens.Space.l),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    projected.foreground.forEach { line ->
                        key(line.contentKey) {
                            Box(Modifier.fillMaxWidth()) {
                                ChatLineContent(
                                    line,
                                    session,
                                    loader,
                                    null,
                                    onToggle = { id ->
                                        opened.value = if (id in opened.value) opened.value - id else opened.value + id
                                    },
                                    onFold = {},
                                    folding = emptySet(),
                                    foldErrors = emptyMap(),
                                    onFullText = {},
                                    style = ChatRenderStyle.Assistant,
                                    supervisionActivity = projected.supervisionActivities[line.id],
                                )
                            }
                        }
                    }
                }
            }
        }
        rule.waitForIdle()
        val captureOnly = (System.getenv("PERSONA_SHOTS_45548_CAPTURE_ONLY") ?: System.getProperty("persona.shots45548.captureOnly")) == "true"
        if (!captureOnly) {
            assertTrue("Quiet scheduled round s3 must fold in default mode", projectedLines.none { it is ChatLine.Row && it.id == "s3" })
            rule.onNodeWithText("Deploy paused after refusal.").assertExists()
            rule.onNodeWithText("Thanks, I will review.").assertExists()
            rule.onAllNodesWithText("Run hourly health digest", substring = true).assertCountEquals(0)
        }
        val lightPixel = captureIfConfigured("default-mode-light")
        rule.runOnIdle { dark.value = true }
        rule.waitForIdle()
        val darkPixel = captureIfConfigured("default-mode-dark")
        assertNotEquals("Dark capture must differ from light capture", lightPixel, darkPixel)
    }
}
