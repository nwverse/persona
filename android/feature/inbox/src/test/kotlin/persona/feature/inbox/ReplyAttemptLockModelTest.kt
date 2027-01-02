package persona.feature.inbox

import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.launch
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import persona.core.contracts.InboxEventFields
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.InboxSuggestionAttempt
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxEntry
import persona.core.contracts.api.ManagerPins
import persona.core.domain.inbox.InboxItem
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.inbox.InboxItemKey
import persona.core.inbox.InboxRecord
import persona.core.inbox.InboxSnapshot
import persona.core.inbox.LarkContentSource
import persona.core.inbox.LarkConversation
import persona.core.inbox.LarkPart
import persona.core.inbox.ReplyDraft
import persona.core.inbox.ReplyRequest
import persona.core.inbox.ReplyTarget
import persona.core.inbox.SuggestionAction
import persona.core.inbox.SuggestionOutcome
import persona.core.inbox.SuggestionRequest
import kotlin.random.Random

/**
 * Bounded seeded model-based / property verification for the Android reply-attempt locking protocol
 * (`LocalUncertainAttemptStore`, `launchReplyConfirm`, `resolveEffectiveSuggestionAttempt`,
 * `suggestionAttemptPresentation`, `observeLocalSuggestionAttemptLocks`, and `PinnedInboxRepository` unwrapping).
 *
 * Drives the real production store and repository facades under arbitrary response orderings, stale vs. fresh
 * `failed` receipts, unlisted single-item lookup retries, multi-manager isolation, screen remounts, and hub
 * source switches, comparing every step against an independent reference state-machine oracle.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ReplyAttemptLockModelTest {

    private data class SlotSpec(
        val slotId: Int,
        val hubItemId: String,
        val manager: String?,
        val version: Long,
        val originalText: String,
    ) {
        val itemId: String = manager?.let { InboxItemKey.of(hubItemId, it) } ?: hubItemId
        val lockKey: SuggestionAttemptLockKey = suggestionAttemptLockKey(itemId, manager, version)
    }

    private data class PendingWireCall(
        val id: Int,
        val slot: SlotSpec,
        val request: SuggestionRequest,
        val attemptedText: String,
        val baselineAttempt: InboxSuggestionAttempt?,
        val hadSenderSelection: Boolean,
        val capturedGen: Long,
        val capturedSource: LarkContentSource?,
        val wireDeferred: CompletableDeferred<SuggestionOutcome>,
        val storeDeferred: Deferred<SuggestionOutcome>,
    )

    private sealed interface WireResolution {
        data class Succeed(
            val outcome: SuggestionOutcome = SuggestionOutcome.Done,
            val pushStatus: String? = "sent",
        ) : WireResolution

        data class DefiniteFail(val error: Exception) : WireResolution
        data class UncertainFail(val error: Throwable) : WireResolution
    }

    private data class OracleSlotState(
        var suggestion: InboxSuggestion,
        var itemDone: Boolean = false,
        var listedInSnapshot: Boolean = true,
        var serverAttempt: InboxSuggestionAttempt? = null,
        var inFlight: LocalUncertainAttempt? = null,
        var inFlightCallId: Int? = null,
        var uncertain: LocalUncertainAttempt? = null,
    )

    private class CoverageCounters {
        var launches = 0
        var sameKeyConcurrentInFlightGuarded = 0
        var lateResponseAfterSourceSwitchSuccess = 0
        var lateResponseAfterSourceSwitchDefiniteFail = 0
        var lateResponseAfterSourceSwitchUncertainFail = 0
        var staleFailedReceiptKeptLocked = 0
        var freshRetryableFailedReceiptUnlocked = 0
        var uncertainFailureLocked = 0
        var serializationExceptionLocked = 0
        var unexpectedCancellationLocked = 0
        var definiteFailureUnlocked = 0
        var remountViaFreshPinnedRepoPreservedLock = 0
        var replyTargetChangedRecoveryRetained = 0
        var terminalFailedLocked = 0
        var unlistedRecordRetryRetainedBaseline = 0
        var multiManagerSameHubIdIsolated = 0
        var editedRetryPayloadConsistent = 0
    }

    private class ModelInboxRepository(
        initialSource: LarkContentSource?,
    ) : InboxRepository {
        override val entries = MutableStateFlow<List<InboxEntry>>(emptyList())
        override val snapshot = MutableStateFlow(InboxSnapshot(contentSource = initialSource))

        var dispatchedCalls: Int = 0
            private set

        private val pendingQueue = ArrayDeque<CompletableDeferred<SuggestionOutcome>>()

        fun enqueueNextCall(): CompletableDeferred<SuggestionOutcome> =
            CompletableDeferred<SuggestionOutcome>().also { pendingQueue.addLast(it) }

        override fun conversation(feedId: String, startPosition: Long?): Flow<LarkConversation> = emptyFlow()
        override suspend fun loadOlder(feedId: String) = Unit
        override suspend fun refreshConversation(feedId: String) = Unit
        override suspend fun setDone(itemId: String, done: Boolean) = Unit
        override suspend fun readDraft(target: ReplyTarget): ReplyDraft? = null
        override suspend fun saveDraft(target: ReplyTarget, draft: ReplyDraft) = Unit
        override suspend fun reply(target: ReplyTarget, request: ReplyRequest) = Unit
        override suspend fun downloadFile(file: LarkPart.File): String = ""
        override suspend fun refresh() = Unit

        override suspend fun actOnSuggestion(request: SuggestionRequest): SuggestionOutcome {
            dispatchedCalls++
            val gate = pendingQueue.removeFirstOrNull()
                ?: error("Unexpected actOnSuggestion call without enqueued gate: $request")
            return gate.await()
        }
    }

    private fun fakeContentSource(scopeName: String): LarkContentSource {
        val empty = JsonObject(emptyMap())
        val transport = object : InboxAssistantTransport {
            override val scope: String = scopeName
            override suspend fun inbox(): JsonObject = empty
            override suspend fun setDone(itemId: String, done: Boolean): JsonObject = empty
            override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = empty
            override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = empty
            override suspend fun assistant(): JsonObject = empty
            override suspend fun createConversation(main: Boolean): JsonObject = empty
            override suspend fun pins(): JsonObject = empty
            override suspend fun mutes(): JsonObject = empty
            override suspend fun readDocument(url: String) = throw UnsupportedOperationException()
            override suspend fun media(ref: String) = ByteArray(0)
            override suspend fun documentMedia(ref: String) = ByteArray(0)
            override suspend fun avatar(ref: String) = ByteArray(0)
        }
        return LarkContentSource(transport)
    }

    private fun pinnedFacade(base: InboxRepository, slot: SlotSpec): InboxRepository {
        val pins = ManagerPins.of(
            ItemDetailPrefixes + listOf(listOf("inbox", slot.hubItemId)),
            slot.manager,
        )
        return base.pinned(pins)
    }

    private fun drainMainLooper() {
        Shadows.shadowOf(android.os.Looper.getMainLooper()).idle()
    }

    private fun buildRecord(slot: SlotSpec, state: OracleSlotState): InboxRecord =
        InboxRecord(
            item = InboxItem(
                id = slot.itemId,
                kind = "lark",
                title = "Item ${slot.hubItemId}",
                doneAt = if (state.itemDone) "2026-11-18T14:00:00Z" else null,
                status = if (state.itemDone) "done" else "needs_you",
            ),
            event = InboxEventFields(
                status = if (state.itemDone) "done" else "needs_you",
                suggestion = state.suggestion,
                suggestionAttempts = listOfNotNull(state.serverAttempt),
            ),
            manager = slot.manager,
        )

    private fun oracleIsSupersededBy(lock: LocalUncertainAttempt, serverAttempt: InboxSuggestionAttempt?): Boolean {
        if (serverAttempt == null) return false
        if (serverAttempt.status != "failed") return true
        return serverAttempt != lock.baselineAttempt
    }

    private fun oracleIsUncertainError(error: Throwable, hadSenderSelection: Boolean): Boolean {
        if (error is CancellationException) return error.message != "Pairing changed"
        if (isInboxSenderInvalidation(error, hadSenderSelection)) return false
        if (error is SerializationException) return true
        if (error::class == IllegalArgumentException::class) return false
        val failure = error as? HubFailure ?: return true
        if (failure.delivered == "none") return false
        if (failure.delivered == "unknown" || failure.code == "assistant_in_doubt") return true
        if (failure.status != null && failure.status in 400..499) return false
        return failure.kind in setOf(HubError.Timeout, HubError.Transport, HubError.Server, HubError.Protocol)
    }

    private fun runSeededWalk(seed: Long, steps: Int, coverage: CoverageCounters) {
        val rng = Random(seed)
        var sourceIndex = 0
        var activeSource = fakeContentSource("scope-$seed-$sourceIndex")
        val baseRepo = ModelInboxRepository(initialSource = activeSource)
        val store = localUncertainAttemptStoreFor(baseRepo)
        syncLocalSuggestionAttemptContentSource(baseRepo, activeSource)

        // Four slots exercising: default assistant, two stamped managers sharing the same hubItemId, and a second version.
        val slots = listOf(
            SlotSpec(0, hubItemId = "hub-shared", manager = null, version = 2L, originalText = "Default draft v2"),
            SlotSpec(1, hubItemId = "hub-shared", manager = "m-1", version = 2L, originalText = "M1 draft v2"),
            SlotSpec(2, hubItemId = "hub-shared", manager = "m-2", version = 2L, originalText = "M2 draft v2"),
            SlotSpec(3, hubItemId = "hub-other", manager = "m-1", version = 3L, originalText = "Other draft v3"),
        )
        val oracle = slots.associateWith { slot ->
            OracleSlotState(
                suggestion = InboxSuggestion(version = slot.version, kind = "reply", text = slot.originalText),
            )
        }.toMutableMap()

        var oracleGen = 0L
        var receiptSeq = 0
        var nextCallId = 0
        val pendingCalls = mutableListOf<PendingWireCall>()

        fun syncRepoSnapshot() {
            val records = slots.mapNotNull { slot ->
                val state = oracle.getValue(slot)
                if (state.listedInSnapshot) buildRecord(slot, state) else null
            }
            baseRepo.snapshot.value = InboxSnapshot(contentSource = activeSource, records = records)
        }

        fun nextTimestamp(): String {
            receiptSeq++
            val minutes = (receiptSeq / 60) % 60
            val seconds = receiptSeq % 60
            return "2026-11-18T13:%02d:%02dZ".format(minutes, seconds)
        }

        fun expectedEffectiveAttempt(state: OracleSlotState): InboxSuggestionAttempt? {
            val server = state.serverAttempt
            state.inFlight?.let { inFlight ->
                if (server == null || server.status == "failed") return inFlight.attempt
            }
            val lock = state.uncertain ?: return server
            return if (oracleIsSupersededBy(lock, server)) server else lock.attempt
        }

        fun assertAllInvariants(context: String) {
            val rawLocks = observeLocalSuggestionAttemptLocks(baseRepo).value
            for (slot in slots) {
                val state = oracle.getValue(slot)
                val pinned = pinnedFacade(baseRepo, slot)
                val pinnedLocks = observeLocalSuggestionAttemptLocks(pinned).value
                assertSame("Pinned facade must observe identical lock snapshot ($context)", rawLocks, pinnedLocks)

                val expectedEff = expectedEffectiveAttempt(state)
                val actualEff = resolveEffectiveSuggestionAttempt(
                    itemId = slot.itemId,
                    manager = slot.manager,
                    version = slot.version,
                    serverAttempt = state.serverAttempt,
                    snapshot = pinnedLocks,
                    includeInFlight = true,
                )
                assertEquals(
                    "Effective attempt mismatch for $slot ($context)",
                    expectedEff,
                    actualEff,
                )

                val actualPresentation = actualEff?.let {
                    suggestionAttemptPresentation(state.suggestion, it, itemDone = state.itemDone)
                }
                val expectedCanDirectSend = !state.itemDone && (
                    expectedEff == null ||
                        (expectedEff.status == "failed" && expectedEff.retryable && expectedEff.code != REPLY_TARGET_CHANGED_CODE)
                    )
                val actualCanDirectSend = !state.itemDone && (actualPresentation == null || actualPresentation.canRetry)
                assertEquals(
                    "Fail-closed send-lock mismatch for $slot ($context)",
                    expectedCanDirectSend,
                    actualCanDirectSend,
                )

                val expectedCanRecover = !state.itemDone &&
                    expectedEff?.status == "failed" &&
                    expectedEff.code == REPLY_TARGET_CHANGED_CODE
                val actualCanRecover = actualPresentation?.canRecover == true
                assertEquals(
                    "Recovery availability mismatch for $slot ($context)",
                    expectedCanRecover,
                    actualCanRecover,
                )
                if (expectedCanRecover) {
                    assertEquals(SuggestionAttemptKind.FailedTargetChanged, actualPresentation!!.kind)
                    assertFalse("reply_target_changed must keep direct send locked ($context)", actualPresentation.canRetry)
                }

                if (actualPresentation != null && actualPresentation.canRetry) {
                    val expectedDisplay = actualEff.text.ifBlank { state.suggestion.text }
                    assertEquals("Retry display text mismatch ($context)", expectedDisplay, actualPresentation.displayText)
                    assertEquals(
                        "Retry payload must match frozen edited text ($context)",
                        confirmText(state.suggestion, actualEff.text),
                        retryConfirmText(state.suggestion, actualEff),
                    )
                }

                val record = buildRecord(slot, state)
                val expectedLockedInTray = state.inFlight != null ||
                    (state.uncertain != null && !oracleIsSupersededBy(state.uncertain!!, state.serverAttempt))
                assertEquals(
                    "Tray lock projection mismatch for $slot ($context)",
                    expectedLockedInTray,
                    pinnedLocks.isLocked(record, slot.version),
                )
            }

            // Multi-manager isolation check across slots 0, 1, 2 sharing hubItemId = "hub-shared".
            val sharedLockedCount = listOf(slots[0], slots[1], slots[2]).count { slot ->
                val state = oracle.getValue(slot)
                state.inFlight != null || (state.uncertain != null && !oracleIsSupersededBy(state.uncertain!!, state.serverAttempt))
            }
            if (sharedLockedCount in 1..2) {
                coverage.multiManagerSameHubIdIsolated++
            }
        }

        syncRepoSnapshot()
        assertAllInvariants("seed=$seed init")

        for (step in 0 until steps) {
            val ctx = "seed=$seed step=$step gen=$oracleGen"
            val roll = rng.nextInt(100)
            when {
                // 1. Launch reply confirm (initial, retry, or same-key concurrent)
                roll < 30 -> {
                    val slot = slots[rng.nextInt(slots.size)]
                    val state = oracle.getValue(slot)
                    val eff = expectedEffectiveAttempt(state)
                    val canLaunchFresh = !state.itemDone && (
                        eff == null ||
                            (eff.status == "failed" && eff.retryable && eff.code != REPLY_TARGET_CHANGED_CODE)
                        )
                    val attemptConcurrentInFlight = state.inFlight != null && rng.nextInt(3) == 0

                    if (attemptConcurrentInFlight) {
                        val existingPending = pendingCalls.firstOrNull { it.id == state.inFlightCallId && it.capturedGen == oracleGen }
                        if (existingPending != null) {
                            val facade = pinnedFacade(baseRepo, slot)
                            val beforeDispatches = baseRepo.dispatchedCalls
                            val request = SuggestionRequest(slot.itemId, slot.version, SuggestionAction.Confirm, text = null)
                            val returned = localUncertainAttemptStoreFor(facade).launchReplyConfirm(
                                repository = facade,
                                itemId = slot.itemId,
                                manager = slot.manager,
                                suggestion = state.suggestion,
                                request = request,
                                attemptedText = "Duplicate attempt must coalesce",
                                baselineAttempt = state.serverAttempt,
                                hadSenderSelection = false,
                            )
                            drainMainLooper()
                            assertEquals(
                                "Concurrent same-key launchReplyConfirm must not dispatch duplicate wire call ($ctx)",
                                beforeDispatches,
                                baseRepo.dispatchedCalls,
                            )
                            assertSame(
                                "Concurrent same-key launchReplyConfirm must coalesce onto active Deferred ($ctx)",
                                existingPending.storeDeferred,
                                returned,
                            )
                            coverage.sameKeyConcurrentInFlightGuarded++
                        }
                    } else if (canLaunchFresh) {
                        val edited = if (eff != null) {
                            retryConfirmText(state.suggestion, eff)
                        } else if (rng.nextBoolean()) {
                            "Edited reply #$seed-$step"
                        } else {
                            null
                        }
                        val attemptedText = edited ?: eff?.text?.takeIf { it.isNotBlank() } ?: state.suggestion.text
                        if (eff != null && edited != null) {
                            coverage.editedRetryPayloadConsistent++
                        }
                        val hadSenderSelection = rng.nextBoolean()
                        val request = SuggestionRequest(
                            itemId = slot.itemId,
                            version = slot.version,
                            action = SuggestionAction.Confirm,
                            text = edited,
                            selectedSender = if (hadSenderSelection) "sender-1" else null,
                        )
                        val facade = if (rng.nextBoolean()) pinnedFacade(baseRepo, slot) else baseRepo
                        val baseline = state.serverAttempt
                        val wireGate = baseRepo.enqueueNextCall()
                        val callId = ++nextCallId
                        val storeDeferred = localUncertainAttemptStoreFor(facade).launchReplyConfirm(
                            repository = facade,
                            itemId = slot.itemId,
                            manager = slot.manager,
                            suggestion = state.suggestion,
                            request = request,
                            attemptedText = attemptedText,
                            baselineAttempt = baseline,
                            hadSenderSelection = hadSenderSelection,
                        )
                        drainMainLooper()

                        // Update oracle on launch.
                        if (state.uncertain != null && oracleIsSupersededBy(state.uncertain!!, baseline)) {
                            state.uncertain = null
                        }
                        state.inFlight = LocalUncertainAttempt(
                            attempt = InboxSuggestionAttempt(
                                version = slot.version,
                                status = "sending",
                                retryable = false,
                                text = attemptedText,
                            ),
                            baselineAttempt = baseline,
                        )
                        state.inFlightCallId = callId
                        pendingCalls += PendingWireCall(
                            id = callId,
                            slot = slot,
                            request = request,
                            attemptedText = attemptedText,
                            baselineAttempt = baseline,
                            hadSenderSelection = hadSenderSelection,
                            capturedGen = oracleGen,
                            capturedSource = activeSource,
                            wireDeferred = wireGate,
                            storeDeferred = storeDeferred,
                        )
                        coverage.launches++
                    }
                }

                // 2. Complete any pending call (in arbitrary order, including old-generation late responses!)
                roll < 58 && pendingCalls.isNotEmpty() -> {
                    val idx = rng.nextInt(pendingCalls.size)
                    val call = pendingCalls.removeAt(idx)
                    val resolution: WireResolution = when (rng.nextInt(11)) {
                        0, 1 -> WireResolution.Succeed(SuggestionOutcome.Done, pushStatus = if (rng.nextBoolean()) "sent" else "sending")
                        2 -> WireResolution.DefiniteFail(HubFailure(HubError.RateLimited, status = 429, delivered = "none"))
                        3 -> WireResolution.DefiniteFail(HubFailure(HubError.Server, status = 400))
                        4 -> WireResolution.DefiniteFail(IllegalArgumentException("pair a hub first"))
                        5 -> WireResolution.UncertainFail(HubFailure(HubError.Transport))
                        6 -> WireResolution.UncertainFail(HubFailure(HubError.Protocol, status = 200))
                        7 -> WireResolution.UncertainFail(SerializationException("2xx decode truncated"))
                        8 -> WireResolution.UncertainFail(
                            HubFailure(HubError.Server, status = 502, code = "assistant_in_doubt", delivered = "unknown"),
                        )
                        9 -> WireResolution.UncertainFail(IllegalStateException("connection reset"))
                        else -> WireResolution.UncertainFail(
                            CancellationException(if (rng.nextInt(4) == 0) "Pairing changed" else "transport cancelled"),
                        )
                    }

                    val isLateFromOldGen = call.capturedGen != oracleGen
                    val slotState = oracle.getValue(call.slot)

                    // On success in the current generation, simulate the hub applying its response to snapshot.
                    if (!isLateFromOldGen && resolution is WireResolution.Succeed && resolution.pushStatus != null) {
                        slotState.serverAttempt = InboxSuggestionAttempt(
                            version = call.slot.version,
                            status = resolution.pushStatus,
                            retryable = false,
                            text = call.attemptedText,
                            at = nextTimestamp(),
                        )
                        syncRepoSnapshot()
                    }

                    when (resolution) {
                        is WireResolution.Succeed -> call.wireDeferred.complete(resolution.outcome)
                        is WireResolution.DefiniteFail -> call.wireDeferred.completeExceptionally(resolution.error)
                        is WireResolution.UncertainFail -> call.wireDeferred.completeExceptionally(resolution.error)
                    }
                    drainMainLooper()

                    if (isLateFromOldGen) {
                        when (resolution) {
                            is WireResolution.Succeed -> coverage.lateResponseAfterSourceSwitchSuccess++
                            is WireResolution.DefiniteFail -> coverage.lateResponseAfterSourceSwitchDefiniteFail++
                            is WireResolution.UncertainFail -> coverage.lateResponseAfterSourceSwitchUncertainFail++
                        }
                    } else {
                        val latestRecord = if (slotState.listedInSnapshot) buildRecord(call.slot, slotState) else null
                        val cardGone = latestRecord != null &&
                            (latestRecord.item.isDone || latestRecord.event.suggestion?.version != call.slot.version)
                        val latestAttempt = latestRecord?.let { suggestionAttemptFor(slotState.suggestion, it.event.suggestionAttempts) }

                        when (resolution) {
                            is WireResolution.Succeed -> {
                                if (slotState.inFlightCallId == call.id) {
                                    slotState.inFlight = null
                                    slotState.inFlightCallId = null
                                }
                                if (slotState.uncertain != null && oracleIsSupersededBy(slotState.uncertain!!, latestAttempt)) {
                                    slotState.uncertain = null
                                }
                            }
                            is WireResolution.DefiniteFail -> {
                                if (slotState.inFlightCallId == call.id) {
                                    slotState.inFlight = null
                                    slotState.inFlightCallId = null
                                }
                                if (slotState.uncertain != null && oracleIsSupersededBy(slotState.uncertain!!, latestAttempt)) {
                                    slotState.uncertain = null
                                }
                                coverage.definiteFailureUnlocked++
                            }
                            is WireResolution.UncertainFail -> {
                                val uncertain = oracleIsUncertainError(resolution.error, call.hadSenderSelection)
                                val shouldLock = uncertain &&
                                    !cardGone &&
                                    (latestAttempt == null || (latestAttempt.status == "failed" && latestAttempt == call.baselineAttempt))
                                if (slotState.inFlightCallId == call.id) {
                                    slotState.inFlight = null
                                    slotState.inFlightCallId = null
                                }
                                if (shouldLock) {
                                    val expectedBaseline = latestAttempt ?: call.baselineAttempt
                                    if (!slotState.listedInSnapshot && call.baselineAttempt != null) {
                                        coverage.unlistedRecordRetryRetainedBaseline++
                                    }
                                    slotState.uncertain = LocalUncertainAttempt(
                                        attempt = InboxSuggestionAttempt(
                                            version = call.slot.version,
                                            status = "unknown",
                                            retryable = false,
                                            code = (resolution.error as? HubFailure)?.code,
                                            text = call.attemptedText,
                                        ),
                                        baselineAttempt = expectedBaseline,
                                    )
                                    coverage.uncertainFailureLocked++
                                    if (resolution.error is SerializationException) {
                                        coverage.serializationExceptionLocked++
                                    }
                                    if (resolution.error is CancellationException) {
                                        coverage.unexpectedCancellationLocked++
                                    }
                                } else {
                                    if (slotState.uncertain != null && oracleIsSupersededBy(slotState.uncertain!!, latestAttempt)) {
                                        slotState.uncertain = null
                                    }
                                }
                            }
                        }
                    }
                }

                // 3. Server snapshot push (stale failed, fresh retryable failed, reply_target_changed, terminal failed, sending/unknown/sent, itemDone, listed toggle)
                roll < 80 -> {
                    val slot = slots[rng.nextInt(slots.size)]
                    val state = oracle.getValue(slot)
                    when (rng.nextInt(9)) {
                        0 -> {
                            // Re-push stale failed receipt identical to an active uncertain lock's baseline (must stay locked!).
                            val lockedSlot = slots.firstOrNull { oracle.getValue(it).uncertain?.baselineAttempt != null } ?: slot
                            val lockedState = oracle.getValue(lockedSlot)
                            val locked = lockedState.uncertain
                            if (locked != null && locked.baselineAttempt != null) {
                                lockedState.serverAttempt = locked.baselineAttempt.copy()
                                syncRepoSnapshot()
                                store.reconcile(lockedSlot.itemId, lockedSlot.manager, lockedSlot.version, lockedState.serverAttempt)
                                coverage.staleFailedReceiptKeptLocked++
                            }
                        }
                        1, 2 -> {
                            // Push fresh retryable failed receipt (new `at`): unlocks any prior uncertain lock.
                            val hadUncertain = state.uncertain != null
                            val frozenText = state.uncertain?.attempt?.text
                                ?: state.inFlight?.attempt?.text
                                ?: "Edited failed #$seed-$step"
                            state.serverAttempt = InboxSuggestionAttempt(
                                version = slot.version,
                                status = "failed",
                                retryable = true,
                                text = frozenText,
                                at = nextTimestamp(),
                                retryAfter = 5,
                            )
                            syncRepoSnapshot()
                            store.reconcile(slot.itemId, slot.manager, slot.version, state.serverAttempt)
                            if (state.uncertain != null && oracleIsSupersededBy(state.uncertain!!, state.serverAttempt)) {
                                state.uncertain = null
                                if (hadUncertain && !state.itemDone && state.inFlight == null) {
                                    coverage.freshRetryableFailedReceiptUnlocked++
                                }
                            }
                        }
                        3 -> {
                            // Push reply_target_changed failure: locks send, keeps recovery actions.
                            state.serverAttempt = InboxSuggestionAttempt(
                                version = slot.version,
                                status = "failed",
                                retryable = false,
                                code = REPLY_TARGET_CHANGED_CODE,
                                text = state.uncertain?.attempt?.text ?: "Edited before conflict #$seed-$step",
                                at = nextTimestamp(),
                            )
                            syncRepoSnapshot()
                            store.reconcile(slot.itemId, slot.manager, slot.version, state.serverAttempt)
                            if (state.uncertain != null && oracleIsSupersededBy(state.uncertain!!, state.serverAttempt)) {
                                state.uncertain = null
                            }
                            if (!state.itemDone && state.inFlight == null) {
                                coverage.replyTargetChangedRecoveryRetained++
                            }
                        }
                        4 -> {
                            // Push ordinary non-retryable terminal failure.
                            state.serverAttempt = InboxSuggestionAttempt(
                                version = slot.version,
                                status = "failed",
                                retryable = false,
                                code = "inbox_send_denied",
                                text = "Denied draft",
                                at = nextTimestamp(),
                            )
                            syncRepoSnapshot()
                            store.reconcile(slot.itemId, slot.manager, slot.version, state.serverAttempt)
                            if (state.uncertain != null && oracleIsSupersededBy(state.uncertain!!, state.serverAttempt)) {
                                state.uncertain = null
                            }
                            coverage.terminalFailedLocked++
                        }
                        5 -> {
                            // Push server sending / unknown / sent attempt.
                            val status = listOf("sending", "unknown", "sent")[rng.nextInt(3)]
                            state.serverAttempt = InboxSuggestionAttempt(
                                version = slot.version,
                                status = status,
                                retryable = false,
                                text = "Server $status draft",
                                at = nextTimestamp(),
                            )
                            syncRepoSnapshot()
                            store.reconcile(slot.itemId, slot.manager, slot.version, state.serverAttempt)
                            if (state.uncertain != null && oracleIsSupersededBy(state.uncertain!!, state.serverAttempt)) {
                                state.uncertain = null
                            }
                        }
                        6 -> {
                            // Toggle unlisted (single-item lookup) mode for this slot.
                            state.listedInSnapshot = !state.listedInSnapshot
                            syncRepoSnapshot()
                        }
                        7 -> {
                            // Mark item done or reopen a fresh attempt-free item on a new step.
                            state.itemDone = !state.itemDone
                            syncRepoSnapshot()
                        }
                        else -> {
                            // Explicit reconcile pass without changing serverAttempt.
                            store.reconcile(slot.itemId, slot.manager, slot.version, state.serverAttempt)
                            if (state.uncertain != null && oracleIsSupersededBy(state.uncertain!!, state.serverAttempt)) {
                                state.uncertain = null
                            }
                        }
                    }
                }

                // 4. Remount detail screen (cancel screen scope + re-open via brand-new PinnedInboxRepository)
                roll < 92 -> {
                    val slot = slots[rng.nextInt(slots.size)]
                    val state = oracle.getValue(slot)
                    val ephemeralUiScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
                    val activeCall = pendingCalls.firstOrNull { it.id == state.inFlightCallId && it.capturedGen == oracleGen }
                    if (activeCall != null) {
                        ephemeralUiScope.launch {
                            try {
                                activeCall.storeDeferred.await()
                            } catch (_: Throwable) {
                                // Expected when the ephemeral UI scope cancels or the call fails.
                            }
                        }
                    }
                    // Simulate leaving the detail page: cancel UI scope, store-owned scope must stay alive.
                    ephemeralUiScope.cancel()
                    drainMainLooper()

                    // Re-enter via fresh PinnedInboxRepository instance (just like pinnedForItem does on remount).
                    val remountedRepo = pinnedFacade(baseRepo, slot)
                    val remountedLocks = observeLocalSuggestionAttemptLocks(remountedRepo).value
                    val hasActiveLocalLock = state.inFlight != null ||
                        (state.uncertain != null && !oracleIsSupersededBy(state.uncertain!!, state.serverAttempt))
                    if (hasActiveLocalLock) {
                        assertTrue(
                            "Remount through fresh PinnedInboxRepository must preserve active lock ($ctx)",
                            remountedLocks.isLocked(buildRecord(slot, state), slot.version),
                        )
                        coverage.remountViaFreshPinnedRepoPreservedLock++
                    }
                }

                // 5. Switch hub content source (leave old-generation pending calls uncompleted so they land late!)
                else -> {
                    sourceIndex++
                    activeSource = fakeContentSource("scope-$seed-$sourceIndex")
                    oracleGen++
                    for (slot in slots) {
                        val state = oracle.getValue(slot)
                        state.inFlight = null
                        state.inFlightCallId = null
                        state.uncertain = null
                        state.serverAttempt = null
                        state.itemDone = false
                        state.listedInSnapshot = true
                    }
                    syncRepoSnapshot()
                    syncLocalSuggestionAttemptContentSource(baseRepo, activeSource)
                    drainMainLooper()
                    assertTrue(
                        "Source switch must immediately clear in-flight locks ($ctx)",
                        observeLocalSuggestionAttemptLocks(baseRepo).value.inFlight.isEmpty(),
                    )
                    assertTrue(
                        "Source switch must immediately clear uncertain locks ($ctx)",
                        observeLocalSuggestionAttemptLocks(baseRepo).value.uncertain.isEmpty(),
                    )
                }
            }

            assertAllInvariants(ctx)
        }

        // Drain any remaining pending calls at the end of the walk so no store coroutines leak.
        for (call in pendingCalls) {
            if (!call.wireDeferred.isCompleted) {
                call.wireDeferred.completeExceptionally(CancellationException("Pairing changed"))
            }
        }
        drainMainLooper()
    }

    @Test fun boundedSeededInterleavingsMatchIndependentOracleWithAntiVacuityGates() {
        val coverage = CoverageCounters()
        val seedCount = 96
        val stepsPerSeed = 56
        for (seed in 1L..seedCount) {
            runSeededWalk(seed = seed * 7919L, steps = stepsPerSeed, coverage = coverage)
        }

        // Anti-vacuity assertions: prove every modeled concurrency & UX branch executed meaningfully.
        assertTrue("Expected launches > 0, got ${coverage.launches}", coverage.launches >= 200)
        assertTrue(
            "Expected same-key concurrent in-flight coalescing > 0, got ${coverage.sameKeyConcurrentInFlightGuarded}",
            coverage.sameKeyConcurrentInFlightGuarded >= 10,
        )
        assertTrue(
            "Expected late success after source switch > 0, got ${coverage.lateResponseAfterSourceSwitchSuccess}",
            coverage.lateResponseAfterSourceSwitchSuccess >= 1,
        )
        assertTrue(
            "Expected late definite failure after source switch > 0, got ${coverage.lateResponseAfterSourceSwitchDefiniteFail}",
            coverage.lateResponseAfterSourceSwitchDefiniteFail >= 1,
        )
        assertTrue(
            "Expected late uncertain failure after source switch > 0, got ${coverage.lateResponseAfterSourceSwitchUncertainFail}",
            coverage.lateResponseAfterSourceSwitchUncertainFail >= 1,
        )
        assertTrue(
            "Expected stale failed receipt kept locked > 0, got ${coverage.staleFailedReceiptKeptLocked}",
            coverage.staleFailedReceiptKeptLocked >= 5,
        )
        assertTrue(
            "Expected fresh retryable failed receipt unlocked > 0, got ${coverage.freshRetryableFailedReceiptUnlocked}",
            coverage.freshRetryableFailedReceiptUnlocked >= 10,
        )
        assertTrue(
            "Expected uncertain failure locked > 0, got ${coverage.uncertainFailureLocked}",
            coverage.uncertainFailureLocked >= 50,
        )
        assertTrue(
            "Expected SerializationException locked > 0, got ${coverage.serializationExceptionLocked}",
            coverage.serializationExceptionLocked >= 5,
        )
        assertTrue(
            "Expected unexpected CancellationException locked > 0, got ${coverage.unexpectedCancellationLocked}",
            coverage.unexpectedCancellationLocked >= 5,
        )
        assertTrue(
            "Expected definite failure unlocked > 0, got ${coverage.definiteFailureUnlocked}",
            coverage.definiteFailureUnlocked >= 50,
        )
        assertTrue(
            "Expected remount via fresh PinnedInboxRepository preserved lock > 0, got ${coverage.remountViaFreshPinnedRepoPreservedLock}",
            coverage.remountViaFreshPinnedRepoPreservedLock >= 20,
        )
        assertTrue(
            "Expected reply_target_changed recovery retained > 0, got ${coverage.replyTargetChangedRecoveryRetained}",
            coverage.replyTargetChangedRecoveryRetained >= 20,
        )
        assertTrue(
            "Expected terminal failed locked > 0, got ${coverage.terminalFailedLocked}",
            coverage.terminalFailedLocked >= 20,
        )
        assertTrue(
            "Expected unlisted record retry retained baseline > 0, got ${coverage.unlistedRecordRetryRetainedBaseline}",
            coverage.unlistedRecordRetryRetainedBaseline >= 5,
        )
        assertTrue(
            "Expected multi-manager isolation observed > 0, got ${coverage.multiManagerSameHubIdIsolated}",
            coverage.multiManagerSameHubIdIsolated >= 50,
        )
        assertTrue(
            "Expected edited retry payload consistency checked > 0, got ${coverage.editedRetryPayloadConsistent}",
            coverage.editedRetryPayloadConsistent >= 10,
        )
        println(
            "ReplyAttemptLockModelTest coverage ($seedCount seeds x $stepsPerSeed steps): " +
                "launches=${coverage.launches}, " +
                "sameKeyInFlightGuarded=${coverage.sameKeyConcurrentInFlightGuarded}, " +
                "lateAfterSwitch=(ok:${coverage.lateResponseAfterSourceSwitchSuccess}," +
                "defFail:${coverage.lateResponseAfterSourceSwitchDefiniteFail}," +
                "uncFail:${coverage.lateResponseAfterSourceSwitchUncertainFail}), " +
                "staleFailedLocked=${coverage.staleFailedReceiptKeptLocked}, " +
                "freshFailedUnlocked=${coverage.freshRetryableFailedReceiptUnlocked}, " +
                "uncertainLocked=${coverage.uncertainFailureLocked}, " +
                "serializationLocked=${coverage.serializationExceptionLocked}, " +
                "cancelLocked=${coverage.unexpectedCancellationLocked}, " +
                "definiteUnlocked=${coverage.definiteFailureUnlocked}, " +
                "remountPinnedPreserved=${coverage.remountViaFreshPinnedRepoPreservedLock}, " +
                "targetChangedRecover=${coverage.replyTargetChangedRecoveryRetained}, " +
                "terminalLocked=${coverage.terminalFailedLocked}, " +
                "unlistedRetryBaseline=${coverage.unlistedRecordRetryRetainedBaseline}, " +
                "multiManagerIsolated=${coverage.multiManagerSameHubIdIsolated}, " +
                "editedRetryConsistent=${coverage.editedRetryPayloadConsistent}",
        )
    }

    @Test fun unlistedRetryUncertainFailurePreservesPriorFailedBaselineAgainstStaleReconcile() {
        val source = fakeContentSource("single-item-lookup")
        val repo = ModelInboxRepository(initialSource = source)
        // Record is intentionally NOT in repo.snapshot.value.records (opened via single-item lookup).
        val suggestion = InboxSuggestion(version = 2L, kind = "reply", text = "Original draft")
        val priorFailed = InboxSuggestionAttempt(
            version = 2L,
            status = "failed",
            retryable = true,
            text = "Edited draft",
            at = "2026-11-18T13:00:00Z",
        )
        val store = localUncertainAttemptStoreFor(repo)
        val gate = repo.enqueueNextCall()

        store.launchReplyConfirm(
            repository = repo,
            itemId = "item-unlisted",
            manager = null,
            suggestion = suggestion,
            request = SuggestionRequest("item-unlisted", 2L, SuggestionAction.Confirm, text = "Edited draft"),
            attemptedText = "Edited draft",
            baselineAttempt = priorFailed,
            hadSenderSelection = false,
        )
        drainMainLooper()

        // Retry loses its response (uncertain transport failure) while record is still absent from list snapshot.
        gate.completeExceptionally(HubFailure(HubError.Timeout))
        drainMainLooper()

        // Reconciling with the stale prior failed receipt F1 MUST NOT unlock the uncertain lock.
        store.reconcile("item-unlisted", null, 2L, priorFailed)
        val afterStale = resolveEffectiveSuggestionAttempt(
            itemId = "item-unlisted",
            manager = null,
            version = 2L,
            serverAttempt = priorFailed,
            snapshot = observeLocalSuggestionAttemptLocks(repo).value,
        )
        assertNotNull(afterStale)
        assertEquals("unknown", afterStale!!.status)
        assertEquals("Edited draft", afterStale.text)
        assertFalse(suggestionAttemptPresentation(suggestion, afterStale).canRetry)

        // A newer failed receipt F2 (updated `at`) supersedes the baseline and unlocks Retry.
        val newerFailed = priorFailed.copy(at = "2026-11-18T13:02:00Z")
        store.reconcile("item-unlisted", null, 2L, newerFailed)
        val afterFresh = resolveEffectiveSuggestionAttempt(
            itemId = "item-unlisted",
            manager = null,
            version = 2L,
            serverAttempt = newerFailed,
            snapshot = observeLocalSuggestionAttemptLocks(repo).value,
        )
        assertEquals(newerFailed, afterFresh)
        assertTrue(suggestionAttemptPresentation(suggestion, afterFresh!!).canRetry)
    }

    @Test fun sameKeyConcurrentLaunchReplyConfirmCoalescesAndKeepsLockUntilSettled() {
        val source = fakeContentSource("concurrent-same-key")
        val repo = ModelInboxRepository(initialSource = source)
        val slot = SlotSpec(0, hubItemId = "hub-dup", manager = "m-1", version = 2L, originalText = "Draft")
        val suggestion = InboxSuggestion(version = 2L, kind = "reply", text = "Draft")
        val state = OracleSlotState(suggestion = suggestion)
        repo.snapshot.value = InboxSnapshot(contentSource = source, records = listOf(buildRecord(slot, state)))

        val facade1 = pinnedFacade(repo, slot)
        val facade2 = pinnedFacade(repo, slot)
        val gate = repo.enqueueNextCall()

        val first = localUncertainAttemptStoreFor(facade1).launchReplyConfirm(
            repository = facade1,
            itemId = slot.itemId,
            manager = slot.manager,
            suggestion = suggestion,
            request = SuggestionRequest(slot.itemId, 2L, SuggestionAction.Confirm, text = "Edited once"),
            attemptedText = "Edited once",
            baselineAttempt = null,
            hadSenderSelection = false,
        )
        val second = localUncertainAttemptStoreFor(facade2).launchReplyConfirm(
            repository = facade2,
            itemId = slot.itemId,
            manager = slot.manager,
            suggestion = suggestion,
            request = SuggestionRequest(slot.itemId, 2L, SuggestionAction.Confirm, text = "Duplicate second"),
            attemptedText = "Duplicate second",
            baselineAttempt = null,
            hadSenderSelection = false,
        )
        drainMainLooper()

        assertSame("Second same-key call must coalesce onto first Deferred", first, second)
        assertEquals("Only one actOnSuggestion wire call may be dispatched", 1, repo.dispatchedCalls)
        assertTrue(observeLocalSuggestionAttemptLocks(facade2).value.isLocked(buildRecord(slot, state), 2L))

        // Definite failure clears the single in-flight lock cleanly.
        gate.completeExceptionally(HubFailure(HubError.RateLimited, status = 429, delivered = "none"))
        drainMainLooper()
        assertFalse(observeLocalSuggestionAttemptLocks(facade2).value.isLocked(buildRecord(slot, state), 2L))
        assertNull(
            resolveEffectiveSuggestionAttempt(
                itemId = slot.itemId,
                manager = slot.manager,
                version = 2L,
                serverAttempt = null,
                snapshot = observeLocalSuggestionAttemptLocks(facade2).value,
            ),
        )
    }

    @Test fun lateResponsesAfterSourceSwitchNeverPolluteNewGeneration() {
        val sourceA = fakeContentSource("hub-A")
        val sourceB = fakeContentSource("hub-B")
        val repo = ModelInboxRepository(initialSource = sourceA)
        val slots = listOf(
            SlotSpec(0, "item-a", null, 2L, "Draft A"),
            SlotSpec(1, "item-b", "m-1", 2L, "Draft B"),
            SlotSpec(2, "item-c", "m-2", 2L, "Draft C"),
        )
        val suggestions = slots.associateWith { InboxSuggestion(it.version, "reply", it.originalText) }
        repo.snapshot.value = InboxSnapshot(
            contentSource = sourceA,
            records = slots.map { buildRecord(it, OracleSlotState(suggestions.getValue(it))) },
        )
        syncLocalSuggestionAttemptContentSource(repo, sourceA)

        val gates = slots.map { slot ->
            val gate = repo.enqueueNextCall()
            val facade = pinnedFacade(repo, slot)
            localUncertainAttemptStoreFor(facade).launchReplyConfirm(
                repository = facade,
                itemId = slot.itemId,
                manager = slot.manager,
                suggestion = suggestions.getValue(slot),
                request = SuggestionRequest(slot.itemId, slot.version, SuggestionAction.Confirm),
                attemptedText = slot.originalText,
                baselineAttempt = null,
                hadSenderSelection = false,
            )
            gate
        }
        drainMainLooper()
        assertEquals(3, observeLocalSuggestionAttemptLocks(repo).value.inFlight.size)

        // Switch hub to sourceB while all 3 calls from sourceA are still in flight.
        repo.snapshot.value = InboxSnapshot(
            contentSource = sourceB,
            records = slots.map { buildRecord(it, OracleSlotState(suggestions.getValue(it))) },
        )
        syncLocalSuggestionAttemptContentSource(repo, sourceB)
        drainMainLooper()
        assertTrue(observeLocalSuggestionAttemptLocks(repo).value.inFlight.isEmpty())
        assertTrue(observeLocalSuggestionAttemptLocks(repo).value.uncertain.isEmpty())

        // Complete all 3 old-generation calls late with success, definite failure, and uncertain SerializationException.
        gates[0].complete(SuggestionOutcome.Done)
        gates[1].completeExceptionally(HubFailure(HubError.Server, status = 400))
        gates[2].completeExceptionally(SerializationException("late 2xx decode error from hub-A"))
        drainMainLooper()

        val locksAfterLate = observeLocalSuggestionAttemptLocks(repo).value
        assertTrue("Old-gen late responses must leave new-gen inFlight empty", locksAfterLate.inFlight.isEmpty())
        assertTrue("Old-gen late responses must leave new-gen uncertain empty", locksAfterLate.uncertain.isEmpty())
        for (slot in slots) {
            assertFalse(locksAfterLate.isLocked(buildRecord(slot, OracleSlotState(suggestions.getValue(slot))), slot.version))
        }
    }

    @Test fun remountAcrossFreshPinnedRepositoriesPreservesLocksWithManagerIsolation() {
        val source = fakeContentSource("remount-isolation")
        val repo = ModelInboxRepository(initialSource = source)
        val m1 = SlotSpec(0, "shared-item", "m-1", 2L, "M1 draft")
        val m2 = SlotSpec(1, "shared-item", "m-2", 2L, "M2 draft")
        val m1State = OracleSlotState(InboxSuggestion(2L, "reply", "M1 draft"))
        val m2State = OracleSlotState(InboxSuggestion(2L, "reply", "M2 draft"))
        repo.snapshot.value = InboxSnapshot(
            contentSource = source,
            records = listOf(buildRecord(m1, m1State), buildRecord(m2, m2State)),
        )

        val firstMountM1 = pinnedFacade(repo, m1)
        val gate = repo.enqueueNextCall()
        val uiScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val deferred = localUncertainAttemptStoreFor(firstMountM1).launchReplyConfirm(
            repository = firstMountM1,
            itemId = m1.itemId,
            manager = m1.manager,
            suggestion = m1State.suggestion,
            request = SuggestionRequest(m1.itemId, 2L, SuggestionAction.Confirm, text = "Edited M1"),
            attemptedText = "Edited M1",
            baselineAttempt = null,
            hadSenderSelection = false,
        )
        uiScope.launch {
            try {
                deferred.await()
            } catch (_: Throwable) {
                // Expected when leaving the detail page cancels the UI scope.
            }
        }
        drainMainLooper()

        // Leave detail page mid-flight and remount through brand-new PinnedInboxRepository wrappers.
        uiScope.cancel()
        drainMainLooper()
        val secondMountM1 = pinnedFacade(repo, m1)
        val secondMountM2 = pinnedFacade(repo, m2)
        assertTrue(observeLocalSuggestionAttemptLocks(secondMountM1).value.isLocked(buildRecord(m1, m1State), 2L))
        assertFalse(observeLocalSuggestionAttemptLocks(secondMountM2).value.isLocked(buildRecord(m2, m2State), 2L))

        // Mid-flight response drops with SerializationException -> store locks M1 as uncertain, M2 stays unlocked.
        gate.completeExceptionally(SerializationException("truncated 2xx body"))
        drainMainLooper()

        val thirdMountM1 = pinnedFacade(repo, m1)
        val m1Eff = resolveEffectiveSuggestionAttempt(
            itemId = m1.itemId,
            manager = m1.manager,
            version = 2L,
            serverAttempt = null,
            snapshot = observeLocalSuggestionAttemptLocks(thirdMountM1).value,
        )
        assertEquals("unknown", m1Eff?.status)
        assertEquals("Edited M1", m1Eff?.text)
        assertTrue(observeLocalSuggestionAttemptLocks(thirdMountM1).value.isLocked(buildRecord(m1, m1State), 2L))
        assertFalse(observeLocalSuggestionAttemptLocks(secondMountM2).value.isLocked(buildRecord(m2, m2State), 2L))
    }

    @Test fun unlistedDefaultItemDoesNotReadAnotherManagersSnapshotRecordOnUncertainFailure() {
        val source = fakeContentSource("cross-manager-unlisted")
        val repo = ModelInboxRepository(initialSource = source)
        val defaultSlot = SlotSpec(0, "hub-shared", null, 2L, "Default draft")
        val m1Slot = SlotSpec(1, "hub-shared", "m-1", 2L, "M1 draft")
        val defaultFailed = InboxSuggestionAttempt(
            version = 2L,
            status = "failed",
            retryable = true,
            text = "Edited default draft",
            at = "2026-11-18T13:00:08Z",
        )
        val m1DoneState = OracleSlotState(
            suggestion = InboxSuggestion(2L, "reply", "M1 draft"),
            itemDone = true,
            serverAttempt = InboxSuggestionAttempt(
                version = 2L,
                status = "sent",
                retryable = false,
                text = "M1 sent",
                at = "2026-11-18T13:00:05Z",
            ),
        )
        // Only m-1's record is in the list snapshot; default assistant's record is unlisted (single-item lookup).
        repo.snapshot.value = InboxSnapshot(
            contentSource = source,
            records = listOf(buildRecord(m1Slot, m1DoneState)),
        )

        val defaultSuggestion = InboxSuggestion(2L, "reply", "Default draft")
        val store = localUncertainAttemptStoreFor(repo)
        val gate = repo.enqueueNextCall()
        store.launchReplyConfirm(
            repository = repo,
            itemId = defaultSlot.itemId,
            manager = defaultSlot.manager,
            suggestion = defaultSuggestion,
            request = SuggestionRequest(defaultSlot.itemId, 2L, SuggestionAction.Confirm, text = "Edited default draft"),
            attemptedText = "Edited default draft",
            baselineAttempt = defaultFailed,
            hadSenderSelection = false,
        )
        drainMainLooper()

        // Default assistant retry hits assistant_in_doubt: must NOT read m-1's done/sent record and skip locking!
        gate.completeExceptionally(
            HubFailure(HubError.Server, status = 502, code = "assistant_in_doubt", delivered = "unknown"),
        )
        drainMainLooper()

        val eff = resolveEffectiveSuggestionAttempt(
            itemId = defaultSlot.itemId,
            manager = defaultSlot.manager,
            version = 2L,
            serverAttempt = defaultFailed,
            snapshot = observeLocalSuggestionAttemptLocks(repo).value,
        )
        assertEquals("unknown", eff?.status)
        assertEquals("assistant_in_doubt", eff?.code)
        assertEquals("Edited default draft", eff?.text)
        assertFalse(suggestionAttemptPresentation(defaultSuggestion, eff!!).canRetry)
    }
}
