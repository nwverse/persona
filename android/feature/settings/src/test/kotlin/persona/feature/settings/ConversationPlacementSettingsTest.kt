package persona.feature.settings

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.SavedPrompt
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout
import persona.feature.chat.ConversationHeaderAction as Action
import persona.feature.chat.LocalSavedPromptPlacements
import persona.feature.chat.LocalSavedPrompts
import persona.feature.chat.SavedPromptPlacement
import persona.feature.chat.SavedPromptPlacementSource
import persona.feature.chat.savedPromptDraftOwner

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ConversationPlacementSettingsTest {
    @get:Rule val rule = createComposeRule()
    private val editor = Editor()
    private val regular = mutableStateOf(false)
    private val appStyle = mutableStateOf(AppStyle.Glass)
    private val dark = mutableStateOf(false)
    private val phone = UIPlacementScope("android:compact")
    private val tablet = UIPlacementScope("android:regular")
    private val region = UIPlacementRegionID("core/conversation.header")
    private val promptRegion = UIPlacementRegionID("core/composer.saved-prompts")
    private val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), region, entries = Action.entries.map {
        UIPlacementEntry(it.id, UIPlacementBinding(hosts = listOf("android")), it.defaultVisibility)
    }))
    private val recommendation = UIPlacementRecommendation("recommendation", baseline)
    private val work = AssistantManagerChoice.Choice("hub", "work")
    private val home = AssistantManagerChoice.Choice("hub", "home", generation = 1)
    private val review = SavedPrompt("review", "Review changes", "Review the latest changes.")
    private val summary = SavedPrompt("summary", "Summarize", "Summarize this conversation.")

    @Test fun multipleActionsUseTheVisibleWindowScopeAndRestoreOnlyTheSelectedLeaf() {
        showPublic(snapshot("old", accepted = false))
        open("Search")
        choice("Show in More").assertIsSelected()
        choice("Restore default").assertIsNotEnabled()
        choice("Pin to top bar").performClick()
        rule.onNodeWithText("Saving layout…").assertExists()
        row("Search", "Show in More").assertIsNotEnabled()
        rule.runOnIdle {
            val (preview, change) = editor.edits.single()
            assertEquals("old", preview.layout.revision.raw)
            assertEquals(Action.Find.id, change.target.id)
            assertEquals(phone, change.target.scope)
            assertEquals(UIPlacementVisibility.Pinned, change.visibility)
            assertTrue(change.adoptBinding)
            editor.complete(snapshot("pinned", Triple(phone, Action.Find, UIPlacementVisibility.Pinned)))
        }
        row("Search", "Pin to top bar").assertIsEnabled()
        select("Files", "Hide")
        rule.runOnIdle {
            val change = editor.edits.last().second
            assertEquals(Action.Files.id, change.target.id)
            assertEquals(phone, change.target.scope)
            assertEquals(UIPlacementVisibility.Hidden, change.visibility)
            editor.complete(snapshot("hidden", Triple(phone, Action.Find, UIPlacementVisibility.Pinned),
                Triple(phone, Action.Files, UIPlacementVisibility.Hidden)))
        }
        row("Files", "Hide").assertIsEnabled()

        rule.runOnIdle { regular.value = true }
        rule.onNodeWithText("Applies to tablets and other large Android windows on this hub.", substring = true).assertExists()
        row("Files", "Show in More").assertIsEnabled()
        select("Files", "Pin to top bar")
        rule.runOnIdle {
            assertEquals(tablet, editor.edits.last().second.target.scope)
            editor.complete(snapshot("both", Triple(phone, Action.Files, UIPlacementVisibility.Hidden),
                Triple(tablet, Action.Files, UIPlacementVisibility.Pinned)))
        }
        select("Files", "Restore default")
        rule.runOnIdle {
            val change = editor.edits.last().second
            assertEquals(tablet, change.target.scope)
            assertEquals(Action.Files.id, change.target.id)
            assertNull(change.visibility)
            editor.complete(snapshot("restored", Triple(phone, Action.Files, UIPlacementVisibility.Hidden)))
            regular.value = false
        }
        row("Files", "Hide").assertIsEnabled()
    }

    @Test fun legacyAndOfflineAreReadOnlyAndConflictShowsTheReconciledChoice() {
        showPublic(null, UIPlacementAccess.Unsupported)
        rule.onNodeWithText("Update the hub to edit this layout.").assertExists()
        row("Search", "Show in More").assertIsNotEnabled()
        row("New chat", "Pin to top bar").assertIsNotEnabled()

        rule.runOnIdle { editor.state.value = UIPlacementEditorState(snapshot("ready"), UIPlacementAccess.Ready) }
        select("Search", "Pin to top bar")
        rule.runOnIdle {
            editor.complete(snapshot("conflict", Triple(phone, Action.Find, UIPlacementVisibility.Hidden)), UIPlacementEditResult.Conflict)
        }
        rule.onNodeWithText("The layout has changed. Review the current choice and try again.").assertExists()
        row("Search", "Hide").assertIsEnabled()

        rule.runOnIdle { editor.state.value = editor.state.value.copy(access = UIPlacementAccess.Unavailable) }
        rule.onNodeWithText("Layout editing is temporarily unavailable.", substring = true).assertExists()
        row("Search", "Hide").assertIsNotEnabled()
        rule.onNodeWithText("Try again").performClick()
        rule.runOnIdle {
            assertEquals(1, editor.refreshes)
            assertEquals(1, editor.edits.size)
        }
    }

    @Test fun privateEditorWritesTheVisibleAssistantsPromptAndDismissesTheOldSelectionOnSwitch() {
        val assistant = mutableStateOf(work)
        val prompts = mutableStateOf(listOf(review, summary))
        editor.state.value = privateState(work, prompts.value, UIPlacementVisibility.More, adopt = false)
        show {
            val source = SavedPromptPlacementSource(assistant.value, editor) { prompts.value }
            CompositionLocalProvider(LocalSavedPromptPlacements provides source, LocalSavedPrompts provides prompts.value) {
                SavedPromptPlacementSettings(if (assistant.value == work) "Work" else "Home")
            }
        }
        rule.onNodeWithText("Private layout for Work.", substring = true).assertExists()
        select(review.name, "Above draft")
        rule.runOnIdle {
            val (preview, edit) = editor.edits.single()
            assertEquals(savedPromptDraftOwner(work.hubId, work.shown), preview.layout.owner)
            assertEquals(promptRegion, edit.target.regionId)
            assertEquals(phone, edit.target.scope)
            assertEquals(SavedPromptPlacement.id(review.id), edit.target.id)
            assertEquals(UIPlacementVisibility.Pinned, edit.visibility)
            assertTrue(edit.adoptBinding)
            editor.complete(privateState(work, prompts.value, UIPlacementVisibility.Pinned).snapshot!!)
        }
        row(review.name, "Above draft").assertIsEnabled()
        open(review.name)
        rule.runOnIdle {
            assistant.value = home
            prompts.value = listOf(summary)
            // Keep the previous assistant's read in the editor until the new request resolves.
        }
        rule.onNodeWithText("Private layout for Home.", substring = true).assertExists()
        rule.onNodeWithText(review.name).assertDoesNotExist()
        row(summary.name, "In / menu").assertIsNotEnabled()
        rule.onNodeWithText("Loading layout…").assertExists()
        rule.runOnIdle { editor.state.value = privateState(home, prompts.value, UIPlacementVisibility.More) }
        row(summary.name, "In / menu").assertIsEnabled()
    }

    @Test fun rendersTheEditorInEveryStyleAndAppearance() = capturePublic("standard")

    @Config(fontScale = 2f)
    @Test fun rendersTheEditorAtLargeTextSize() = capturePublic("large-text")

    @Test fun rendersThePrivateEditorInEveryStyleAndAppearance() {
        val prompts = listOf(review, summary)
        editor.state.value = privateState(work, prompts, UIPlacementVisibility.Pinned)
        val source = SavedPromptPlacementSource(work, editor) { prompts }
        show {
            CompositionLocalProvider(LocalSavedPromptPlacements provides source, LocalSavedPrompts provides prompts) {
                SavedPromptPlacementSettings("Work")
            }
        }
        capture("private") { row(review.name, "Above draft").assertIsEnabled() }
    }

    private fun capturePublic(size: String) {
        showPublic(snapshot("pinned", Triple(phone, Action.Find, UIPlacementVisibility.Pinned)))
        capture(size) { row("Search", "Pin to top bar").assertIsEnabled() }
    }

    private fun capture(name: String, verify: () -> Unit) {
        val output = File(System.getenv("PERSONA_PLACEMENT_SHOTS") ?: "build/reports/tests/conversation-layout-shots").apply { mkdirs() }
        for (style in AppStyle.entries) for (isDark in listOf(false, true)) {
            rule.runOnIdle { appStyle.value = style; dark.value = isDark }
            verify()
            val theme = if (isDark) "dark" else "light"
            val image = rule.onNodeWithTag("editor").captureToImage().asAndroidBitmap()
            File(output, "$name-${style.name.lowercase()}-$theme.png").outputStream().use {
                assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }

    private fun row(title: String, value: String) = rule.onNode(hasText(title) and hasText(value))
    private fun choice(label: String) = rule.onNode(hasText(label) and hasAnyAncestor(isDialog()))
    private fun open(title: String) { rule.onNodeWithText(title).performClick() }
    private fun select(title: String, label: String) { open(title); choice(label).performClick() }

    private fun showPublic(snapshot: UIPlacementSnapshot?, access: UIPlacementAccess = UIPlacementAccess.Ready) {
        editor.state.value = UIPlacementEditorState(snapshot, access)
        show { ConversationHeaderPlacementSettings(editor) }
    }

    private fun show(body: @Composable () -> Unit) {
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true, style = appStyle.value) {
                CompositionLocalProvider(LocalWindowLayout provides WindowLayout(regular = regular.value)) {
                    Box(Modifier.width(360.dp).background(PersonaTheme.palette.background).testTag("editor")) { body() }
                }
            }
        }
    }

    private fun snapshot(
        revision: String,
        vararg placements: Triple<UIPlacementScope, Action, UIPlacementVisibility>,
        accepted: Boolean = true,
    ) = UIPlacementSnapshot(
        UIPlacementLayout(
            revision = UIPlacementRevision(revision),
            baseline = if (accepted) baseline else emptyList(),
            overrides = placements.groupBy { it.first }.map { (scope, entries) ->
                UIPlacementBucket(scope, region, entries = entries.map { (_, action, visibility) ->
                    UIPlacementEntry(action.id, visibility = visibility)
                })
            },
        ),
        recommendation,
    )

    private fun privateState(assistant: AssistantManagerChoice.Choice, prompts: List<SavedPrompt>,
                             visibility: UIPlacementVisibility, adopt: Boolean = true): UIPlacementEditorState {
        val baseline = listOf(UIPlacementBucket(
            UIPlacementScope("global"), promptRegion, entries = prompts.map {
                UIPlacementEntry(SavedPromptPlacement.id(it.id), UIPlacementBinding(hosts = listOf("android")),
                    if (it == review) visibility else UIPlacementVisibility.More)
            },
        ))
        val layout = UIPlacementLayout(
            revision = UIPlacementRevision("current"),
            baseline = if (adopt) baseline else emptyList(),
            owner = requireNotNull(savedPromptDraftOwner(assistant.hubId, assistant.shown)),
        )
        return UIPlacementEditorState(UIPlacementSnapshot(layout, UIPlacementRecommendation("rec", baseline)), UIPlacementAccess.Ready, assistant)
    }

    private class Editor : UIPlacementEditor {
        override val state = MutableStateFlow(UIPlacementEditorState())
        val edits = mutableListOf<Pair<UIPlacementSnapshot, UIPlacementVisibilityEdit>>()
        private val replies = Channel<UIPlacementEditResult>(Channel.UNLIMITED)
        var refreshes = 0

        override fun refresh() { refreshes++ }
        override suspend fun edit(preview: UIPlacementSnapshot, change: persona.core.contracts.UIPlacementEdit): UIPlacementEditResult {
            edits.add(preview to (change as UIPlacementVisibilityEdit))
            return replies.receive()
        }

        fun complete(snapshot: UIPlacementSnapshot, result: UIPlacementEditResult = UIPlacementEditResult.Saved) {
            state.value = state.value.copy(snapshot = snapshot, access = UIPlacementAccess.Ready)
            assertTrue(replies.trySend(result).isSuccess)
        }
    }
}
