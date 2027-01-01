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
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.outboundPreviewSummary
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.SpatialPermissionControls
import persona.spacepro.ui.SpatialWindowTheme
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
}
