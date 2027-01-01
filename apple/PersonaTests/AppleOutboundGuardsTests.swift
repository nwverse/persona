import Foundation
import Testing
@testable import Persona
import PersonaWire

/// U1 PR 4 Apple slice regression guards: outward quick-approval gate (A1), blank editable / missing outward body
/// (A3), edited outward draft SHA binding (A4), truncation metadata notice (A5), read-only default sender (A6),
/// Inbox folded-draft send routing (A2), and Watch draft send confirmation (A8).
@MainActor
struct AppleOutboundGuardsTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private func decode(_ json: String) throws -> Interaction {
        try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    private func base(_ extra: String = "", tool: String = "message_send") -> String {
        #"{"id":"ix_guard","machine_id":"m","session_id":"s1","kind":"permission","tool_name":"\#(tool)","summary":"Send note""# + extra + "}"
    }

    // MARK: - A1 outward quick-approval gate

    @Test func isOutwardCardMatchesServerPredicates() throws {
        let flagOnly = try decode(#"{"id":"out1","machine_id":"m","session_id":"","kind":"permission","tool_name":"custom","outward_write":true}"#)
        #expect(flagOnly.isOutwardCard)

        let previewOnly = try decode(#"{"id":"out2","machine_id":"m","session_id":"","kind":"permission","tool_name":"custom","message_preview":{}}"#)
        #expect(previewOnly.isOutwardCard)

        let editableOnly = try decode(#"{"id":"out3","machine_id":"m","session_id":"","kind":"permission","tool_name":"custom","editable_text":"  Draft body  "}"#)
        #expect(editableOnly.isOutwardCard)
        #expect(editableOnly.hasEditableText)

        let blankEditable = try decode(#"{"id":"out4","machine_id":"m","session_id":"","kind":"permission","tool_name":"custom","editable_text":"   \n\t"}"#)
        #expect(!blankEditable.isOutwardCard)
        #expect(!blankEditable.hasEditableText)

        for channel in ["message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli"] {
            let ix = try decode(base(tool: channel))
            #expect(ix.isOutwardCard, "channel \(channel) must be outward")
            let upper = try decode(base(tool: "  " + channel.uppercased() + "  "))
            #expect(upper.isOutwardCard, "channel \(channel) must match trimmed and case-insensitively")
        }

        let ordinary = try decode(base(#","outward_write":false"#, tool: "shell"))
        #expect(!ordinary.isOutwardCard)
    }

    @Test func outwardCompletePreviewBlocksEveryQuickApprovalPathButFullCardAllows() throws {
        let ix = try decode(base(#","outward_write":true,"message_preview":{"body":"Full message body."}"#))
        #expect(ix.isOutwardCard)
        #expect(ix.requiresInput)
        #expect(!ix.allowsQuickApproval)
        #expect(ix.outboundMessageReview?.isBlocked == false)

        // Notification button, category, Siri, Watch, Live Activity, urgent call, and compact list card are all off.
        #expect(NotificationActions.category(for: ix) == NotificationActions.inputCategory)
        #expect(!NotificationActions.answerable(ix.id, action: NotificationActions.allow, among: [ix]))
        #expect(NotificationActions.answerable(ix.id, action: NotificationActions.deny, among: [ix]))
        #expect(ApproveFirstIntent.resolution(for: ix) == nil)
        #expect(WatchPermissionPolicy.action(for: ix) == .reviewOnPhone)
        #expect(!WatchPermissionPolicy.canResolve(ix, resolution: Resolution(allow: true)))
        #expect(WatchPermissionPolicy.canResolve(ix, resolution: Resolution(allow: false)))
        #expect(FleetActions.verdict(.allow, ix.id, group: "", occurrence: nil, among: [ix]) == .needsInput)
        #expect(InteractionPreviewCard.permissionPresentation(for: ix) == .openToReview)

        // The complete card still allows once the preview is complete.
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
        let draft = PermissionApprovalDraft(interaction: ix)
        #expect(draft.canAllow)
        #expect(draft.allowResolution(for: ix)?.allow == true)
    }

    @Test func outwardCardWithoutCardFaceBlocksReviewAndQuickAllow() throws {
        let ix = try decode(base(#","outward_write":true"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked)
        #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(ix.requiresInput)
        #expect(!ix.allowsQuickApproval)
        #expect(!NotificationActions.answerable(ix.id, action: NotificationActions.allow, among: [ix]))
        #expect(ApproveFirstIntent.resolution(for: ix) == nil)
        #expect(PermissionApprovalDraft(interaction: ix).canAllow == false)
    }

    @Test func nonMessageOutwardWriteSkipsMessageReviewButStillBlocksQuickAllow() throws {
        let ix = try decode(base(#","outward_write":true"#, tool: "Bash"))
        #expect(ix.isOutwardCard)
        #expect(ix.outboundMessageReview == nil)
        #expect(!ix.hasOutboundMessageMetadata)
        #expect(ix.isNonMessageOutwardWrite)
        #expect(!ix.isExactOwnerProposal)
        #expect(ix.requiresInput)
        #expect(!ix.allowsQuickApproval)
        #expect(!NotificationActions.answerable(ix.id, action: NotificationActions.allow, among: [ix]))
        #expect(ApproveFirstIntent.resolution(for: ix) == nil)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(PermissionApprovalDraft(interaction: ix).canAllow)
    }

    // MARK: - P0-1 connector and degraded gated cards must not open the full-card Allow path

    @Test func connectorAndDegradedGatedCardsBlockFullCardAllowButKeepDeny() throws {
        let cases: [(tool: String, gated: String)] = [
            ("mcp__feishu__send_message", ""),
            ("mcp__other__connector_write", ""),
            ("Bash", #","gated_command":{"risk":"high","line_count":1}"#),
            ("larkcli", #","gated_command":{"risk":"write","line_count":1}"#),
        ]
        for (tool, gated) in cases {
            for requiresReview in [false, true] {
                let flag = requiresReview ? #","requires_review":true"# : ""
                let json = #"{"id":"ix_p0","machine_id":"m","session_id":"s1","kind":"permission","tool_name":"\#(tool)","outward_write":true\#(gated)\#(flag)}"#
                let ix = try decode(json)
                #expect(ix.isOutwardCard, "\(tool) must be an outward card")
                let review = try #require(ix.outboundMessageReview, "\(tool) must produce a body review")
                #expect(review.isBlocked, "\(tool) without a canonical body must block")
                #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)), "\(tool) full-card Allow must be disabled")
                #expect(ix.outboundApprovalAllowed(Resolution(allow: false)), "\(tool) Deny must remain available")
                #expect(!ix.allowsQuickApproval, "\(tool) quick approval must stay withheld")
                #expect(!NotificationActions.answerable(ix.id, action: NotificationActions.allow, among: [ix]))
                #expect(ApproveFirstIntent.resolution(for: ix) == nil)
                #expect(PermissionApprovalDraft(interaction: ix).canAllow == false)
            }
        }
    }

    @Test func gatedCommandSummaryRoundTripsOnInteraction() throws {
        let ix = try decode(#"{"id":"ix_gate","machine_id":"m","session_id":"","kind":"permission","tool_name":"Bash","outward_write":true,"gated_command":{"risk":"read","script":false,"references":["lark-cli auth status"],"line_count":1,"local_files":true}}"#)
        let gate = try #require(ix.gatedCommand)
        #expect(gate.risk == "read")
        #expect(gate.lineCount == 1)
        #expect(gate.references == ["lark-cli auth status"])
        #expect(gate.localFiles == true)

        let encoded = try JSON.encoder.encode(ix)
        let reparsed = try decode(String(decoding: encoded, as: UTF8.self))
        #expect(reparsed.gatedCommand == gate)
    }

    // MARK: - A3 whitespace editable and missing outward body

    @Test func whitespaceOnlyEditableTextFailsClosedForOutwardCards() throws {
        let noPreview = try decode(base(#","editable_text":"  \n  ""#))
        #expect(!noPreview.hasEditableText)
        #expect(noPreview.isOutwardCard)
        let review = try #require(noPreview.outboundMessageReview)
        #expect(review.isBlocked)
        #expect(!noPreview.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(noPreview.requiresInput)
        let draft = PermissionApprovalDraft(interaction: noPreview)
        #expect(!draft.hasEditableText)
        #expect(!draft.canAllow)
        #expect(draft.allowResolution(for: noPreview) == nil)

        // With a complete preview the blank editable draft is ignored and the full card still allows the preview.
        let withPreview = try decode(base(#","editable_text":"   ","message_preview":{"body":"Preview body."}"#))
        #expect(!withPreview.hasEditableText)
        let previewReview = try #require(withPreview.outboundMessageReview)
        #expect(!previewReview.isBlocked)
        #expect(withPreview.outboundApprovalAllowed(Resolution(allow: true)))
        let previewDraft = PermissionApprovalDraft(interaction: withPreview)
        #expect(!previewDraft.hasEditableText)
        #expect(previewDraft.canAllow)
        #expect(previewDraft.allowResolution(for: withPreview)?.editedText == nil)
    }

    @Test func outwardChannelWithoutPreviewAndEditableReturnsBlockedReview() throws {
        for channel in ["message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli"] {
            let ix = try decode(base(tool: channel))
            let review = try #require(ix.outboundMessageReview)
            #expect(review.isBlocked, "\(channel) without preview/editable must block review")
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
            #expect(ix.outboundApprovalAllowed(Resolution(allow: false)))
        }
    }

    // MARK: - A4 edited outward draft SHA binding

    @Test func editedOutwardPreviewCardWithoutVoiceMetadataSendsApprovedTextSHA256() throws {
        let ix = try decode(base(#","message_preview":{"body":"Preview body."},"editable_text":"Original draft""#))
        #expect(ix.draftSHA256 == nil)
        #expect(ix.lintReport == nil)
        var draft = PermissionApprovalDraft(interaction: ix)
        #expect(draft.canAllow)
        #expect(draft.allowResolution(for: ix)?.approvedTextSHA256 == nil)

        draft.editedText = "Changed draft"
        #expect(draft.textChanged)
        let edited = try #require(draft.allowResolution(for: ix))
        #expect(edited.editedText == "Changed draft")
        #expect(edited.approvedTextSHA256 == OutboundDraftHash.sha256Hex("Changed draft"))

        let encoded = try JSONSerialization.jsonObject(with: JSON.encoder.encode(edited)) as? [String: Any]
        #expect(encoded?["approved_text_sha256"] as? String == OutboundDraftHash.sha256Hex("Changed draft"))

        // CRLF line endings hash exactly like the server's LF-normalized digest.
        draft.editedText = "Changed\r\ndraft"
        #expect(draft.allowResolution(for: ix)?.approvedTextSHA256 == OutboundDraftHash.sha256Hex("Changed\ndraft"))
    }

    // MARK: - A5 truncation metadata and notice

    @Test func truncationMetadataIsCarriedIntoReviewAndNotice() throws {
        let truncated = try decode(base(#","message_preview":{"body":"prefix","truncated":true,"truncation_reason":"preview_cap","original_runes":8001}"#))
        let review = try #require(truncated.outboundMessageReview)
        #expect(review.truncated)
        #expect(review.truncationReason == "preview_cap")
        #expect(review.originalRunes == 8001)
        let reasonLabel = String(localized: "message too long for the preview")
        let expected = String(localized: "Part of this message is hidden (\(reasonLabel)). The full text is \(8001) characters.")
        #expect(review.truncationNotice == expected)

        let countOnly = try decode(base(#","message_preview":{"body":"prefix","truncated":true,"original_runes":42}"#))
        let countReview = try #require(countOnly.outboundMessageReview)
        #expect(countReview.truncationNotice == String(localized: "Part of this message is hidden. The full text is \(42) characters."))

        let unknownReason = try decode(base(#","message_preview":{"body":"prefix","truncation_reason":"future_cap"}"#))
        let unknownReview = try #require(unknownReason.outboundMessageReview)
        #expect(unknownReview.truncated)
        #expect(unknownReview.truncationReason == "future_cap")
        #expect(unknownReview.truncationNotice == String(localized: "Part of this message is hidden."))

        let complete = try decode(base(#","message_preview":{"body":"Complete body."}"#))
        #expect(complete.outboundMessageReview?.truncationNotice == nil)
        #expect(complete.outboundMessageReview?.truncationReason == nil)
        #expect(complete.outboundMessageReview?.originalRunes == nil)
    }

    // MARK: - A6 read-only default sender

    @Test func readOnlyDefaultSenderRowWithoutSenderOptions() throws {
        let ix = try decode(base(#","default_sender":"larkcli:bot","message_preview":{"body":"Preview body."}"#))
        #expect(!ix.hasSenderOptions)
        #expect(ix.hasDefaultSender)
        #expect(ix.usesOutboundPermissionForm)

        let selection = OutboundSenderSelectionState(scopeKey: ix.uid, options: [], defaultSender: "larkcli:bot", loading: false)
        #expect(selection.readOnlyDefaultSender == "larkcli:bot")
        #expect(selection.selected == nil)

        let blank = OutboundSenderSelectionState(scopeKey: "x", options: [], defaultSender: "   ", loading: false)
        #expect(blank.readOnlyDefaultSender == nil)

        let withOptions = OutboundSenderSelectionState(
            scopeKey: "y",
            options: [SenderOption(key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot")],
            defaultSender: "larkcli:bot",
            loading: false
        )
        #expect(withOptions.readOnlyDefaultSender == nil)

        let blankJSON = try decode(#"{"id":"ix_blank","machine_id":"m","session_id":"","kind":"permission","tool_name":"custom","default_sender":"  "}"#)
        #expect(!blankJSON.hasDefaultSender)
    }

    // MARK: - A2 Inbox folded draft routing and sender gate

    @Test func inboxFoldedDraftSendRoutesToDraftSheetWithSenderGate() throws {
        let inbox = Self.repoRoot.appending(path: "apple/Persona/Views/Inbox")
        let view = try String(contentsOf: inbox.appending(path: "InboxView.swift"), encoding: .utf8)
        let actions = try String(contentsOf: inbox.appending(path: "InboxActions.swift"), encoding: .utf8)
        let rows = try String(contentsOf: inbox.appending(path: "InboxRowViews.swift"), encoding: .utf8)

        // The list row no longer calls InboxStore.send directly; Send opens the draft sheet for full text and sender pick.
        #expect(view.contains("send: { _ in editingDraft = it }"))
        #expect(!view.contains("store.send(it, text: text"))
        #expect(actions.contains("OutboundSenderPickerView("))
        #expect(actions.contains("InboxDraftSendGate.canSend("))
        #expect(actions.contains(".disabled(!canSend)"))
        #expect(rows.contains("lineLimit(4)"))

        // No sender selected with options present cannot send; an explicit available choice unlocks Send.
        var selection = OutboundSenderSelectionState(
            scopeKey: "inbox",
            options: [SenderOption(key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot", chatScope: "group")],
            defaultSender: nil,
            loading: false
        )
        #expect(!selection.canSend)
        #expect(!InboxDraftSendGate.canSend(text: "Full reply", hasKeptChanges: false, eligibleSenders: true,
                                           senderCanSend: selection.canSend, loading: false))
        selection.select("larkcli:bot")
        #expect(selection.canSend)
        #expect(InboxDraftSendGate.canSend(text: "Full reply", hasKeptChanges: false, eligibleSenders: true,
                                          senderCanSend: selection.canSend, loading: false))
        #expect(!InboxDraftSendGate.canSend(text: "Full reply", hasKeptChanges: false, eligibleSenders: true,
                                           senderCanSend: true, loading: true))
        #expect(!InboxDraftSendGate.canSend(text: "   ", hasKeptChanges: false, eligibleSenders: false,
                                           senderCanSend: true, loading: false))
        #expect(InboxDraftSendGate.canSend(text: "", hasKeptChanges: true, eligibleSenders: false,
                                          senderCanSend: true, loading: false))
    }

    // MARK: - A8 Watch draft send confirmation

    @Test func watchDraftSendRequiresExplicitFullTextConfirmation() throws {
        #expect(WatchInboxText.sendTapped(from: .review) == .confirming)
        #expect(WatchInboxText.sendTapped(from: .confirming) == .sending)
        #expect(WatchInboxText.sendTapped(from: .sending) == .sending)
        #expect(WatchInboxText.canSend("Reply", phase: .review))
        #expect(WatchInboxText.canSend("Reply", phase: .confirming))
        #expect(!WatchInboxText.canSend("Reply", phase: .sending))
        #expect(!WatchInboxText.canSend("", phase: .review))
        #expect(!WatchInboxText.canSend("  \n\t", phase: .confirming))

        let watch = try String(contentsOf: Self.repoRoot.appending(path: "apple/PersonaWatch/PersonaWatchApp.swift"), encoding: .utf8)
        #expect(watch.contains("watch.inbox.draft.fullText"))
        #expect(watch.contains("watch.inbox.draft.confirmSend"))
        #expect(watch.contains("Review the full reply before sending"))
    }

    @Test func watchDraftBlankIsDisabledAndPhaseResetsOnItemOrDraftChange() throws {
        #expect(!WatchInboxText.canSend("   ", phase: .review))
        #expect(!WatchInboxText.canSend("\n", phase: .confirming))

        let watch = try String(contentsOf: Self.repoRoot.appending(path: "apple/PersonaWatch/PersonaWatchApp.swift"), encoding: .utf8)
        #expect(watch.contains(".disabled(!draftCanSend)"))
        #expect(watch.contains("guard let draft, WatchInboxText.canSend(draft, phase: sendPhase) else { return }"))
        #expect(watch.contains(".onChange(of: item.key) { _, _ in sendPhase = .review }"))
        #expect(watch.contains(".onChange(of: draft) { _, _ in sendPhase = .review }"))
    }
}
