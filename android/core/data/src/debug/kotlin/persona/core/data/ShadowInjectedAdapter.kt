package persona.core.data

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Injected
import persona.core.contracts.JsonCodec
import persona.core.contracts.ProtocolCompatibility
import persona.core.rustcore.RustCoreProjections

/** Only the unmarked text fallback is shared. JSON null is a successful non-match. */
internal class ShadowInjectedAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::injected,
) {
    fun observe(text: String, local: Injected?) = worker.submit(ProjectionKind.Injected, 1) {
        if (text.length > 65_536 || text.encodeToByteArray().size > 65_536 || local?.kind == "extension_event" ||
            local?.state == "supervise" || local?.todoId != null || local?.level != null) return@submit ProjectionRule.Unsupported
        // A persisted source (including malformed metadata) can veto the Kotlin parser before it runs.
        if ("message-source" in text && ProtocolCompatibility.findLeadingContextBlocks(text).first.any {
                "message-source" in it.attributes
            }) return@submit ProjectionRule.Unsupported
        projectSnapshot(buildJsonObject { put("text", text) }, project, strict = true) { reply ->
            if (reply !== JsonNull) validate(reply.jsonObject)
            // An empty wake reason is legal. The shared wire format omits an empty title, while
            // Kotlin preserves the empty capture. Whitespace and nonempty reasons must still compare.
            val expected = local?.let {
                val notice = if (it.kind == "followup" && it.state == "wake" && it.title == "") it.copy(title = null) else it
                JsonCodec.encodeToJsonElement(Injected.serializer(), notice)
            } ?: JsonNull
            when {
                reply == expected -> ProjectionRule.Match
                reply === JsonNull || expected === JsonNull -> ProjectionRule.NoticeRecognition
                reply.jsonObject - "line" != expected.jsonObject - "line" -> ProjectionRule.NoticeFields
                else -> ProjectionRule.NoticeLine
            }
        }
    }

    private fun validate(result: JsonObject) {
        val kind = result.getValue("kind").strictText()
        val state = result.getValue("state").strictText()
        check(result.getValue("line").strictText().isNotEmpty())
        check(when (kind) {
            "task_notice" -> state in setOf("done", "needs", "interrupted", "failed") && "title" in result
            "followup" -> state == "wake" || state in setOf("once", "daily", "interval") && "title" in result
            "system" -> state == "lost_tasks"
            else -> false
        })
        for ((key, value) in result) {
            check(value.strictText().isNotEmpty())
            when (key) {
                "kind", "state", "line" -> Unit
                "title" -> check(kind != "system")
                "machine" -> check(kind == "task_notice")
                "detail" -> check(kind == "followup" && state != "wake")
                else -> error("Unexpected notice field")
            }
        }
    }
}
