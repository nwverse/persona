package persona.platform.notify

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.DelegatedAnswer
import persona.core.contracts.DialogOption
import persona.core.contracts.FleetItem
import persona.core.contracts.FleetState
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.NotifyEvent
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.contracts.ScreenDialog
import persona.core.contracts.Session
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.SessionsRepository

/**
 * Notifications for `terminal_only` / `answer_in` cards (#41220): posted without answer buttons,
 * body states where to answer in en/zh/ja, ongoing status omits actions, and action executor fails closed.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class CardToReadNotificationTest {
    private val context: Context get() = ApplicationProvider.getApplicationContext()

    private val orcaPermission = Interaction(
        id = "ix-orca-perm",
        machineId = "box",
        sessionId = "s1",
        kind = "permission",
        toolName = "Bash",
        summary = "git status",
        terminalOnly = true,
        answerIn = "orca",
    )

    private val orcaPlan = Interaction(
        id = "ix-orca-plan",
        machineId = "box",
        sessionId = "s1",
        kind = "plan",
        plan = "1. Read spec\n2. Build Android UI",
        terminalOnly = true,
        answerIn = "orca",
    )

    private val orcaFlattenedQuestions = Interaction(
        id = "ix-orca-q",
        machineId = "box",
        sessionId = "s1",
        kind = "question",
        terminalOnly = true,
        answerIn = "orca",
        questions = listOf(
            Question(
                question = "1. Which branch?\n• main — production\n• dev\n\n2. Run tests?\n• Yes\n• No\n\n3. Tag release?\n• Yes\n• No",
                options = emptyList(),
            ),
        ),
    )

    private val computerPermission = orcaPermission.copy(id = "ix-comp-perm", answerIn = null)

    private val hooksScreen = Interaction(
        id = "ix-hooks",
        machineId = "box",
        sessionId = "s1",
        kind = "screen",
        dialog = ScreenDialog(
            question = "Review Codex hooks",
            detail = "pre-commit",
            options = listOf(DialogOption("1", "Approve"), DialogOption("2", "Reject")),
        ),
        terminalOnly = true,
    )

    @Test fun notificationPolicyOmitsAllActionsAndRefusesResolutionForTerminalOnlyCards() {
        for (card in listOf(orcaPermission, orcaPlan, orcaFlattenedQuestions, computerPermission, hooksScreen)) {
            assertTrue("expected no actions for ${card.id}", NotificationPolicy.actions(card).isEmpty())
            assertNull(NotificationPolicy.resolution(card, "allow", null))
            assertNull(NotificationPolicy.resolution(card, "deny", null))
            assertNull(NotificationPolicy.resolution(card, "approve_edits", null))
            assertNull(NotificationPolicy.resolution(card, "answer.0", null))
            assertNull(NotificationPolicy.resolution(card, "option.1", null))
        }
        // Normal card without terminal_only keeps its actions.
        val normal = orcaPermission.copy(terminalOnly = null, answerIn = null)
        assertEquals(listOf("deny", "allow"), NotificationPolicy.actions(normal).map { it.key })
        assertEquals(true, NotificationPolicy.resolution(normal, "allow", null)?.allow)
    }

    @Test fun executorReturnsReadOnlyWithoutResolvingTerminalOnlyCard() = runTest {
        var resolved = 0
        val center = FakeCenter(listOf(orcaPermission)) { resolved++ }
        val executor = NotificationActionExecutor(center, claim = { true })
        assertEquals(
            NotificationActionResult.ReadOnly,
            executor.execute(orcaPermission.id, "allow", reply = null, locked = { false }),
        )
        assertEquals(0, resolved)
    }

    @Test fun ongoingStatusOmitsActionButtonsForTerminalOnlyCard() {
        val fleet = FleetState(
            phase = "needsYou",
            needsYou = 1,
            items = listOf(FleetItem(id = "box/s1", title = "Orca chat", kind = "permission", interaction = orcaPermission.id)),
        )
        val status = OngoingStatus.from(ConnectionState.Online, fleet, pending = listOf(orcaPermission))
        assertNull(status.action)
        assertEquals(1, status.needsYou)

        val normal = OngoingStatus.from(ConnectionState.Online, fleet, pending = listOf(orcaPermission.copy(terminalOnly = null, answerIn = null)))
        assertNotNull(normal.action)
    }

    @Test fun deliveryStillPostsTerminalOnlyCardsUnlikeSupervisorHeld() = runTest {
        val center = FakeCenter(listOf(orcaPermission))
        val posted = mutableListOf<String>()
        val delivery = NotificationDelivery(
            interactions = center,
            sessions = FakeSessions(),
            suppressed = { false },
            postInteraction = { ix, _, _ -> posted += ix.id },
            postNotify = {},
            retract = {},
            preferences = { DeviceNotificationPreferences(input = true) },
        )
        delivery.accept(NotifyEvent(kind = "interaction", machineId = "box", sessionId = "s1", interactionId = orcaPermission.id))
        assertEquals(listOf(orcaPermission.id), posted)
    }

    @Test fun englishNotificationCopyStatesWhereToAnswerAndFormatsFlattenedQuestions() {
        val (permLine, permDetail) = requestCopy(context, orcaPermission)
        assertTrue(permLine.contains("Answer it in Orca, on the computer or in its phone app."))
        assertTrue(permDetail.endsWith("\nAnswer it in Orca, on the computer or in its phone app."))

        val (_, qDetail) = requestCopy(context, orcaFlattenedQuestions)
        assertEquals(
            "1. Which branch?\nmain / dev\n2 more questions\nAnswer it in Orca, on the computer or in its phone app.",
            qDetail,
        )

        val (_, compDetail) = requestCopy(context, computerPermission)
        assertTrue(compDetail.endsWith("\nAnswer it on the computer."))

        val (_, hooksDetail) = requestCopy(context, hooksScreen)
        assertTrue(hooksDetail.endsWith("\nReview the hooks in the original Codex terminal."))
    }

    @Test fun ordinaryThreeParagraphQuestionKeepsAllParagraphsWithoutFakeMoreQuestions() {
        val threeParagraphs = "First paragraph sets the context.\n\nSecond paragraph explains the trade-off.\n\nThird paragraph asks what you prefer?"
        val ordinary = Interaction(
            id = "ix-ordinary-3p",
            machineId = "box",
            sessionId = "s1",
            kind = "question",
            questions = listOf(Question(question = threeParagraphs, options = emptyList())),
        )
        val (line, detail) = requestCopy(context, ordinary)
        assertEquals(threeParagraphs, line)
        assertEquals(threeParagraphs, detail)

        // Even numbered paragraphs on an ordinary card (not terminal_only + answer_in) stay one intact question.
        val numberedOrdinary = ordinary.copy(
            id = "ix-ordinary-numbered",
            questions = listOf(Question(question = "1. First point\n• detail\n\n2. Second point\n• more", options = emptyList())),
        )
        val (numLine, numDetail) = requestCopy(context, numberedOrdinary)
        assertEquals("1. First point\n• detail\n\n2. Second point\n• more", numLine)
        assertEquals("1. First point\n• detail\n\n2. Second point\n• more", numDetail)

        // A terminal_only card without answer_in is never flattened either.
        val terminalOnlyNoApp = numberedOrdinary.copy(id = "ix-term-no-app", terminalOnly = true, answerIn = null)
        val (_, noAppDetail) = requestCopy(context, terminalOnlyNoApp)
        assertEquals(
            "1. First point\n• detail\n\n2. Second point\n• more\nAnswer it on the computer.",
            noAppDetail,
        )

        // A single multi-paragraph question on an Orca card (not numbered 1./2.) keeps all three paragraphs too.
        val orcaSingleThreeParagraphs = ordinary.copy(id = "ix-orca-3p", terminalOnly = true, answerIn = "orca")
        val (_, orcaDetail) = requestCopy(context, orcaSingleThreeParagraphs)
        assertEquals(
            "$threeParagraphs\nAnswer it in Orca, on the computer or in its phone app.",
            orcaDetail,
        )
    }

    @Config(sdk = [35], qualifiers = "zh")
    @Test fun chineseNotificationCopyUsesLocalizedWhereToAnswerText() {
        val (_, orcaDetail) = requestCopy(context, orcaPermission)
        assertTrue(orcaDetail.endsWith("\n请在 Orca 里回答：电脑上的 Orca 或它的手机 App。"))

        val (_, compDetail) = requestCopy(context, computerPermission)
        assertTrue(compDetail.endsWith("\n请在电脑上回答。"))

        val (_, hooksDetail) = requestCopy(context, hooksScreen)
        assertTrue(hooksDetail.endsWith("\n请在原 Codex 终端审阅这些 hooks。"))
    }

    @Config(sdk = [35], qualifiers = "ja")
    @Test fun japaneseNotificationCopyUsesLocalizedWhereToAnswerText() {
        val (_, orcaDetail) = requestCopy(context, orcaPermission)
        assertTrue(orcaDetail.endsWith("\nOrca（コンピューターまたはスマートフォンアプリ）で回答してください。"))

        val (_, compDetail) = requestCopy(context, computerPermission)
        assertTrue(compDetail.endsWith("\nコンピューターで回答してください。"))

        val (_, hooksDetail) = requestCopy(context, hooksScreen)
        assertTrue(hooksDetail.endsWith("\n元の Codex ターミナルでフックを確認してください。"))
    }

    private class FakeCenter(initial: List<Interaction>, private val onResolve: () -> Unit = {}) : InteractionCenter {
        override val pending = MutableStateFlow(initial)
        override val arrivals = MutableSharedFlow<Interaction>()
        override val lostAnswers = MutableSharedFlow<Unit>()
        override val delegated = MutableStateFlow(emptyList<DelegatedAnswer>())
        override val reanswered = MutableStateFlow(emptyMap<String, Map<String, String>>())
        override suspend fun refresh() = Unit
        override suspend fun resolve(id: String, resolution: Resolution) { onResolve() }
        override fun dropDelegated(id: String) = Unit
        override suspend fun reanswer(id: String, answers: Map<String, String>, manager: String?) = Unit
    }

    private class FakeSessions : SessionsRepository {
        override val sessions = MutableStateFlow(emptyList<Session>())
        override val machines = MutableStateFlow(emptyList<Machine>())
        override suspend fun refresh() = Unit
    }
}
