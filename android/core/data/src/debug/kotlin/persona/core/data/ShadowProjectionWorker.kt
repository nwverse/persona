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
    CountsViews, CountsRoster, ToolHumanize, ToolLabel, ToolSubject, ToolCommand, ToolArguments, LinkRouting, PermissionTitle,
    SidebarAliases, SidebarVisibility, UsageWindows, ReplyLanguage,
    Injected, StarPrompt, ExecutionName, SessionName,
    EditEligibility, BranchView, ForwardWrite, ForwardRead, ChatTime, AgentTime,
    GraphLayout, SessionDetail, SessionError, InboxSources,
    BotLine, BotOrder, PassedUpCards, DueBoard, DuePersonal, DueWait,
    ApprovalPolicy, TodoOutcome, TodoSettlement, TokenCount,
    SidebarChats, ChatSearch, FilesIcon, AttachmentIcon,
    Answer, BackgroundFold, Sort,
}
internal enum class ProjectionRule {
    Match, Unsupported, Rejected, Failure, Rows, BadgeRows, Badge, SearchMembership, SearchOrder, Groups, Counts, Bar,
    NeedsYou, Running, Review, Parked, Verify, Shelved, Finished, Fresh, Activity, Tray,
    Section, Decision, LastActivity, RelatedKeys, Page, Refusal,
    SideMembers, SideRollup, CardRoutes, CardClass, CardReview, CardActions, ModelName, ModelContext, ModelIdentity,
    KeptViews, CountTotals, ToolWords, ToolLabel, ToolRow, ToolRowWhitespace, ToolRowPrefix, ToolRowPath, ToolRowWorkflow,
    CommandLine, ArgumentKeys, ArgumentLabel, ArgumentPreview, ArgumentClip, ArgumentNested, ArgumentStyle,
    LinkClass, LinkMetadata, PermissionKey, PermissionFallback,
    SidebarAlias, SidebarMask, UsageAccounts, UsageStale, UsageResets, ReplyHintAbsent, ReplyFamily, TranslationOffer,
    NoticeRecognition, NoticeFields, NoticeLine, PromptState, PromptVisibility, PromptToast, AgentSpelling, AgentName,
    EditAction, EditBlock, RewindRights, BranchSelection, BranchRows, BranchControls,
    ForwardXml, ForwardBlocks, ForwardOrigin, ForwardGroups, ForwardRest, TimeForm, TimeCount, TimeCalendar,
    GraphPoints, GraphSize, GraphEdges, GraphOrder, GraphDepth, GraphFolds, GraphFrames,
    DetailOutcome, DetailRow, DetailRights, ErrorClassification, SourceVisibility,
    BotWords, BotRank, BotWaiting, CardOwnership, DueSections, DueDelay,
    ApprovalActions, TodoState, TokenLabel,
    SidebarMain, SidebarSections, SidebarOthers, ChatFields, FileIcon,
    AnswerGate, AnswerPage, AnswerPicks, AnswerOther, AnswerResolution, RoundFold, SortGroups, SortRows, SortVisible,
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

    fun submit(domain: ProjectionKind, records: Int, compare: () -> ProjectionRule) = enqueue {
        report(domain, records, compare)
    }

    fun submit(domain: ProjectionKind, records: () -> Int, compare: () -> ProjectionRule) = enqueue {
        val count = try { records() } catch (_: Throwable) { -1 }
        report(domain, count, compare)
    }

    /** One FIFO slot per input. A failed operation must not hide the other results of that input. */
    fun submitTools(batch: (report: (ProjectionKind, () -> ProjectionRule) -> Unit) -> Unit) = enqueue {
        batch { domain, compare -> report(domain, 1, compare) }
    }

    private fun report(domain: ProjectionKind, records: Int, compare: () -> ProjectionRule) {
        val rule = try {
            if (records !in 0..MAX_PROJECTION_RECORDS) ProjectionRule.Unsupported else compare()
        } catch (_: Throwable) {
            ProjectionRule.Failure
        }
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

    @Synchronized private fun enqueue(run: () -> Unit) {
        if (pending.get() >= capacity) {
            dropped.incrementAndGet()
            return
        }
        pending.incrementAndGet()
        try {
            executor.execute {
                try { run() } finally { pending.decrementAndGet() }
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

internal fun projectSnapshot(input: JsonObject, project: (String) -> String, strict: Boolean = false,
    check: (JsonElement) -> ProjectionRule): ProjectionRule = projectRawSnapshot(input.toString(), project, strict, check)

internal fun projectRawSnapshot(raw: String, project: (String) -> String, strict: Boolean,
    check: (JsonElement) -> ProjectionRule): ProjectionRule {
    // String.length counts UTF-16 units. Up to a third of the byte budget is always safe, even for CJK.
    if (oversized(raw) || strict && !raw.wellFormedUtf16()) return ProjectionRule.Unsupported
    val result = project(raw)
    if (result.isEmpty()) return ProjectionRule.Rejected
    if (strict && (oversized(result) || !result.wellFormedUtf16())) return ProjectionRule.Failure
    val decoded = Json.parseToJsonElement(result)
    // These replays return compact JSON. Parsing alone silently discards duplicate fields.
    if (strict && decoded.toString() != result) return ProjectionRule.Failure
    return check(decoded)
}

// A lone surrogate is not a Rust string. Refuse it before JNI tries to decode modified UTF-8.
private fun String.wellFormedUtf16(): Boolean {
    var i = 0
    while (i < length) {
        val c = this[i++]
        if (c.isHighSurrogate()) {
            if (i == length || !this[i++].isLowSurrogate()) return false
        } else if (c.isLowSurrogate()) return false
    }
    return true
}

private fun oversized(raw: String) = raw.length > MAX_PROJECTION_BYTES ||
    (raw.length > MAX_PROJECTION_BYTES / 3 && raw.encodeToByteArray().size > MAX_PROJECTION_BYTES)

internal fun preferenceKeys(sessions: List<String>, spaces: List<String>, allowed: Set<String>) = buildJsonObject {
    put("sessions", Json.encodeToJsonElement(sessions))
    put("spaces", Json.encodeToJsonElement(spaces))
    put("allowed", Json.encodeToJsonElement(allowed))
}
