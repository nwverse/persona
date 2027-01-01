package persona.spacepro

import android.content.Context
import android.content.ContextWrapper
import java.time.Instant
import java.util.Locale
import kotlin.random.Random
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionField
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MessagePreview
import persona.core.contracts.NotifyEvent
import persona.core.contracts.Resolution
import persona.core.contracts.SenderOption
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.ResolveOutcome
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.blocksQuickAllow
import persona.core.domain.answer.requiresFullPreviewReview
import persona.spacepro.headset.HeadsetAppTarget
import persona.spacepro.headset.HeadsetLocalActionBackend
import persona.spacepro.headset.HeadsetLocalActionRegistry
import persona.spacepro.headset.HeadsetMediaAction
import persona.spacepro.headset.HeadsetScreenshot
import persona.spacepro.headset.HeadsetSettingsSection
import persona.spacepro.headset.HeadsetStatusSnapshot
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.state.PopupSuppression
import persona.spacepro.state.SpatialApprovalAndReviewCoordinator
import persona.spacepro.state.SpatialResidentAssistantCoordinator
import persona.spacepro.state.SpatialResidentDevice
import persona.spacepro.state.SpatialResidentHost
import persona.spacepro.state.SpatialResidentPrefs
import persona.spacepro.state.SpatialResidentWindows
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.ConfirmationMethod
import persona.spacepro.ui.PopupCard
import persona.spacepro.ui.PopupCommandResult
import persona.spacepro.ui.PopupDecision
import persona.spacepro.ui.PopupDegradeReason
import persona.spacepro.ui.PopupHideReason
import persona.spacepro.ui.PopupItem
import persona.spacepro.ui.PopupPlacement
import persona.spacepro.ui.PopupPriority
import persona.spacepro.ui.PopupRejectionReason
import persona.spacepro.ui.PopupResponse
import persona.spacepro.ui.PopupRouterState
import persona.spacepro.ui.PopupSource
import persona.spacepro.ui.PopupSuppressReason
import persona.spacepro.ui.SpatialPopupCardRouter
import persona.spacepro.ui.isResidentPopupApprovable

// ---------------------------------------------------------------------------
// Seeded bounded model-based test for the resident popup FSM (REVIEW.md New-FSM anti-rot, #40625)
// ---------------------------------------------------------------------------

private enum class CardVariant(val expectedApprovable: Boolean) {
    OrdinaryPermission(true),
    OptionalOnlyFields(false),
    RequiredFields(false),
    SecretTopLevel(false),
    SecretRun(false),
    SecretHandoff(false),
    SecretField(false),
    CommandInput(false),
    OutwardWrite(false),
    TruncatedPreview(false),
    RequiresReview(false),
    DisplayMirror(false),
    SupervisorHeld(false),
    Question(false),
    Plan(false),
    EditableText(false),
    SenderOptions(false),
}

private data class CardSpec(
    val id: String,
    val variant: CardVariant,
    val createdAt: String?,
    val expiresAt: String?,
)

private val FSM_INTERACTION_IDS = listOf("ix-1", "ix-2", "ix-3")
private val FSM_ALERT_IDS = listOf("nt-1", "nt-2", "ix-1")
private const val FSM_BASE_ISO = "2026-12-31T00:00:00Z"
private val FSM_BASE_NOW: Long = Instant.parse(FSM_BASE_ISO).toEpochMilli()
private const val FSM_FAR_FUTURE_ISO = "2027-06-01T00:00:00Z"
private const val FSM_NEAR_EXPIRY_ISO = "2026-12-31T00:00:30Z"
private const val FSM_PAST_ISO = "2026-01-01T00:00:00Z"

private val FSM_VARIANT_WEIGHTS: List<Pair<CardVariant, Int>> = listOf(
    CardVariant.OrdinaryPermission to 14,
    CardVariant.OptionalOnlyFields to 7,
    CardVariant.RequiredFields to 7,
    CardVariant.SecretTopLevel to 5,
    CardVariant.SecretRun to 7,
    CardVariant.SecretHandoff to 7,
    CardVariant.SecretField to 5,
    CardVariant.CommandInput to 5,
    CardVariant.OutwardWrite to 6,
    CardVariant.TruncatedPreview to 6,
    CardVariant.RequiresReview to 6,
    CardVariant.DisplayMirror to 8,
    CardVariant.SupervisorHeld to 8,
    CardVariant.Question to 5,
    CardVariant.Plan to 4,
    CardVariant.EditableText to 4,
    CardVariant.SenderOptions to 4,
)
private val FSM_VARIANT_TOTAL = FSM_VARIANT_WEIGHTS.sumOf { it.second }

private fun parseInstantMs(text: String?): Long? {
    if (text.isNullOrEmpty()) return null
    return runCatching { Instant.parse(text).toEpochMilli() }.getOrNull()
}

private fun isSecretRun(i: Interaction): Boolean = i.kind == "permission" && i.toolName == "secret_run"
private fun isSecretHandoff(i: Interaction): Boolean = i.kind == "permission" && i.toolName == "secret_handoff"
private fun isCommandInput(i: Interaction): Boolean = i.kind == "permission" && i.toolName == "command_input"

private fun isSecretInteraction(i: Interaction): Boolean =
    i.secret == true || isSecretRun(i) || isSecretHandoff(i) || (i.fields?.any { it.secret } == true)

private val FSM_L2_KINDS = setOf("permission", "plan", "screen")
private val FSM_LOCAL_DECISION_CLASSES = setOf("direction", "owner_knows")
private val FSM_GESTURE_ONLY_TOOLS =
    setOf("secret_run", "secret_handoff", "command_input", "secret_store", "personal_unlock", "auth_relay", "ui_confirm")

private fun referenceL2(i: Interaction): Boolean {
    if (i.kind in FSM_L2_KINDS) return true
    if (i.outwardWrite == true || i.secret == true || i.ownerProposal == true) return true
    if (isSecretRun(i) || isSecretHandoff(i)) return true
    if (i.reversible == false) return true
    if (!i.editableText.isNullOrEmpty() || !i.senderOptions.isNullOrEmpty()) return true
    val decisionClass = i.decisionClass
    if (!decisionClass.isNullOrEmpty() && decisionClass !in FSM_LOCAL_DECISION_CLASSES) return true
    return i.toolName?.lowercase(Locale.ROOT) in FSM_GESTURE_ONLY_TOOLS
}

private fun referenceApprovable(i: Interaction): Boolean {
    if (i.kind != "permission") return false
    if (i.secret == true) return false
    val fieldsForm = i.kind == "permission" && !isSecretRun(i) && !isSecretHandoff(i) && !i.fields.isNullOrEmpty()
    if (fieldsForm) return false
    if (!i.fields.isNullOrEmpty()) return false
    if (isCommandInput(i)) return false
    if (i.blocksQuickAllow) return false
    if (i.requiresFullPreviewReview) return false
    return true
}

/** Independent reference projection of a live interaction into the resident popup item universe. */
private fun referenceProject(interaction: Interaction, nowMs: Long): PopupItem? {
    if (!interaction.mirrorOf.isNullOrEmpty()) return null
    if (interaction.delegating && interaction.kind != "question") return null
    val secret = isSecretInteraction(interaction)
    val l2 = referenceL2(interaction)
    val kind = interaction.kind.ifBlank { "unknown" }
    val priority: PopupPriority
    val placement: PopupPlacement
    val timeoutMs: Long?
    when {
        secret -> {
            priority = PopupPriority.Normal
            placement = PopupPlacement.AnchorSide
            timeoutMs = null
        }
        l2 || kind == "plan" -> {
            priority = PopupPriority.Urgent
            placement = PopupPlacement.BelowGaze
            timeoutMs = null
        }
        else -> {
            priority = PopupPriority.Normal
            placement = PopupPlacement.AnchorSide
            timeoutMs = SpatialPopupCardRouter.NORMAL_CARD_TIMEOUT_MS
        }
    }
    val title = if (secret) {
        "Action on computer"
    } else {
        interaction.taskTitle
            ?: interaction.sessionTitle
            ?: interaction.toolTitle
            ?: interaction.summary
            ?: kind
    }
    val body = if (secret) "" else interaction.summary.orEmpty()
    return PopupItem(
        id = interaction.id,
        source = PopupSource.Interaction,
        kind = kind,
        machineId = interaction.machineId,
        sessionId = interaction.sessionId,
        title = title,
        body = body,
        priority = priority,
        placement = placement,
        timeoutMs = timeoutMs,
        expiresAtMs = parseInstantMs(interaction.expiresAt),
        l2 = l2,
        secret = secret,
        blocking = priority == PopupPriority.Urgent && timeoutMs == null,
        createdAtMs = parseInstantMs(interaction.createdAt) ?: nowMs,
        createdAt = interaction.createdAt?.takeIf(String::isNotBlank),
        approvable = referenceApprovable(interaction),
    )
}

private fun buildInteraction(spec: CardSpec): Interaction {
    val base = Interaction(
        id = spec.id,
        machineId = "m1",
        sessionId = "s1",
        createdAt = spec.createdAt,
        expiresAt = spec.expiresAt,
    )
    return when (spec.variant) {
        CardVariant.OrdinaryPermission ->
            base.copy(kind = "permission", toolName = "Bash", summary = "Run command")
        CardVariant.OptionalOnlyFields ->
            base.copy(
                kind = "permission",
                toolName = "Bash",
                summary = "Optional note",
                fields = listOf(InteractionField(key = "note", label = "Note", optional = true)),
            )
        CardVariant.RequiredFields ->
            base.copy(
                kind = "permission",
                toolName = "Bash",
                summary = "Password needed",
                fields = listOf(InteractionField(key = "password", label = "Password")),
            )
        CardVariant.SecretTopLevel ->
            base.copy(kind = "permission", toolName = "Bash", summary = "SECRET top body", secret = true)
        CardVariant.SecretRun ->
            base.copy(kind = "permission", toolName = "secret_run", summary = "SECRET run body")
        CardVariant.SecretHandoff ->
            base.copy(kind = "permission", toolName = "secret_handoff", summary = "SECRET handoff body")
        CardVariant.SecretField ->
            base.copy(
                kind = "permission",
                toolName = "Bash",
                summary = "SECRET field body",
                fields = listOf(InteractionField(key = "token", label = "Token", secret = true, optional = true)),
            )
        CardVariant.CommandInput ->
            base.copy(kind = "permission", toolName = "command_input", summary = "Command input")
        CardVariant.OutwardWrite ->
            base.copy(
                kind = "permission",
                toolName = "Bash",
                summary = "Send message",
                outwardWrite = true,
                messagePreview = MessagePreview(body = "Full outbound body"),
            )
        CardVariant.TruncatedPreview ->
            base.copy(
                kind = "permission",
                toolName = "Bash",
                summary = "Long message",
                outwardWrite = true,
                messagePreview = MessagePreview(
                    body = "Cut prefix",
                    truncated = true,
                    truncationReason = "preview_cap",
                    originalRunes = 9000,
                ),
            )
        CardVariant.RequiresReview ->
            base.copy(kind = "permission", toolName = "Bash", summary = "Review tone", requiresReview = true)
        CardVariant.DisplayMirror ->
            base.copy(kind = "permission", toolName = "Bash", summary = "Mirror", mirrorOf = "authoritative")
        CardVariant.SupervisorHeld ->
            base.copy(kind = "permission", toolName = "Bash", summary = "Held", delegating = true)
        CardVariant.Question ->
            base.copy(kind = "question", summary = "Proceed?")
        CardVariant.Plan ->
            base.copy(kind = "plan", plan = "Do the work", summary = "Plan")
        CardVariant.EditableText ->
            base.copy(kind = "permission", toolName = "Bash", summary = "Edit body", editableText = "Draft body")
        CardVariant.SenderOptions ->
            base.copy(
                kind = "permission",
                toolName = "Bash",
                summary = "Pick sender",
                senderOptions = listOf(SenderOption(key = "bot", label = "Bot")),
            )
    }
}

private fun chooseVariant(rng: Random): CardVariant {
    var roll = rng.nextInt(FSM_VARIANT_TOTAL)
    for ((variant, weight) in FSM_VARIANT_WEIGHTS) {
        if (roll < weight) return variant
        roll -= weight
    }
    return CardVariant.OrdinaryPermission
}

private fun nextSpec(id: String, rng: Random, lastSpecs: MutableMap<String, CardSpec>): CardSpec {
    val previous = lastSpecs[id]
    if (previous != null && rng.nextInt(100) < 18) return previous
    val variant = chooseVariant(rng)
    val createdAt = when (rng.nextInt(100)) {
        in 0..24 -> null
        in 25..57 -> "2026-12-31T00:00:00Z"
        in 58..82 -> "2026-12-31T00:00:02Z"
        else -> "2026-12-31T00:00:05Z"
    }
    val expiresAt = when (rng.nextInt(100)) {
        in 0..64 -> null
        in 65..84 -> FSM_FAR_FUTURE_ISO
        in 85..92 -> FSM_PAST_ISO
        else -> FSM_NEAR_EXPIRY_ISO
    }
    return CardSpec(id = id, variant = variant, createdAt = createdAt, expiresAt = expiresAt).also {
        lastSpecs[id] = it
    }
}

private fun replaceInState(state: PopupRouterState, id: String, replacement: PopupItem): PopupRouterState {
    val active = state.activeCard
    return when {
        active?.item?.id == id -> state.copy(activeCard = active.copy(item = replacement))
        state.queue.any { it.id == id } ->
            state.copy(queue = state.queue.map { if (it.id == id) replacement else it })
        state.deferred.any { it.id == id } ->
            state.copy(deferred = state.deferred.map { if (it.id == id) replacement else it })
        else -> state.copy(hiddenPending = state.hiddenPending.map { if (it.id == id) replacement else it })
    }
}

/** Reference state machine of the resident popup router (independent of the production router implementation). */
private class ReferencePopupModel {
    var state: PopupRouterState = PopupRouterState()
    val shown = mutableListOf<PopupCard>()
    val hidden = mutableListOf<Pair<PopupItem, PopupHideReason>>()
    val degraded = mutableListOf<Pair<PopupItem, PopupDegradeReason>>()
    val responded = mutableListOf<Triple<PopupItem, PopupResponse, ConfirmationMethod>>()
    val receipts = mutableListOf<PopupItem>()
    private val seenDeliveryIds = LinkedHashSet<String>()
    private val resolvedIds = LinkedHashSet<String>()
    private var syntheticSeq = 0L

    private fun publish(next: PopupRouterState) {
        if (next != state) state = next
    }

    private fun nextSyntheticId(prefix: String): String {
        syntheticSeq += 1L
        return "$prefix-local-$syntheticSeq"
    }

    fun effectiveSuppression(suppression: PopupSuppression, nowMs: Long): PopupSuppressReason? = when {
        suppression == PopupSuppression.QuietHours -> PopupSuppressReason.QuietHours
        suppression == PopupSuppression.LowDistraction -> PopupSuppressReason.LowDistraction
        state.lastUserActionAtMs?.let { nowMs - it < SpatialPopupCardRouter.RECENT_USER_ACTION_MS } == true ->
            PopupSuppressReason.RecentUserAction
        else -> null
    }

    private fun pickHighestPriority(items: List<PopupItem>): PopupItem? = items.minWithOrNull(
        compareBy<PopupItem>(
            { if (it.priority == PopupPriority.Urgent) 0 else 1 },
            { if (it.priority == PopupPriority.Urgent && it.timeoutMs == null) 0 else 1 },
            { it.createdAtMs },
            { it.id },
        ),
    )

    private fun repeatReceiptIfShown(itemId: String) {
        val card = state.activeCard ?: return
        if (card.item.id == itemId && card.firstFrameShownAtMs != null) receipts += card.item
    }

    fun onInteractionEvent(
        interaction: Interaction,
        nowMs: Long,
        suppression: PopupSuppression = state.suppression,
    ): PopupDecision {
        val item = referenceProject(interaction, nowMs)
        if (item == null) {
            if (state.pendingItems.any { it.id == interaction.id }) {
                removeItem(interaction.id, PopupHideReason.Resolved, nowMs)
            }
            return PopupDecision.Ignored("filtered_interaction")
        }
        val existing = state.pendingItems.firstOrNull { it.id == item.id }
        if (existing != null) {
            if (existing.source == PopupSource.Interaction) {
                if (existing.copy(createdAtMs = item.createdAtMs) == item) return PopupDecision.Duplicate(item.id)
                val replacement = item.copy(createdAtMs = existing.createdAtMs)
                replacePending(item.id, replacement)
                return PopupDecision.Replaced(replacement)
            }
            replacePending(item.id, item)
            return PopupDecision.Replaced(item)
        }
        return enqueue(item, nowMs, suppression)
    }

    fun onNotifyEvent(
        event: NotifyEvent,
        nowMs: Long,
        pendingInteractions: List<Interaction> = emptyList(),
        suppression: PopupSuppression = state.suppression,
    ): PopupDecision {
        val deliveryId = event.deliveryId?.trim()?.takeIf { it.isNotEmpty() }
        if (deliveryId != null && deliveryId in seenDeliveryIds) return PopupDecision.Duplicate(deliveryId)
        if (deliveryId != null) seenDeliveryIds.add(deliveryId)
        val kind = event.kind.trim().lowercase(Locale.ROOT)
        when (kind) {
            "done" -> {
                val next = state.copy(silentCompletionCount = state.silentCompletionCount + 1)
                publish(next)
                return PopupDecision.SilentUpdate(next.silentCompletionCount)
            }
            "unknown", "" -> return PopupDecision.Ignored("unknown_kind")
        }
        if (kind == "interaction") {
            val interactionId = event.interactionId?.trim().orEmpty()
            val interaction = pendingInteractions.firstOrNull { it.id == interactionId }
            if (interaction != null) {
                if (referenceProject(interaction, nowMs) != null) repeatReceiptIfShown(interactionId)
                return onInteractionEvent(interaction, nowMs, suppression)
            }
            repeatReceiptIfShown(interactionId)
            val id = interactionId.takeIf { it.isNotEmpty() }
                ?: event.id?.trim()?.takeIf { it.isNotEmpty() }
                ?: deliveryId
                ?: nextSyntheticId("interaction")
            val item = PopupItem(
                id = id,
                source = PopupSource.Notify,
                kind = "interaction",
                machineId = event.machineId,
                sessionId = event.sessionId,
                title = event.title,
                body = event.body,
                priority = PopupPriority.Normal,
                placement = PopupPlacement.AnchorSide,
                timeoutMs = SpatialPopupCardRouter.NORMAL_CARD_TIMEOUT_MS,
                l2 = true,
                createdAtMs = nowMs,
            )
            return enqueue(item, nowMs, suppression)
        }
        if (kind == "alert") {
            val id = event.id?.trim()?.takeIf { it.isNotEmpty() } ?: deliveryId ?: nextSyntheticId("alert")
            val existing = state.pendingItems.firstOrNull { it.id == id }
            val replacement = PopupItem(
                id = id,
                source = PopupSource.Notify,
                kind = "alert",
                machineId = event.machineId,
                sessionId = event.sessionId,
                title = event.title,
                body = event.body,
                priority = PopupPriority.Urgent,
                placement = PopupPlacement.BelowGaze,
                timeoutMs = SpatialPopupCardRouter.URGENT_ALERT_TIMEOUT_MS,
                createdAtMs = existing?.createdAtMs ?: nowMs,
            )
            if (existing != null) {
                replacePending(id, replacement)
                return PopupDecision.Replaced(replacement)
            }
            return enqueue(replacement, nowMs, suppression)
        }
        val todoCardId = event.todoId?.trim()?.takeIf { it.isNotEmpty() }?.let {
            SpatialPopupCardRouter.TODO_ASK_CARD_PREFIX + it
        }
        val id = todoCardId ?: event.id?.trim()?.takeIf { it.isNotEmpty() } ?: deliveryId ?: nextSyntheticId(kind)
        if (state.pendingItems.any { it.id == id }) return PopupDecision.Duplicate(id)
        val item = PopupItem(
            id = id,
            source = PopupSource.Notify,
            kind = kind,
            machineId = event.machineId,
            sessionId = event.sessionId,
            title = event.title,
            body = event.body,
            priority = PopupPriority.Normal,
            placement = PopupPlacement.AnchorSide,
            timeoutMs = SpatialPopupCardRouter.NORMAL_CARD_TIMEOUT_MS,
            createdAtMs = nowMs,
        )
        return enqueue(item, nowMs, suppression)
    }

    fun onInteractionResolved(id: String, nowMs: Long): Boolean = removeItem(id, PopupHideReason.Resolved, nowMs)

    fun resolveItem(id: String, nowMs: Long): Boolean = removeItem(id, PopupHideReason.Resolved, nowMs)

    fun reportFirstFrameShown(itemId: String, nowMs: Long): Boolean {
        val card = state.activeCard ?: return false
        if (card.item.id != itemId || card.firstFrameShownAtMs != null) return false
        val updated = card.copy(firstFrameShownAtMs = nowMs)
        publish(state.copy(activeCard = updated))
        receipts += updated.item
        return true
    }

    fun reconcile(pendingIds: Set<String>, nowMs: Long): Int {
        val gone = state.pendingItems.filter { it.source == PopupSource.Interaction && it.id !in pendingIds }
        return gone.count { removeItem(it.id, PopupHideReason.Resolved, nowMs) }
    }

    fun noteUserAction(nowMs: Long) {
        publish(state.copy(lastUserActionAtMs = nowMs))
    }

    fun updateSuppression(suppression: PopupSuppression, nowMs: Long) {
        if (state.suppression != suppression) publish(state.copy(suppression = suppression))
        if (suppression == PopupSuppression.None && state.activeCard == null) {
            showNextIfPossible(nowMs, suppression)
        }
    }

    fun setAnchorVisible(
        visible: Boolean,
        nowMs: Long,
        suppression: PopupSuppression = state.suppression,
    ): PopupCard? {
        if (!visible) {
            if (!state.anchorVisible && state.immersive) return null
            val active = state.activeCard
            val queued = state.queue
            val deferred = state.deferred + queued + listOfNotNull(active?.item)
            publish(
                state.copy(
                    anchorVisible = false,
                    immersive = true,
                    activeCard = null,
                    queue = emptyList(),
                    deferred = deferred,
                    suppression = suppression,
                    highlightedItemId = null,
                ),
            )
            if (active != null) {
                hidden += active.item to PopupHideReason.AnchorInvisible
                degraded += active.item to PopupDegradeReason.AnchorInvisible
            }
            queued.forEach { degraded += it to PopupDegradeReason.AnchorInvisible }
            return null
        }
        if (state.anchorVisible && !state.immersive) return state.activeCard
        val unexpired = state.deferred.filterNot { it.expiresAtMs != null && it.expiresAtMs <= nowMs }
        val chosen = pickHighestPriority(unexpired)
        val rest = unexpired.filterNot { it.id == chosen?.id }
        val nextQueue = if (chosen != null) state.queue + chosen else state.queue
        publish(
            state.copy(
                anchorVisible = true,
                immersive = false,
                deferred = emptyList(),
                hiddenPending = state.hiddenPending + rest,
                queue = nextQueue,
                suppression = suppression,
            ),
        )
        if (state.activeCard != null) return state.activeCard
        showNextIfPossible(nowMs, suppression)
        return state.activeCard
    }

    fun tick(nowMs: Long, suppression: PopupSuppression = state.suppression): PopupRouterState {
        val expiredIds = state.pendingItems
            .filter { it.expiresAtMs != null && it.expiresAtMs <= nowMs }
            .map { it.id }
            .toSet()
        if (expiredIds.isNotEmpty()) {
            val activeExpired = state.activeCard?.takeIf { it.item.id in expiredIds }
            publish(
                state.copy(
                    activeCard = if (activeExpired != null) null else state.activeCard,
                    queue = state.queue.filterNot { it.id in expiredIds },
                    deferred = state.deferred.filterNot { it.id in expiredIds },
                    hiddenPending = state.hiddenPending.filterNot { it.id in expiredIds },
                    highlightedItemId = state.highlightedItemId?.takeIf { it !in expiredIds },
                ),
            )
            if (activeExpired != null) hidden += activeExpired.item to PopupHideReason.Resolved
        }
        if (state.suppression != suppression) publish(state.copy(suppression = suppression))
        val card = state.activeCard
        if (card != null) {
            val shownAt = card.firstFrameShownAtMs
            if (shownAt == null) {
                if (nowMs - card.openedAtMs >= SpatialPopupCardRouter.FIRST_FRAME_TIMEOUT_MS) {
                    degradeActive(PopupDegradeReason.FirstFrameTimeout, nowMs, suppression)
                }
            } else {
                val timeoutMs = card.item.timeoutMs
                when {
                    timeoutMs != null && nowMs - shownAt >= timeoutMs ->
                        hideActiveAfterTimeout(card.item, nowMs, suppression)
                    card.item.priority == PopupPriority.Urgent &&
                        card.item.timeoutMs == null &&
                        !card.item.secret &&
                        card.autoReopenCount < SpatialPopupCardRouter.MAX_AUTO_REOPEN &&
                        nowMs - shownAt >= SpatialPopupCardRouter.URGENT_REOPEN_AFTER_MS ->
                        reopenActiveCard(card, nowMs, suppression, automatic = true)
                }
            }
        } else {
            showNextIfPossible(nowMs, suppression)
        }
        return state
    }

    fun respond(
        response: PopupResponse,
        method: ConfirmationMethod,
        nowMs: Long,
        itemId: String? = null,
    ): PopupCommandResult {
        val card = state.activeCard ?: return PopupCommandResult.Rejected(PopupRejectionReason.NoActiveCard)
        if (itemId != null && card.item.id != itemId) {
            return PopupCommandResult.Rejected(PopupRejectionReason.ItemMismatch)
        }
        val item = card.item
        if (item.expiresAtMs != null && item.expiresAtMs <= nowMs) {
            removeItem(item.id, PopupHideReason.Resolved, nowMs)
            return PopupCommandResult.Rejected(PopupRejectionReason.Expired)
        }
        if (item.id in resolvedIds) return PopupCommandResult.Rejected(PopupRejectionReason.AlreadyResolved)
        if (item.l2 && response == PopupResponse.Approve && method == ConfirmationMethod.Voice) {
            return PopupCommandResult.Rejected(PopupRejectionReason.L2RequiresPinch)
        }
        val next = state.copy(
            activeCard = null,
            queue = state.queue.filterNot { it.id == item.id },
            deferred = state.deferred.filterNot { it.id == item.id },
            hiddenPending = state.hiddenPending.filterNot { it.id == item.id },
            highlightedItemId = state.highlightedItemId?.takeIf { it != item.id },
        )
        resolvedIds.add(item.id)
        publish(next)
        hidden += item to PopupHideReason.Responded
        responded += Triple(item, response, method)
        showNextIfPossible(nowMs, state.suppression)
        return PopupCommandResult.Executed(item, response, method)
    }

    fun handleVoiceCommand(text: String, nowMs: Long): PopupCommandResult {
        if (state.activeCard == null) return PopupCommandResult.Rejected(PopupRejectionReason.NoActiveCard)
        return when (text) {
            "同意" -> respond(PopupResponse.Approve, ConfirmationMethod.Voice, nowMs)
            "不同意" -> respond(PopupResponse.Deny, ConfirmationMethod.Voice, nowMs)
            "跳过" -> respond(PopupResponse.Dismiss, ConfirmationMethod.Voice, nowMs)
            else -> PopupCommandResult.Unrecognized
        }
    }

    private fun enqueue(item: PopupItem, nowMs: Long, suppression: PopupSuppression): PopupDecision {
        if (item.expiresAtMs != null && item.expiresAtMs <= nowMs) return PopupDecision.Ignored("expired")
        if (state.pendingItems.any { it.id == item.id }) return PopupDecision.Duplicate(item.id)
        resolvedIds.remove(item.id)
        if (!state.anchorVisible || state.immersive) {
            publish(state.copy(deferred = state.deferred + item, suppression = suppression))
            degraded += item to PopupDegradeReason.AnchorInvisible
            return PopupDecision.Degraded(item, PopupDegradeReason.AnchorInvisible)
        }
        val suppressReason = effectiveSuppression(suppression, nowMs)
        if (suppressReason != null) {
            publish(state.copy(deferred = state.deferred + item, suppression = suppression))
            return PopupDecision.Suppressed(item, suppressReason)
        }
        publish(state.copy(queue = state.queue + item, suppression = suppression))
        val card = showNextIfPossible(nowMs, suppression)
        return when {
            card?.item?.id == item.id -> PopupDecision.Shown(card)
            state.queue.any { it.id == item.id } -> PopupDecision.Queued(item)
            else -> PopupDecision.Degraded(item, PopupDegradeReason.OpenFailed)
        }
    }

    private fun replacePending(id: String, replacement: PopupItem) {
        val active = state.activeCard
        val next = state.copy(
            activeCard = if (active?.item?.id == id) active.copy(item = replacement) else active,
            queue = state.queue.map { if (it.id == id) replacement else it },
            deferred = state.deferred.map { if (it.id == id) replacement else it },
            hiddenPending = state.hiddenPending.map { if (it.id == id) replacement else it },
        )
        publish(next)
    }

    private fun removeItem(id: String, hideReason: PopupHideReason, nowMs: Long): Boolean {
        val active = state.activeCard
        val activeMatches = active?.item?.id == id
        val present = activeMatches ||
            state.queue.any { it.id == id } ||
            state.deferred.any { it.id == id } ||
            state.hiddenPending.any { it.id == id }
        if (!present) return false
        resolvedIds.add(id)
        val next = state.copy(
            activeCard = if (activeMatches) null else active,
            queue = state.queue.filterNot { it.id == id },
            deferred = state.deferred.filterNot { it.id == id },
            hiddenPending = state.hiddenPending.filterNot { it.id == id },
            highlightedItemId = state.highlightedItemId?.takeIf { it != id },
        )
        publish(next)
        if (active != null && activeMatches) {
            hidden += active.item to hideReason
            showNextIfPossible(nowMs, state.suppression)
        }
        return true
    }

    private fun showNextIfPossible(nowMs: Long, suppression: PopupSuppression): PopupCard? {
        if (state.activeCard != null) return null
        if (!state.anchorVisible || state.immersive) return null
        if (effectiveSuppression(suppression, nowMs) != null) return null
        var candidate = pickHighestPriority(state.queue)
        if (candidate == null) {
            val deferred = state.deferred.filterNot { it.expiresAtMs != null && it.expiresAtMs <= nowMs }
            if (deferred != state.deferred) publish(state.copy(deferred = deferred))
            candidate = pickHighestPriority(deferred)
            if (candidate == null) return null
            publish(
                state.copy(
                    deferred = state.deferred.filterNot { it.id == candidate.id },
                    queue = state.queue + candidate,
                ),
            )
        }
        val chosen: PopupItem = candidate
        val remaining = state.queue.filterNot { it.id == chosen.id }
        publish(state.copy(queue = remaining))
        if (chosen.expiresAtMs != null && chosen.expiresAtMs <= nowMs) {
            return showNextIfPossible(nowMs, suppression)
        }
        return openCard(chosen, nowMs, suppression)
    }

    private fun openCard(item: PopupItem, nowMs: Long, suppression: PopupSuppression): PopupCard {
        val card = PopupCard(item = item, openedAtMs = nowMs)
        publish(state.copy(activeCard = card, suppression = suppression))
        shown += card
        return card
    }

    private fun hideActiveAfterTimeout(item: PopupItem, nowMs: Long, suppression: PopupSuppression) {
        val card = state.activeCard ?: return
        publish(
            state.copy(
                activeCard = null,
                hiddenPending = state.hiddenPending + card.item,
                highlightedItemId = state.highlightedItemId?.takeIf { it != item.id },
            ),
        )
        hidden += card.item to PopupHideReason.Timeout
        showNextIfPossible(nowMs, suppression)
    }

    private fun degradeActive(reason: PopupDegradeReason, nowMs: Long, suppression: PopupSuppression) {
        val card = state.activeCard ?: return
        publish(
            state.copy(
                activeCard = null,
                hiddenPending = state.hiddenPending + card.item,
                highlightedItemId = state.highlightedItemId?.takeIf { it != card.item.id },
            ),
        )
        hidden += card.item to PopupHideReason.Dismissed
        degraded += card.item to reason
        showNextIfPossible(nowMs, suppression)
    }

    private fun reopenActiveCard(
        card: PopupCard,
        nowMs: Long,
        suppression: PopupSuppression,
        automatic: Boolean,
    ) {
        val nextCount = if (automatic) card.autoReopenCount + 1 else card.autoReopenCount
        hidden += card.item to PopupHideReason.Reopened
        val reopened = PopupCard(item = card.item, openedAtMs = nowMs, autoReopenCount = nextCount)
        publish(state.copy(activeCard = reopened, suppression = suppression))
        shown += reopened
    }
}

private class CallbackLog {
    val shown = mutableListOf<PopupCard>()
    val hidden = mutableListOf<Pair<PopupItem, PopupHideReason>>()
    val degraded = mutableListOf<Pair<PopupItem, PopupDegradeReason>>()
    val responded = mutableListOf<Triple<PopupItem, PopupResponse, ConfirmationMethod>>()
    val receipts = mutableListOf<PopupItem>()
}

private class TestResidentBackend : HeadsetLocalActionBackend {
    override suspend fun readStatus() = HeadsetStatusSnapshot(batteryPercent = 80)
    override suspend fun setMediaVolume(percent: Int) = Unit
    override suspend fun readMediaVolume(): Int? = 20
    override suspend fun setBrightness(percent: Int) = Unit
    override suspend fun readBrightness(): Int? = null
    override suspend fun launchApp(target: HeadsetAppTarget) = Unit
    override suspend fun readForegroundApp(): HeadsetAppTarget? = null
    override suspend fun launchStreaming() = Unit
    override suspend fun readStreamingActive(): Boolean? = null
    override suspend fun mediaControl(action: HeadsetMediaAction) = Unit
    override suspend fun readPlaybackState(): String? = null
    override suspend fun startTimer(durationSeconds: Long, label: String?): String? = null
    override suspend fun readActiveTimerEndsAtMs(): Long? = null
    override suspend fun readLatestScreenshot(): HeadsetScreenshot? = null
    override suspend fun openSettings(section: HeadsetSettingsSection) = Unit
    override suspend fun readOpenSettingsSection(): HeadsetSettingsSection? = null
}

private class TestResidentPrefs : SpatialResidentPrefs {
    private var anchor = true
    private var bootStart = false
    private var tools = HeadsetToolSwitches()
    override fun anchorEnabled() = anchor
    override fun setAnchorEnabled(enabled: Boolean) { anchor = enabled }
    override fun bootStartEnabled() = bootStart
    override fun setBootStartEnabled(enabled: Boolean) { bootStart = enabled }
    override fun toolSwitches() = tools
    override fun setToolSwitches(switches: HeadsetToolSwitches) { tools = switches }
}

private class TestResidentHost : SpatialResidentHost {
    val answers = mutableListOf<Triple<String, AnswerAction, AnswerEntry>>()
    override fun hubGen() = 7L
    override fun startVoice(context: Context, handsFreeAutoStop: Boolean) = false
    override fun stopVoiceAndSend() = Unit
    override fun cancelVoice() = Unit
    override fun dispatchPrompt(text: String, hubGen: Long?): Boolean = false
    override fun resolve(interaction: Interaction, action: AnswerAction, hubGen: Long, spoken: Boolean, entry: AnswerEntry) {
        answers += Triple(interaction.id, action, entry)
    }
    override suspend fun fetchPending(hubGen: Long): List<Interaction>? = null
    override fun reconnectHub() = Unit
    override fun openOverview(context: Context) = Unit
    override fun openPendingWork(context: Context, item: PopupItem?) = Unit
}

private class TestResidentWindows : SpatialResidentWindows {
    override fun openAnchor(context: Context) = true
    override fun closeAnchor(context: Context) = Unit
    override fun openCard(context: Context, item: PopupItem) = true
    override fun closeCard(context: Context) = Unit
    override fun openCommandBar(context: Context) = true
    override fun closeCommandBar(context: Context) = Unit
}

/**
 * Bounded seeded model-based verification of the resident popup FSM hardening (U1-V2 / An1, #40625):
 * - same-ID projection replacement, filtered removal and fail-closed approvability are checked against an independent
 *   reference state machine after every random event;
 * - the SpacePro coordinators never emit Allow/Always for a non-approvable live interaction or a voice confirmation.
 * Pure JVM, fixed seeds, zero network or file I/O, no wall-clock timing assertions.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpatialResidentPopupFsmPropertyTest {

    private fun assertInteractionTransition(
        tag: String,
        beforeState: PopupRouterState,
        router: SpatialPopupCardRouter,
        interaction: Interaction,
        nowMs: Long,
        decision: PopupDecision,
        hiddenBefore: Int,
        log: CallbackLog,
    ) {
        val projected = referenceProject(interaction, nowMs)
        val existing = beforeState.pendingItems.firstOrNull { it.id == interaction.id }
        if (projected == null) {
            assertEquals("$tag filtered decision", PopupDecision.Ignored("filtered_interaction"), decision)
            assertTrue(
                "$tag filtered update must clear the id from all buckets",
                router.state.pendingItems.none { it.id == interaction.id },
            )
            if (beforeState.activeCard?.item?.id == interaction.id) {
                assertTrue(
                    "$tag filtered active update must hide the active card as Resolved",
                    log.hidden.drop(hiddenBefore).any {
                        it.first.id == interaction.id && it.second == PopupHideReason.Resolved
                    },
                )
            }
            return
        }
        if (existing == null) {
            if (projected.expiresAtMs != null && projected.expiresAtMs <= nowMs) {
                assertEquals("$tag expired enqueue decision", PopupDecision.Ignored("expired"), decision)
                assertEquals("$tag expired enqueue must not change state", beforeState, router.state)
            }
            return
        }
        if (existing.source == PopupSource.Interaction) {
            val identical = existing.copy(createdAtMs = projected.createdAtMs) == projected
            if (identical) {
                assertEquals("$tag identical same-ID event must be Duplicate", PopupDecision.Duplicate(interaction.id), decision)
                assertEquals("$tag duplicate event must not change state", beforeState, router.state)
            } else {
                assertTrue("$tag same-ID projection change must be Replaced, got $decision", decision is PopupDecision.Replaced)
                val replacement = projected.copy(createdAtMs = existing.createdAtMs)
                assertEquals("$tag replacement payload", replacement, (decision as PopupDecision.Replaced).item)
                assertEquals(
                    "$tag replacement must stay in the same bucket at the same position and preserve card metadata",
                    replaceInState(beforeState, interaction.id, replacement),
                    router.state,
                )
                if (beforeState.activeCard?.item?.id == interaction.id) {
                    val beforeCard = beforeState.activeCard
                    val afterCard = router.state.activeCard!!
                    assertEquals("$tag active openedAtMs preserved", beforeCard.openedAtMs, afterCard.openedAtMs)
                    assertEquals("$tag active firstFrameShownAtMs preserved", beforeCard.firstFrameShownAtMs, afterCard.firstFrameShownAtMs)
                    assertEquals("$tag active autoReopenCount preserved", beforeCard.autoReopenCount, afterCard.autoReopenCount)
                }
            }
        } else {
            assertTrue("$tag notify placeholder upgrade must be Replaced, got $decision", decision is PopupDecision.Replaced)
            assertEquals("$tag placeholder replacement payload", projected, (decision as PopupDecision.Replaced).item)
            assertEquals(
                "$tag placeholder upgrade must replace in place",
                replaceInState(beforeState, interaction.id, projected),
                router.state,
            )
        }
    }

    private fun assertInvariantsAndModel(
        seed: Int,
        step: Int,
        nowMs: Long,
        router: SpatialPopupCardRouter,
        model: ReferencePopupModel,
        log: CallbackLog,
        liveLatest: Map<String, Interaction>,
        expectedApprovable: Map<String, Boolean>,
    ) {
        val tag = "seed=$seed step=$step"
        val s = router.state
        val activeIds = listOfNotNull(s.activeCard?.item?.id)
        val buckets = listOf(
            "activeCard" to activeIds,
            "queue" to s.queue.map { it.id },
            "deferred" to s.deferred.map { it.id },
            "hiddenPending" to s.hiddenPending.map { it.id },
        )
        val seen = mutableSetOf<String>()
        for ((name, ids) in buckets) {
            assertEquals("$tag duplicate id inside $name: $ids", ids.size, ids.toSet().size)
            for (id in ids) assertTrue("$tag id $id must live in exactly one bucket", seen.add(id))
        }
        assertEquals("$tag pendingCount matches buckets", seen.size, s.pendingCount)
        assertEquals("$tag pendingItems matches buckets", seen.size, s.pendingItems.size)

        for (item in s.pendingItems) {
            if (item.secret) {
                assertEquals("$tag secret item must have an empty body", "", item.body)
                assertEquals("$tag secret item must be redacted", "Action on computer", item.title)
            }
            if (item.source == PopupSource.Interaction) {
                val live = liveLatest[item.id]
                assertNotNull("$tag missing live interaction for pending ${item.id}", live)
                live!!
                assertEquals(
                    "$tag item.approvable must equal isResidentPopupApprovable(live) for ${item.id}",
                    isResidentPopupApprovable(live),
                    item.approvable,
                )
                val expected = expectedApprovable[item.id]
                assertNotNull("$tag missing reference approvable for ${item.id}", expected)
                assertEquals("$tag item.approvable must equal the reference for ${item.id}", expected, item.approvable)
                if (live.kind != "permission" || isSecretInteraction(live) || !live.fields.isNullOrEmpty() ||
                    isCommandInput(live) || live.blocksQuickAllow || live.requiresFullPreviewReview
                ) {
                    assertFalse("$tag ${item.id} must never be one-tap approvable", item.approvable)
                }
            }
        }

        val active = s.activeCard
        if (active != null) {
            val item = active.item
            val expired = item.expiresAtMs != null && item.expiresAtMs <= nowMs
            if (item.l2 && !expired) {
                val stateBefore = router.state
                val hiddenBefore = log.hidden.size
                val shownBefore = log.shown.size
                val respondedBefore = log.responded.size
                val degradedBefore = log.degraded.size
                val receiptsBefore = log.receipts.size
                val voiceResult = router.respond(PopupResponse.Approve, ConfirmationMethod.Voice, nowMs)
                assertEquals(
                    "$tag l2 voice approval must be Rejected(L2RequiresPinch)",
                    PopupCommandResult.Rejected(PopupRejectionReason.L2RequiresPinch),
                    voiceResult,
                )
                assertEquals("$tag l2 voice approval must not change state", stateBefore, router.state)
                val voiceCommand = router.handleVoiceCommand("同意", nowMs)
                assertEquals(
                    "$tag l2 voice command must be Rejected(L2RequiresPinch)",
                    PopupCommandResult.Rejected(PopupRejectionReason.L2RequiresPinch),
                    voiceCommand,
                )
                assertEquals("$tag l2 voice rejection must not change state", stateBefore, router.state)
                assertEquals("$tag l2 voice rejection must not fire hidden", hiddenBefore, log.hidden.size)
                assertEquals("$tag l2 voice rejection must not fire shown", shownBefore, log.shown.size)
                assertEquals("$tag l2 voice rejection must not fire responded", respondedBefore, log.responded.size)
                assertEquals("$tag l2 voice rejection must not fire degraded", degradedBefore, log.degraded.size)
                assertEquals("$tag l2 voice rejection must not fire receipts", receiptsBefore, log.receipts.size)
            }
        }

        assertEquals("$tag reference model state", model.state, s)
        assertEquals("$tag onCardShown", model.shown, log.shown)
        assertEquals("$tag onCardHidden", model.hidden, log.hidden)
        assertEquals("$tag onDegrade", model.degraded, log.degraded)
        assertEquals("$tag onResponded", model.responded, log.responded)
        assertEquals("$tag onFirstFrameShownReceipt", model.receipts, log.receipts)
    }

    @Test
    fun propertyResidentPopupFsmMatchesReferenceModelAndSafetyInvariants() {
        for (seed in 1..120) {
            val rng = Random(seed * 1_000_003L + 97L)
            val log = CallbackLog()
            val router = SpatialPopupCardRouter(
                openWindow = { true },
                onFirstFrameShownReceipt = { log.receipts += it },
                onDegrade = { item, reason -> log.degraded += item to reason },
                onCardShown = { log.shown += it },
                onCardHidden = { item, reason -> log.hidden += item to reason },
                onResponded = { item, response, method -> log.responded += Triple(item, response, method) },
            )
            val model = ReferencePopupModel()
            val lastSpecs = mutableMapOf<String, CardSpec>()
            val liveLatest = mutableMapOf<String, Interaction>()
            val expectedApprovable = mutableMapOf<String, Boolean>()
            val usedDeliveryIds = mutableListOf<String>()
            var deliverySeq = 0
            var now = FSM_BASE_NOW

            for (step in 0 until 40) {
                if (step > 0) now += rng.nextLong(0L, 2_501L)
                val tag = "seed=$seed step=$step"
                val suppression = when (rng.nextInt(6)) {
                    0 -> PopupSuppression.QuietHours
                    1 -> PopupSuppression.LowDistraction
                    else -> PopupSuppression.None
                }
                val roll = rng.nextInt(100)
                when {
                    roll < 40 -> {
                        val pendingInteractionIds = router.state.pendingItems
                            .filter { it.source == PopupSource.Interaction }
                            .map { it.id }
                        val activeId = router.state.activeCard?.item?.id
                        val id = when {
                            pendingInteractionIds.isNotEmpty() && rng.nextInt(100) < 65 ->
                                if (activeId in pendingInteractionIds && rng.nextInt(100) < 70) {
                                    activeId!!
                                } else {
                                    pendingInteractionIds[rng.nextInt(pendingInteractionIds.size)]
                                }
                            else -> FSM_INTERACTION_IDS[rng.nextInt(FSM_INTERACTION_IDS.size)]
                        }
                        val spec = nextSpec(id, rng, lastSpecs)
                        val interaction = buildInteraction(spec)
                        val beforeState = router.state
                        val hiddenBefore = log.hidden.size
                        liveLatest[id] = interaction
                        expectedApprovable[id] = spec.variant.expectedApprovable
                        val expected = model.onInteractionEvent(interaction, now, suppression)
                        val actual = router.onInteractionEvent(interaction, now, suppression)
                        assertEquals("$tag onInteractionEvent decision", expected, actual)
                        assertInteractionTransition(tag, beforeState, router, interaction, now, actual, hiddenBefore, log)
                    }
                    roll < 55 -> {
                        val reusedDelivery = rng.nextInt(100) < 8 && usedDeliveryIds.isNotEmpty()
                        val deliveryId = if (reusedDelivery) {
                            usedDeliveryIds[rng.nextInt(usedDeliveryIds.size)]
                        } else {
                            deliverySeq += 1
                            "d-$deliverySeq"
                        }
                        if (!reusedDelivery) usedDeliveryIds += deliveryId
                        val notifyMode = rng.nextInt(100)
                        var deliveredInteraction: Pair<Interaction, CardVariant>? = null
                        val pendingList: List<Interaction>
                        val event: NotifyEvent
                        when {
                            notifyMode < 55 -> {
                                val pendingIds = router.state.pendingItems
                                    .filter { it.source == PopupSource.Interaction }
                                    .map { it.id }
                                val id = if (pendingIds.isNotEmpty() && rng.nextInt(100) < 55) {
                                    pendingIds[rng.nextInt(pendingIds.size)]
                                } else {
                                    FSM_INTERACTION_IDS[rng.nextInt(FSM_INTERACTION_IDS.size)]
                                }
                                if (rng.nextInt(100) < 55) {
                                    val spec = nextSpec(id, rng, lastSpecs)
                                    val interaction = buildInteraction(spec)
                                    deliveredInteraction = interaction to spec.variant
                                    pendingList = listOf(interaction)
                                    event = NotifyEvent(
                                        kind = "interaction",
                                        machineId = "m1",
                                        sessionId = "s1",
                                        interactionId = id,
                                        title = "Notify $id",
                                        body = "Notify body $id",
                                        deliveryId = deliveryId,
                                    )
                                } else {
                                    val otherSpec = lastSpecs.entries.firstOrNull { it.key != id }?.value
                                    pendingList = listOfNotNull(otherSpec?.let(::buildInteraction))
                                    event = NotifyEvent(
                                        kind = "interaction",
                                        machineId = "m1",
                                        sessionId = "s1",
                                        interactionId = id,
                                        title = "Placeholder $id",
                                        body = "Placeholder body $id",
                                        deliveryId = deliveryId,
                                    )
                                }
                            }
                            notifyMode < 85 -> {
                                pendingList = emptyList()
                                val id = FSM_ALERT_IDS[rng.nextInt(FSM_ALERT_IDS.size)]
                                val variant = rng.nextInt(3)
                                event = NotifyEvent(
                                    kind = "alert",
                                    machineId = "m1",
                                    sessionId = "s1",
                                    title = "Alert $id $variant",
                                    body = "Alert body $variant",
                                    id = id,
                                    deliveryId = deliveryId,
                                )
                            }
                            else -> {
                                pendingList = emptyList()
                                event = NotifyEvent(
                                    kind = "done",
                                    machineId = "m1",
                                    sessionId = "s1",
                                    title = "Task finished",
                                    body = "All green",
                                    deliveryId = deliveryId,
                                )
                            }
                        }
                        val beforeState = router.state
                        val hiddenBefore = log.hidden.size
                        val expected = model.onNotifyEvent(event, now, pendingList, suppression)
                        val actual = router.onNotifyEvent(event, now, pendingList, suppression)
                        assertEquals("$tag onNotifyEvent decision", expected, actual)
                        if (!reusedDelivery) {
                            val delivered = deliveredInteraction
                            if (delivered != null) {
                                val (interaction, variant) = delivered
                                liveLatest[interaction.id] = interaction
                                expectedApprovable[interaction.id] = variant.expectedApprovable
                                assertInteractionTransition(
                                    tag = "$tag notify-interaction",
                                    beforeState = beforeState,
                                    router = router,
                                    interaction = interaction,
                                    nowMs = now,
                                    decision = actual,
                                    hiddenBefore = hiddenBefore,
                                    log = log,
                                )
                            }
                        } else {
                            assertEquals("$tag duplicate delivery id", PopupDecision.Duplicate(event.deliveryId!!), actual)
                            assertEquals("$tag duplicate delivery must not change state", beforeState, router.state)
                        }
                    }
                    roll < 63 -> {
                        val activeId = router.state.activeCard?.item?.id
                        val id = when {
                            activeId != null && rng.nextInt(100) < 75 -> activeId
                            rng.nextBoolean() -> FSM_INTERACTION_IDS[rng.nextInt(FSM_INTERACTION_IDS.size)]
                            else -> FSM_ALERT_IDS[rng.nextInt(FSM_ALERT_IDS.size)]
                        }
                        val expected = model.reportFirstFrameShown(id, now)
                        val actual = router.reportFirstFrameShown(id, now)
                        assertEquals("$tag reportFirstFrameShown decision", expected, actual)
                    }
                    roll < 71 -> {
                        val response = PopupResponse.entries[rng.nextInt(PopupResponse.entries.size)]
                        val method = if (rng.nextInt(100) < 60) ConfirmationMethod.Pinch else ConfirmationMethod.Voice
                        val active = router.state.activeCard
                        val itemId = when {
                            active == null -> null
                            rng.nextInt(100) < 72 -> active.item.id
                            rng.nextInt(100) < 35 -> "wrong-id"
                            else -> null
                        }
                        val expected = model.respond(response, method, now, itemId)
                        val actual = router.respond(response, method, now, itemId)
                        assertEquals("$tag respond decision", expected, actual)
                    }
                    roll < 76 -> {
                        val texts = listOf("同意", "不同意", "跳过", "我同意了")
                        val text = texts[rng.nextInt(texts.size)]
                        val expected = model.handleVoiceCommand(text, now)
                        val actual = router.handleVoiceCommand(text, now)
                        assertEquals("$tag handleVoiceCommand decision", expected, actual)
                    }
                    roll < 81 -> {
                        val pendingIds = router.state.pendingItems.map { it.id }
                        val id = if (pendingIds.isNotEmpty() && rng.nextInt(100) < 65) {
                            pendingIds[rng.nextInt(pendingIds.size)]
                        } else {
                            val all = FSM_INTERACTION_IDS + FSM_ALERT_IDS
                            all[rng.nextInt(all.size)]
                        }
                        val expected = model.onInteractionResolved(id, now)
                        val actual = router.onInteractionResolved(id, now)
                        assertEquals("$tag onInteractionResolved decision", expected, actual)
                    }
                    roll < 84 -> {
                        val keep = FSM_INTERACTION_IDS.filter { rng.nextInt(100) < 55 }.toSet()
                        val expected = model.reconcile(keep, now)
                        val actual = router.reconcile(keep, now)
                        assertEquals("$tag reconcile decision", expected, actual)
                    }
                    roll < 89 -> {
                        val visible = rng.nextBoolean()
                        val expected = model.setAnchorVisible(visible, now, suppression)
                        val actual = router.setAnchorVisible(visible, now, suppression)
                        assertEquals("$tag setAnchorVisible result", expected, actual)
                    }
                    roll < 93 -> {
                        model.updateSuppression(suppression, now)
                        router.updateSuppression(suppression, now)
                    }
                    roll < 96 -> {
                        model.noteUserAction(now)
                        router.noteUserAction(now)
                    }
                    else -> {
                        val expected = model.tick(now, suppression)
                        val actual = router.tick(now, suppression)
                        assertEquals("$tag tick state", expected, actual)
                    }
                }
                assertInvariantsAndModel(
                    seed = seed,
                    step = step,
                    nowMs = now,
                    router = router,
                    model = model,
                    log = log,
                    liveLatest = liveLatest,
                    expectedApprovable = expectedApprovable,
                )
            }
        }
    }

    private fun approvalCoordinator(
        scope: TestScope,
        pending: List<Interaction>,
        sent: MutableList<Pair<String, Resolution>>,
    ): SpatialApprovalAndReviewCoordinator {
        val transport = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun interactions(): List<Interaction> = pending
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = ItemsResponse()
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = Item(itemId, 1)
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun resolveOccurrence(
                interaction: Interaction,
                resolution: Resolution,
                handoffCard: Boolean,
            ): ResolveOutcome {
                sent += interaction.id to resolution
                return ResolveOutcome(already = false, status = "resolved")
            }
        }
        val state = MutableStateFlow(SpatialUiState(pendingInteractions = pending))
        val hubScope = HubScope("hub-1", "gen-1")
        return SpatialApprovalAndReviewCoordinator(
            hubStorageLock = Any(),
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeHubScopeLocked = { hubScope },
            activeChatTransportLocked = { transport },
            activeReviewApiLocked = { null },
            onInteractionResolved = { _, _, _, _, _, _ -> },
        )
    }

    private fun TestScope.residentWith(
        initial: Interaction,
    ): Pair<SpatialResidentAssistantCoordinator, TestResidentHost> {
        val host = TestResidentHost()
        val ui = MutableStateFlow(SpatialUiState(pendingInteractions = listOf(initial)))
        val resident = SpatialResidentAssistantCoordinator(
            scope = backgroundScope,
            uiState = ui,
            host = host,
            windows = TestResidentWindows(),
            clock = { 1_000L + currentTime },
        )
        resident.attachDevice(
            SpatialResidentDevice(
                context = ContextWrapper(null),
                registry = HeadsetLocalActionRegistry(TestResidentBackend()),
                supportedTools = emptySet(),
                prefs = TestResidentPrefs(),
                text = { id, _ -> "notice:$id" },
            ),
        )
        resident.router.setAnchorVisible(true, 1_000L)
        val shown = resident.router.onInteractionEvent(initial, 1_000L)
        assertTrue("${initial.id} must be shown, got $shown", shown is PopupDecision.Shown)
        return resident to host
    }

    @Test
    fun propertyCoordinatorNeverApprovesNonApprovableLiveOrVoiceConfirmations() {
        for (seed in 1..30) {
            runTest {
                val rng = Random(seed * 7_919L + 11L)
                val ordinary = Interaction(
                    id = "live-$seed",
                    machineId = "m1",
                    sessionId = "s1",
                    kind = "permission",
                    toolName = "Bash",
                    summary = "Run command",
                    createdAt = "2026-12-31T00:00:00Z",
                )
                val categories = listOf("outward", "truncated", "fields", "secret", "filtered", "disappeared")
                for (category in categories) {
                    val id = "live-$seed-$category"
                    val initial = ordinary.copy(id = id)
                    val ui = MutableStateFlow(SpatialUiState(pendingInteractions = listOf(initial)))
                    val host = TestResidentHost()
                    val resident = SpatialResidentAssistantCoordinator(
                        scope = backgroundScope,
                        uiState = ui,
                        host = host,
                        windows = TestResidentWindows(),
                        clock = { 1_000L + currentTime },
                    )
                    resident.attachDevice(
                        SpatialResidentDevice(
                            context = ContextWrapper(null),
                            registry = HeadsetLocalActionRegistry(TestResidentBackend()),
                            supportedTools = emptySet(),
                            prefs = TestResidentPrefs(),
                            text = { _, _ -> "notice" },
                        ),
                    )
                    resident.router.setAnchorVisible(true, 1_000L)
                    assertTrue(
                        "seed=$seed $category initial card must be shown",
                        resident.router.onInteractionEvent(initial, 1_000L) is PopupDecision.Shown,
                    )
                    assertTrue(
                        "seed=$seed $category initial card must be approvable",
                        resident.router.state.activeCard?.item?.approvable == true,
                    )
                    runCurrent()

                    // Mutate the live pendingInteractions between showing the stale popup item and responding.
                    val live: Interaction? = when (category) {
                        "outward" -> initial.copy(
                            outwardWrite = true,
                            messagePreview = MessagePreview(body = "Full outbound body"),
                        )
                        "truncated" -> initial.copy(
                            outwardWrite = true,
                            messagePreview = MessagePreview(
                                body = "Cut prefix",
                                truncated = true,
                                truncationReason = "preview_cap",
                                originalRunes = 9000,
                            ),
                        )
                        "fields" -> when (rng.nextInt(3)) {
                            0 -> initial.copy(fields = listOf(InteractionField(key = "note", label = "Note", optional = true)))
                            1 -> initial.copy(fields = listOf(InteractionField(key = "password", label = "Password")))
                            else -> initial.copy(
                                fields = listOf(InteractionField(key = "token", label = "Token", secret = true, optional = true)),
                            )
                        }
                        "secret" -> when (rng.nextInt(3)) {
                            0 -> initial.copy(secret = true, summary = "Secret card")
                            1 -> initial.copy(toolName = "secret_run", summary = "Secret run")
                            else -> initial.copy(toolName = "secret_handoff", summary = "Secret handoff")
                        }
                        "filtered" -> {
                            val base = when (rng.nextInt(3)) {
                                0 -> initial
                                1 -> initial.copy(
                                    fields = listOf(InteractionField(key = "note", label = "Note", optional = true)),
                                )
                                else -> initial.copy(
                                    outwardWrite = true,
                                    messagePreview = MessagePreview(
                                        body = "Truncated",
                                        truncated = true,
                                        truncationReason = "preview_cap",
                                    ),
                                )
                            }
                            if (rng.nextBoolean()) base.copy(mirrorOf = "authoritative") else base.copy(delegating = true)
                        }
                        else -> null
                    }
                    ui.value = ui.value.copy(pendingInteractions = listOfNotNull(live))
                    runCurrent()

                    // Voice confirmation must never dispatch Allow/Always.
                    val voice = resident.router.handleVoiceCommand("同意", 1_100L)
                    assertTrue(
                        "seed=$seed $category voice result must be rejected or executed, got $voice",
                        voice is PopupCommandResult.Rejected || voice is PopupCommandResult.Executed,
                    )
                    runCurrent()
                    assertTrue(
                        "seed=$seed $category voice must never dispatch Allow/Always: ${host.answers}",
                        host.answers.none { it.second == AnswerAction.Allow || it.second == AnswerAction.Always },
                    )

                    // Pinch approval on the stale item re-evaluates the live interaction fail-closed.
                    resident.respondToCard(id, PopupResponse.Approve)
                    runCurrent()
                    if (live == null || !isResidentPopupApprovable(live)) {
                        assertTrue(
                            "seed=$seed $category stale popup must never dispatch Allow/Always: ${host.answers}",
                            host.answers.none { it.second == AnswerAction.Allow || it.second == AnswerAction.Always },
                        )
                    }
                }

                // Non-L2 question card: voice Approve executes at the router with spoken=true, so onCardResponse runs
                // its spoken guard and never dispatches Allow/Always.
                val question = Interaction(
                    id = "voice-q-$seed",
                    machineId = "m1",
                    sessionId = "s1",
                    kind = "question",
                    summary = "Proceed?",
                    createdAt = "2026-12-31T00:00:00Z",
                )
                val (questionResident, questionHost) = residentWith(question)
                runCurrent()
                val questionVoice = questionResident.router.handleVoiceCommand("同意", 1_100L)
                assertTrue("seed=$seed question voice approve executes", questionVoice is PopupCommandResult.Executed)
                runCurrent()
                assertTrue(
                    "seed=$seed spoken onCardResponse must never dispatch Allow/Always: ${questionHost.answers}",
                    questionHost.answers.none { it.second == AnswerAction.Allow || it.second == AnswerAction.Always },
                )

                // Positive control: unchanged ordinary permission pinch still dispatches Allow.
                val positive = ordinary.copy(id = "positive-$seed")
                val (positiveResident, positiveHost) = residentWith(positive)
                runCurrent()
                assertTrue(isResidentPopupApprovable(positive))
                positiveResident.respondToCard(positive.id, PopupResponse.Approve)
                runCurrent()
                assertEquals(
                    "seed=$seed ordinary pinch allow",
                    listOf(Triple(positive.id, AnswerAction.Allow, AnswerEntry.Notification)),
                    positiveHost.answers,
                )

                // SpatialApprovalAndReviewCoordinator fail-closed barrier for every quick entry, pinch and spoken flags.
                val barrierLive = listOf(
                    ordinary.copy(id = "b-outward-$seed", outwardWrite = true, messagePreview = MessagePreview(body = "Full body")),
                    ordinary.copy(
                        id = "b-truncated-$seed",
                        messagePreview = MessagePreview(body = "Cut", truncated = true, truncationReason = "preview_cap"),
                    ),
                    ordinary.copy(id = "b-optional-$seed", fields = listOf(InteractionField(key = "note", label = "Note", optional = true))),
                    ordinary.copy(id = "b-required-$seed", fields = listOf(InteractionField(key = "password", label = "Password", secret = true))),
                    ordinary.copy(id = "b-secret-$seed", secret = true),
                    ordinary.copy(id = "b-secretrun-$seed", toolName = "secret_run"),
                    ordinary.copy(id = "b-secrethandoff-$seed", toolName = "secret_handoff"),
                    ordinary.copy(id = "b-command-$seed", toolName = "command_input"),
                    ordinary.copy(id = "b-review-$seed", requiresReview = true),
                    ordinary.copy(
                        id = "b-filtered-$seed",
                        mirrorOf = "authoritative",
                        outwardWrite = true,
                        messagePreview = MessagePreview(
                            body = "Truncated",
                            truncated = true,
                            truncationReason = "preview_cap",
                        ),
                    ),
                    question.copy(id = "b-question-$seed"),
                    question.copy(id = "b-plan-$seed", kind = "plan", plan = "Do it"),
                    ordinary.copy(id = "b-editable-$seed", editableText = "Draft body"),
                    ordinary.copy(id = "b-sender-$seed", senderOptions = listOf(SenderOption(key = "bot", label = "Bot"))),
                )
                val sent = mutableListOf<Pair<String, Resolution>>()
                for (live in barrierLive) {
                    assertFalse("seed=$seed ${live.id} must be non-approvable", isResidentPopupApprovable(live))
                    val coordinator = approvalCoordinator(this, listOf(live), sent)
                    for (entry in listOf(AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch, AnswerEntry.SiriShortcut)) {
                        for (action in listOf(AnswerAction.Allow, AnswerAction.Always)) {
                            for (spoken in listOf(false, true)) {
                                coordinator.resolveInteraction(
                                    live,
                                    action,
                                    AnswerDraft(),
                                    expectedHubGen = 1L,
                                    spoken = spoken,
                                    entry = entry,
                                )
                                runCurrent()
                            }
                        }
                    }
                }
                assertTrue("seed=$seed coordinator barrier must never dispatch Allow/Always: $sent", sent.isEmpty())

                // Positive control: unchanged ordinary permission still resolves through the notification entry.
                val positiveLive = ordinary.copy(id = "b-positive-$seed")
                assertTrue(isResidentPopupApprovable(positiveLive))
                val positiveSent = mutableListOf<Pair<String, Resolution>>()
                val positiveCoordinator = approvalCoordinator(this, listOf(positiveLive), positiveSent)
                positiveCoordinator.resolveInteraction(
                    positiveLive,
                    AnswerAction.Allow,
                    AnswerDraft(),
                    expectedHubGen = 1L,
                    entry = AnswerEntry.Notification,
                )
                runCurrent()
                assertEquals(listOf(positiveLive.id), positiveSent.map { it.first })
                assertTrue(positiveSent.single().second.allow == true)
            }
        }
    }
}
