package persona.feature.inbox

import androidx.annotation.StringRes
import androidx.navigation3.runtime.NavKey
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import persona.core.contracts.InboxChainEntry
import persona.core.contracts.InboxHandling
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.InboxSuggestionAttempt
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ManagerRoster
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.Status
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.icons.PhIcons
import persona.core.domain.inbox.isInboxItemDone
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.navigation.ChatRoute
import persona.core.navigation.RouteSource
import java.time.Instant
import java.time.ZoneId
import java.util.Collections
import java.util.Locale
import java.util.WeakHashMap
import persona.core.inbox.*

// Inbox phase 1 (docs/assistant/inbox.md"Events and handling chain", docs/android/android.md"Inbox: events, suggestions and handling chain"): the pure parts of
// how an event reads in the list and on its page. Older items have no event sections; chat and mail still open the detail
// so their originals stay unmounted until an explicit source action.

/** An item's detail page: event sections when present, with "View original" opening the source above it. */
@Serializable @SerialName("persona.feature.inbox.InboxEventRoute")
data class InboxEventRoute(val itemId: String) : NavKey

/**
 * Opening [record] from the list: its detail for event fields or a chat/mail original, so merely opening it cannot
 * acknowledge the source. The assistant's own row goes straight to its conversation card. Other legacy items retain
 * their own pages. Explicit source links still use [pages] directly.
 */
fun inboxRowPage(record: InboxRecord, pages: InboxItemPages): NavKey {
    if (record.isAssistantRow) return pages.open(record)
    if (record.event.present) return InboxEventRoute(record.item.id)
    return when (inboxItemPage(record)) {
        is LarkRoute, is MailRoute -> InboxEventRoute(record.item.id)
        else -> pages.open(record)
    }
}

/** The words for a processing conversation that is on it (In progress): AI is reviewing, Agent is working, Waiting for reply. */
@StringRes
internal fun handlingWord(handling: InboxHandling?): Int? = when (handling?.state) {
    "looking" -> R.string.inbox_handling_looking
    "agent" -> R.string.inbox_handling_agent
    "waiting" -> R.string.inbox_handling_waiting
    else -> null
}

/** What an open event's row says under its preview, besides its status mark. */
internal sealed interface EventMark {
    /** In In progress: who is on it ([word]). */
    data class Working(@StringRes val word: Int) : EventMark
    /** Urgent in Needs you while the manager prepares its suggestion. */
    data object Preparing : EventMark
    /** The suggestion's kind and the first line of its text. */
    data class Suggests(@StringRes val kind: Int, val line: String) : EventMark
    /** The manager failed or timed out: back in Needs you without a suggestion. */
    data class Failed(val reason: String?) : EventMark
    /** The shared `now` words; an unknown key never reaches this variant and keeps the old mark. */
    data class Now(val text: String, val status: Status, val problem: Boolean = false, val key: String? = null) : EventMark
}

/** The processing conversation, from the handling record or its handling-chain entry, when the hub gave both ids. */
internal fun inboxProcessingSession(record: InboxRecord): SessionKey? {
    record.event.handling?.let {
        if (!it.machineId.isNullOrBlank() && !it.sessionId.isNullOrBlank()) return SessionKey(it.machineId!!, it.sessionId!!)
    }
    val entry = record.event.chain.lastOrNull {
        it.kind == "handling" && it.link?.let { link ->
            link.type == "session" && !link.machineId.isNullOrBlank() && !link.sessionId.isNullOrBlank()
        } == true
    } ?: return null
    return SessionKey(entry.link!!.machineId!!, entry.link!!.sessionId!!)
}

internal fun eventMark(record: InboxRecord): EventMark? {
    val item = record.item
    if (item.isDone || isInboxItemDone(item.doneAt, record.event.now)) return null
    val event = record.event
    event.suggestion?.let { suggestion ->
        val text = suggestionAttemptFor(suggestion, event.suggestionAttempts)?.text?.ifBlank { null } ?: suggestion.text
        return EventMark.Suggests(suggestionKindLabel(suggestion), firstLine(text))
    }
    if (item.isWorking) return EventMark.Working(handlingWord(event.handling) ?: R.string.inbox_handling_looking)
    val handling = event.handling
    if (handling?.state == "failed") return EventMark.Failed(handling.error?.takeIf { it.isNotBlank() })
    if (item.urgent && handling?.state == "looking") return EventMark.Preparing
    return null
}

internal fun firstLine(text: String): String = text.trim().lineSequence().firstOrNull { it.isNotBlank() }?.trim().orEmpty()

/** The suggestion card's title: what it suggests (a handback one needs the user's judgment, whatever its kind). */
@StringRes
internal fun suggestionKindLabel(suggestion: InboxSuggestion): Int = when {
    suggestion.handback -> R.string.inbox_suggestion_handback
    suggestion.kind == "reply" -> R.string.inbox_suggestion_reply
    suggestion.kind == "agent" -> R.string.inbox_suggestion_agent
    suggestion.kind == "conclusion" -> R.string.inbox_suggestion_conclusion
    else -> R.string.inbox_suggestion_handback
}

/**
 * The card's buttons: [confirm]'s label, and whether it can be changed (Edit opens the editor with the text and
 * "Say something"). reply Send · Edit · Reject, agent Start · Edit · Reject, conclusion Got it · Reject, handback Confirm · Edit · Reject.
 */
internal data class SuggestionButtons(@StringRes val confirm: Int, val editable: Boolean)

internal fun suggestionButtons(suggestion: InboxSuggestion): SuggestionButtons = when {
    suggestion.handback -> SuggestionButtons(R.string.inbox_suggestion_confirm, true)
    suggestion.kind == "reply" -> SuggestionButtons(R.string.inbox_suggestion_send, true)
    suggestion.kind == "agent" -> SuggestionButtons(R.string.inbox_suggestion_start, true)
    suggestion.kind == "conclusion" -> SuggestionButtons(R.string.inbox_suggestion_ack, false)
    else -> SuggestionButtons(R.string.inbox_suggestion_confirm, true)
}

/**
 * The confirm request for [suggestion] with the text the user leaves in the editor: the edited text only when it
 * differs from the suggestion's (the hub records Edited then), else none (run exactly as shown).
 */
internal fun confirmText(suggestion: InboxSuggestion, edited: String?): String? =
    edited?.trim()?.takeIf { it.isNotEmpty() && it != suggestion.text.trim() }

/** Hub failure code indicating the reply target changed before delivery and the draft expects rejection or redrafting. */
internal const val REPLY_TARGET_CHANGED_CODE = "reply_target_changed"

/** Visual and action state of a hub-retained reply attempt for the current suggestion version. */
internal enum class SuggestionAttemptKind { Sending, Unknown, FailedRetryable, FailedTargetChanged, FailedTerminal, Sent }

internal data class SuggestionAttemptPresentation(
    val attempt: InboxSuggestionAttempt,
    val kind: SuggestionAttemptKind,
    val displayText: String,
    @StringRes val statusLabel: Int,
    @StringRes val hintLabel: Int?,
    val retryAfterSeconds: Int?,
    val canRetry: Boolean,
    val canRecover: Boolean = false,
)

/** The hub-retained reply attempt matching [suggestion]'s version, or null when none applies. */
internal fun suggestionAttemptFor(
    suggestion: InboxSuggestion,
    attempts: List<InboxSuggestionAttempt>,
): InboxSuggestionAttempt? {
    if (suggestion.kind != "reply" || suggestion.handback) return null
    return attempts.firstOrNull { it.version == suggestion.version }
}

/**
 * Presentation and send-lock rules for [attempt] on [suggestion]:
 * - `sending` and `unknown` (including unrecognized future statuses) show the frozen attempted text and lock sending.
 * - `failed` with `reply_target_changed` on an open item locks direct sending while keeping recovery actions (Reject / Tell the AI) available.
 * - other `failed` attempts allow Retry only when [InboxSuggestionAttempt.retryable] is true and the item is still open.
 * - `sent` shows the frozen attempted text as already sent without send or retry actions.
 */
internal fun suggestionAttemptPresentation(
    suggestion: InboxSuggestion,
    attempt: InboxSuggestionAttempt,
    itemDone: Boolean = false,
): SuggestionAttemptPresentation {
    val displayText = attempt.text.ifBlank { suggestion.text }
    val targetChanged = attempt.status == "failed" && attempt.code == REPLY_TARGET_CHANGED_CODE && !itemDone
    val kind = when (attempt.status) {
        "sending" -> SuggestionAttemptKind.Sending
        "sent" -> SuggestionAttemptKind.Sent
        "failed" -> when {
            targetChanged -> SuggestionAttemptKind.FailedTargetChanged
            attempt.retryable && !itemDone -> SuggestionAttemptKind.FailedRetryable
            else -> SuggestionAttemptKind.FailedTerminal
        }
        else -> SuggestionAttemptKind.Unknown
    }
    return when (kind) {
        SuggestionAttemptKind.Sending -> SuggestionAttemptPresentation(
            attempt = attempt,
            kind = kind,
            displayText = displayText,
            statusLabel = R.string.inbox_suggestion_attempt_sending,
            hintLabel = R.string.inbox_suggestion_attempt_sending_hint,
            retryAfterSeconds = null,
            canRetry = false,
        )
        SuggestionAttemptKind.Unknown -> SuggestionAttemptPresentation(
            attempt = attempt,
            kind = kind,
            displayText = displayText,
            statusLabel = R.string.inbox_suggestion_attempt_uncertain,
            hintLabel = R.string.inbox_suggestion_attempt_uncertain_hint,
            retryAfterSeconds = null,
            canRetry = false,
        )
        SuggestionAttemptKind.FailedRetryable -> SuggestionAttemptPresentation(
            attempt = attempt,
            kind = kind,
            displayText = displayText,
            statusLabel = R.string.inbox_suggestion_attempt_failed,
            hintLabel = R.string.inbox_suggestion_attempt_retry_hint,
            retryAfterSeconds = attempt.retryAfter?.takeIf { it > 0 },
            canRetry = true,
        )
        SuggestionAttemptKind.FailedTargetChanged -> SuggestionAttemptPresentation(
            attempt = attempt,
            kind = kind,
            displayText = displayText,
            statusLabel = R.string.inbox_suggestion_attempt_failed,
            hintLabel = R.string.inbox_suggestion_attempt_target_changed_hint,
            retryAfterSeconds = null,
            canRetry = false,
            canRecover = true,
        )
        SuggestionAttemptKind.FailedTerminal -> SuggestionAttemptPresentation(
            attempt = attempt,
            kind = kind,
            displayText = displayText,
            statusLabel = R.string.inbox_suggestion_attempt_failed,
            hintLabel = R.string.inbox_suggestion_attempt_failed_hint,
            retryAfterSeconds = null,
            canRetry = false,
        )
        SuggestionAttemptKind.Sent -> SuggestionAttemptPresentation(
            attempt = attempt,
            kind = kind,
            displayText = displayText,
            statusLabel = R.string.inbox_suggestion_attempt_sent,
            hintLabel = null,
            retryAfterSeconds = null,
            canRetry = false,
        )
    }
}

/**
 * The confirm text sent when retrying a failed [attempt] for [suggestion]: sends the frozen edited payload when it
 * differs from [suggestion]'s original text, or null when unchanged so retries keep the exact request shape and
 * client ID of the initial confirmation.
 */
internal fun retryConfirmText(suggestion: InboxSuggestion, attempt: InboxSuggestionAttempt): String? =
    confirmText(suggestion, attempt.text)

/** Whether a reply confirmation failure leaves delivery uncertain and must lock locally until reconciled. */
internal fun isUncertainReplyFailure(error: Throwable): Boolean {
    if (error is SerializationException) return true
    if (error::class == IllegalArgumentException::class) return false
    val failure = error as? HubFailure ?: return true
    if (failure.delivered == "none") return false
    if (failure.delivered == "unknown" || failure.code == "assistant_in_doubt") return true
    if (failure.status != null && failure.status in 400..499) return false
    return failure.kind in setOf(HubError.Timeout, HubError.Transport, HubError.Server, HubError.Protocol)
}

/** Recursively unwraps [PinnedInboxRepository] wrappers to the underlying shared repository instance. */
internal tailrec fun InboxRepository.unwrappedRepository(): InboxRepository =
    if (this is PinnedInboxRepository) base.unwrappedRepository() else this

/** Canonical key identifying one reply suggestion version for a specific manager-scoped inbox item. */
internal data class SuggestionAttemptLockKey(
    val hubItemId: String,
    val manager: String?,
    val version: Long,
)

internal fun suggestionAttemptLockKey(
    itemId: String,
    manager: String?,
    version: Long,
): SuggestionAttemptLockKey {
    val normalizedManager = (manager?.trim()?.takeIf { it.isNotEmpty() } ?: InboxItemKey.managerOf(itemId))
        ?.takeUnless { it == ManagerRoster.ASSISTANT_MANAGER }
    return SuggestionAttemptLockKey(
        hubItemId = InboxItemKey.hubId(itemId),
        manager = normalizedManager,
        version = version,
    )
}

/**
 * Conservative client-side uncertainty lock recorded when a reply confirm/retry loses its response.
 *
 * [baselineAttempt] snapshots the hub attempt already known when the lock was created (`null` for an initial
 * send, or the prior `failed` attempt for a retry). Any subsequent non-`failed` hub attempt, or a `failed`
 * attempt that differs from [baselineAttempt] (e.g. a newly written `failed` receipt with updated `at`/fields),
 * supersedes this lock.
 */
internal data class LocalUncertainAttempt(
    val attempt: InboxSuggestionAttempt,
    val baselineAttempt: InboxSuggestionAttempt?,
) {
    fun isSupersededBy(serverAttempt: InboxSuggestionAttempt?): Boolean {
        if (serverAttempt == null) return false
        if (serverAttempt.status != "failed") return true
        return serverAttempt != baselineAttempt
    }
}

/** Immutable snapshot of active client-side reply locks (in-flight or uncertain) for card and tray reconciliation. */
class LocalSuggestionAttemptLockSnapshot internal constructor(
    internal val inFlight: Map<SuggestionAttemptLockKey, LocalUncertainAttempt>,
    internal val uncertain: Map<SuggestionAttemptLockKey, LocalUncertainAttempt>,
) {
    /** True when [record]'s suggestion [version] is locally locked (in-flight or unconfirmed without a newer hub receipt). */
    fun isLocked(record: InboxRecord, version: Long): Boolean {
        val key = suggestionAttemptLockKey(record.item.id, record.manager, version)
        if (key in inFlight) return true
        val lock = uncertain[key] ?: return false
        val serverAttempt = record.event.suggestionAttempts.firstOrNull { it.version == version }
        return !lock.isSupersededBy(serverAttempt)
    }

    companion object {
        val Empty = LocalSuggestionAttemptLockSnapshot(emptyMap(), emptyMap())
    }
}

/** Repository-scoped store of local reply locks keyed by `(hubItemId, manager, version)`, surviving scroll, item switch, and page unmount. */
internal class LocalUncertainAttemptStore {
    private data class ActiveInFlight(val token: Long, val deferred: Deferred<SuggestionOutcome>)

    private val _snapshot = MutableStateFlow(LocalSuggestionAttemptLockSnapshot.Empty)
    val snapshot: StateFlow<LocalSuggestionAttemptLockSnapshot> = _snapshot
    private var lastContentSource: LarkContentSource? = null
    private var generation: Long = 0L
    private var nextInFlightToken: Long = 0L
    private var scope: CoroutineScope? = null
    private val activeInFlight = HashMap<SuggestionAttemptLockKey, ActiveInFlight>()

    private fun ensureScopeLocked(): CoroutineScope =
        scope ?: CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate).also { scope = it }

    fun observeContentSource(source: LarkContentSource?) {
        synchronized(this) {
            val prev = lastContentSource
            if (source != null) {
                if (prev != null && prev !== source) {
                    generation++
                    scope?.cancel()
                    scope = null
                    activeInFlight.clear()
                    _snapshot.value = LocalSuggestionAttemptLockSnapshot.Empty
                }
                lastContentSource = source
            }
        }
    }

    fun lock(
        itemId: String,
        manager: String?,
        version: Long,
        attempt: InboxSuggestionAttempt,
        baselineAttempt: InboxSuggestionAttempt?,
        expectedGeneration: Long? = null,
        inFlightToken: Long? = null,
    ) {
        val key = suggestionAttemptLockKey(itemId, manager, version)
        synchronized(this) {
            if (expectedGeneration != null && generation != expectedGeneration) return
            val cur = _snapshot.value
            val nextInFlight = if (inFlightToken == null || activeInFlight[key]?.token == inFlightToken) {
                if (inFlightToken != null) activeInFlight.remove(key)
                cur.inFlight - key
            } else {
                cur.inFlight
            }
            _snapshot.value = LocalSuggestionAttemptLockSnapshot(
                inFlight = nextInFlight,
                uncertain = cur.uncertain + (key to LocalUncertainAttempt(attempt, baselineAttempt)),
            )
        }
    }

    fun reconcile(itemId: String, manager: String?, version: Long, serverAttempt: InboxSuggestionAttempt?) {
        val key = suggestionAttemptLockKey(itemId, manager, version)
        synchronized(this) {
            val cur = _snapshot.value
            val existing = cur.uncertain[key] ?: return
            if (existing.isSupersededBy(serverAttempt)) {
                _snapshot.value = LocalSuggestionAttemptLockSnapshot(
                    inFlight = cur.inFlight,
                    uncertain = cur.uncertain - key,
                )
            }
        }
    }

    fun clearItem(itemId: String, manager: String?) {
        val key = suggestionAttemptLockKey(itemId, manager, 0L)
        synchronized(this) {
            val cur = _snapshot.value
            val nextUncertain = cur.uncertain.filterKeys { it.hubItemId != key.hubItemId || it.manager != key.manager }
            if (nextUncertain.size != cur.uncertain.size) {
                _snapshot.value = LocalSuggestionAttemptLockSnapshot(
                    inFlight = cur.inFlight,
                    uncertain = nextUncertain,
                )
            }
        }
    }

    /**
     * Runs a reply suggestion confirmation in a store-owned scope outliving the detail page, keeping the version
     * locked while in flight and recording an uncertain lock if response delivery fails or cancels unexpectedly.
     * Coalesces concurrent same-key launches in the same generation and never writes locks into a switched hub's
     * generation.
     */
    fun launchReplyConfirm(
        repository: InboxRepository,
        itemId: String,
        manager: String?,
        suggestion: InboxSuggestion,
        request: SuggestionRequest,
        attemptedText: String,
        baselineAttempt: InboxSuggestionAttempt?,
        hadSenderSelection: Boolean,
    ): Deferred<SuggestionOutcome> {
        val capturedSource = repository.snapshot.value.contentSource
        val key = suggestionAttemptLockKey(itemId, manager, suggestion.version)
        val (existing, deferredToStart) = synchronized(this) {
            val prev = lastContentSource
            if (capturedSource != null) {
                if (prev != null && prev !== capturedSource) {
                    generation++
                    scope?.cancel()
                    scope = null
                    activeInFlight.clear()
                    _snapshot.value = LocalSuggestionAttemptLockSnapshot.Empty
                }
                lastContentSource = capturedSource
            }
            activeInFlight[key]?.takeIf { !it.deferred.isCompleted }?.let { active ->
                return@synchronized active.deferred to null
            }
            val capturedGen = generation
            val token = ++nextInFlightToken
            val runner = ensureScopeLocked()
            val cur = _snapshot.value
            val sendingAttempt = InboxSuggestionAttempt(
                version = suggestion.version,
                status = "sending",
                retryable = false,
                text = attemptedText,
            )
            val nextUncertain = if (cur.uncertain[key]?.isSupersededBy(baselineAttempt) == true) {
                cur.uncertain - key
            } else {
                cur.uncertain
            }
            val deferred = runner.async(start = CoroutineStart.LAZY) {
                try {
                    val outcome = repository.actOnSuggestion(request)
                    val currentSource = repository.snapshot.value.contentSource
                    val pairingChanged = capturedSource != null && currentSource != null && capturedSource !== currentSource
                    if (pairingChanged) {
                        clearInFlight(key, capturedGen, token)
                    } else {
                        val latest = repository.snapshot.value.records.recordForLockKey(key)
                        val latestAttempt = latest?.let { suggestionAttemptFor(suggestion, it.event.suggestionAttempts) }
                        settleInFlight(key, capturedGen, token, latestAttempt)
                    }
                    outcome
                } catch (e: CancellationException) {
                    val currentSource = repository.snapshot.value.contentSource
                    val pairingChanged = (capturedSource != null && currentSource != null && capturedSource !== currentSource) ||
                        e.message == "Pairing changed"
                    if (pairingChanged) {
                        clearInFlight(key, capturedGen, token)
                    } else {
                        val latest = repository.snapshot.value.records.recordForLockKey(key)
                        val cardGone = latest != null && (latest.item.isDone || latest.event.suggestion?.version != suggestion.version)
                        val latestAttempt = latest?.let { suggestionAttemptFor(suggestion, it.event.suggestionAttempts) }
                        if (!cardGone && (latestAttempt == null || (latestAttempt.status == "failed" && latestAttempt == baselineAttempt))) {
                            lock(
                                itemId = itemId,
                                manager = manager,
                                version = suggestion.version,
                                attempt = InboxSuggestionAttempt(
                                    version = suggestion.version,
                                    status = "unknown",
                                    retryable = false,
                                    text = attemptedText,
                                ),
                                baselineAttempt = latestAttempt ?: baselineAttempt,
                                expectedGeneration = capturedGen,
                                inFlightToken = token,
                            )
                        } else {
                            settleInFlight(key, capturedGen, token, latestAttempt)
                        }
                    }
                    throw e
                } catch (e: Exception) {
                    val currentSource = repository.snapshot.value.contentSource
                    val pairingChanged = capturedSource != null && currentSource != null && capturedSource !== currentSource
                    if (pairingChanged) {
                        clearInFlight(key, capturedGen, token)
                        throw e
                    }
                    val latest = repository.snapshot.value.records.recordForLockKey(key)
                    val cardGone = latest != null && (latest.item.isDone || latest.event.suggestion?.version != suggestion.version)
                    val latestAttempt = latest?.let { suggestionAttemptFor(suggestion, it.event.suggestionAttempts) }
                    val senderInvalidated = isInboxSenderInvalidation(e, hadSenderSelection)
                    if (!senderInvalidated &&
                        !cardGone &&
                        isUncertainReplyFailure(e) &&
                        (latestAttempt == null || (latestAttempt.status == "failed" && latestAttempt == baselineAttempt))
                    ) {
                        lock(
                            itemId = itemId,
                            manager = manager,
                            version = suggestion.version,
                            attempt = InboxSuggestionAttempt(
                                version = suggestion.version,
                                status = "unknown",
                                retryable = false,
                                code = (e as? HubFailure)?.code,
                                text = attemptedText,
                            ),
                            baselineAttempt = latestAttempt ?: baselineAttempt,
                            expectedGeneration = capturedGen,
                            inFlightToken = token,
                        )
                    } else {
                        settleInFlight(key, capturedGen, token, latestAttempt)
                    }
                    throw e
                }
            }
            activeInFlight[key] = ActiveInFlight(token, deferred)
            _snapshot.value = LocalSuggestionAttemptLockSnapshot(
                inFlight = cur.inFlight + (key to LocalUncertainAttempt(sendingAttempt, baselineAttempt)),
                uncertain = nextUncertain,
            )
            null to deferred
        }
        if (existing != null) return existing
        deferredToStart!!.start()
        return deferredToStart
    }

    private fun List<InboxRecord>.recordForLockKey(key: SuggestionAttemptLockKey): InboxRecord? =
        firstOrNull { record ->
            val recordKey = suggestionAttemptLockKey(record.item.id, record.manager, key.version)
            recordKey.hubItemId == key.hubItemId && recordKey.manager == key.manager
        }

    private fun clearInFlight(key: SuggestionAttemptLockKey, expectedGeneration: Long, token: Long) {
        synchronized(this) {
            if (generation != expectedGeneration) return
            if (activeInFlight[key]?.token != token) return
            activeInFlight.remove(key)
            val cur = _snapshot.value
            if (key !in cur.inFlight) return
            _snapshot.value = LocalSuggestionAttemptLockSnapshot(
                inFlight = cur.inFlight - key,
                uncertain = cur.uncertain,
            )
        }
    }

    private fun settleInFlight(
        key: SuggestionAttemptLockKey,
        expectedGeneration: Long,
        token: Long,
        serverAttempt: InboxSuggestionAttempt?,
    ) {
        synchronized(this) {
            if (generation != expectedGeneration) return
            val matchesToken = activeInFlight[key]?.token == token
            if (matchesToken) activeInFlight.remove(key)
            val cur = _snapshot.value
            val nextUncertain = if (cur.uncertain[key]?.isSupersededBy(serverAttempt) == true) {
                cur.uncertain - key
            } else {
                cur.uncertain
            }
            val nextInFlight = if (matchesToken) cur.inFlight - key else cur.inFlight
            _snapshot.value = LocalSuggestionAttemptLockSnapshot(
                inFlight = nextInFlight,
                uncertain = nextUncertain,
            )
        }
    }
}

internal fun resolveEffectiveSuggestionAttempt(
    itemId: String,
    manager: String?,
    version: Long,
    serverAttempt: InboxSuggestionAttempt?,
    snapshot: LocalSuggestionAttemptLockSnapshot,
    includeInFlight: Boolean = true,
): InboxSuggestionAttempt? {
    val key = suggestionAttemptLockKey(itemId, manager, version)
    if (includeInFlight) {
        snapshot.inFlight[key]?.let { inFlight ->
            if (serverAttempt == null || serverAttempt.status == "failed") return inFlight.attempt
        }
    }
    val locked = snapshot.uncertain[key] ?: return serverAttempt
    return if (locked.isSupersededBy(serverAttempt)) serverAttempt else locked.attempt
}

private val uncertainAttemptStores = Collections.synchronizedMap(
    WeakHashMap<InboxRepository, LocalUncertainAttemptStore>(),
)

internal fun localUncertainAttemptStoreFor(repository: InboxRepository): LocalUncertainAttemptStore {
    val base = repository.unwrappedRepository()
    return synchronized(uncertainAttemptStores) {
        uncertainAttemptStores.getOrPut(base) { LocalUncertainAttemptStore() }
    }
}

/** Observes active local reply suggestion locks (in-flight or unconfirmed) for [repository], unwrapping pinned facades. */
fun observeLocalSuggestionAttemptLocks(repository: InboxRepository): StateFlow<LocalSuggestionAttemptLockSnapshot> =
    localUncertainAttemptStoreFor(repository).snapshot

/** Updates the active pairing content source on [repository]'s local lock store so hub switches clear stale locks. */
fun syncLocalSuggestionAttemptContentSource(repository: InboxRepository, source: LarkContentSource?) {
    localUncertainAttemptStoreFor(repository).observeContentSource(source)
}

/** The chain as shown: the three newest entries while collapsed, else all of it, oldest of the shown entries first. */
internal fun shownChain(chain: List<InboxChainEntry>, expanded: Boolean): List<InboxChainEntry> =
    if (expanded || chain.size <= 3) chain else chain.takeLast(3)

/** What tapping a chain entry does. */
internal sealed interface ChainTarget {
    data class Page(val key: NavKey) : ChainTarget
    /** The item's own source page (Feishu chat, mail, connector thread, the extension's page): what "View original" opens. */
    data object Source : ChainTarget
    /** A connector's link, opened in the in-app browser. */
    data class Url(val url: String) : ChainTarget
    /** Another inbox item. */
    data class Item(val id: String) : ChainTarget
    /** It opens its [InboxChainEntry.detail] / [InboxChainEntry.messages] in place. */
    data object Inline : ChainTarget
    /** Nothing more to show. */
    data object None : ChainTarget
}

/** A conversation opened from this item; its source lets the shell keep Back pointed at the item. */
internal fun inboxConversationRoute(machineId: String, sessionId: String, itemId: String) =
    ChatRoute(machineId, sessionId, source = RouteSource.InboxItem(itemId))

internal fun chainTarget(entry: InboxChainEntry, record: InboxRecord): ChainTarget {
    val inline = if (!entry.detail.isNullOrBlank() || entry.messages.isNotEmpty()) ChainTarget.Inline else ChainTarget.None
    val link = entry.link ?: return inline
    return when (link.type) {
        "source" -> {
            val position = link.positionValue
            when {
                position != null && record.feedId != null -> ChainTarget.Page(LarkRoute(record.feedId!!, record.item.id, position))
                !link.url.isNullOrBlank() -> ChainTarget.Url(link.url!!)
                link.uid != null && record.isMail && record.doc == null -> ChainTarget.Page(MailRoute(record.item.id, link.uid))
                else -> ChainTarget.Source
            }
        }
        "session" -> if (!link.machineId.isNullOrBlank() && !link.sessionId.isNullOrBlank())
            ChainTarget.Page(inboxConversationRoute(link.machineId!!, link.sessionId!!, record.item.id)) else inline
        "item" -> link.id?.takeIf { it.isNotBlank() }?.let { ChainTarget.Item(it) } ?: inline
        else -> inline
    }
}

/** A chain entry's icon by its kind; a kind this app does not know gets a plain one. */
internal fun chainIcon(kind: String, record: InboxRecord): PhIcon = when (kind) {
    "received" -> if (record.isMail) PhIcons.EnvelopeSimple else PhIcons.ChatCircleDots
    "triaged" -> PhIcons.FunnelSimple
    "handling" -> PhIcons.Sparkle
    "sent" -> PhIcons.PaperPlaneTilt
    "agent" -> PhIcons.Robot
    "confirmed" -> PhIcons.CheckCircle
    "rejected" -> PhIcons.XCircle
    "instructed" -> PhIcons.Quotes
    "self_replied" -> PhIcons.ArrowBendUpLeft
    "failed" -> PhIcons.WarningCircle
    "concluded" -> PhIcons.Lightbulb
    // Filed (Done) by the manager or the user; not in the contract table, drawn like iOS does.
    "done" -> PhIcons.Checks
    else -> PhIcons.Info
}

/** A chain entry's time: the 24-hour clock today, the localized short date and 24-hour clock before. */
internal fun chainTime(value: String?, locale: Locale, now: Instant = Instant.now(), zone: ZoneId = ZoneId.systemDefault()): String {
    val at = value?.let { runCatching { Instant.parse(it) }.getOrNull() } ?: return ""
    val today = at.atZone(zone).toLocalDate() == now.atZone(zone).toLocalDate()
    return LocalizedFormats.format24(at, if (today) LocalizedFormats.TIME_24 else LocalizedFormats.MONTH_DAY_TIME_24, locale, zone)
}
