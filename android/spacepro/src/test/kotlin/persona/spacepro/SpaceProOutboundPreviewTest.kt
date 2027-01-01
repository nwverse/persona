package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.GatedCommandSummary
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.contracts.OutboundReviewState
import persona.core.contracts.SenderOption
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundChannels
import persona.core.domain.answer.blocksAlwaysForOutboundReviewState
import persona.core.domain.answer.offersAlways
import persona.core.domain.answer.outboundPreviewSummary
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.SpatialPermissionControls
import persona.spacepro.ui.SpatialWindowTheme
import persona.spacepro.ui.isL2Interaction
import persona.spacepro.ui.isResidentPopupApprovable
import persona.spacepro.ui.spatialOutboundAllowGate

/** P0-02/P0-04 SpacePro outward preview: canonical preview rendering, read-only editable body and full-preview Allow gate. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w420dp-h700dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProOutboundPreviewTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    private val longBody = (1..8).joinToString("\n") { "Spatial message line $it" }
    private val singleParagraphBody = (1..80).joinToString(" ") { "Spatialwrap$it" }
    // (a) Long, complete preview: folded until explicitly expanded.
    private val outwardCard = Interaction(
        id = "spatial-outward",
        machineId = "hub",
        sessionId = "session",
        kind = "permission",
        toolName = "lark_send",
        outwardWrite = true,
        messagePreview = MessagePreview(targetName = "Team room", body = longBody),
    )
    // (b)/(c) Server-truncated preview: blocked unless a non-blank editable draft replaces the body.
    private val truncatedCard = outwardCard.copy(
        id = "spatial-truncated",
        messagePreview = MessagePreview(
            targetName = "Team room",
            body = longBody,
            truncated = true,
            truncationReason = "preview_cap",
            originalRunes = 900,
        ),
    )

    // Manager-owned complete external operation: no canonical message preview, non-blank summary, never Always.
    private val externalCompleteCard = Interaction(
        id = "spatial-external-complete",
        machineId = "hub",
        sessionId = "session",
        kind = "permission",
        toolName = "calendar_create",
        summary = "Create the release review event",
        requiresReview = false,
        alwaysHonored = false,
        outboundReviewState = OutboundReviewState.ExternalOperationComplete,
    )

    @Test
    fun outwardGateRequiresCanonicalBodyAndExplicitExpand() {
        // (a) long untruncated preview: folded blocks, explicit expand opens the gate.
        assertFalse(spatialOutboundAllowGate(outwardCard, previewExpanded = false))
        assertTrue(spatialOutboundAllowGate(outwardCard, previewExpanded = true))
        // Missing preview without editable text fails closed.
        val missing = outwardCard.copy(messagePreview = null)
        assertFalse(spatialOutboundAllowGate(missing, previewExpanded = true))
        // Editable text alone is a canonical readable body (shown read-only by default).
        val editable = outwardCard.copy(messagePreview = null, editableText = "Draft body")
        assertTrue(spatialOutboundAllowGate(editable, previewExpanded = false))
        // (b) truncated non-editable preview stays blocked before and after expand.
        assertFalse(spatialOutboundAllowGate(truncatedCard, previewExpanded = false))
        assertFalse(spatialOutboundAllowGate(truncatedCard, previewExpanded = true))
        assertFalse(spatialOutboundAllowGate(truncatedCard.copy(editableText = "   "), previewExpanded = true))
        // (c) truncated preview with a non-blank editable draft approves with the draft once un-folded.
        val truncatedEditable = truncatedCard.copy(editableText = "Complete editable draft")
        assertTrue(spatialOutboundAllowGate(truncatedEditable, previewExpanded = false))
        assertFalse(spatialOutboundAllowGate(truncatedEditable.copy(editableText = longBody), previewExpanded = false))
        assertTrue(spatialOutboundAllowGate(truncatedEditable.copy(editableText = longBody), previewExpanded = true))
    }

    @Test
    fun collapsedOutwardPreviewDisablesAllowUntilExpanded() {
        val resolved = mutableListOf<AnswerAction>()
        val state = persona.spacepro.state.SpatialUiState(pendingInteractions = listOf(outwardCard))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(state)
            persona.spacepro.ui.PendingApprovalList(
                state = state,
                drafts = drafts,
                interactions = listOf(outwardCard),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(outwardCard),
                onMarkPlanRead = {},
                onResolve = { _, action, _ -> resolved += action },
            )
        }
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-preview").assertExists()
        // (a) M9: the outward full-preview gate keeps Allow disabled while the complete body is folded.
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        assertTrue(resolved.isEmpty())
    }

    @Test
    fun truncatedNonEditablePreviewShowsNoticeAndStaysBlockedAfterExpand() {
        val resolved = mutableListOf<AnswerAction>()
        val state = persona.spacepro.state.SpatialUiState(pendingInteractions = listOf(truncatedCard))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(state)
            persona.spacepro.ui.PendingApprovalList(
                state = state,
                drafts = drafts,
                interactions = listOf(truncatedCard),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(truncatedCard),
                onMarkPlanRead = {},
                onResolve = { _, action, _ -> resolved += action },
            )
        }
        rule.waitForIdle()
        // (b) The truncation notice is explicit before and after expand, and Allow never opens.
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertExists()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertExists()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        assertTrue(resolved.isEmpty())
    }

    @Test
    fun truncatedPreviewWithNonBlankEditableDraftShowsNoticeAndAllows() {
        val resolved = mutableListOf<AnswerAction>()
        val card = truncatedCard.copy(editableText = "Complete editable draft")
        val state = persona.spacepro.state.SpatialUiState(pendingInteractions = listOf(card))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(state)
            persona.spacepro.ui.PendingApprovalList(
                state = state,
                drafts = drafts,
                interactions = listOf(card),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(card),
                onMarkPlanRead = {},
                onResolve = { _, action, _ -> resolved += action },
            )
        }
        rule.waitForIdle()
        // (c) The notice stays visible beside the editable draft, the draft renders once, and Allow is available.
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertExists()
        rule.onAllNodesWithTag("spacepro-outbound-body").assertCountEquals(1)
        rule.onNodeWithTag("spacepro-outbound-body").assertTextContains("Complete editable draft", substring = true)
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        assertTrue(resolved.isEmpty())
    }

    @Test
    fun editableBodyIsReadableBeforeTappingEdit() {
        val editable = outwardCard.copy(messagePreview = null, editableText = "Draft body shown read-only")
        rule.setContent {
            Column {
                SpatialPermissionControls(
                    interaction = editable,
                    isPrimaryCard = true,
                    onResolve = { _, _ -> },
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-editable-body").assertExists()
        rule.onNodeWithTag("spacepro-permission-edit-toggle").assertExists()
    }

    private fun setApproval(
        interaction: Interaction,
        resolved: MutableList<AnswerAction> = mutableListOf(),
    ) {
        val state = persona.spacepro.state.SpatialUiState(pendingInteractions = listOf(interaction))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(state)
            persona.spacepro.ui.PendingApprovalList(
                state = state,
                drafts = drafts,
                interactions = listOf(interaction),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(interaction),
                onMarkPlanRead = {},
                onResolve = { _, action, _ -> resolved += action },
            )
        }
    }

    @Test
    fun singleParagraphOverflowGateBlocksAllowUntilExpanded() {
        val single = outwardCard.copy(
            messagePreview = MessagePreview(targetName = "Team room", body = singleParagraphBody),
        )
        assertEquals(1, single.outboundPreviewSummary().bodyLines)
        assertFalse(spatialOutboundAllowGate(single, previewExpanded = false, previewOverflows = true))
        assertTrue(spatialOutboundAllowGate(single, previewExpanded = true, previewOverflows = true))
        assertTrue(spatialOutboundAllowGate(single, previewExpanded = false, previewOverflows = false))
        assertFalse(spatialOutboundAllowGate(outwardCard, previewExpanded = false, previewOverflows = false))
    }

    @Test
    fun singleParagraphVisualOverflowShowsExpandAndBlocksAllowUntilExpanded() {
        val single = outwardCard.copy(
            messagePreview = MessagePreview(targetName = "Team room", body = singleParagraphBody),
        )
        assertEquals("single paragraph has one explicit line", 1, single.outboundPreviewSummary().bodyLines)
        val resolved = mutableListOf<AnswerAction>()
        setApproval(single, resolved)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-body").assertExists()
        // bodyLines == 1 is not folded by line count; the visual overflow keeps Allow disabled until expand.
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists()
        assertTrue(resolved.isEmpty())
    }

    @Test
    fun foldedPreviewBlocksAllowAndAlwaysUntilExpanded() {
        val card = outwardCard.copy(alwaysHonored = true)
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsEnabled()
    }

    @Test
    fun collapseAfterExpandRelocksAllowAndAlways() {
        val card = outwardCard.copy(alwaysHonored = true)
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsNotEnabled()
    }

    @Test
    fun singleParagraphOverflowBlocksAllowAndAlwaysUntilExpanded() {
        val card = outwardCard.copy(
            alwaysHonored = true,
            messagePreview = MessagePreview(targetName = "Team room", body = singleParagraphBody),
        )
        assertEquals(1, card.outboundPreviewSummary().bodyLines)
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onNodeWithTag("spacepro-permission-always").assertIsEnabled()
    }

    @Test
    fun subjectIsShownWhenPresent() {
        val card = outwardCard.copy(
            messagePreview = outwardCard.messagePreview!!.copy(subject = "Release plan"),
        )
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-subject").assertExists()
            .assertTextContains("Release plan", substring = true)
    }

    @Test
    fun subjectIsOmittedWhenBlank() {
        val card = outwardCard.copy(
            messagePreview = outwardCard.messagePreview!!.copy(subject = "   "),
        )
        setApproval(card)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-subject").assertDoesNotExist()
    }

    @Test
    fun previewAndEditableTextRenderTheFullBodyOnceKeepingMetadataEditorAndAllowGate() {
        val editable = (1..8).joinToString("\n") { "Spatial editable line $it" }
        val card = outwardCard.copy(
            editableText = editable,
            messagePreview = MessagePreview(
                targetName = "Team room",
                subject = "Release plan",
                mentions = listOf("Alice"),
                senderLabel = "Persona Bot",
                attachments = listOf("report.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Quoted original"),
                body = "Spatial preview body",
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 900,
            ),
        )
        setApproval(card)
        rule.waitForIdle()
        // Metadata stays visible.
        rule.onNodeWithTag("spacepro-outbound-target").assertExists()
        rule.onNodeWithTag("spacepro-outbound-subject").assertExists()
            .assertTextContains("Release plan", substring = true)
        rule.onNodeWithTag("spacepro-outbound-mentions").assertExists()
        rule.onNodeWithTag("spacepro-outbound-sender").assertExists()
        rule.onNodeWithTag("spacepro-outbound-attachments").assertExists()
        rule.onNodeWithTag("spacepro-outbound-reply").assertExists()
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertExists()
        // The body renders once, in SpatialOutboundPreview; the editable section keeps only its Edit text control.
        rule.onAllNodesWithTag("spacepro-outbound-body").assertCountEquals(1)
        rule.onNodeWithTag("spacepro-outbound-body").assertTextContains(editable, substring = true)
        rule.onAllNodesWithTag("spacepro-permission-editable-body").assertCountEquals(0)
        rule.onAllNodesWithText(editable, useUnmergedTree = true).assertCountEquals(1)
        // Expand gate still blocks Allow until the full editable body is shown.
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        // Editing still opens the full editable text input.
        rule.onNodeWithTag("spacepro-permission-edit-toggle").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-edit-input").assertExists()
    }

    @Test
    fun truncationNoticeLocalizesAllFourReasonsWithoutRawEnumCodes() {
        val expected = linkedMapOf(
            "transport_cap" to "cut for transport",
            "preview_cap" to "message too long for the preview",
            "summary_cap" to "message too long for the summary",
            "card_cap" to "message too long for the card",
        )
        val base = Interaction(
            id = "spatial-truncation-reasons", machineId = "hub", sessionId = "session", kind = "permission",
            toolName = "lark_send", outwardWrite = true,
            messagePreview = MessagePreview(
                targetName = "Team room",
                body = "Truncated prefix",
                truncated = true,
                truncationReason = expected.keys.first(),
                originalRunes = 4321,
            ),
        )
        var card by mutableStateOf(base)
        var uiState by mutableStateOf(SpatialUiState(pendingInteractions = listOf(base)))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(uiState)
            persona.spacepro.ui.PendingApprovalList(
                state = uiState,
                drafts = drafts,
                interactions = listOf(card),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(card),
                onMarkPlanRead = {},
                onResolve = { _, _, _ -> },
            )
        }
        rule.waitForIdle()
        fun noticeText(): String = rule.onNodeWithTag("spacepro-outbound-truncation-notice")
            .fetchSemanticsNode().config[SemanticsProperties.Text].joinToString("\n") { it.text }
        for ((reason, label) in expected) {
            val next = base.copy(messagePreview = base.messagePreview!!.copy(truncationReason = reason))
            rule.runOnIdle {
                card = next
                uiState = SpatialUiState(pendingInteractions = listOf(next))
            }
            rule.waitForIdle()
            rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertTextContains(label, substring = true)
            rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertTextContains("4321", substring = true)
            val rendered = noticeText()
            assertFalse("raw reason $reason leaked: $rendered", rendered.contains(reason))
            assertFalse("raw reason suffix leaked: $rendered", rendered.contains("_cap"))
        }
        val unknown = base.copy(
            messagePreview = base.messagePreview!!.copy(truncationReason = "legacy_raw_reason", originalRunes = 99),
        )
        rule.runOnIdle {
            card = unknown
            uiState = SpatialUiState(pendingInteractions = listOf(unknown))
        }
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertTextContains("99", substring = true)
        assertFalse(noticeText().contains("legacy_raw_reason"))
    }

    // ---- Wave U1 R2: declared outbound_review_state parity with the shared full-card approval floor ----

    @Test
    fun externalOperationCompleteAllowsSpaceProFullCardButKeepsQuickAndVoiceGatesClosed() {
        assertTrue(spatialOutboundAllowGate(externalCompleteCard, previewExpanded = false))
        assertTrue(spatialOutboundAllowGate(externalCompleteCard, previewExpanded = true, previewOverflows = true))
        assertFalse(externalCompleteCard.offersAlways)
        assertTrue(AnswerBuilder.build(externalCompleteCard, AnswerAction.Allow, AnswerDraft()).allowed)
        // SpacePro resident popup: one-tap approval stays closed and voice approval requires a pinch (L2).
        assertFalse(isResidentPopupApprovable(externalCompleteCard))
        assertTrue(isL2Interaction(externalCompleteCard))

        val resolved = mutableListOf<AnswerAction>()
        setApproval(externalCompleteCard, resolved)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onAllNodesWithTag("spacepro-permission-always").assertCountEquals(0)
        rule.onNodeWithTag("spacepro-permission-allow").performClick()
        rule.waitForIdle()
        assertEquals(listOf(AnswerAction.Allow), resolved)
    }

    @Test
    fun externalOperationCompleteNeverOffersPersistentAlwaysInSpacePro() {
        val card = externalCompleteCard.copy(
            id = "spatial-external-complete-always",
            sessionId = "s1",
            alwaysHonored = true,
            alwaysLabel = "Always allow",
        )
        assertTrue(card.blocksAlwaysForOutboundReviewState)
        assertFalse(card.offersAlways)
        assertTrue(spatialOutboundAllowGate(card, previewExpanded = false))
        assertFalse(isResidentPopupApprovable(card))
        assertTrue(isL2Interaction(card))
        assertFalse(AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft()).allowed)
        assertTrue(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft()).allowed)

        val resolved = mutableListOf<AnswerAction>()
        setApproval(card, resolved)
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        rule.onAllNodesWithTag("spacepro-permission-always").assertCountEquals(0)
        rule.onNodeWithTag("spacepro-permission-allow").performClick()
        rule.waitForIdle()
        assertEquals(listOf(AnswerAction.Allow), resolved)
    }

    @Test
    fun externalOperationCompleteWithBlankSummaryFailsClosedInSpacePro() {
        for (summary in listOf(null, "", "   ", "\t\n")) {
            val card = externalCompleteCard.copy(id = "spatial-complete-blank-$summary", summary = summary)
            assertFalse("summary=$summary must fail shut", spatialOutboundAllowGate(card, previewExpanded = true))
            assertFalse("summary=$summary stays out of one-tap", isResidentPopupApprovable(card))
            assertTrue("summary=$summary stays L2", isL2Interaction(card))
        }
    }

    @Test
    fun otherDeclaredStatesAndBodylessMessageFailClosedInSpacePro() {
        val states = listOf(
            OutboundReviewState.ExternalOperationIncomplete,
            OutboundReviewState.OpaqueAgentProxy,
            OutboundReviewState.Unknown,
            OutboundReviewState.Message,
        )
        for (state in states) {
            val card = externalCompleteCard.copy(
                id = "spatial-state-${state.wire}",
                summary = "Create the release review event",
                outboundReviewState = state,
            )
            assertFalse("${state.wire} must fail shut", spatialOutboundAllowGate(card, previewExpanded = true))
            assertFalse("${state.wire} stays out of one-tap", isResidentPopupApprovable(card))
            assertTrue("${state.wire} stays L2", isL2Interaction(card))
        }
        // Bodyless canonical preview declaring message is still a message card without a body.
        val bodylessPreview = externalCompleteCard.copy(
            id = "spatial-state-message-preview-bodyless",
            messagePreview = MessagePreview(targetName = "Team room"),
        )
        assertFalse(spatialOutboundAllowGate(bodylessPreview, previewExpanded = true))
    }

    @Test
    fun rule1MessageIndicatorsOverrideExternalOperationCompleteInSpacePro() {
        for (channel in OutboundChannels) {
            val card = externalCompleteCard.copy(
                id = "spatial-rule1-channel-$channel",
                toolName = channel,
                outboundReviewState = OutboundReviewState.ExternalOperationComplete,
            )
            assertFalse("channel $channel must fail shut without a body", spatialOutboundAllowGate(card, previewExpanded = true))
            assertFalse("channel $channel stays out of one-tap", isResidentPopupApprovable(card))
            assertTrue("channel $channel stays L2", isL2Interaction(card))
        }
        val gated = externalCompleteCard.copy(
            id = "spatial-rule1-gated",
            toolName = "shell_exec",
            outwardWrite = true,
            gatedCommand = GatedCommandSummary(risk = "write", script = true, lineCount = 2),
            outboundReviewState = OutboundReviewState.ExternalOperationComplete,
        )
        assertFalse(spatialOutboundAllowGate(gated, previewExpanded = true))
        val bodylessPreview = externalCompleteCard.copy(
            id = "spatial-rule1-preview",
            messagePreview = MessagePreview(targetName = "Team room"),
            outboundReviewState = OutboundReviewState.ExternalOperationComplete,
        )
        assertFalse(spatialOutboundAllowGate(bodylessPreview, previewExpanded = true))
        val metadata = listOf(
            "editable_text_empty" to externalCompleteCard.copy(id = "spatial-rule1-editable-empty", editableText = ""),
            "sender_options" to externalCompleteCard.copy(
                id = "spatial-rule1-senders",
                senderOptions = listOf(SenderOption(key = "bot:1", label = "Persona Bot", identity = "bot")),
            ),
            "default_sender" to externalCompleteCard.copy(id = "spatial-rule1-default", defaultSender = "bot:1"),
            "draft_sha256" to externalCompleteCard.copy(id = "spatial-rule1-draft", draftSha256 = "0123456789abcdef"),
        )
        for ((label, card) in metadata) {
            assertFalse("$label must fail shut without a canonical body", spatialOutboundAllowGate(card, previewExpanded = true))
        }
    }

    @Test
    fun legacyAbsentStateOutwardCardsWithoutBodyStillFailClosedInSpacePro() {
        val legacyChannel = outwardCard.copy(id = "spatial-legacy-channel", messagePreview = null)
        val legacyOutwardFlag = Interaction(
            id = "spatial-legacy-outward-flag", machineId = "hub", sessionId = "session", kind = "permission",
            toolName = "custom_tool", outwardWrite = true,
        )
        val legacyDecisionClass = Interaction(
            id = "spatial-legacy-decision", machineId = "hub", sessionId = "session", kind = "permission",
            toolName = "custom_tool", decisionClass = "outward",
        )
        for (card in listOf(legacyChannel, legacyOutwardFlag, legacyDecisionClass)) {
            assertFalse(card.id, spatialOutboundAllowGate(card, previewExpanded = true))
            assertFalse(card.id, isResidentPopupApprovable(card))
        }
        val ordinary = Interaction(
            id = "spatial-legacy-ordinary", machineId = "hub", sessionId = "session", kind = "permission",
            toolName = "Bash", summary = "Run tests",
        )
        assertTrue(spatialOutboundAllowGate(ordinary, previewExpanded = false))
    }

    @Test
    fun declaredStateTruncatedAndFoldedPreviewsKeepBlockingUntilExpandOrEditableReplacement() {
        val declaredFold = externalCompleteCard.copy(
            id = "spatial-complete-folded",
            messagePreview = MessagePreview(targetName = "Team room", body = longBody),
        )
        assertFalse(spatialOutboundAllowGate(declaredFold, previewExpanded = false))
        assertTrue(spatialOutboundAllowGate(declaredFold, previewExpanded = true))
        assertFalse(spatialOutboundAllowGate(declaredFold, previewExpanded = false, previewOverflows = true))
        assertTrue(spatialOutboundAllowGate(declaredFold, previewExpanded = true, previewOverflows = true))

        val declaredTruncated = declaredFold.copy(
            id = "spatial-complete-truncated",
            messagePreview = MessagePreview(
                targetName = "Team room",
                body = longBody,
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 900,
            ),
        )
        assertFalse(spatialOutboundAllowGate(declaredTruncated, previewExpanded = false))
        assertFalse(spatialOutboundAllowGate(declaredTruncated, previewExpanded = true))
        assertFalse(spatialOutboundAllowGate(declaredTruncated.copy(editableText = "   "), previewExpanded = true))
        val editableReplacement = declaredTruncated.copy(editableText = "Complete editable draft")
        assertTrue(spatialOutboundAllowGate(editableReplacement, previewExpanded = false))
        assertFalse(spatialOutboundAllowGate(editableReplacement.copy(editableText = longBody), previewExpanded = false))
        assertTrue(spatialOutboundAllowGate(editableReplacement.copy(editableText = longBody), previewExpanded = true))
    }
}
