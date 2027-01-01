package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.PaseoAgent
import persona.core.domain.injectedOf

class NoticeNameProjectionsTest {
    @Test fun onlyTheUnmarkedCompleteItemsAreSubmittedOnceAcrossReaders() {
        val raw = "🔔 任务「x」做完了\n这是 Persona 的任务通知"
        val item = Item("a", role = "user", kind = "text", text = raw)
        val mark = Injected("followup", "once", line = "private")
        val plain = item.copy(id = "b", text = "ordinary")
        val samples = listOf(item, plain, item.copy(injected = mark), item.copy(role = "assistant"),
            item.copy(kind = "tool_result"), item.copy(clientMsgId = ""), item.copy(from = ""),
            item.copy(withdrawn = true), item.copy(source = MessageSource("peer")), item.copy(fullSize = 70_000),
            item.copy(text = "x".repeat(65_537)))
        val calls = mutableListOf<Pair<String, Injected?>>()
        val rows = samples.map { it to injectedOf(it) }
        repeat(1000) {
            for ((sample, decision) in rows) observeInjected(sample, decision) { text, local -> calls.add(text to local) }
        }
        assertEquals(listOf(raw to injectedOf(item), "ordinary" to null), calls)
        assertEquals(mark, injectedOf(item.copy(injected = mark)))
        assertEquals(listOf("event" to injectedOf(item)!!.line), item.searchFields())
        assertEquals(listOf("text" to "ordinary"), plain.searchFields())
    }

    @Test fun progressUsesTheChosenProductWithoutInventingADefaultOrReplacingTheAnswer() {
        assertEquals("Codex", executionAgentName(PaseoAgent, "codex"))
        assertEquals("TRAE CLI", executionAgentName("trae-cli", null))
        assertEquals("Pi", executionAgentName("pi", null))
        assertEquals("OpenCode", executionAgentName("Open.Code", null))
        assertEquals("label", executionAgentName("other", null, " label "))
        assertEquals("Cursor", executionAgentName(null, "cursor-agent", allowLauncherOnly = true))
        assertNull(executionAgentName(null, "codex"))
        assertNull(executionAgentName("unknown", null))
        val calls = mutableListOf<Triple<String, String?, String>>()
        fun collect(kind: String, label: String?, name: String) { calls.add(Triple(kind, label, name)) }
        observeExecutionName(null, null, null, ::collect)
        observeExecutionName("custom", null, null, ::collect)
        observeExecutionName("other", "label", "label", ::collect)
        assertEquals(listOf(Triple("other", "label", "label")), calls)
    }
}
