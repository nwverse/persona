package persona.core.domain.answer

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.GatedCommandSummary
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.MessagePreview
import persona.core.contracts.OutboundReviewState
import persona.core.contracts.SenderOption
import persona.core.contracts.generated.VoiceLintLang
import persona.core.contracts.generated.VoiceLintReport
import persona.core.contracts.generated.VoiceLintSoftHint
import persona.core.contracts.generated.VoiceLintSoftHintCode

/**
 * Wave U1 Android contract alignment: the closed `outbound_review_state` set (PR #52151) and its Rule 1/2/3 review
 * floor across the domain predicates and AnswerBuilder.
 */
class OutboundReviewStateTest {
    private val quickEntries = listOf(
        AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch, AnswerEntry.SiriShortcut,
    )

    private val softLintReport = VoiceLintReport(
        lang = VoiceLintLang.En,
        softHints = listOf(VoiceLintSoftHint(code = VoiceLintSoftHintCode.ENMSGFILLER, msg = "Trim filler")),
    )

    private fun nonMessageCard(
        state: OutboundReviewState?,
        summary: String? = "Create the calendar event",
        id: String = "ix-state-${state?.wire ?: "legacy"}",
    ) = Interaction(
        id = id,
        machineId = "m1",
        sessionId = "s1",
        kind = "permission",
        toolName = "calendar_create",
        summary = summary,
        requiresReview = false,
        outboundReviewState = state,
    )

    // ---- Rule 1: message indicators always win and are never exempted by external_operation_complete ----

    @Test
    fun rule1GatedCommandOutwardWriteOverridesExternalOperationComplete() {
        val card = Interaction(
            id = "ix-gated", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "shell_exec", summary = "Run the release script",
            gatedCommand = GatedCommandSummary(risk = "write", script = true, lineCount = 3),
            outwardWrite = true,
            outboundReviewState = OutboundReviewState.ExternalOperationComplete,
        )
        assertEquals(OutboundReviewState.Message, card.normalizedOutboundReviewState)
        assertTrue(card.isOutboundMessageIndicator)
        assertTrue(card.requiresFullPreviewReview)
        assertTrue(card.blocksQuickAllow)
        assertTrue(card.blocksFullCardOutboundApproval)
        assertTrue("outbound_review_state" in card.outboundQuickAllowBlockReasons())
        assertFalse(
            "Rule 1 message card without canonical body must fail closed on the full card",
            AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed,
        )
        for (entry in quickEntries) {
            assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed)
            assertFalse(AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry)).allowed)
        }
    }

    @Test
    fun rule1AllEightOutwardChannelsOverrideExternalOperationComplete() {
        for (channel in OutboundChannels) {
            val card = Interaction(
                id = "ix-channel-$channel", machineId = "m1", sessionId = "s1", kind = "permission",
                toolName = channel, summary = "Complete external operation",
                outboundReviewState = OutboundReviewState.ExternalOperationComplete,
            )
            assertEquals("$channel resolves message", OutboundReviewState.Message, card.normalizedOutboundReviewState)
            assertTrue("$channel message indicator", card.isOutboundMessageIndicator)
            assertTrue("$channel requires full review", card.requiresFullPreviewReview)
            assertTrue("$channel blocks quick allow", card.blocksQuickAllow)
            assertTrue("$channel blocks full card without body", card.blocksFullCardOutboundApproval)
            assertFalse(
                "$channel full card Allow must fail closed without canonical body",
                AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed,
            )
            for (entry in quickEntries) {
                assertFalse(
                    "$channel Allow must be refused on $entry",
                    AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed,
                )
            }
        }
    }

    @Test
    fun rule1MessagePreviewAndDegradedMarkersOverrideExternalOperationComplete() {
        val bodylessPreview = Interaction(
            id = "ix-preview-bodyless", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "custom_tool", summary = "Complete external operation",
            messagePreview = MessagePreview(targetName = "Ops room"),
            outboundReviewState = OutboundReviewState.ExternalOperationComplete,
        )
        assertEquals(OutboundReviewState.Message, bodylessPreview.normalizedOutboundReviewState)
        assertTrue(bodylessPreview.blocksFullCardOutboundApproval)
        assertFalse(AnswerBuilder.build(bodylessPreview, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)

        val fullPreview = bodylessPreview.copy(
            id = "ix-preview-full",
            messagePreview = MessagePreview(targetName = "Ops room", body = "Canonical body"),
        )
        assertEquals(OutboundReviewState.Message, fullPreview.normalizedOutboundReviewState)
        assertTrue(fullPreview.requiresFullPreviewReview)
        assertFalse(fullPreview.blocksFullCardOutboundApproval)
        assertTrue(AnswerBuilder.build(fullPreview, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
        for (entry in quickEntries) {
            assertFalse(
                "Message preview still refuses quick Allow on $entry",
                AnswerBuilder.build(fullPreview, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed,
            )
        }

        val truncatedBodyless = bodylessPreview.copy(
            id = "ix-preview-truncated",
            messagePreview = MessagePreview(truncated = true, truncationReason = "preview_cap", originalRunes = 900),
        )
        assertTrue(truncatedBodyless.requiresFullPreviewReview)
        assertTrue(truncatedBodyless.blocksFullCardOutboundApproval)
        assertTrue("preview_truncated" in truncatedBodyless.outboundQuickAllowBlockReasons())
        assertFalse(AnswerBuilder.build(truncatedBodyless, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)

        val truncatedBody = bodylessPreview.copy(
            id = "ix-preview-truncated-body",
            messagePreview = MessagePreview(
                body = "partial body", truncated = true, truncationReason = "transport_cap", originalRunes = 1200,
            ),
        )
        assertEquals(OutboundReviewState.Message, truncatedBody.normalizedOutboundReviewState)
        assertTrue(truncatedBody.requiresFullPreviewReview)
        assertTrue(truncatedBody.blocksQuickAllow)
        assertTrue("preview_truncated" in truncatedBody.outboundQuickAllowBlockReasons())
        for (entry in quickEntries) {
            assertFalse(
                "truncated preview blocks quick Allow on $entry",
                AnswerBuilder.build(truncatedBody, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed,
            )
            assertFalse(
                "truncated preview blocks quick Always on $entry",
                AnswerBuilder.build(truncatedBody, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry)).allowed,
            )
        }

        val degradedChannel = Interaction(
            id = "ix-degraded-channel", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "custom_tool", summary = "Complete external operation",
            degradedPreviewChannel = "larkcli",
            outboundReviewState = OutboundReviewState.ExternalOperationComplete,
        )
        assertEquals(OutboundReviewState.Message, degradedChannel.normalizedOutboundReviewState)
        assertTrue(degradedChannel.blocksFullCardOutboundApproval)

        val degradedMarker = degradedChannel.copy(id = "ix-degraded-marker", degradedPreviewChannel = null, degradedOutboundPreview = true)
        assertEquals(OutboundReviewState.Message, degradedMarker.normalizedOutboundReviewState)
        assertTrue(degradedMarker.blocksFullCardOutboundApproval)
    }

    @Test
    fun rule1OutboundMessageMetadataOverridesExternalOperationComplete() {
        val indicators = listOf(
            "editable_text_empty" to Interaction(id = "meta-empty", toolName = "custom_tool", editableText = ""),
            "editable_text_non_blank" to Interaction(id = "meta-draft", toolName = "custom_tool", editableText = "Draft body"),
            "sender_options" to Interaction(
                id = "meta-senders", toolName = "custom_tool",
                senderOptions = listOf(SenderOption(key = "bot:1", label = "Persona Bot", identity = "bot")),
            ),
            "default_sender" to Interaction(id = "meta-default", toolName = "custom_tool", defaultSender = "bot:1"),
            "draft_sha256" to Interaction(id = "meta-draft-sha", toolName = "custom_tool", draftSha256 = "0123456789abcdef"),
            "lint_report" to Interaction(id = "meta-lint", toolName = "custom_tool", lintReport = softLintReport),
        )
        for ((label, base) in indicators) {
            val card = base.copy(
                machineId = "m1", sessionId = "s1", kind = "permission",
                summary = "Complete external operation",
                outboundReviewState = OutboundReviewState.ExternalOperationComplete,
            )
            assertTrue("$label message indicator", card.isOutboundMessageIndicator)
            assertEquals("$label resolves message", OutboundReviewState.Message, card.normalizedOutboundReviewState)
            assertTrue("$label requires full review", card.requiresFullPreviewReview)
            assertTrue("$label blocks quick allow", card.blocksQuickAllow)
            if (label == "editable_text_non_blank") {
                assertFalse("$label canonical body allows full card", card.blocksFullCardOutboundApproval)
                assertTrue(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
            } else {
                assertTrue("$label blocks full card without canonical body", card.blocksFullCardOutboundApproval)
                assertFalse(
                    "$label full card Allow must fail closed",
                    AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed,
                )
            }
            for (entry in quickEntries) {
                assertFalse(
                    "$label Allow must be refused on $entry",
                    AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed,
                )
            }
        }
    }

    // ---- Rule 2: declared non-message state with external_operation_complete and a non-blank summary ----

    @Test
    fun rule2ExternalOperationCompleteWithSummaryAllowsFullCardButBlocksQuickAllow() {
        val card = nonMessageCard(OutboundReviewState.ExternalOperationComplete)
        assertEquals(OutboundReviewState.ExternalOperationComplete, card.normalizedOutboundReviewState)
        assertFalse(card.isOutboundMessageIndicator)
        assertTrue(card.blocksQuickAllow)
        assertTrue(card.requiresFullPreviewReview)
        assertFalse(card.blocksFullCardOutboundApproval)
        assertTrue(card.outboundQuickAllowBlockReasons().isNotEmpty())
        assertTrue("outbound_review_state" in card.outboundQuickAllowBlockReasons())

        val full = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation))
        assertTrue("full conversation Allow is allowed for complete external operation", full.allowed)
        assertEquals(true, full.resolution?.allow)

        for (entry in quickEntries) {
            val allow = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Allow must be refused on $entry", allow.allowed)
            assertNull(allow.resolution)
            val always = AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Always must be refused on $entry", always.allowed)
            assertNull(always.resolution)
        }
        for (entry in listOf(AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch)) {
            val deny = AnswerBuilder.build(card, AnswerAction.Deny, AnswerDraft(), AnswerContext(entry = entry))
            assertTrue("Deny stays available on $entry", deny.allowed)
            assertEquals(false, deny.resolution?.allow)
        }
    }

    @Test
    fun rule2ExternalOperationCompleteWithBlankSummaryFailsClosed() {
        for (summary in listOf(null, "", "   ", "\t\n ")) {
            val card = nonMessageCard(OutboundReviewState.ExternalOperationComplete, summary = summary, id = "ix-blank-$summary")
            assertEquals(
                "blank summary downgrades to incomplete",
                OutboundReviewState.ExternalOperationIncomplete,
                card.normalizedOutboundReviewState,
            )
            assertTrue(card.blocksQuickAllow)
            assertTrue(card.requiresFullPreviewReview)
            assertTrue(card.blocksFullCardOutboundApproval)
            assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
            assertFalse(AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
        }
    }

    @Test
    fun rule2OtherStatesFailClosedWithoutCanonicalBody() {
        val states = listOf(
            OutboundReviewState.Message,
            OutboundReviewState.ExternalOperationIncomplete,
            OutboundReviewState.OpaqueAgentProxy,
            OutboundReviewState.Unknown,
        )
        for (state in states) {
            val card = nonMessageCard(state, id = "ix-state-${state.wire}")
            assertEquals(state, card.normalizedOutboundReviewState)
            assertTrue("${state.wire} blocks quick allow", card.blocksQuickAllow)
            assertTrue("${state.wire} requires full review", card.requiresFullPreviewReview)
            assertTrue("${state.wire} blocks full card", card.blocksFullCardOutboundApproval)
            assertFalse(
                "${state.wire} full card Allow fails closed",
                AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed,
            )
            assertFalse(
                "${state.wire} full card Always fails closed",
                AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed,
            )
            for (entry in quickEntries) {
                assertFalse(
                    "${state.wire} Allow must be refused on $entry",
                    AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed,
                )
            }
            for (entry in listOf(AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch)) {
                assertTrue(
                    "${state.wire} Deny stays available on $entry",
                    AnswerBuilder.build(card, AnswerAction.Deny, AnswerDraft(), AnswerContext(entry = entry)).allowed,
                )
            }
        }
    }

    @Test
    fun anyDeclaredStateBlocksQuickAllowEvenWhenRequiresReviewFalseAndNoOutwardMarker() {
        for (state in OutboundReviewState.ALL) {
            val card = Interaction(
                id = "ix-plain-${state.wire}", machineId = "m1", sessionId = "s1", kind = "permission",
                toolName = "Bash", summary = "Run tests", requiresReview = false, outwardWrite = false,
                outboundReviewState = state,
            )
            assertTrue("${state.wire} blocksQuickAllow", card.blocksQuickAllow)
            assertTrue("${state.wire} requiresFullPreviewReview", card.requiresFullPreviewReview)
            assertTrue("${state.wire} reason present", "outbound_review_state" in card.outboundQuickAllowBlockReasons())
            for (entry in quickEntries) {
                val allow = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
                assertFalse("${state.wire} Allow refused on $entry", allow.allowed)
                assertNull(allow.resolution)
                val always = AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry))
                assertFalse("${state.wire} Always refused on $entry", always.allowed)
                assertNull(always.resolution)
            }
            val deny = AnswerBuilder.build(card, AnswerAction.Deny, AnswerDraft(), AnswerContext(entry = AnswerEntry.Notification))
            assertTrue("${state.wire} Deny stays on Notification", deny.allowed)
            assertEquals(false, deny.resolution?.allow)
        }
    }

    // ---- Rule 3: legacy hub absent declaration keeps the existing U1-V7 behavior ----

    @Test
    fun rule3LegacyAbsentStatePreservesExistingBehaviorAndOwnerProposalCompatibility() {
        val ordinary = Interaction(
            id = "ix-legacy-bash", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "Bash", summary = "Run tests", requiresReview = false,
        )
        assertNull(ordinary.outboundReviewState)
        assertNull(ordinary.normalizedOutboundReviewState)
        assertFalse(ordinary.blocksQuickAllow)
        assertFalse(ordinary.requiresFullPreviewReview)
        assertFalse(ordinary.blocksFullCardOutboundApproval)
        assertTrue(AnswerBuilder.build(ordinary, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Notification)).allowed)

        // Legacy voice-gate metadata without a declared state keeps its existing soft-hints quick-approvable behavior.
        val softVoice = Interaction(
            id = "ix-legacy-voice", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "persona_settings", summary = "Tone proposal", lintReport = softLintReport, draftSha256 = "abc",
        )
        assertFalse(softVoice.blocksQuickAllow)
        assertFalse(softVoice.requiresFullPreviewReview)
        assertTrue(AnswerBuilder.build(softVoice, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Notification)).allowed)

        // owner_proposal cards (ownercard/prepare.go) declare no outbound_review_state: a bodyless outward proposal
        // still fails closed on OwnerReply, while a canonical editable draft still resolves OwnerReply.
        val proposal = Interaction(
            id = "ix-owner-proposal", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "calendar_create", summary = "Create event", outwardWrite = true,
            ownerProposal = true, approvalBatchId = "batch-1", ownerApprovalPhrases = listOf("Approve"),
        )
        assertNull(proposal.outboundReviewState)
        assertFalse(AnswerBuilder.build(proposal, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext()).allowed)
        assertFalse(AnswerBuilder.build(proposal, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)

        val editableProposal = proposal.copy(editableText = "Draft body")
        assertTrue(AnswerBuilder.build(editableProposal, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext()).allowed)
        assertTrue(AnswerBuilder.build(editableProposal, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
    }

    @Test
    fun explicitDeclaredStateOnOwnerProposalFollowsRule1AndRule2() {
        val proposal = Interaction(
            id = "ix-owner-proposal-state", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "calendar_create", summary = "Create event", outwardWrite = false,
            ownerProposal = true, approvalBatchId = "batch-1", ownerApprovalPhrases = listOf("Approve"),
            requiresReview = false,
        )
        val complete = proposal.copy(outboundReviewState = OutboundReviewState.ExternalOperationComplete)
        assertFalse(complete.blocksFullCardOutboundApproval)
        assertTrue(AnswerBuilder.build(complete, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
        val ownerReply = AnswerBuilder.build(complete, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext())
        assertTrue(ownerReply.allowed)
        assertEquals(true, ownerReply.resolution?.allow)

        val unknown = proposal.copy(outboundReviewState = OutboundReviewState.Unknown)
        assertTrue(unknown.blocksFullCardOutboundApproval)
        assertFalse(AnswerBuilder.build(unknown, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
        assertFalse(AnswerBuilder.build(unknown, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext()).allowed)

        // An explicit state never exempts message metadata (Rule 1 wins over external_operation_complete).
        val metadataComplete = complete.copy(draftSha256 = "0123456789abcdef")
        assertEquals(OutboundReviewState.Message, metadataComplete.normalizedOutboundReviewState)
        assertTrue(metadataComplete.blocksFullCardOutboundApproval)
        assertFalse(AnswerBuilder.build(metadataComplete, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
        assertFalse(AnswerBuilder.build(metadataComplete, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext()).allowed)
    }

    // ---- degradeOutboundPreview preserves the declared state and strengthens the review floor ----

    @Test
    fun degradeOutboundPreviewPreservesDeclaredStateAndStrengthensReviewFloor() {
        val complete = nonMessageCard(OutboundReviewState.ExternalOperationComplete)
        assertFalse(complete.requiresReview)
        val degradedComplete = complete.degradeOutboundPreview()
        assertEquals(OutboundReviewState.ExternalOperationComplete, degradedComplete.outboundReviewState)
        assertTrue(degradedComplete.requiresReview)
        assertTrue(degradedComplete.requiresFullPreviewReview)
        assertTrue(degradedComplete.blocksQuickAllow)
        assertTrue(
            "Complete non-message card still allows full-card review after degrade",
            AnswerBuilder.build(degradedComplete, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed,
        )
        assertFalse(
            AnswerBuilder.build(degradedComplete, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Notification)).allowed,
        )

        val message = Interaction(
            id = "ix-message-degrade", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "custom_tool", summary = "Send message",
            messagePreview = MessagePreview(channel = "message_send", body = "Hello"),
            outboundReviewState = OutboundReviewState.Message,
        )
        val degradedMessage = message.degradeOutboundPreview()
        assertEquals(OutboundReviewState.Message, degradedMessage.outboundReviewState)
        assertNull(degradedMessage.messagePreview)
        assertTrue(degradedMessage.requiresReview)
        assertTrue(degradedMessage.blocksFullCardOutboundApproval)
        assertFalse(AnswerBuilder.build(degradedMessage, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)

        val editableComplete = complete.copy(editableText = "Draft body")
        val degradedEditable = editableComplete.degradeOutboundPreview()
        assertEquals(OutboundReviewState.ExternalOperationComplete, degradedEditable.outboundReviewState)
        assertTrue(degradedEditable.requiresReview)
        assertTrue(degradedEditable.hasCanonicalOutboundBody)
        assertNotNull(degradedEditable.outboundPreviewSummary().body)
        assertTrue(AnswerBuilder.build(degradedEditable, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
    }

    // ---- Declared non-message review states never offer or resolve a persistent session Always ----

    @Test
    fun declaredExternalOperationCompleteNeverOffersOrResolvesAlways() {
        val complete = Interaction(
            id = "ix-always-complete", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "calendar_create", summary = "Create the release review event",
            requiresReview = false, alwaysHonored = true, alwaysLabel = "Always allow",
            outboundReviewState = OutboundReviewState.ExternalOperationComplete,
        )
        assertTrue(complete.blocksAlwaysForOutboundReviewState)
        assertFalse(complete.offersAlways)
        val blockedAlways = AnswerBuilder.build(complete, AnswerAction.Always, AnswerDraft(), AnswerContext())
        assertFalse(blockedAlways.allowed)
        assertNull(blockedAlways.resolution)
        val allow = AnswerBuilder.build(complete, AnswerAction.Allow, AnswerDraft(), AnswerContext())
        assertTrue(allow.allowed)
        assertEquals(true, allow.resolution?.allow)
        assertNull(allow.resolution?.always)

        // always_honored absent on Claude's own card and labelled other-agent cards are blocked as well.
        val absentHonored = complete.copy(id = "ix-always-complete-default", alwaysHonored = null, alwaysLabel = null)
        assertFalse(absentHonored.offersAlways)
        assertFalse(AnswerBuilder.build(absentHonored, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
        val labelledOtherAgent = complete.copy(
            id = "ix-always-complete-codex", agent = "codex", alwaysHonored = null, alwaysLabel = "Always allow",
        )
        assertFalse(labelledOtherAgent.offersAlways)
        assertFalse(AnswerBuilder.build(labelledOtherAgent, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
        assertTrue(AnswerBuilder.build(labelledOtherAgent, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
    }

    @Test
    fun otherDeclaredNonMessageStatesAndExplicitJsonNullNeverOfferAlways() {
        val states = listOf(
            OutboundReviewState.ExternalOperationIncomplete,
            OutboundReviewState.OpaqueAgentProxy,
            OutboundReviewState.Unknown,
        )
        for (state in states) {
            val card = Interaction(
                id = "ix-always-${state.wire}", machineId = "m1", sessionId = "s1", kind = "permission",
                toolName = "calendar_create", summary = "Create the release review event",
                requiresReview = false, alwaysHonored = true, alwaysLabel = "Always allow",
                outboundReviewState = state,
            )
            assertTrue("${state.wire} blocks persistent Always", card.blocksAlwaysForOutboundReviewState)
            assertFalse("${state.wire} offersAlways", card.offersAlways)
            assertFalse(
                "${state.wire} Always must fail shut",
                AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed,
            )
        }
        val explicitNull = JsonCodec.decodeFromString<Interaction>(
            """{"id":"ix-always-json-null","machine_id":"m1","session_id":"s1","kind":"permission",
               "tool_name":"calendar_create","summary":"Create the release review event",
               "requires_review":false,"always_honored":true,"always_label":"Always allow",
               "outbound_review_state":null}""",
        )
        assertEquals(OutboundReviewState.Unknown, explicitNull.outboundReviewState)
        assertTrue(explicitNull.blocksAlwaysForOutboundReviewState)
        assertFalse(explicitNull.offersAlways)
        assertFalse(AnswerBuilder.build(explicitNull, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
    }

    @Test
    fun contradictoryCompleteStateWithMessagePreviewStillBlocksAlwaysButAllowsOneShotAllow() {
        val contradictory = Interaction(
            id = "ix-always-contradictory", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "custom_tool", summary = "Send the release note",
            messagePreview = MessagePreview(targetName = "Ops room", body = "Canonical body"),
            alwaysHonored = true, alwaysLabel = "Always allow",
            outboundReviewState = OutboundReviewState.ExternalOperationComplete,
        )
        assertTrue(contradictory.blocksAlwaysForOutboundReviewState)
        assertFalse(contradictory.offersAlways)
        assertFalse(contradictory.blocksFullCardOutboundApproval)
        assertFalse(AnswerBuilder.build(contradictory, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
        val allow = AnswerBuilder.build(contradictory, AnswerAction.Allow, AnswerDraft(), AnswerContext())
        assertTrue(allow.allowed)
        assertEquals(true, allow.resolution?.allow)
        assertNull(allow.resolution?.always)
    }

    @Test
    fun messageStateAndLegacyAbsentStateKeepExistingAlwaysBehavior() {
        val message = Interaction(
            id = "ix-always-message", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "custom_tool", summary = "Send the release note",
            messagePreview = MessagePreview(targetName = "Ops room", body = "Canonical body"),
            alwaysHonored = true, alwaysLabel = "Always allow",
            outboundReviewState = OutboundReviewState.Message,
        )
        assertFalse(message.blocksAlwaysForOutboundReviewState)
        assertTrue(message.offersAlways)
        val always = AnswerBuilder.build(message, AnswerAction.Always, AnswerDraft(), AnswerContext())
        assertTrue(always.allowed)
        assertEquals(true, always.resolution?.always)

        val legacy = Interaction(
            id = "ix-always-legacy", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "Bash", summary = "Run tests", alwaysHonored = true,
        )
        assertNull(legacy.outboundReviewState)
        assertFalse(legacy.blocksAlwaysForOutboundReviewState)
        assertTrue(legacy.offersAlways)
        assertTrue(AnswerBuilder.build(legacy, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
    }
}
