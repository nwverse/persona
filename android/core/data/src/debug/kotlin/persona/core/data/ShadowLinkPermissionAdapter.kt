package persona.core.data

import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.rustcore.RustCoreProjections

/** Neutral outcomes of the client's readers, not navigation targets, translated titles or approval actions. */
enum class ObservedLink { Public, Private, Invalid }

class ObservedTitle(val tool: String, val command: String, val choice: Choice, val what: String = "") {
    enum class Choice(val key: String) {
        Create("permission_todo_create"), Edit("permission_todo_update"), Mail("permission_mail_send"),
        Message("permission_message_send"), Fallback("permission_run_fallback"),
    }
}

internal class ShadowLinkPermissionAdapter(
    private val worker: ShadowProjectionWorker,
    private val projectLink: (String) -> String = RustCoreProjections::linkRouting,
    private val projectTitle: (String) -> String = RustCoreProjections::permissionTitle,
) {
    fun link(url: String, decision: () -> ObservedLink) = worker.submit(ProjectionKind.LinkRouting, 1) {
        if (url.length > 8192 || url.encodeToByteArray().size > 8192) return@submit ProjectionRule.Unsupported
        val local = decision()
        projectSnapshot(buildJsonObject { put("url", url) }, projectLink, strict = true) {
            val actual = when (it.strictText()) {
                "public" -> ObservedLink.Public
                "private" -> ObservedLink.Private
                "invalid" -> ObservedLink.Invalid
                // Android has no equivalent class. Do not report it as an ordinary private host.
                "metadata" -> return@projectSnapshot ProjectionRule.LinkMetadata
                else -> return@projectSnapshot ProjectionRule.Failure
            }
            if (actual == local) ProjectionRule.Match else ProjectionRule.LinkClass
        }
    }

    fun title(decision: () -> ObservedTitle?) = worker.submit(ProjectionKind.PermissionTitle, 1) {
        val local = decision() ?: return@submit ProjectionRule.Unsupported
        if (local.tool.length > 512 || local.command.length > 4096) return@submit ProjectionRule.Unsupported
        val request = buildJsonObject { put("tool_name", local.tool); put("command", local.command) }
        projectSnapshot(request, projectTitle, strict = true) {
            val spec = it.jsonObject
            val key = spec.getValue("key").strictText()
            val fallback = key == ObservedTitle.Choice.Fallback.key
            if (fallback) {
                val values = spec.getValue("values").jsonObject
                check(spec.size == 2 && values.size == 1 && values.getValue("what").strictText().isNotEmpty())
            } else {
                check(spec.size == 1 && (key in otherKeys || ObservedTitle.Choice.entries.any { choice -> choice.key == key }))
            }
            when {
                local.choice.key != key -> ProjectionRule.PermissionKey
                fallback && spec.getValue("values").jsonObject["what"] != JsonPrimitive(local.what) -> ProjectionRule.PermissionFallback
                else -> ProjectionRule.Match
            }
        }
    }

    private val otherKeys = setOf("", "permission_todo_complete", "permission_reminder_set", "permission_routine_set",
        "permission_knowledge_write", "permission_calendar_event_add")
}

internal fun JsonElement.strictText(): String {
    check(this is JsonPrimitive && isString)
    return content
}
