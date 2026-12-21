package persona.feature.chat

import androidx.compose.material3.Text
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.api.*

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-w360dp-h780dp-xhdpi")
class PrivateOutboxUiTest {
    @get:Rule val rule = createComposeRule()
    private val calls = mutableListOf<String>()
    private val fake = object : ChatActions {
        var state = "held"
        var enabled = true
        var reply: String? = null
        var rejected: String? = null
        var messageId = "m"
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
        override suspend fun privateOutbox(session: Session, command: OutboxCommand): OutboxView {
            calls.add(command.action)
            when (command.action) {
                "release-once" -> {
                    state = "unknown"
                    error("lost receipt")
                }
                "cancel" -> state = "cancelled"
                "enable" -> enabled = true
                "disable" -> enabled = false
                "hold" -> {
                    if (command.text == "wrong") {
                        rejected = requireNotNull(command.id)
                        error("hold rejected")
                    }
                    rejected?.let { assertEquals(it, command.id) }
                    assertEquals("private", command.text)
                    messageId = requireNotNull(command.id)
                    state = "held"
                }
            }
            return OutboxView("s", calls.size.toString(), enabled, listOf(OutboxRow(messageId, state, reply)))
        }
    }
    private fun open() {
        rule.setContent { if (!PrivateOutbox(Session("pc", "s"), fake)) Text("ordinary") }
        rule.onNodeWithText("ordinary").assertDoesNotExist()
        rule.onNodeWithText("关闭隐私模式").assertIsNotEnabled()
    }

    @Test fun toggleHoldAndReturnToOrdinaryComposer() {
        fake.enabled = false
        fake.state = "cancelled"
        rule.setContent { if (!PrivateOutbox(Session("pc", "s"), fake)) Text("ordinary") }
        rule.onNodeWithText("ordinary").assertExists()
        rule.onNodeWithText("开启隐私模式").performClick()
        rule.onNodeWithText("ordinary").assertDoesNotExist()
        rule.onNode(hasSetTextAction()).performScrollTo().performTextInput("private")
        rule.onNodeWithText("存为待发").performScrollTo().performClick()
        rule.onNodeWithText("待发 · 已存电脑", substring = true).assertExists()
        rule.onNodeWithText("关闭隐私模式").assertIsNotEnabled()
        rule.onNodeWithText("取消待发").performScrollTo().performClick()
        rule.onNodeWithText("关闭隐私模式").performScrollTo().performClick()
        rule.onNodeWithText("ordinary").assertExists()
        assertEquals(listOf("status", "enable", "hold", "cancel", "disable"), calls)
    }

    @Test fun pollsOnlyStatusAndShowsFinalReplyAfterConsumption() {
        fake.state = "queued"
        fake.reply = "TEST-REPLY"
        open()
        rule.onNodeWithText("TEST-REPLY").assertDoesNotExist()
        fake.state = "consumed"
        rule.mainClock.advanceTimeBy(5500)
        rule.onNodeWithText("TEST-REPLY").assertExists()
        rule.mainClock.advanceTimeBy(12000)
        assertEquals(listOf("status", "status"), calls)
    }

    @Test fun editRejectedHoldAfterRefreshWithoutChangingId() {
        open()
        rule.onNode(hasSetTextAction()).performScrollTo().performTextInput("wrong")
        rule.onNodeWithText("存为待发").performScrollTo().performClick()
        rule.onNodeWithText("隐私待发箱 · 刷新").performScrollTo().performClick()
        rule.onNode(hasSetTextAction()).performScrollTo().performTextReplacement("private")
        rule.onNodeWithText("存为待发").performScrollTo().performClick()
        assertEquals(listOf("status", "hold", "status", "hold"), calls)
        assertEquals(fake.rejected, fake.messageId)
    }

    @Test fun transcriptShowsOnlyConsumedPairs() {
        rule.setContent {
            PrivateTranscript(OutboxView("s", "1", true, listOf(
                OutboxRow("a", "consumed", "answer", "question"),
                OutboxRow("b", "held", "hidden", "secret"),
                OutboxRow("c", "unknown", "wrong", "unverified"),
            )))
        }
        rule.onNodeWithText("question").assertExists()
        rule.onNodeWithText("answer").assertExists()
        rule.onNodeWithText("secret").assertDoesNotExist()
        rule.onNodeWithText("wrong").assertDoesNotExist()
    }

    @Test fun cancelDoesNotRelease() {
        open()
        rule.onNodeWithText("取消待发").performClick()
        rule.onNodeWithText("已取消", substring = true).assertExists()
        rule.onNodeWithText("关闭隐私模式").assertIsEnabled()
        assertEquals(listOf("status", "cancel"), calls)
    }

    @Test fun explicitConfirmationAndRecovery() {
        open()
        rule.onNodeWithText("继续一次").performClick()
        rule.onNodeWithText("入队后", substring = true).assertExists()
        assertEquals(listOf("status"), calls)
        rule.onNode(hasText("继续一次") and hasAnyAncestor(isDialog())).performClick()
        rule.onNodeWithText("状态未确认", substring = true).assertExists()
        rule.onNodeWithText("继续一次").assertIsNotEnabled()
        rule.onNodeWithText("隐私待发箱 · 刷新").performClick()
        rule.onNodeWithText("结果未知", substring = true).assertExists()
        rule.onNodeWithText("继续一次").assertDoesNotExist()
        rule.onNodeWithText("取消待发").assertDoesNotExist()
        rule.onNodeWithText("ordinary").assertDoesNotExist()
        assertEquals(listOf("status", "release-once", "status"), calls)
    }
}
