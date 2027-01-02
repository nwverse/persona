package persona.spacepro

import android.content.Context
import android.content.ContextWrapper
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionField
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MessagePreview
import persona.core.contracts.Resolution
import persona.core.contracts.SenderOption
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.ResolveOutcome
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.OutboundChannels
import persona.spacepro.headset.HeadsetAppTarget
import persona.spacepro.headset.HeadsetLocalActionBackend
import persona.spacepro.headset.HeadsetLocalActionRegistry
import persona.spacepro.headset.HeadsetMediaAction
import persona.spacepro.headset.HeadsetScreenshot
import persona.spacepro.headset.HeadsetSettingsSection
import persona.spacepro.headset.HeadsetStatusSnapshot
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.state.SpatialApprovalAndReviewCoordinator
import persona.spacepro.state.SpatialResidentAssistantCoordinator
import persona.spacepro.state.SpatialResidentDevice
import persona.spacepro.state.SpatialResidentHost
import persona.spacepro.state.SpatialResidentPrefs
import persona.spacepro.state.SpatialResidentWindows
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.PopupDecision
import persona.spacepro.ui.PopupHideReason
import persona.spacepro.ui.PopupItem
import persona.spacepro.ui.PopupResponse
import persona.spacepro.ui.PopupSource
import persona.spacepro.ui.SpatialPopupCardRouter
import persona.spacepro.ui.isResidentPopupApprovable
import persona.spacepro.ui.popupItemFromInteraction

/**
 * Resident popup outbound guards (U1-V2 / An1): an outward, truncated, review-required, bodyless, secret, command-input
 * or structured-fields (including optional-only) card never offers one-tap Approve on the headset popup, same-ID
 * updates re-project the active item fail-closed, and the popup's non-Conversation entry is independently refused by
 * the SpacePro coordinator barrier.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpatialResidentPopupGuardTest {
    private class Backend : HeadsetLocalActionBackend {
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

    private class Prefs : SpatialResidentPrefs {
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

    private class Host : SpatialResidentHost {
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

    private class Windows : SpatialResidentWindows {
        override fun openAnchor(context: Context) = true
        override fun closeAnchor(context: Context) = Unit
        override fun openCard(context: Context, item: PopupItem) = true
        override fun closeCard(context: Context) = Unit
        override fun openCommandBar(context: Context) = true
        override fun closeCommandBar(context: Context) = Unit
    }

    private fun card(id: String, toolName: String = "Bash") = Interaction(
        id = id,
        machineId = "m1",
        sessionId = "s1",
        kind = "permission",
        toolName = toolName,
        createdAt = "2026-12-31T00:00:00Z",
    )

    /** Cards the Core [AnswerBuilder] already refuses outside Conversation. */
    private fun coreGuardedCards(): List<Interaction> = buildList {
        for (channel in OutboundChannels) add(card("channel-$channel", toolName = channel))
        add(card("channel-normalized", toolName = "  LARKX_EDIT  "))
        add(card("outward-missing-body").copy(outwardWrite = true))
        add(card("outward-blank-preview").copy(outwardWrite = true, messagePreview = MessagePreview(body = "   ")))
        add(card("outward-blank-editable").copy(outwardWrite = true, editableText = "  \n "))
        add(card("outward-empty-preview-object").copy(messagePreview = MessagePreview()))
        add(
            card("truncated").copy(
                outwardWrite = true,
                messagePreview = MessagePreview(
                    body = "Cut prefix",
                    truncated = true,
                    truncationReason = "preview_cap",
                    originalRunes = 9000,
                ),
            ),
        )
        add(
            card("truncated-blank-editable").copy(
                outwardWrite = true,
                editableText = "   ",
                messagePreview = MessagePreview(body = "Cut prefix", truncated = true, truncationReason = "summary_cap"),
            ),
        )
        add(card("requires-review").copy(requiresReview = true))
        add(card("outward-full-preview").copy(messagePreview = MessagePreview(body = "Full body")))
        add(card("outward-editable").copy(editableText = "Complete editable body"))
        add(card("sender-options").copy(senderOptions = listOf(SenderOption(key = "bot", label = "Bot"))))
        add(card("required-fields").copy(fields = listOf(InteractionField(key = "password", label = "Password", secret = true))))
        add(card("degraded-channel").copy(degradedPreviewChannel = "mail_send"))
        add(card("command-input", toolName = "command_input"))
        add(card("secret-run", toolName = "secret_run"))
        add(card("secret-handoff", toolName = "secret_handoff"))
    }

    /**
     * Cards the Core AnswerBuilder alone still allows from a Notification entry (per the R1 audit): every structured
     * fields form, including optional-only fields, and a top-level `secret = true` card without fields. The SpacePro
     * fail-closed predicate and coordinator barrier must reject them.
     */
    private fun spaceProOnlyGuardedCards(): List<Interaction> = listOf(
        card("optional-field").copy(fields = listOf(InteractionField(key = "note", label = "Note", optional = true))),
        card("secret-optional-field").copy(
            fields = listOf(InteractionField(key = "token", label = "Token", secret = true, optional = true)),
        ),
        card("top-level-secret").copy(secret = true, summary = "Secret card"),
    )

    private fun guardedCards(): List<Interaction> = coreGuardedCards() + spaceProOnlyGuardedCards()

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

    private fun TestScope.residentWithCard(
        card: Interaction,
        uiState: MutableStateFlow<SpatialUiState> = MutableStateFlow(SpatialUiState(pendingInteractions = listOf(card))),
    ): Pair<SpatialResidentAssistantCoordinator, Host> {
        val host = Host()
        val resident = SpatialResidentAssistantCoordinator(
            scope = backgroundScope,
            uiState = uiState,
            host = host,
            windows = Windows(),
            clock = { 1_000L + currentTime },
        )
        resident.attachDevice(
            SpatialResidentDevice(
                context = ContextWrapper(null),
                registry = HeadsetLocalActionRegistry(Backend()),
                supportedTools = emptySet(),
                prefs = Prefs(),
                text = { id, _ -> "notice:$id" },
            ),
        )
        resident.router.setAnchorVisible(true, 1_000L)
        val shown = resident.router.onInteractionEvent(card, 1_000L)
        assertTrue("${card.id} must be shown, got $shown", shown is PopupDecision.Shown)
        return resident to host
    }

    @Test
    fun residentPopupIsNeverApprovableForOutboundTruncatedReviewOrBodylessCards() {
        for (card in guardedCards()) {
            val item = popupItemFromInteraction(card, nowMs = 1_000L)
            assertTrue(card.id, item != null)
            assertFalse("${card.id} must not offer one-tap Approve", item!!.approvable)
            assertFalse("${card.id} shared predicate must be false", isResidentPopupApprovable(card))
        }
        // Non-permission kinds are never one-tap approvable either.
        assertFalse(isResidentPopupApprovable(card("plan").copy(kind = "plan")))
        assertFalse(isResidentPopupApprovable(card("question").copy(kind = "question")))
        // Ordinary shell permission cards keep their existing pinch approval on the popup.
        val ordinary = card("ordinary")
        assertEquals(true, popupItemFromInteraction(ordinary, nowMs = 1_000L)?.approvable)
        assertTrue(isResidentPopupApprovable(ordinary))
    }

    @Test
    fun answerBuilderAloneAllowsOptionalOnlyFieldsAndTopLevelSecretFromNotification() {
        val notification = AnswerContext(entry = AnswerEntry.Notification)
        for (card in spaceProOnlyGuardedCards()) {
            // The Core AnswerBuilder is permissive for these cards; the SpacePro predicate and barrier are the guard.
            assertTrue(
                "${card.id} core AnswerBuilder is expected to allow a Notification quick Allow",
                AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), notification).allowed,
            )
            assertFalse(card.id, isResidentPopupApprovable(card))
            assertFalse(card.id, popupItemFromInteraction(card, nowMs = 1_000L)!!.approvable)
        }
    }

    @Test
    fun notificationEntryAnswerBuilderIndependentlyRefusesCoreGuardedCards() {
        val notification = AnswerContext(entry = AnswerEntry.Notification)
        for (card in coreGuardedCards()) {
            val result = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), notification)
            assertFalse("${card.id} must be refused outside Conversation", result.allowed)
        }
        val conversation = AnswerContext(entry = AnswerEntry.Conversation)
        // Canonical full bodies remain approvable on the full conversation card (unchanged behavior).
        assertTrue(AnswerBuilder.build(card("outward-editable").copy(editableText = "Complete editable body"), AnswerAction.Allow, AnswerDraft(), conversation).allowed)
        assertTrue(AnswerBuilder.build(card("outward-full-preview").copy(messagePreview = MessagePreview(body = "Full body")), AnswerAction.Allow, AnswerDraft(), conversation).allowed)
        // Missing bodies fail closed even in Conversation.
        assertFalse(AnswerBuilder.build(card("outward-missing-body").copy(outwardWrite = true), AnswerAction.Allow, AnswerDraft(), conversation).allowed)
        // Ordinary permission cards keep quick Allow.
        val ordinary = card("ordinary")
        assertTrue(AnswerBuilder.build(ordinary, AnswerAction.Allow, AnswerDraft(), notification).allowed)
    }

    @Test
    fun popupNotificationEntryRefusesResolveBeforeTransportForGuardedCards() = runTest {
        val guarded = guardedCards()
        val sent = mutableListOf<Pair<String, Resolution>>()
        val coordinator = approvalCoordinator(this, guarded, sent)
        for (card in guarded) {
            coordinator.resolveInteraction(
                card,
                AnswerAction.Allow,
                AnswerDraft(),
                expectedHubGen = 1L,
                entry = AnswerEntry.Notification,
            )
            runCurrent()
        }
        assertTrue("popup entry must not submit Allow: $sent", sent.isEmpty())

        // The same canonical outward card is still resolvable through the full conversation card path.
        val outward = guarded.first { it.id == "outward-full-preview" }
        coordinator.resolveInteraction(outward, AnswerAction.Allow, AnswerDraft(), expectedHubGen = 1L)
        runCurrent()
        assertEquals(listOf("outward-full-preview"), sent.map { it.first })
        assertTrue(sent.single().second.allow == true)

        // A bodyless outward card is refused even through the conversation entry.
        val missing = guarded.first { it.id == "outward-missing-body" }
        coordinator.resolveInteraction(missing, AnswerAction.Allow, AnswerDraft(), expectedHubGen = 1L)
        runCurrent()
        assertEquals(listOf("outward-full-preview"), sent.map { it.first })
    }

    @Test
    fun stalePopupItemApprovalIsRejectedByCoordinatorForEveryQuickEntry() = runTest {
        val liveCards = spaceProOnlyGuardedCards() + listOf(
            card("stale-outbound").copy(outwardWrite = true, messagePreview = MessagePreview(body = "Full body")),
            card("stale-truncated").copy(
                messagePreview = MessagePreview(body = "Cut prefix", truncated = true, truncationReason = "preview_cap"),
            ),
            card("stale-required-field").copy(fields = listOf(InteractionField(key = "password", label = "Password", secret = true))),
        )
        val sent = mutableListOf<Pair<String, Resolution>>()
        val coordinator = approvalCoordinator(this, liveCards, sent)
        val quickEntries = listOf(
            AnswerEntry.Notification,
            AnswerEntry.LockScreen,
            AnswerEntry.Watch,
            AnswerEntry.SiriShortcut,
        )
        for (live in liveCards) {
            // A stale PopupItem still claims one-tap approval; the live interaction is re-evaluated fail-closed.
            val stale = PopupItem(
                id = live.id,
                source = PopupSource.Interaction,
                kind = "permission",
                machineId = live.machineId,
                sessionId = live.sessionId,
                title = "Stale",
                body = "Stale",
                priority = persona.spacepro.ui.PopupPriority.Normal,
                placement = persona.spacepro.ui.PopupPlacement.AnchorSide,
                timeoutMs = null,
                createdAtMs = 0L,
                approvable = true,
            )
            assertTrue(stale.approvable)
            for (entry in quickEntries) {
                coordinator.resolveInteraction(live, AnswerAction.Allow, AnswerDraft(), expectedHubGen = 1L, entry = entry)
                coordinator.resolveInteraction(live, AnswerAction.Always, AnswerDraft(), expectedHubGen = 1L, entry = entry)
                runCurrent()
            }
        }
        assertTrue("stale popup items must dispatch nothing: $sent", sent.isEmpty())
    }

    @Test
    fun residentCardResponseReevaluatesLiveInteractionBeforeDispatch() = runTest {
        val updates = spaceProOnlyGuardedCards() + listOf(
            card("stale-outbound").copy(outwardWrite = true, messagePreview = MessagePreview(body = "Full body")),
            card("stale-truncated").copy(
                messagePreview = MessagePreview(body = "Cut prefix", truncated = true, truncationReason = "preview_cap"),
            ),
            card("stale-required-field").copy(fields = listOf(InteractionField(key = "password", label = "Password", secret = true))),
        )
        for (live in updates) {
            val ordinary = card(live.id)
            val ui = MutableStateFlow(SpatialUiState(pendingInteractions = listOf(ordinary)))
            val (resident, host) = residentWithCard(ordinary, ui)
            assertTrue("${live.id} starts one-pinch approvable", resident.router.state.activeCard?.item?.approvable == true)
            // The live interaction updates before the stale popup item is re-projected.
            ui.value = ui.value.copy(pendingInteractions = listOf(live))
            resident.respondToCard(live.id, PopupResponse.Approve)
            runCurrent()
            assertTrue("${live.id} stale popup Approve must dispatch nothing: ${host.answers}", host.answers.isEmpty())
        }
        // An unchanged ordinary permission still approves through the same Notification popup path.
        val ordinary = card("ordinary-live")
        val (resident, host) = residentWithCard(ordinary)
        resident.respondToCard(ordinary.id, PopupResponse.Approve)
        runCurrent()
        assertEquals(listOf(Triple(ordinary.id, AnswerAction.Allow, AnswerEntry.Notification)), host.answers)
    }

    @Test
    fun sameIdInteractionUpdateReprojectsActiveCardFailClosed() {
        val original = card("same-id")
        val updates = listOf(
            original.copy(createdAt = "2026-12-31T01:00:00Z", secret = true),
            original.copy(fields = listOf(InteractionField(key = "note", label = "Note", optional = true))),
            original.copy(fields = listOf(InteractionField(key = "token", label = "Token", secret = true, optional = true))),
            original.copy(outwardWrite = true),
            original.copy(
                messagePreview = MessagePreview(body = "Cut prefix", truncated = true, truncationReason = "preview_cap", originalRunes = 900),
            ),
            original.copy(requiresReview = true),
            original.copy(editableText = "Draft body"),
        )
        for (updated in updates) {
            val router = SpatialPopupCardRouter(openWindow = { true })
            assertTrue(router.onInteractionEvent(original, 1_000L) is PopupDecision.Shown)
            val initial = router.state.activeCard!!.item
            assertTrue(initial.approvable)
            assertTrue(router.reportFirstFrameShown(original.id, 1_100L))

            val decision = router.onInteractionEvent(updated, 1_500L)
            assertTrue("$updated must replace, got $decision", decision is PopupDecision.Replaced)
            val card = router.state.activeCard!!
            assertEquals(original.id, card.item.id)
            assertEquals(1, router.state.pendingCount)
            assertFalse("$updated must re-project non-approvable", card.item.approvable)
            assertEquals("replace preserves createdAtMs", initial.createdAtMs, card.item.createdAtMs)
            assertEquals("replace preserves first-frame receipt", 1_100L, card.firstFrameShownAtMs)
            assertEquals((decision as PopupDecision.Replaced).item, card.item)

            // Delivering the identical update again is a duplicate, not another replace.
            assertEquals(PopupDecision.Duplicate(updated.id), router.onInteractionEvent(updated, 1_600L))
            // An identical original event is still a duplicate at the router level.
            assertTrue(router.onInteractionEvent(original, 1_700L) is PopupDecision.Replaced)
            assertTrue(router.state.activeCard!!.item.approvable)
            assertEquals(PopupDecision.Duplicate(original.id), router.onInteractionEvent(original, 1_800L))
        }
    }

    @Test
    fun filteredSameIdUpdateRemovesPendingResidentCard() {
        val original = card("filtered-id")
        for (filtered in listOf(original.copy(delegating = true), original.copy(mirrorOf = "authoritative"))) {
            val hidden = mutableListOf<Pair<String, PopupHideReason>>()
            val router = SpatialPopupCardRouter(
                openWindow = { true },
                onCardHidden = { item, reason -> hidden += item.id to reason },
            )
            assertTrue(router.onInteractionEvent(original, 1_000L) is PopupDecision.Shown)
            assertEquals(PopupDecision.Ignored("filtered_interaction"), router.onInteractionEvent(filtered, 1_500L))
            assertNull(router.state.activeCard)
            assertEquals(0, router.state.pendingCount)
            assertEquals(listOf("filtered-id" to PopupHideReason.Resolved), hidden)
        }
    }
}
