package persona.core.data

import java.util.concurrent.atomic.AtomicReferenceArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.rustcore.RustCoreProjections

/** Keep session and progress naming separate. The progress reader has already selected its provider. */
internal class ShadowAgentNamesAdapter(
    private val worker: ShadowProjectionWorker,
    private val clock: () -> Long = System::nanoTime,
    private val project: (String) -> String = RustCoreProjections::agentNames,
) {
    private class Sample(val kind: String, val label: String?, val local: String, val at: Long)
    private val recent = AtomicReferenceArray<Sample>(32)

    fun observe(reader: ProjectionKind, kind: String, label: String?, local: String) {
        // Keep repeated rows out of the FIFO. Do not hash or retain an unbounded launcher or label.
        if (kind.length > 512 || (label?.length ?: 0) > 512 || local.length > 512) return
        val index = (if (reader == ProjectionKind.SessionName) 16 else 0) + (kind.hashCode() and 15)
        val now = clock()
        val old = recent.get(index)
        if (old != null && now - old.at < 1_000_000_000L && old.kind == kind && old.label == label && old.local == local) return
        if (!recent.compareAndSet(index, old, Sample(kind, label, local, now))) return
        worker.submit(reader, 1) {
            val request = buildJsonObject {
                put("kind", kind)
                if (label != null) put("label", label)
            }
            projectSnapshot(request, project, strict = true) {
                val actual = it.strictText()
                check(actual.isNotEmpty())
                when {
                    actual == local -> ProjectionRule.Match
                    actual.equals(local, ignoreCase = true) -> ProjectionRule.AgentSpelling
                    else -> ProjectionRule.AgentName
                }
            }
        }
    }
}
