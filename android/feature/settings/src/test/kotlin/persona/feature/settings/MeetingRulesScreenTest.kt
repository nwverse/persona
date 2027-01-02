package persona.feature.settings

import android.content.Context
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertHasNoClickAction
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsOff
import androidx.compose.ui.test.assertIsOn
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performImeAction
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTextReplacement
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.LifecycleRegistry
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.api.BindPrompt
import persona.core.contracts.api.ChannelAccount
import persona.core.contracts.api.ChannelChange
import persona.core.contracts.api.ChannelDetail
import persona.core.contracts.api.ChannelFeature
import persona.core.contracts.api.ChannelManagement
import persona.core.contracts.api.ChannelTarget
import persona.core.contracts.api.ChannelWaiting
import persona.core.contracts.api.HubChannel
import persona.core.contracts.api.MeetingRulesSettings
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingRule
import persona.core.contracts.generated.MeetingRuleKind
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.UIPlacementFormFactor

private class BotChannels(override val meetingRules: MeetingRulesSettings?, joining: Boolean, private val paired: Boolean = true,
    private val id: String = "feishu") : ChannelManagement {
    override val available = MutableStateFlow(true)
    private var on = joining
    private fun detail() = ChannelDetail(HubChannel(id, "Lark bot", "im", "builtin", installed = true, enabled = true,
        state = "connected", bind = "fields", target = ChannelTarget.Main, account = ChannelAccount(name = "Example user").takeIf { paired },
        features = listOf(ChannelFeature("main", "Main chat", "", true), ChannelFeature(MeetingsFeature, "Join online meetings", "Accept invitations", on),
            ChannelFeature("later", "A later switch", "", true))), ChannelWaiting())
    override suspend fun channels() = listOf(detail().channel)
    override suspend fun channel(id: String) = detail()
    override suspend fun update(id: String, change: ChannelChange): ChannelDetail { change.features[MeetingsFeature]?.let { on = it }; return detail() }
    override suspend fun bind(id: String, step: String?, values: Map<String, String>?) = BindPrompt("done", done = true)
    override suspend fun unbind(id: String) = detail()
    override suspend fun test(id: String) {}
}

/** The layout as the app reads it, with the rules' entry shown or hidden. */
private class RulesPlacement(private val shown: Boolean) : ConversationPlacements {
    private val none = PlacementSection(emptyList(), null)
    @Composable override fun header(state: UIPlacementEditorState, form: UIPlacementFormFactor) = none
    @Composable override fun composer(state: UIPlacementEditorState, form: UIPlacementFormFactor) = none
    @Composable override fun messages(state: UIPlacementEditorState, form: UIPlacementFormFactor) = none
    @Composable override fun hasPrompts() = false
    @Composable override fun prompts(form: UIPlacementFormFactor): PromptSection? = null
    @Composable override fun meetingAutoJoin(state: UIPlacementEditorState, form: UIPlacementFormFactor) = PlacementSection(
        listOf(PlacementRow(UIPlacementID("module/lark/meeting-auto-join"), "Rules",
            if (shown) UIPlacementVisibility.More else UIPlacementVisibility.Hidden, null)), null)
}

/** Settings › Channels › Lark bot: the auto-join rules under Join online meetings (#34164). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h2600dp-xhdpi")
class MeetingRulesScreenTest {
    @get:Rule val rule = createComposeRule()
    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)
    private val notices = mutableListOf<Pair<String, FeedbackStyle>>()
    private val organizerOn = MeetingRule(MeetingRuleKind.Organizer, on = true)
    private val refused = HubFailure(HubError.Server, "The hub's words", status = 400, code = "invalid_request")

    private fun text(id: Int): String = ApplicationProvider.getApplicationContext<Context>().getString(id)
    private val title get() = text(R.string.settings_meeting_rules_title)

    private fun show(api: MeetingRulesSettings?, joining: Boolean = true, shown: Boolean = true, paired: Boolean = true, id: String = "feishu",
        lifecycle: LifecycleOwner? = null) {
        val channels = BotChannels(api, joining, paired, id)
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean) = false
            override fun notice(message: String) = notices.add(message to FeedbackStyle.Info)
            override fun notice(message: String, style: FeedbackStyle) = notices.add(message to style)
        }
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                CompositionLocalProvider(LocalConversationPlacements provides RulesPlacement(shown), LocalAppFeedback provides feedback,
                    LocalUIPlacementState provides MutableStateFlow(UIPlacementEditorState()),
                    LocalLifecycleOwner provides (lifecycle ?: LocalLifecycleOwner.current)) {
                    key(style, dark) {
                        Box(Modifier.testTag("shot").width(400.dp).height(2600.dp).background(PersonaTheme.palette.background)) {
                            ChannelPage(channels, id, onBack = {})
                        }
                    }
                }
            }
        }
        rule.waitUntil(5_000) { rule.onAllNodesWithText("Join online meetings").fetchSemanticsNodes().isNotEmpty() }
        rule.waitForIdle()
    }

    private fun waitFor(tag: String) = rule.waitUntil(5_000) { rule.onAllNodesWithTag(tag).fetchSemanticsNodes().isNotEmpty() }
    private fun top(tag: String) = rule.onNodeWithTag(tag).fetchSemanticsNode().boundsInRoot.top
    private fun titleField() = rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("meeting-rules-title-words")))
    private fun topOf(text: String) = rule.onNodeWithText(text).fetchSemanticsNode().boundsInRoot.top

    @Test fun hiddenInTheLayoutShowsNothingAndAsksTheHubNothing() {
        val api = FakeMeetingRules(ruleSet(organizerOn))
        show(api, shown = false)
        rule.onAllNodesWithText(title).fetchSemanticsNodes().let { assertEquals(0, it.size) }
        assertEquals(emptyList<String>(), api.asked)
    }

    @Test fun anotherChannelAnUnpairedBotAndAClientWithoutTheApiHaveNoRules() {
        val api = FakeMeetingRules()
        show(api, paired = false)
        assertEquals(0, rule.onAllNodesWithText(title).fetchSemanticsNodes().size)
        assertEquals(emptyList<String>(), api.asked)
    }

    @Test fun anotherChannelsMeetingsSwitchHasNoRules() {
        val api = FakeMeetingRules()
        show(api, id = "chat")
        assertEquals(0, rule.onAllNodesWithText(title).fetchSemanticsNodes().size)
        assertEquals(emptyList<String>(), api.asked)
    }

    @Test fun joiningOffIsOneInactiveRowAndTurningItOnReadsTheRules() {
        val api = FakeMeetingRules()
        show(api, joining = false)
        rule.onNodeWithTag("meeting-rules-off").assertHasNoClickAction()
        rule.onNodeWithText(text(R.string.settings_meeting_rules_needs_join)).assertExists()
        assertEquals(emptyList<String>(), api.asked)
        rule.onNodeWithText("Join online meetings").performClick()
        waitFor("meeting-rule-organizer")
        assertEquals(listOf("rules", "bookings"), api.asked)
        // Right under the switch they depend on, before the switch that follows it.
        assertTrue(topOf("Join online meetings") < top("meeting-rule-organizer"))
        assertTrue(top("meeting-rules-skip-unanswered") < topOf("A later switch"))
        rule.onNodeWithText("Join online meetings").performClick()
        waitFor("meeting-rules-off")
        assertEquals(0, rule.onAllNodesWithTag("meeting-rule-organizer").fetchSemanticsNodes().size)
    }

    @Test fun aHubWithoutRulesShowsNone() {
        show(FakeMeetingRules(set = null))
        assertEquals(0, rule.onAllNodesWithText(title).fetchSemanticsNodes().size)
        rule.onNodeWithText("A later switch").assertExists()
    }

    @Test fun aFailedReadSaysSoAndTriesAgain() {
        val api = FakeMeetingRules().apply { failRead = refused }
        show(api)
        rule.onNodeWithText(text(R.string.settings_meeting_rules_failed)).assertExists()
        api.failRead = null
        rule.onNodeWithText(text(R.string.settings_meeting_rules_retry)).performClick()
        waitFor("meeting-rule-organizer")
    }

    @Test fun everyRuleIsOffUntilTurnedOnAndTheExclusionsAreOn() {
        val api = FakeMeetingRules()
        show(api)
        for (kind in MeetingRuleKind.ALL) rule.onNodeWithTag("meeting-rule-${kind.raw}").assertIsOff()
        rule.onNodeWithTag("meeting-rules-skip-private").assertIsOn()
        rule.onNodeWithTag("meeting-rules-skip-unanswered").assertIsOn()
        assertEquals(0, rule.onAllNodesWithText(text(R.string.settings_meeting_rules_coming_up)).fetchSemanticsNodes().size)
        rule.onNodeWithTag("meeting-rule-accepted").performClick()
        rule.onNodeWithTag("meeting-rule-accepted").assertIsOn()
        rule.onNodeWithText(text(R.string.settings_meeting_rules_no_matches)).assertExists()
        rule.onNodeWithTag("meeting-rules-skip-private").performClick()
        rule.runOnIdle { assertEquals(true, api.set!!.includePrivate) }
    }

    @Test fun theTitleRuleAsksForAWordFirst() {
        val api = FakeMeetingRules()
        show(api)
        rule.onNodeWithTag("meeting-rule-title").performClick()
        rule.onNodeWithText(text(R.string.settings_meeting_rules_words_needed)).assertExists()
        rule.onNodeWithTag("meeting-rules-title-words-save").assertIsNotEnabled()
        assertEquals(0, api.sent.size)
        titleField().performTextReplacement("x".repeat(41))
        rule.onNodeWithText("Keep each word to 40 characters or fewer.").assertExists()
        rule.onNodeWithTag("meeting-rules-title-words-save").assertIsNotEnabled()
        // The keyboard's Done sends nothing either while the list cannot be sent.
        titleField().performImeAction()
        assertEquals(0, api.sent.size)
        titleField().performTextReplacement("review, weekly sync")
        rule.onNodeWithTag("meeting-rules-title-words-save").assertIsEnabled()
        titleField().performImeAction()
        rule.runOnIdle { assertEquals(listOf("review", "weekly sync"), api.sent.single().rule(MeetingRuleKind.Title).keywords) }
        rule.onNodeWithText(text(R.string.settings_meeting_rules_words_hint)).assertExists()
    }

    @Test fun aRefusedChangeGoesBackAndSaysWhy() {
        val api = FakeMeetingRules().apply { failSave = refused }
        show(api)
        rule.onNodeWithTag("meeting-rule-organizer").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("meeting-rule-organizer").assertIsOff()
        assertEquals(listOf("Couldn’t save your rules: The hub's words" to FeedbackStyle.Error), notices)
    }

    @Test fun theMeetingsTheRulesBookedCanBeSkippedAndAllShown() {
        val api = FakeMeetingRules(ruleSet(organizerOn), List(7) { ruleBooking("b-$it", title = "Meeting $it") })
        show(api)
        assertEquals(5, (0 until 7).count { rule.onAllNodesWithTag("meeting-rules-match-b-$it").fetchSemanticsNodes().isNotEmpty() })
        rule.onNodeWithText("2 more meetings", substring = true).assertExists()
        rule.onNodeWithContentDescription("Skip Meeting 0").performScrollTo().performClick()
        rule.waitUntil(5_000) { rule.onAllNodesWithTag("meeting-rules-match-b-0").fetchSemanticsNodes().isEmpty() }
        assertEquals(listOf("skip b-0"), api.asked.filter { it.startsWith("skip") })
        rule.onNodeWithTag("meeting-rules-show-all").performClick()
        rule.onNodeWithTag("meeting-rules-match-b-6").assertExists()
    }

    @Test fun aCalendarThatCannotBeReadSaysWhatToDo() {
        show(FakeMeetingRules(ruleSet(organizerOn), calendar = MeetingCalendarAccess.NeedsGrant))
        rule.onNodeWithText(text(R.string.settings_meeting_rules_calendar_needed)).assertExists()
        assertEquals(0, rule.onAllNodesWithText(text(R.string.settings_meeting_rules_no_matches)).fetchSemanticsNodes().size)
    }

    @Test fun comingBackToTheAppReadsThemAgainInPlace() {
        val owner = object : LifecycleOwner { override val lifecycle = LifecycleRegistry(this) }
        rule.runOnUiThread { owner.lifecycle.currentState = Lifecycle.State.RESUMED }
        val api = FakeMeetingRules(ruleSet(organizerOn))
        show(api, lifecycle = owner)
        rule.onNodeWithTag("meeting-rule-organizer").assertIsOn()
        rule.runOnUiThread { owner.lifecycle.currentState = Lifecycle.State.CREATED }
        rule.waitForIdle()
        api.set = ruleSet(MeetingRule(MeetingRuleKind.Accepted, on = true))
        val before = api.asked.count { it == "rules" }
        rule.runOnUiThread { owner.lifecycle.currentState = Lifecycle.State.RESUMED }
        rule.waitUntil(5_000) { api.asked.count { it == "rules" } == before + 1 }
        rule.waitForIdle()
        rule.onNodeWithTag("meeting-rule-accepted").assertIsOn()
        rule.onNodeWithTag("meeting-rule-organizer").assertIsOff()
    }

    private fun out() = File(System.getProperty("persona.shots") ?: "build/meeting-rules-shots").also { it.mkdirs() }

    private fun shots(name: String, tag: String) {
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s; dark = d
            waitFor(tag)
            rule.waitForIdle()
            val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
            File(out(), "meeting-rules-$name-${s.name.lowercase()}-${if (d) "dark" else "light"}.png").outputStream()
                .use { assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)) }
        }
    }

    private fun full(title: String) = FakeMeetingRules(
        ruleSet(organizerOn, MeetingRule(MeetingRuleKind.Title, on = true, keywords = listOf("review", "weekly sync")), exclude = listOf("1:1")),
        List(6) { ruleBooking("b-$it", title = if (it == 1) "$title, a long one that runs over the end of its line" else title,
            rule = MeetingRuleKind.ALL[it % 3]) })

    @Test fun drawsTheRules() { show(full("Design review")); shots("en", "meeting-rules-show-all") }

    @Test fun drawsTheRulesInChinese() {
        RuntimeEnvironment.setQualifiers("+zh")
        show(full("设计评审")); shots("zh", "meeting-rules-show-all") // i18n-ignore: a meeting's own title
    }

    @Test fun drawsTheRulesInJapanese() {
        RuntimeEnvironment.setQualifiers("+ja")
        show(full("デザインレビュー")); shots("ja", "meeting-rules-show-all") // i18n-ignore: a meeting's own title
    }

    @Test fun drawsTheRulesInLargeText() {
        RuntimeEnvironment.setFontScale(2f)
        show(full("Design review")); shots("large-text", "meeting-rules-skip-private")
    }

    @Test fun drawsTheRowWhileJoiningIsOff() { show(FakeMeetingRules(), joining = false); shots("off", "meeting-rules-off") }

    @Test fun drawsThePageWithTheRulesHidden() {
        show(FakeMeetingRules(), shown = false)
        for (d in listOf(false, true)) {
            dark = d
            rule.waitUntil(5_000) { rule.onAllNodesWithText("Join online meetings").fetchSemanticsNodes().isNotEmpty() }
            val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
            File(out(), "meeting-rules-hidden-glass-${if (d) "dark" else "light"}.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }
}
