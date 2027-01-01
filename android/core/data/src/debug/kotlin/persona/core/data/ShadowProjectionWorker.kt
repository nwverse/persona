package persona.core.data

import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.logging.Logger
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.put

internal enum class ProjectionKind {
    NeedsYou, SessionSearch, InboxList, InboxBar, Entries, Triage, TriageGroups, Related, DeepLinks,
    SideFold, SidePanel, CardRoutes, CardActions, DecisionCards, ModelDisplay, ModelCompact, ModelSame,
}
internal enum class ProjectionRule {
    Match, Unsupported, Rejected, Failure, Rows, BadgeRows, Badge, SearchMembership, SearchOrder, Groups, Counts, Bar,
    NeedsYou, Running, Review, Parked, Verify, Shelved, Finished, Fresh, Activity, Tray,
    Section, Decision, LastActivity, RelatedKeys, Page, Refusal,
    SideMembers, SideRollup, CardRoutes, CardClass, CardReview, CardActions, ModelName, ModelContext, ModelIdentity,
}

internal const val MAX_PROJECTION_RECORDS = 4096
internal const val MAX_PROJECTION_BYTES = 4 * 1024 * 1024

/** No free-form strings, throwable, native payload or row keys can reach the diagnostic sink. */
internal data class ProjectionDiagnostic(
    val domain: ProjectionKind, val rule: ProjectionRule, val records: Int,
    val compared: Int, val mismatches: Int, val skipped: Int, val failures: Int, val dropped: Int,
)

/** A single process-wide FIFO for independent snapshots. Never block the producer or run work on rejection. */
internal class ShadowProjectionWorker(
    private val capacity: Int = 8,
    private val sink: (ProjectionDiagnostic) -> Unit = {
        Logger.getLogger("PersonaCoreShadow").info(it.toString())
    },
) : AutoCloseable {
    private val executor = ThreadPoolExecutor(1, 1, 0L, TimeUnit.MILLISECONDS, ArrayBlockingQueue(capacity + 1)) {
        Thread(it, "PersonaProjectionShadow").apply { isDaemon = true }
    }
    private val pending = AtomicInteger()
    private val dropped = AtomicInteger()
    private var compared = 0
    private var mismatches = 0
    private var skipped = 0
    private var failures = 0
    @Volatile var last: ProjectionDiagnostic? = null
        private set

    @Synchronized fun submit(domain: ProjectionKind, records: Int, compare: () -> ProjectionRule) {
        if (pending.get() >= capacity) {
            dropped.incrementAndGet()
            return
        }
        pending.incrementAndGet()
        try {
            executor.execute {
                val rule = try {
                    if (records !in 0..MAX_PROJECTION_RECORDS) ProjectionRule.Unsupported else compare()
                } catch (_: Throwable) {
                    ProjectionRule.Failure
                }
                pending.decrementAndGet()
                when (rule) {
                    ProjectionRule.Unsupported -> skipped++
                    ProjectionRule.Failure, ProjectionRule.Rejected -> failures++
                    ProjectionRule.Match -> compared++
                    else -> { compared++; mismatches++ }
                }
                val event = ProjectionDiagnostic(domain, rule, records, compared, mismatches, skipped, failures, dropped.get())
                last = event
                val _ = runCatching { sink(event) }
            }
        } catch (_: Throwable) {
            pending.decrementAndGet()
            dropped.incrementAndGet()
        }
    }

    /** The extra queue slot is reserved for this test barrier. A timeout is never a match. */
    fun awaitIdle() {
        val barrier = synchronized(this) { executor.submit {} }
        barrier.get(30, TimeUnit.SECONDS)
    }

    override fun close() = executor.shutdown()
}

internal fun projectSnapshot(input: JsonObject, project: (String) -> String, check: (JsonElement) -> ProjectionRule): ProjectionRule {
    val raw = input.toString()
    // String.length counts UTF-16 units. Up to a third of the byte budget is always safe, even for CJK.
    if (raw.length > MAX_PROJECTION_BYTES ||
        (raw.length > MAX_PROJECTION_BYTES / 3 && raw.encodeToByteArray().size > MAX_PROJECTION_BYTES)) return ProjectionRule.Unsupported
    val result = project(raw)
    if (result.isEmpty()) return ProjectionRule.Rejected
    return check(Json.parseToJsonElement(result))
}

internal fun preferenceKeys(sessions: List<String>, spaces: List<String>, allowed: Set<String>) = buildJsonObject {
    put("sessions", Json.encodeToJsonElement(sessions))
    put("spaces", Json.encodeToJsonElement(spaces))
    put("allowed", Json.encodeToJsonElement(allowed))
}
