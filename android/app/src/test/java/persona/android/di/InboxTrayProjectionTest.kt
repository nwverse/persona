package persona.android.di

import android.app.Application
import androidx.compose.foundation.layout.Box
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.android.ui.ComponentActivityHostRule
import persona.core.contracts.InboxEventFields
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.InboxSuggestionAttempt
import persona.core.contracts.api.InboxEntry
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.inbox.InboxItem
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.inbox.InboxRecord
import persona.core.inbox.InboxSnapshot
import persona.core.inbox.LarkConversation
import persona.core.inbox.LarkPart
import persona.core.inbox.ReplyDraft
import persona.core.inbox.ReplyRequest
import persona.core.inbox.ReplyTarget
import persona.core.inbox.SuggestionOutcome
import persona.core.inbox.SuggestionRequest
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator
import persona.feature.inbox.InboxEventRoute
import persona.feature.inbox.InboxEventScreen
import persona.feature.inbox.InboxRepository
import persona.feature.inbox.observeLocalSuggestionAttemptLocks

@RunWith(AndroidJUnit4::class)
@Config(application = Application::class, sdk = [35], qualifiers = "en-w500dp-h1200dp-xhdpi")
class InboxTrayProjectionTest {
    private val rule = createComposeRule()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    private fun replyRecord(
        id: String,
        version: Long = 2L,
        attempts: List<InboxSuggestionAttempt> = emptyList(),
        doneAt: String? = null,
        kind: String = "reply",
        handback: Boolean = false,
        manager: String? = "assistant",
    ): InboxRecord {
        val suggestion = InboxSuggestion(version = version, kind = kind, text = "Suggested reply $id", handback = handback)
        return InboxRecord(
            item = InboxItem(id = id, title = "Title $id", doneAt = doneAt),
            event = InboxEventFields(
                status = if (doneAt == null) "action" else null,
                suggestion = suggestion,
                suggestionAttempts = attempts,
            ),
            manager = manager,
        )
    }

    @Test
    fun excludesReplySuggestionsWithAnyAttemptForCurrentVersion() {
        val records = listOf(
            replyRecord("sending", version = 2L, attempts = listOf(InboxSuggestionAttempt(version = 2L, status = "sending", text = "Sending"))),
            replyRecord("unknown", version = 2L, attempts = listOf(InboxSuggestionAttempt(version = 2L, status = "unknown", text = "Unknown"))),
            replyRecord("failed-retryable", version = 2L, attempts = listOf(InboxSuggestionAttempt(version = 2L, status = "failed", retryable = true, text = "Edited"))),
            replyRecord("failed-terminal", version = 2L, attempts = listOf(InboxSuggestionAttempt(version = 2L, status = "failed", retryable = false, text = "Blocked"))),
            replyRecord("sent", version = 2L, attempts = listOf(InboxSuggestionAttempt(version = 2L, status = "sent", text = "Sent"))),
        )

        assertTrue(assistantInboxTrayDrafts(records).isEmpty())
        for (record in records) {
            assertFalse(record.isEligibleTrayDraft(requireNotNull(record.event.suggestion)))
        }
    }

    @Test
    fun keepsReplySuggestionsWithoutMatchingVersionAttempt() {
        val legacy = replyRecord("legacy", version = 1L, attempts = emptyList())
        val newerVersion = replyRecord(
            id = "newer",
            version = 3L,
            attempts = listOf(InboxSuggestionAttempt(version = 2L, status = "failed", retryable = false, text = "Old v2")),
        )
        val nonReply = replyRecord("agent", version = 1L, kind = "agent")
        val handback = replyRecord("handback", version = 1L, handback = true)
        val done = replyRecord("done", version = 1L, doneAt = "2026-11-18T13:00:00Z")

        val drafts = assistantInboxTrayDrafts(listOf(legacy, newerVersion, nonReply, handback, done))
        assertEquals(listOf("legacy", "newer"), drafts.map { it.itemId })
        assertTrue(legacy.isEligibleTrayDraft(requireNotNull(legacy.event.suggestion)))
        assertTrue(newerVersion.isEligibleTrayDraft(requireNotNull(newerVersion.event.suggestion)))
    }

    @Test
    fun excludesReplySuggestionsWithActiveLocalUncertainLock() {
        val locked = replyRecord("locked-1", version = 2L)
        val unaffected = replyRecord("open-2", version = 1L)
        val repo = object : InboxRepository {
            override val entries = MutableStateFlow(emptyList<InboxEntry>())
            override val snapshot = MutableStateFlow(InboxSnapshot(records = listOf(locked, unaffected)))
            override suspend fun actOnSuggestion(request: SuggestionRequest): SuggestionOutcome {
                throw HubFailure(HubError.Timeout, "lost response", delivered = "unknown", retryable = false)
            }
            override suspend fun refresh() = Unit
            override fun conversation(feedId: String, startPosition: Long?) = flowOf(LarkConversation())
            override suspend fun loadOlder(feedId: String) = Unit
            override suspend fun refreshConversation(feedId: String) = Unit
            override suspend fun setDone(itemId: String, done: Boolean) = Unit
            override suspend fun readDraft(target: ReplyTarget): ReplyDraft? = null
            override suspend fun saveDraft(target: ReplyTarget, draft: ReplyDraft) = Unit
            override suspend fun reply(target: ReplyTarget, request: ReplyRequest) = Unit
            override suspend fun downloadFile(file: LarkPart.File): String = error("unused")
        }
        val navigator = object : Navigator {
            override fun navigate(key: NavKey) = Unit
            override fun back() = Unit
            override fun selectTab(tab: AppTab) = Unit
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box { InboxEventScreen(repo, InboxEventRoute("locked-1"), navigator) }
            }
        }
        rule.onNodeWithText("Send").performClick()
        rule.waitForIdle()

        val locks = observeLocalSuggestionAttemptLocks(repo).value
        assertEquals(listOf("open-2"), assistantInboxTrayDrafts(listOf(locked, unaffected), locks).map { it.itemId })
        assertFalse(locked.isEligibleTrayDraft(requireNotNull(locked.event.suggestion), locks))
        assertTrue(unaffected.isEligibleTrayDraft(requireNotNull(unaffected.event.suggestion), locks))

        // A newer suggestion version on the same item is eligible again in the tray.
        val newer = replyRecord("locked-1", version = 3L)
        assertTrue(newer.isEligibleTrayDraft(requireNotNull(newer.event.suggestion), locks))
    }
}
