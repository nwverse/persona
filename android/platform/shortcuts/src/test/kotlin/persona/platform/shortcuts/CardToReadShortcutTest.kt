package persona.platform.shortcuts

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.DelegatedAnswer
import persona.core.contracts.Interaction
import persona.core.contracts.Resolution
import persona.core.contracts.api.InteractionCenter

/**
 * Shortcuts ("Approve first pending") refuse to approve `terminal_only` / `answer_in` cards (#41220)
 * and direct the user to where the card can be answered.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class CardToReadShortcutTest {
    private val res get() = ApplicationProvider.getApplicationContext<Context>().resources

    private val orcaPermission = Interaction(
        id = "ix-orca",
        machineId = "box",
        sessionId = "s1",
        kind = "permission",
        toolName = "Bash",
        createdAt = "2026-12-25T10:00:00Z",
        terminalOnly = true,
        answerIn = "orca",
    )

    private val computerPlan = Interaction(
        id = "ix-plan",
        machineId = "box",
        sessionId = "s1",
        kind = "plan",
        plan = "1. Step",
        createdAt = "2026-12-25T10:00:00Z",
        terminalOnly = true,
    )

    private val hooksScreen = Interaction(
        id = "ix-hooks",
        machineId = "box",
        sessionId = "s1",
        kind = "screen",
        createdAt = "2026-12-25T10:00:00Z",
        terminalOnly = true,
    )

    @Test fun shortcutResolutionRefusesTerminalOnlyCardsAndApproveFirstEntersNeedsApp() = runTest {
        assertNull(ShortcutText.resolution(orcaPermission))
        assertNull(ShortcutText.resolution(computerPlan))
        assertEquals(true, ShortcutText.resolution(orcaPermission.copy(terminalOnly = null, answerIn = null))?.allow)

        var resolved = 0
        val model = ApproveFirstModel(
            res = res,
            paired = { true },
            center = FakeCenter(listOf(orcaPermission)) { resolved++ },
            machines = { emptyList() },
        )
        model.load()
        val state = model.state.value
        assertTrue("expected NeedsApp but got $state", state is ApproveState.NeedsApp)
        assertEquals("ix-orca", (state as ApproveState.NeedsApp).request.id)
        assertNull(model.approve(locked = false))
        assertEquals(0, resolved)
    }

    @Test fun englishNeedsAppCopyNamesWhereToAnswer() {
        assertEquals(
            "This version of Orca takes the answer only in Orca itself, on the computer or in its phone app.",
            ShortcutText.needsApp(res, orcaPermission),
        )
        assertEquals(
            "This session can't be answered from here. Answer it on the computer.",
            ShortcutText.needsApp(res, computerPlan),
        )
        assertEquals(
            "Review the hooks in the original Codex terminal.",
            ShortcutText.needsApp(res, hooksScreen),
        )
    }

    @Config(sdk = [35], qualifiers = "zh")
    @Test fun chineseNeedsAppCopyNamesWhereToAnswer() {
        assertEquals(
            "这个版本的 Orca 只接受在 Orca 里回答：请在电脑上的 Orca 或它的手机 App 里回答。",
            ShortcutText.needsApp(res, orcaPermission),
        )
        assertEquals(
            "当前会话无法在此回复，请在电脑上处理。",
            ShortcutText.needsApp(res, computerPlan),
        )
    }

    @Config(sdk = [35], qualifiers = "ja")
    @Test fun japaneseNeedsAppCopyNamesWhereToAnswer() {
        assertEquals(
            "このバージョンの Orca では、回答できるのは Orca だけです。コンピューターの Orca か、そのスマートフォンアプリで回答してください。",
            ShortcutText.needsApp(res, orcaPermission),
        )
        assertEquals(
            "このセッションはここでは回答できません。コンピューターで回答してください。",
            ShortcutText.needsApp(res, computerPlan),
        )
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
}
