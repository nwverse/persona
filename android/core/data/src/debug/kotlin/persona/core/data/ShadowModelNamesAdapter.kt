package persona.core.data

import java.util.concurrent.atomic.AtomicReferenceArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.ModelNames
import persona.core.rustcore.RustCoreProjections

/** Bounded, lock-free sampling before FIFO admission. Never retain or hash an oversize provider string. */
internal class ShadowModelNamesAdapter(
    private val worker: ShadowProjectionWorker,
    private val clock: () -> Long = System::nanoTime,
    private val project: (String) -> String = RustCoreProjections::modelNames,
) {
    private class Sample(val first: String, val second: String?, val at: Long)
    private val recent = AtomicReferenceArray<Sample>(3 * 17)

    fun display(id: String) = sample(ProjectionKind.ModelDisplay, 0, id) {
        val input = buildJsonObject { put("operation", "display"); put("id", id) }
        projectSnapshot(input, project) {
            val result = it.jsonObject
            when {
                result["name"] != JsonPrimitive(ModelNames.display(id)) -> ProjectionRule.ModelName
                result["context"] != JsonPrimitive(ModelNames.contextSize(id)) -> ProjectionRule.ModelContext
                else -> ProjectionRule.Match
            }
        }
    }

    fun compact(full: String) = sample(ProjectionKind.ModelCompact, 1, full) {
        val input = buildJsonObject { put("operation", "compact"); put("input", full) }
        projectSnapshot(input, project) {
            if (it == JsonPrimitive(ModelNames.compactDisplay(full))) ProjectionRule.Match else ProjectionRule.ModelName
        }
    }

    // Compare the raw pair, not ReplyModel.off, which also accounts for reported aliases and orchestration.
    fun same(picked: String, answered: String) = sample(ProjectionKind.ModelSame, 2, picked, answered) {
        val input = buildJsonObject { put("operation", "same"); put("picked", picked); put("answered", answered) }
        projectSnapshot(input, project) {
            if (it == JsonPrimitive(ModelNames.same(picked, answered))) ProjectionRule.Match else ProjectionRule.ModelIdentity
        }
    }

    private fun sample(kind: ProjectionKind, lane: Int, first: String, second: String? = null, compare: () -> ProjectionRule) {
        val oversized = first.length > 512 || (second?.length ?: 0) > 512
        val index = lane * 17 + if (oversized) 16 else (31 * first.hashCode() + second.hashCode()) and 15
        val now = clock()
        val old = recent.get(index)
        if (old != null && now - old.at < 1_000_000_000L && (oversized || old.first == first && old.second == second)) return
        val next = if (oversized) Sample("", null, now) else Sample(first, second, now)
        if (!recent.compareAndSet(index, old, next)) return
        if (oversized) worker.submit(kind, 1) { ProjectionRule.Unsupported } else worker.submit(kind, 1, compare)
    }
}
