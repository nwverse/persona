package persona.core.data

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import kotlinx.serialization.json.put
import persona.core.domain.StarPromptEvent
import persona.core.domain.StarPromptState
import persona.core.domain.StarPromptStep
import persona.core.domain.showsStarCard
import persona.core.domain.showsStarPill
import persona.core.rustcore.RustCoreProjections

/** Never resample the clock or the store. A second event may have been persisted before this job starts. */
internal class ShadowStarPromptAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::starPrompt,
) {
    fun observe(before: StarPromptState, event: StarPromptEvent?, now: Long, step: StarPromptStep) =
        worker.submit(ProjectionKind.StarPrompt, 1) {
            if (now < 0 || !before.valid() || !step.state.valid()) return@submit ProjectionRule.Unsupported
            val request = buildJsonObject {
                put("state", before.snapshot())
                put("now", now)
                put("event", JsonPrimitive(event?.key))
            }
            projectSnapshot(request, project, strict = true) { reply ->
                val result = reply.jsonObject
                val state = result.getValue("state").jsonObject
                check(result.size == 4 && state.size == 6)
                state.nonnegative("launches", Int.MAX_VALUE.toLong())
                state.nonnegative("threshold", Int.MAX_VALUE.toLong())
                if (state["snoozedUntil"] !== JsonNull) state.nonnegative("snoozedUntil", Long.MAX_VALUE)
                for (key in listOf("done", "pillHidden", "welcomed")) state.flag(key)
                val pill = result.flag("pill")
                val card = result.flag("card")
                val toast = result.flag("toast")
                when {
                    state != step.state.snapshot() -> ProjectionRule.PromptState
                    pill != showsStarPill(step.state) || card != showsStarCard(step.state, now) -> ProjectionRule.PromptVisibility
                    toast != step.toast -> ProjectionRule.PromptToast
                    else -> ProjectionRule.Match
                }
            }
        }

    private fun StarPromptState.valid() = launches >= 0 && threshold >= 0 && (snoozedUntil ?: 0L) >= 0

    private fun StarPromptState.snapshot() = buildJsonObject {
        put("launches", launches)
        put("threshold", threshold)
        put("snoozedUntil", JsonPrimitive(snoozedUntil))
        put("done", done)
        put("pillHidden", pillHidden)
        put("welcomed", welcomed)
    }

    private fun JsonObject.nonnegative(key: String, max: Long) {
        val value = getValue(key).jsonPrimitive
        val number = value.long
        check(value == JsonPrimitive(number) && number in 0..max)
    }

    private fun JsonObject.flag(key: String) = when (getValue(key)) {
        JsonPrimitive(true) -> true
        JsonPrimitive(false) -> false
        else -> error("Expected a prompt flag")
    }
}
