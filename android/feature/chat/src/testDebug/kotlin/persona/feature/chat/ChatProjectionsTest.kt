package persona.feature.chat

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.data.ObservedLink
import persona.core.data.ObservedTitle
import persona.core.domain.answer.approvalAction

/** Exercise the real Android decisions separately from the data module's host-JNI tests. */
class ChatProjectionsTest {
    private fun cases(path: String) = Json.parseToJsonElement(File(System.getProperty("persona.repo.root"), path).readText())
        .jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content

    @Test fun onlyAssistantRepliesSubmitTheActualLanguageDecisionOncePerItem() {
        val reply = Item("id", role = "assistant", kind = "text", text = "short", fullSize = 700, textLang = "en")
        val other = reply.copy(id = "old", textLang = null, fullSize = null)
        val ignored = listOf(reply.copy(kind = "tool_result"), reply.copy(role = "user"), reply.copy(text = null),
            reply.copy(withdrawn = true), reply.copy(kind = "thinking"), reply.copy(text = ""))
        val decisions = mutableListOf<String>()
        repeat(100) {
            for (item in ignored + reply + other) {
                observeReplyLanguage(item, "en-US", item.textLang == null) { text, size, hint, locale, offer ->
                    assertEquals("short", text)
                    decisions += "$size:$hint:$locale:$offer"
                }
            }
        }
        assertEquals(listOf("700:en:en-US:false", "0:null:en-US:true"), decisions)
    }

    @Test fun classifyActualChatUrlsWithoutOpeningAnything() {
        val cases = cases("spec/fixtures/link-routing/url-classification.json")
        assertEquals(50, cases.size)
        val differences = mutableListOf<String>()
        for (case in cases) {
            val web = ChatLinks.webUrl(case.text("url"))
            val actual = linkDecision(web)
            if (actual.name.lowercase() != case.text("expected")) differences.add(case.text("name"))
        }
        // The public-origin check excludes the fixture's local suffix. Chat trims surrounding
        // whitespace and recognizes some loopback spellings refused by the shared classifier.
        assertEquals(listOf("hex-only DNS label", "cloud metadata IPv4", "cloud metadata IPv4 with port", "cloud metadata IPv6",
            "cloud metadata hostname", "cloud metadata IPv4-mapped IPv6", "octal IPv4 literal", "hex IPv4 integer",
            "decimal IPv4 integer", "IPv6 zone id", "leading space"), differences)
        assertEquals(ObservedLink.Invalid, linkDecision(null))
    }

    @Test fun sensitiveRowsNeverSubmitAndInterleavedRepeatedReadsDoNotFloodTheWorker() {
        val input = buildJsonObject { put("command", JsonPrimitive("private")) }
        fun row(name: String) = Item("call", kind = "tool_use", toolName = name, toolInput = input)
        for (name in listOf("secret_run", "secret_handoff", "command_input", "x".repeat(513))) {
            for (prefix in listOf("", "mcp__persona__", "mcp__plugin_persona__", "mcp_persona_")) {
                observeToolPresentation(row(prefix + name)) { _, _ -> error("sensitive tool reached worker") }
            }
        }
        val rows = listOf(row("Bash"), row("Read"), row("x".repeat(512)))
        val links = listOf("https://example.com/once", "https://example.com/twice")
        val cards = listOf("mail_send", "conversation_send").map { Interaction(it, kind = "permission", toolName = it) }
        val actions = cards.map(::approvalAction)
        val submitted = mutableListOf<String>()
        val linkDecisions = mutableListOf<() -> ObservedLink>()
        val choices = mutableListOf<() -> ObservedTitle?>()
        repeat(100) {
            rows.forEach { item -> observeToolPresentation(item) { name, _ -> submitted.add(name) } }
            links.forEach { link -> observeChatWebLink(link, link) { _, choose -> linkDecisions.add(choose) } }
            cards.forEachIndexed { i, card -> observePermissionTitle(card, actions[i]) { choices.add(it) } }
        }
        assertEquals(rows.map { it.toolName }, submitted)
        assertEquals(List(2) { ObservedLink.Public }, linkDecisions.map { it() })
        assertEquals(listOf(ObservedTitle.Choice.Mail, ObservedTitle.Choice.Message), choices.map { it()?.choice })
    }

    @Test fun compareOnlyTheUntranslatedChoiceNeverASummaryOrSecret() {
        val cases = cases("spec/fixtures/permission-title/cases.json")
        assertEquals(16, cases.size)
        var same = 0
        val different = mutableListOf<String>()
        val unsupported = mutableListOf<String>()
        for (case in cases) {
            val input = case.getValue("input").jsonObject
            val command = input["command"]
            val card = Interaction("card", kind = "permission", toolName = input["tool_name"]?.jsonPrimitive?.content,
                toolInput = command?.let { buildJsonObject { put("command", it) } })
            val local = titleDecision(card, approvalAction(card))
            val expected = case.getValue("expected").jsonObject
            when {
                local == null -> unsupported.add(case.text("name"))
                local.choice.key != expected.text("key") || local.what != expected["values"]?.jsonObject?.text("what").orEmpty() ->
                    different.add(case.text("name"))
                else -> same++
            }
        }
        // Android knows create, mail and message actions here. Alias tools and unnamed shell
        // actions use the headline, whose interpolation is the tool, not the first command line.
        assertEquals(listOf("persona_tool_todo_complete", "persona_tool_todo_update", "persona_tool_schedule_followup",
            "persona_tool_schedule_routine", "ol_calendar_event", "ol_todo_update", "ol_message_in_a_chat",
            "ol_path_nobody_named", "plain_command", "a_long_command_is_cut_to_its_first_line"), different)
        assertEquals(listOf("persona_tool_kb_update", "tool_nobody_named", "nothing_to_go_by"), unsupported)
        assertEquals(3, same)
        val plain = Interaction("card", kind = "permission", toolName = "other")
        assertEquals(ObservedTitle.Choice.Fallback, titleDecision(plain, approvalAction(plain))?.choice)
        for (card in listOf(plain.copy(summary = "private"), plain.copy(toolTitle = "private"),
            plain.copy(toolName = "Edit", editableText = "private"), plain.copy(toolName = "mcp__persona__mail_send"),
            plain.copy(toolName = "PowerShell", toolInput = buildJsonObject { put("command", JsonPrimitive("ol POST /todos")) }),
            plain.copy(toolInput = buildJsonObject { put("cmd", JsonPrimitive("private")) }),
            plain.copy(toolName = "Bash", toolInput = buildJsonObject { put("command", JsonPrimitive("gh pr comment 1")) }),
            plain.copy(secret = true), plain.copy(toolName = "secret_run"), plain.copy(toolName = "secret_handoff"),
            plain.copy(toolName = "command_input"), plain.copy(kind = "question"),
            plain.copy(toolName = "Bash", toolInput = buildJsonObject { put("command", JsonPrimitive(1)) }))) {
            assertNull(titleDecision(card, approvalAction(card)))
        }
    }
}
