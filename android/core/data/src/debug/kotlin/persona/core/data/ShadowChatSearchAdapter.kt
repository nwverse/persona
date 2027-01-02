package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.generated.ClientMsgID
import persona.core.domain.messageText
import persona.core.domain.toolBaseName
import persona.core.domain.views.AssistantFences
import persona.core.rustcore.RustCoreProjections

/** Chat search consumes ordered fields, not the hub's separate owner-only index. */
internal class ShadowChatSearchAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::chatSearch,
) {
    fun observe(item: Item, local: List<Pair<String, String>>) = worker.submit(ProjectionKind.ChatSearch, 1) {
        if (local.size > MAX_PROJECTION_RECORDS || local.any { it.first !in fieldGroups } || !supported(item)) {
            return@submit ProjectionRule.Unsupported
        }
        val input = buildJsonObject {
            put("id", item.id)
            put("seq", item.seq)
            put("kind", item.kind)
            put("role", item.role)
            put("withdrawn", item.withdrawn)
            if (item.injected == null) put("text", item.text)
            item.injected?.let { mark -> put("injected", buildJsonObject {
                put("kind", mark.kind)
                put("line", mark.line)
                put("detail", mark.detail)
            }) }
            if (item.kind == "text" && item.role == "user") {
                put("from", item.from)
                item.clientMsgId?.let { put("client_msg_id", JsonCodec.encodeToJsonElement(ClientMsgID(it))) }
                item.source?.let { put("source", buildJsonObject { put("kind", it.kind) }) }
            }
            if (item.kind == "tool_use") {
                put("tool_name", item.toolName)
                item.toolInput?.let { put("tool_input", it) }
            }
            item.task?.let { note -> put("task", buildJsonObject {
                put("title", note.title)
                put("detail", note.detail)
                put("status", note.status)
            }) }
            item.visualization?.let { put("visualization", buildJsonObject { put("title", it.title) }) }
        }
        projectSnapshot(input, project, strict = true) { result ->
            val row = result.jsonObject
            check(row.keys == setOf("fields", "index"))
            if (row["index"] !== JsonNull) row.getValue("index").strictText()
            val fields = row.getValue("fields").jsonArray.map { pair ->
                check(pair.jsonArray.size == 2)
                pair.jsonArray[0].strictText() to pair.jsonArray[1].strictText()
            }
            if (fields == local) ProjectionRule.Match else ProjectionRule.ChatFields
        }
    }

    private fun supported(item: Item): Boolean {
        if (item.id.isBlank() || item.role.isBlank() || item.kind !in searchable || item.fullSize != null ||
            item.stored?.complete == false || item.botmux != null || item.toolViews.isNotEmpty() || item.fold != null) return false
        val text = item.text.orEmpty()
        val note = item.task
        if (listOf(item.id, item.role, text, item.toolName, item.from, item.clientMsgId, item.source?.kind,
                note?.title, note?.detail, note?.status, item.visualization?.title).any { !compatible(it) }) return false
        item.injected?.let { mark ->
            // Kotlin joins present parts; Rust joins nonblank parts. Do not manufacture a line
            // from the model prompt or pass the underlying prompt along with the display mark.
            if (item.kind != "text" || item.role != "user" || mark.kind.isBlank() || !compatible(mark.kind) ||
                !compatible(mark.line) || !compatible(mark.detail) ||
                (mark.detail != null && (mark.line.isBlank() || mark.detail.isNullOrBlank()))) return false
        }
        return when (item.kind) {
            "text" -> if (item.role == "user") item.injected != null || userText(item, text)
                else !AssistantFences.mentions(text) && text.none { it in '\uDB80'..'\uDBFF' }
            "visualization" -> item.visualization?.let { it.name == it.title } ?: true
            "tool_use" -> toolBaseName(item.toolName.orEmpty().trim()) !in sensitive && ToolBudget().accept(item.toolInput, 0)
            else -> true
        }
    }

    private fun userText(item: Item, text: String): Boolean {
        // Restrict markup to a simple, losslessly quoted context. Attachments can insert a newline
        // on Android, context bodies trim differently, and legacy notices can gain a localized line.
        val owner = !item.clientMsgId.isNullOrEmpty() || !item.from.isNullOrEmpty()
        val words = if ('<' in text) {
            if (!owner) return false
            val quote = simpleQuote.matchEntire(text) ?: return false
            if (quote.groupValues.drop(1).any { it != it.trim() }) return false
            quote.groupValues[3]
        } else text.trim()
        // Stripping a leading quote can expose a legacy photo note at column zero.
        if (words.contains("&lt;", ignoreCase = true) || "[Image #" in words ||
            messageText(words, files = false).text != words) return false
        if (owner) return true
        val head = words
        return !head.startsWith("Approval ") && !head.startsWith("Question ") &&
            !head.startsWith("This is an event reported by an extension") && head.firstOrNull()?.isLetterOrDigit() != false
    }

    // Bound recursion before serialization. Preserve key order and non-string leaves in the request.
    private class ToolBudget {
        private var remaining = 131_072
        private var nodes = MAX_PROJECTION_RECORDS
        fun accept(value: JsonElement?, depth: Int): Boolean {
            if (depth > 32 || --nodes < 0) return false
            return when (value) {
                null, JsonNull -> true
                is JsonObject -> value.all { (key, child) -> fits(key) && accept(child, depth + 1) }
                is JsonArray -> value.all { accept(it, depth + 1) }
                is JsonPrimitive -> fits(value.content) && (value.isString || value.booleanOrNull != null ||
                    value.doubleOrNull?.isFinite() == true)
            }
        }
        private fun fits(text: String): Boolean {
            remaining -= text.length
            return remaining >= 0 && compatible(text)
        }
    }

    private companion object {
        val fieldGroups = setOf("text", "quoted", "thinking", "tool_name", "tool_input", "tool_output", "event")
        val searchable = setOf("text", "thinking", "tool_use", "tool_result", "notice", "recap", "visualization")
        val sensitive = setOf("secret_run", "secret_handoff", "command_input")
        val simpleQuote = Regex("""<persona-context kind="context" title="([^"<>&]*)">([^<>&]*)</persona-context>\s*([^<]*)""")

        // Kotlin and Rust disagree on these whitespace scalars in trim / isBlank.
        fun compatible(text: String?) = text == null || (text.length <= 65_536 &&
            text.none { it in '\u001C'..'\u001F' || it == '\u0085' })
    }
}
