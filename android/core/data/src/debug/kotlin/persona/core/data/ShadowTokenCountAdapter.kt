package persona.core.data

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.rustcore.RustCoreProjections

internal class ShadowTokenCountAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::tokenCount,
) {
    // Suppress recompositions before they occupy the shared queue. A changed label for the same
    // count must still be compared. Keep only a small working set of numbers and compact labels.
    private val recent = LinkedHashMap<Long, String>()

    @Synchronized fun sample(tokens: Long, label: String) {
        if (recent[tokens] == label) return
        recent[tokens] = label
        if (recent.size > 32) recent.remove(recent.keys.first())
        observe(tokens, label)
    }

    fun observe(tokens: Long, label: String) = worker.submit(ProjectionKind.TokenCount, 1) {
        val input = buildJsonObject {
            put("tokens", tokens)
            put("rounding", "decimal")
        }
        projectSnapshot(input, project, strict = true) {
            if (it == buildJsonObject { put("text", label) }) ProjectionRule.Match else ProjectionRule.TokenLabel
        }
    }
}
