package persona.core.data

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.put
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.AvailableAction
import persona.core.rustcore.RustCoreProjections

/** The ordered matrix cell, before notification sorting, card filters or answer construction. */
internal class ShadowApprovalPolicyAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::approvalPolicy,
) {
    fun observe(entry: AnswerEntry, kind: String, locked: Boolean, actions: List<AvailableAction>) =
        worker.submit(ProjectionKind.ApprovalPolicy, actions.size) {
            // Kotlin returns an empty list for other interaction kinds. The native query is closed.
            when (kind) {
                "plan", "permission", "question", "screen" -> Unit
                else -> return@submit ProjectionRule.Unsupported
            }
            val input = buildJsonObject {
                put("profile", "unified")
                put("entry", entry.wire)
                put("kind", kind)
                put("locked", locked)
            }
            val local = buildJsonObject { put("actions", JsonArray(actions.map(::action))) }
            projectSnapshot(input, project, strict = true) {
                if (it == local) ProjectionRule.Match else ProjectionRule.ApprovalActions
            }
        }

    // Retry is local only. A locked, platform-default action has explicit null gates, not false.
    private fun action(item: AvailableAction) = buildJsonObject {
        put("id", item.id.wire)
        put("authentication", item.authentication.wire)
        put("requires_unlock", item.requiresUnlock)
        put("available_now", item.availableNow)
        item.mode?.let { put("mode", it) }
        item.input?.let { put("input", it) }
        item.maxOptions?.let { put("max_options", it) }
        if (item.requirements.isNotEmpty()) put("requirements", Json.encodeToJsonElement(item.requirements.map { it.wire }))
    }
}
