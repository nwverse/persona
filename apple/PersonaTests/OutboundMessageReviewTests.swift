import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Body-completeness rule for outward approval cards.
/// Every case is decoded from the real wire shape so the test fails if the hub fields stop being consumed.
@MainActor
struct OutboundMessageReviewTests {
    private func interaction(_ extra: String = "") throws -> Interaction {
        let json = #"{"id":"ix_outbound","machine_id":"m","session_id":"","kind":"permission","tool_name":"message_send","summary":"Send note to Ops","outward_write":true"# + extra + "}"
        return try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    private func preview(_ fields: String) -> String {
        // Callers historically include the object's closing brace; tolerate it so the wrapper adds exactly one.
        let inner = fields.hasSuffix("}") ? String(fields.dropLast()) : fields
        return #","message_preview":{"# + inner + "}"
    }

    @Test func decodesPreviewAndOutwardFlagAndReencodesThem() throws {
        let ix = try interaction(preview(#""channel":"mail_send","subject":"Hello","body":"Line one\n\nLine three","attachments":["a.pdf"],"truncated":true,"truncation_reason":"preview_cap","original_runes":8001}"#))
        #expect(ix.outwardWrite == true)
        #expect(ix.messagePreview?.channel == "mail_send")
        #expect(ix.messagePreview?.subject == "Hello")
        #expect(ix.messagePreview?.attachments == ["a.pdf"])
        #expect(ix.messagePreview?.truncated == true)
        #expect(ix.messagePreview?.originalRunes == 8001)

        let encoded = try JSON.encoder.encode(ix)
        let reparsed = try JSON.decoder.decode(Interaction.self, from: encoded)
        #expect(reparsed.messagePreview == ix.messagePreview)
        #expect(reparsed.outwardWrite == true)
    }

    @Test func decodesRecipientMentionsAndReplyMetadata() throws {
        let ix = try interaction(preview(#""target_name":"Ops room","target_id":"oc_1","mentions":["@all","Alex","@Sam"],"reply_preview":"Alex: see below"}"#))
        #expect(ix.messagePreview?.targetDisplay == "Ops room")
        #expect(ix.messagePreview?.visibleMentions == ["all", "Alex", "Sam"])
        #expect(ix.messagePreview?.replyDisplay == "Alex: see below")

        let idOnly = try interaction(preview(#""target_id":"oc_2","mentions":["@"]}"#))
        #expect(idOnly.messagePreview?.targetDisplay == "oc_2")
        #expect(idOnly.messagePreview?.visibleMentions.isEmpty == true)
    }

    @Test func blockedReviewAndOutwardCardsRequireInputWithoutRequiresReviewFlag() throws {
        let truncated = try interaction(preview(#""body":"prefix","truncated":true}"#))
        #expect(truncated.requiresFullCardReview == false)
        #expect(truncated.outboundMessageReview?.isBlocked == true)
        #expect(truncated.requiresInput == true)

        // A complete outward preview never quick-approves from a faceless or compact surface, while its full card
        // still allows (U1 A1).
        let complete = try interaction(preview(#""body":"Full message.""#))
        #expect(complete.isOutwardCard)
        #expect(complete.allowsQuickApproval == false)
        #expect(complete.requiresInput == true)
        #expect(complete.outboundMessageReview?.isBlocked == false)
        #expect(complete.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func fullMultiParagraphBodyIsTheDisplayedBodyAndCanAllow() throws {
        let body = "First paragraph.\n\nSecond paragraph.\n\nLast paragraph marker ZEBRA."
        let ix = try interaction(preview(#""body":"\#(body.replacingOccurrences(of: "\n", with: "\\n"))""#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.blockReason == nil)
        #expect(review.isBlocked == false)
        #expect(review.body == body)
        #expect(review.body?.contains("Last paragraph marker ZEBRA.") == true)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func truncatedPreviewWithoutEditableDraftBlocksEvenWithAttachments() throws {
        let ix = try interaction(preview(#""body":"prefix","truncated":true,"truncation_reason":"preview_cap","attachments":["a.pdf"]}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.truncated == true)
        #expect(review.isBlocked == true)
        #expect(review.attachments == ["a.pdf"])
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)) == false)
        // Deny and clarification are never blocked.
        #expect(ix.outboundApprovalAllowed(Resolution(allow: false)) == true)
    }

    @Test func truncatedPreviewWithoutOriginalLengthStillBlocks() throws {
        let ix = try interaction(preview(#""body":"prefix","truncated":true}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == true)
        #expect(review.blockReason?.isEmpty == false)
    }

    @Test func completeAttachmentOnlyPreviewCanAllowAndKeepsEveryAttachmentName() throws {
        let ix = try interaction(preview(#""attachments":["quarterly-report.pdf","budget.xlsx"]}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        #expect(review.textless == true)
        #expect(review.body == nil)
        #expect(review.subject == nil)
        #expect(review.attachments == ["quarterly-report.pdf", "budget.xlsx"])
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func completeSubjectOnlyPreviewCanAllowAndShowsSubject() throws {
        let ix = try interaction(preview(#""subject":"Weekly digest","body":""}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        #expect(review.textless == true)
        #expect(review.subject == "Weekly digest")
        #expect(review.attachments.isEmpty)
    }

    @Test func whitespaceOnlySubjectCountsAsMissing() throws {
        let ix = try interaction(preview("\"subject\":\"   \",\"body\":\"\""))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.subject == nil)
        #expect(review.isBlocked == true)
    }

    @Test func duplicateAttachmentNamesArePreserved() throws {
        let ix = try interaction(preview(#""attachments":["report.pdf","report.pdf"]}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.attachments == ["report.pdf", "report.pdf"])
        #expect(review.isBlocked == false)
    }

    @Test func completeEmptyPreviewWithoutSubjectAttachmentsOrDraftBlocksAsMissing() throws {
        let ix = try interaction(preview(#""body":""}"#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == true)
        #expect(review.blockReason?.isEmpty == false)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true, always: true)) == false)
    }

    @Test func previewLessOutwardCardReturnsBlockedReview() throws {
        // Outward cards without a canonical preview or non-blank editable draft have no body to review: never fail open.
        let ix = try interaction(#","tool_name":"larkcli","summary":"lark-cli im message create --file report.pdf""#)
        #expect(ix.isOutwardCard)
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == true)
        #expect(review.blockReason?.isEmpty == false)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)) == false)
        #expect(ix.requiresInput == true)
        #expect(ix.allowsQuickApproval == false)
    }

    @Test func nonMessageOutwardWriteIsNotBlockedByMessageReview() throws {
        let json = #"{"id":"ix_flagged_command","machine_id":"m","session_id":"","kind":"permission","tool_name":"Bash","outward_write":true,"summary":"Run command"}"#
        let ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        #expect(ix.isOutwardCard)
        #expect(!ix.hasOutboundMessageMetadata)
        #expect(ix.isNonMessageOutwardWrite)
        #expect(ix.outboundMessageReview == nil)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(ix.requiresInput)
        #expect(!ix.allowsQuickApproval)
    }

    @Test func exactOwnerProposalWithoutPreviewSkipsMissingBodyBlock() throws {
        let exact = try interaction(#","owner_proposal":true,"approval_batch_id":"batch-1""#)
        #expect(exact.isExactOwnerProposal)
        #expect(exact.outboundMessageReview == nil)
        #expect(exact.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(exact.requiresInput)
        #expect(!exact.allowsQuickApproval)

        let channelOnly = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_owner_channel","machine_id":"m","session_id":"","kind":"permission","tool_name":"message_send","owner_proposal":true,"approval_batch_id":" batch-1 ","summary":"Send"}"#.utf8
        ))
        #expect(channelOnly.isOutwardCard)
        #expect(channelOnly.isExactOwnerProposal)
        #expect(channelOnly.outboundMessageReview == nil)

        for (extra, label) in [
            (#","owner_proposal":true"#, "missing batch id"),
            (#","owner_proposal":true,"approval_batch_id":"   ""#, "blank batch id"),
            (#","owner_proposal":false,"approval_batch_id":"batch-1""#, "not an owner proposal"),
        ] {
            let ix = try interaction(extra)
            #expect(!ix.isExactOwnerProposal, "\(label) must not be an exact owner proposal")
            let review = try #require(ix.outboundMessageReview, "\(label) must remain blocked")
            #expect(review.isBlocked, "\(label) must remain blocked")
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }
    }

    @Test func previewLessOutwardChannelsWithBlankEditableDraftStayBlocked() throws {
        for channel in Interaction.outwardMessageChannels.sorted() {
            let json = #"{"id":"ix_blank","machine_id":"m","session_id":"","kind":"permission","tool_name":"\#(channel)","editable_text":" \n\t "}"#
            let ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
            #expect(!ix.hasEditableText)
            #expect(ix.isOutwardCard)
            #expect(ix.hasOutboundMessageMetadata)
            #expect(ix.outboundMessageReview?.isBlocked == true, "\(channel) blank editable draft must stay fail-closed")
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }

        let flaggedBlank = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_blank_flagged","machine_id":"m","session_id":"","kind":"permission","tool_name":"Bash","outward_write":true,"editable_text":"   ","summary":"Run"}"#.utf8
        ))
        #expect(flaggedBlank.hasOutboundMessageMetadata)
        #expect(!flaggedBlank.isNonMessageOutwardWrite)
        #expect(flaggedBlank.outboundMessageReview?.isBlocked == true)
        #expect(!flaggedBlank.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func decisionClassAloneDoesNotTriggerTheBodyGate() throws {
        let json = #"{"id":"ix_decision","machine_id":"m","session_id":"","kind":"permission","tool_name":"shell","decision_class":"outward","summary":"ordinary extension write"}"#
        let ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        #expect(!ix.isOutwardCard)
        #expect(ix.outboundMessageReview == nil)
        #expect(ix.allowsQuickApproval)
    }

    // MARK: - P0-1 connector and degraded gated cards default fail-closed

    private func p0Interaction(_ tool: String?, extra: String = "") throws -> Interaction {
        var toolField = ""
        if let tool {
            toolField = #","tool_name":"\#(tool)""#
        }
        let json = #"{"id":"ix_p0","machine_id":"m","session_id":"","kind":"permission"\#(toolField),"outward_write":true\#(extra)}"#
        return try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    @Test func genericOutboundMcpConnectorWithoutBodyBlocksFullCardAllow() throws {
        for requiresReview in [false, true] {
            let flag = requiresReview ? #","requires_review":true"# : ""
            let ix = try p0Interaction("mcp__feishu__send_message", extra: flag)
            #expect(ix.isOutwardCard)
            #expect(!ix.hasOutboundMessageMetadata)
            #expect(ix.gatedCommand == nil)
            let review = try #require(ix.outboundMessageReview, "connector card without a body must be reviewed")
            #expect(review.isBlocked)
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
            #expect(ix.outboundApprovalAllowed(Resolution(allow: false)))
            #expect(ix.requiresInput)
            #expect(!ix.allowsQuickApproval)
        }
    }

    @Test func degradedGatedLarkSendBlocksAndDecodesGateSummary() throws {
        for tool in ["Bash", "larkcli"] {
            for requiresReview in [false, true] {
                let flag = requiresReview ? #","requires_review":true"# : ""
                let gated = #","gated_command":{"risk":"high","line_count":1,"script":true,"references":["lark-cli im message create"],"interpreters":["bash"],"local_files":false}"#
                let ix = try p0Interaction(tool, extra: gated + flag)
                let gate = try #require(ix.gatedCommand, "\(tool) gated_command must decode")
                #expect(gate.risk == "high")
                #expect(gate.lineCount == 1)
                #expect(gate.script == true)
                #expect(gate.references == ["lark-cli im message create"])
                #expect(gate.interpreters == ["bash"])
                #expect(gate.localFiles == false)
                let review = try #require(ix.outboundMessageReview, "\(tool) gated send without canonical body must block")
                #expect(review.isBlocked)
                #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
                #expect(ix.outboundApprovalAllowed(Resolution(allow: false)))
                #expect(!ix.allowsQuickApproval)
            }
        }

        // The gate summary survives an encode/decode round trip.
        let original = try p0Interaction("larkcli", extra: #","gated_command":{"risk":"write","line_count":2}"#)
        let encoded = try JSON.encoder.encode(original)
        let reparsed = try JSON.decoder.decode(Interaction.self, from: encoded)
        #expect(reparsed.gatedCommand?.risk == "write")
        #expect(reparsed.gatedCommand?.lineCount == 2)
    }

    @Test func malformedNonNilGatedCommandFailsClosed() throws {
        // A present non-null payload of the wrong type or with drifting subfield types must never decode to nil:
        // a nil gate would classify the card as an un-gated non-message write and reopen Allow.
        for payload in ["\"bad\"", "123", "true", "[]", #"{"risk":123,"line_count":"x"}"#] {
            let ix = try p0Interaction("Bash", extra: #","gated_command":\#(payload)"#)
            #expect(ix.gatedCommand != nil, "payload \(payload) must keep a non-nil gate summary")
            #expect(ix.isNonMessageOutwardWrite == false)
            #expect(ix.outboundMessageReview?.isBlocked == true, "payload \(payload) must block Allow")
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }

        // Explicit null is the absent-gate case and keeps the Bash non-message path.
        let explicitNull = try p0Interaction("Bash", extra: #","gated_command":null"#)
        #expect(explicitNull.gatedCommand == nil)
        #expect(explicitNull.isNonMessageOutwardWrite)
        #expect(explicitNull.outboundMessageReview == nil)
    }

    @Test func unknownCustomOrNilToolOutwardWriteWithoutBodyBlocks() throws {
        for tool in ["custom_connector", "mcp__other__write", ""] {
            let ix = try p0Interaction(tool)
            #expect(ix.isOutwardCard, "\(tool) outward_write must mark the card")
            #expect(!ix.isNonMessageOutwardWrite, "\(tool) is not a built-in non-message tool")
            #expect(ix.outboundMessageReview?.isBlocked == true)
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }

        let missingTool = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_p0_nil","machine_id":"m","session_id":"","kind":"permission","outward_write":true}"#.utf8
        ))
        #expect(missingTool.isOutwardCard)
        #expect(missingTool.outboundMessageReview?.isBlocked == true)
        #expect(!missingTool.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func proposeExternalActionsOwnerProposalExemptionRequiresNoEditableDraft() throws {
        let toolOnly = try p0Interaction("propose_external_actions", extra: #","owner_proposal":true"#)
        #expect(toolOnly.isExactOwnerProposal)
        #expect(toolOnly.outboundMessageReview == nil)
        #expect(toolOnly.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(toolOnly.requiresInput)
        #expect(!toolOnly.allowsQuickApproval)

        let withBatch = try p0Interaction("propose_external_actions", extra: #","owner_proposal":true,"approval_batch_id":"batch-1""#)
        #expect(withBatch.isExactOwnerProposal)
        #expect(withBatch.outboundMessageReview == nil)

        // A present blank editable draft is message metadata and fails closed even on the proposal tool.
        let blankDraft = try p0Interaction(
            "propose_external_actions",
            extra: #","owner_proposal":true,"approval_batch_id":"batch-1","editable_text":"   ""#
        )
        #expect(!blankDraft.isExactOwnerProposal)
        #expect(blankDraft.hasOutboundMessageMetadata)
        #expect(blankDraft.outboundMessageReview?.isBlocked == true)
        #expect(!blankDraft.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func builtInNonMessageOutwardToolsStayApprovableForBothReviewFlags() throws {
        let tools = [
            "bash", "exec_command", "shell", "computer_state", "computer_run",
            "browser_run", "browser_fetch_download", "iphone_do",
        ]
        for tool in tools {
            for requiresReview in [false, true] {
                let flag = requiresReview ? #","requires_review":true"# : ""
                let ix = try p0Interaction(tool, extra: flag)
                #expect(ix.isOutwardCard, "\(tool) must be an outward card")
                #expect(!ix.hasOutboundMessageMetadata, "\(tool) carries no message metadata")
                #expect(ix.gatedCommand == nil)
                #expect(ix.isNonMessageOutwardWrite, "\(tool) must be classified as a non-message outward write")
                #expect(ix.outboundMessageReview == nil, "\(tool) full command/operation stays approvable")
                #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
                #expect(ix.requiresInput, "\(tool) still blocks quick approval")
                #expect(!ix.allowsQuickApproval)
            }
        }
    }

    @Test func gatedlessBashWithOutboundMessageMetadataBlocks() throws {
        let metadataCases: [(String, String)] = [
            ("blank editable", #","editable_text":"   ""#),
            ("sender options", #","sender_options":[{"key":"larkcli:bot","label":"Bot","connector":"larkcli","identity":"bot"}]"#),
            ("default sender", #","default_sender":"larkcli:bot""#),
            ("draft digest", #","draft_sha256":"0123456789abcdef""#),
            ("lint report", #","lint_report":{}"#),
        ]
        for (label, metadata) in metadataCases {
            let comment = Comment(stringLiteral: label)
            let ix = try p0Interaction("Bash", extra: #","gated_command":null"# + metadata)
            #expect(ix.isOutwardCard, comment)
            #expect(ix.hasOutboundMessageMetadata, comment)
            #expect(!ix.isNonMessageOutwardWrite, comment)
            #expect(ix.outboundMessageReview?.isBlocked == true, comment)
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)), comment)
            #expect(ix.outboundApprovalAllowed(Resolution(allow: false)), "\(label) deny must still pass")
        }
    }

    // MARK: - U1-V3 fail-closed until the server classifies connector writes

    private func connectorInteraction(_ tool: String, summary: String? = "Create an item in the board") throws -> Interaction {
        var summaryField = ""
        if let summary {
            let escaped = summary
                .replacingOccurrences(of: "\\", with: "\\\\")
                .replacingOccurrences(of: "\"", with: "\\\"")
                .replacingOccurrences(of: "\n", with: "\\n")
            summaryField = #","summary":"\#(escaped)""#
        }
        let json = #"{"id":"ix_connector","machine_id":"m","session_id":"","kind":"permission","tool_name":"\#(tool)","outward_write":true\#(summaryField)}"#
        return try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    @Test func connectorWritesWithoutServerContractFailClosed() throws {
        // Apple does not mirror Web tool-name heuristics: without a canonical message preview or non-blank editable
        // draft, every outward card outside the built-in non-message tools stays fail-closed until the server contract
        // classifies it.
        let tools = [
            "personaphone_run_task", "personaphone_steer_task", "chatgpt_write", "cursorcloud_launch",
            "monday_create_item", "monday_update_status",
        ]
        for tool in tools {
            for summary in [nil, "", "   ", "Create an item in the board"] as [String?] {
                let ix = try connectorInteraction(tool, summary: summary)
                let label = "\(tool) summary \(summary ?? "<missing>")"
                #expect(ix.isOutwardCard, "\(label) is an outward_write card")
                #expect(!ix.hasOutboundMessageMetadata, "\(label) carries no message metadata")
                #expect(!ix.isExactOwnerProposal, "\(label) is not an exact owner proposal")
                #expect(!ix.isNonMessageOutwardWrite, "\(label) is not a built-in non-message tool")
                let review = try #require(ix.outboundMessageReview, "\(label) must stay governed by the body gate")
                #expect(review.isBlocked, "\(label) must fail closed")
                #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)), "\(label) Allow must be disabled")
                #expect(ix.outboundApprovalAllowed(Resolution(allow: false)), "\(label) Deny must remain enabled")
                #expect(ix.requiresInput, "\(label) still requires opening the complete card")
                #expect(!ix.allowsQuickApproval, "\(label) quick approval stays blocked")
                #expect(!NotificationActions.answerable(ix.id, action: NotificationActions.allow, among: [ix]))
                #expect(ApproveFirstIntent.resolution(for: ix) == nil)
                #expect(!PermissionApprovalDraft(interaction: ix).canAllow)
            }
        }
    }

    @Test func truncationReasonWithoutOriginalRunesKeepsKnownReason() throws {
        let ix = try interaction(preview(#""body":"prefix","truncated":true,"truncation_reason":"preview_cap""#))
        let review = try #require(ix.outboundMessageReview)
        #expect(review.truncationReason == "preview_cap")
        let notice = try #require(review.truncationNotice)
        #expect(notice.contains(String(localized: "message too long for the preview")))
        #expect(notice == String(localized: "Part of this message is hidden (\(String(localized: "message too long for the preview")))."))
        #expect(!notice.contains("characters"))

        // An unknown reason token is never rendered raw; the generic notice stays.
        let unknown = try interaction(preview(#""body":"prefix","truncated":true,"truncation_reason":"future_cap""#))
        let unknownReview = try #require(unknown.outboundMessageReview)
        #expect(unknownReview.truncationReason == "future_cap")
        let unknownNotice = try #require(unknownReview.truncationNotice)
        #expect(!unknownNotice.contains("future_cap"))
        #expect(unknownNotice == String(localized: "Part of this message is hidden."))
    }

    @Test func completeEditableDraftAllowsEvenWhenPreviewIsTruncated() throws {
        let ix = try interaction(preview(#""body":"cut prefix","truncated":true}"#) + #","editable_text":"Complete edited draft""#)
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        let draft = PermissionApprovalDraft(interaction: ix)
        #expect(draft.canAllow == true)
        #expect(draft.allowResolution(for: ix) != nil)
    }

    @Test func draftCanAllowMirrorsMissingBodyBlock() throws {
        let ix = try interaction(preview(#""body":""}"#))
        let draft = PermissionApprovalDraft(interaction: ix)
        #expect(draft.canAllow == false)
        #expect(draft.allowResolution(for: ix) == nil)
        #expect(draft.denyResolution().allow == false)
    }

    @Test func requiresReviewDoesNotBlockWhenBodyIsComplete() throws {
        let ix = try interaction(preview(#""body":"Full message.""#) + #","requires_review":true"#)
        let review = try #require(ix.outboundMessageReview)
        #expect(review.isBlocked == false)
        #expect(ix.requiresFullCardReview == true)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
    }

    // MARK: - Wave U1 outbound_review_state contract (PR #52151)

    private func stateInteraction(
        _ fields: String,
        tool: String = "custom_connector",
        outward: Bool = false,
        summary: String? = "Create an item on the board"
    ) throws -> Interaction {
        let outwardField = outward ? #","outward_write":true"# : ""
        var summaryField = ""
        if let summary {
            let escaped = summary
                .replacingOccurrences(of: "\\", with: "\\\\")
                .replacingOccurrences(of: "\"", with: "\\\"")
                .replacingOccurrences(of: "\n", with: "\\n")
                .replacingOccurrences(of: "\t", with: "\\t")
            summaryField = #","summary":"\#(escaped)""#
        }
        let json = #"{"id":"ix_state","machine_id":"m","session_id":"","kind":"permission","tool_name":"\#(tool)"\#(summaryField)\#(outwardField)"# + fields + "}"
        return try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    @Test func outboundReviewStateDecodesExactClosedSetAndRoundTrips() throws {
        let cases: [(String, OutboundReviewState)] = [
            ("message", .message),
            ("external_operation_complete", .externalOperationComplete),
            ("external_operation_incomplete", .externalOperationIncomplete),
            ("opaque_agent_proxy", .opaqueAgentProxy),
            ("unknown", .unknown),
        ]
        for (raw, expected) in cases {
            let ix = try stateInteraction(#","outbound_review_state":"\#(raw)""#)
            #expect(ix.outboundReviewState == expected)
            let encoded = try JSON.encoder.encode(ix)
            let object = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
            #expect(object["outbound_review_state"] as? String == raw)
            let reparsed = try JSON.decoder.decode(Interaction.self, from: encoded)
            #expect(reparsed.outboundReviewState == expected)
        }
    }

    @Test func outboundReviewStateAbsentAndEmptyStringKeepLegacyFallback() throws {
        let absent = try stateInteraction("", outward: true)
        #expect(absent.outboundReviewState == nil)
        let absentObject = try #require(JSONSerialization.jsonObject(with: JSON.encoder.encode(absent)) as? [String: Any])
        #expect(absentObject["outbound_review_state"] == nil)

        let empty = try stateInteraction(#","outbound_review_state":"""#, outward: true)
        #expect(empty.outboundReviewState == nil)
        let emptyObject = try #require(JSONSerialization.jsonObject(with: JSON.encoder.encode(empty)) as? [String: Any])
        #expect(emptyObject["outbound_review_state"] == nil)

        // Legacy U1-V7 hub behavior stays unchanged for absent and empty declarations.
        for ix in [absent, empty] {
            #expect(ix.isOutwardCard)
            #expect(ix.outboundMessageReview?.isBlocked == true)
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }
    }

    @Test func outboundReviewStateExplicitNullMapsToUnknown() throws {
        let ix = try stateInteraction(#","outbound_review_state":null"#)
        #expect(ix.outboundReviewState == .unknown)
        #expect(ix.outboundMessageReview?.isBlocked == true)
        #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(ix.requiresInput)
        #expect(!ix.allowsQuickApproval)
    }

    @Test func outboundReviewStateNonStringValuesMapToUnknownWithoutDroppingCard() throws {
        for payload in [#"123"#, #"true"#, #"false"#, #"[]"#, #"{}"#, #"["message"]"#, #"0.5"#] {
            let ix = try stateInteraction(#","outbound_review_state":\#(payload)"#)
            #expect(ix.id == "ix_state", "payload \(payload) must not drop the card")
            #expect(ix.outboundReviewState == .unknown, "payload \(payload) must fail closed")
            #expect(ix.outboundMessageReview?.isBlocked == true)
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }
    }

    @Test func outboundReviewStateCaseAndWhitespaceVariantsMapToUnknown() throws {
        let payloads = [
            #","outbound_review_state":"MESSAGE""#,
            #","outbound_review_state":"Message""#,
            #","outbound_review_state":" external_operation_complete""#,
            #","outbound_review_state":"external_operation_complete ""#,
            #","outbound_review_state":"External_Operation_Complete""#,
            #","outbound_review_state":"external_operation_complete\n""#,
            #","outbound_review_state":"\tunknown""#,
            #","outbound_review_state":"unknown ""#,
            #","outbound_review_state":"future_state""#,
            #","outbound_review_state":"message​""#,
        ]
        for fields in payloads {
            let ix = try stateInteraction(fields)
            #expect(ix.id == "ix_state")
            #expect(ix.outboundReviewState == .unknown, "\(fields) must not normalize")
            #expect(ix.outboundMessageReview?.isBlocked == true)
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }
    }

    @Test func externalOperationCompleteWithSummaryAllowsButStillRequiresOpeningCard() throws {
        let ix = try stateInteraction(#","outbound_review_state":"external_operation_complete""#)
        #expect(ix.outboundReviewState == .externalOperationComplete)
        #expect(ix.outboundMessageReview == nil)
        #expect(ix.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(ix.requiresInput)
        #expect(!ix.allowsQuickApproval)
    }

    @Test func externalOperationCompleteWithBlankSummaryDowngradesAndBlocks() throws {
        let summaries: [String?] = ["", "   \n\t ", nil]
        for summary in summaries {
            let ix = try stateInteraction(#","outbound_review_state":"external_operation_complete""#, summary: summary)
            #expect(ix.outboundReviewState == .externalOperationComplete)
            #expect(ix.outboundMessageReview?.isBlocked == true, "blank summary \(String(describing: summary)) must downgrade")
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
            #expect(ix.requiresInput)
            #expect(!ix.allowsQuickApproval)
        }

        // Built-in non-message tools and exact owner proposals get no blank-summary exemption.
        let bash = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_bash","machine_id":"m","session_id":"","kind":"permission","tool_name":"Bash","outward_write":true,"summary":"  ","outbound_review_state":"external_operation_complete"}"#.utf8
        ))
        #expect(bash.outboundReviewState == .externalOperationComplete)
        #expect(bash.outboundMessageReview?.isBlocked == true)
        #expect(!bash.outboundApprovalAllowed(Resolution(allow: true)))

        let owner = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_owner","machine_id":"m","session_id":"","kind":"permission","tool_name":"owner_action_prepare","owner_proposal":true,"approval_batch_id":"batch-1","summary":"","outbound_review_state":"external_operation_complete"}"#.utf8
        ))
        #expect(owner.outboundMessageReview?.isBlocked == true)
        #expect(!owner.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func messageIndicatorsOverrideExternalOperationComplete() throws {
        // 1. Gated outward command.
        let gated = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_gated","machine_id":"m","session_id":"","kind":"permission","tool_name":"Bash","outward_write":true,"summary":"Run command","gated_command":{"risk":"write","line_count":1},"outbound_review_state":"external_operation_complete"}"#.utf8
        ))
        #expect(gated.outboundReviewState == .externalOperationComplete)
        #expect(gated.outboundMessageReview?.isBlocked == true)
        #expect(!gated.outboundApprovalAllowed(Resolution(allow: true)))

        // 2. All eight outward message channels.
        for channel in Interaction.outwardMessageChannels.sorted() {
            let ix = try JSON.decoder.decode(Interaction.self, from: Data(
                #"{"id":"ix_channel","machine_id":"m","session_id":"","kind":"permission","tool_name":"\#(channel)","summary":"Send message","outbound_review_state":"external_operation_complete"}"#.utf8
            ))
            #expect(ix.outboundMessageReview?.isBlocked == true, "\(channel) must review as a message card")
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)))
        }

        // 3. Canonical message preview.
        let emptyPreview = try stateInteraction(#","message_preview":{},"outbound_review_state":"external_operation_complete""#)
        #expect(emptyPreview.outboundMessageReview?.isBlocked == true)
        #expect(!emptyPreview.outboundApprovalAllowed(Resolution(allow: true)))

        let truncatedPreview = try stateInteraction(#","message_preview":{"body":"prefix","truncated":true},"outbound_review_state":"external_operation_complete""#)
        #expect(truncatedPreview.outboundMessageReview?.isBlocked == true)
        #expect(!truncatedPreview.outboundApprovalAllowed(Resolution(allow: true)))

        let completePreview = try stateInteraction(#","message_preview":{"body":"Complete body."},"outbound_review_state":"external_operation_complete""#)
        #expect(completePreview.outboundMessageReview?.isBlocked == false)
        #expect(completePreview.outboundApprovalAllowed(Resolution(allow: true)))

        // 4. Outbound message metadata (blank editable, sender options, default sender, draft digest, lint report).
        let metadataCases: [(String, String)] = [
            ("blank editable", #","editable_text":"   ""#),
            ("sender options", #","sender_options":[{"key":"larkcli:bot","label":"Bot","connector":"larkcli","identity":"bot"}]"#),
            ("default sender", #","default_sender":"larkcli:bot""#),
            ("draft digest", #","draft_sha256":"0123456789abcdef""#),
            ("lint report", #","lint_report":{}"#),
        ]
        for (label, metadata) in metadataCases {
            let comment = Comment(stringLiteral: label)
            let ix = try stateInteraction(metadata + #","outbound_review_state":"external_operation_complete""#)
            #expect(ix.hasOutboundMessageMetadata, comment)
            #expect(ix.outboundMessageReview?.isBlocked == true, comment)
            #expect(!ix.outboundApprovalAllowed(Resolution(allow: true)), comment)
        }
    }

    @Test func explicitMessageStateWithoutBodyBlocksEvenForExemptLookingCards() throws {
        let custom = try stateInteraction(#","outbound_review_state":"message""#)
        #expect(custom.outboundReviewState == .message)
        #expect(custom.outboundMessageReview?.isBlocked == true)
        #expect(!custom.outboundApprovalAllowed(Resolution(allow: true)))

        let bash = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_bash","machine_id":"m","session_id":"","kind":"permission","tool_name":"Bash","outward_write":true,"summary":"Run command","outbound_review_state":"message"}"#.utf8
        ))
        #expect(bash.outboundMessageReview?.isBlocked == true)
        #expect(!bash.outboundApprovalAllowed(Resolution(allow: true)))

        let owner = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_owner","machine_id":"m","session_id":"","kind":"permission","tool_name":"owner_action_prepare","owner_proposal":true,"approval_batch_id":"batch-1","summary":"Approve?","outbound_review_state":"message"}"#.utf8
        ))
        #expect(owner.outboundMessageReview?.isBlocked == true)
        #expect(!owner.outboundApprovalAllowed(Resolution(allow: true)))

        // A message state with a complete canonical preview still approves under the message rules.
        let complete = try stateInteraction(#","message_preview":{"body":"Complete body."},"outbound_review_state":"message""#)
        #expect(complete.outboundMessageReview?.isBlocked == false)
        #expect(complete.outboundApprovalAllowed(Resolution(allow: true)))
    }

    @Test func nonMessageStatesFailClosedWithoutExemptionAndBlockQuickApproval() throws {
        let states = ["external_operation_incomplete", "opaque_agent_proxy", "unknown"]
        for state in states {
            let custom = try stateInteraction(#","outbound_review_state":"\#(state)""#, tool: "custom_connector", outward: false)
            #expect(custom.outboundMessageReview?.isBlocked == true, "\(state) must block")
            #expect(!custom.outboundApprovalAllowed(Resolution(allow: true)), "\(state) must block Allow")
            #expect(custom.outboundApprovalAllowed(Resolution(allow: false)), "\(state) keeps Deny")
            #expect(custom.requiresInput, "\(state) requires opening the card")
            #expect(!custom.allowsQuickApproval, "\(state) blocks quick Allow")

            for tool in ["Bash", "computer_state", "iphone_do"] {
                let builtIn = try JSON.decoder.decode(Interaction.self, from: Data(
                    #"{"id":"ix_built_in","machine_id":"m","session_id":"","kind":"permission","tool_name":"\#(tool)","outward_write":true,"summary":"Operation summary","outbound_review_state":"\#(state)"}"#.utf8
                ))
                #expect(builtIn.isNonMessageOutwardWrite, "\(tool) is a built-in tool")
                #expect(builtIn.outboundMessageReview?.isBlocked == true, "\(state) must not be exempted for \(tool)")
                #expect(!builtIn.outboundApprovalAllowed(Resolution(allow: true)))
            }
        }
    }

    @Test func anyDeclaredOutboundReviewStateBlocksRequiresInputAndQuickApproval() throws {
        for raw in ["message", "external_operation_complete", "external_operation_incomplete", "opaque_agent_proxy", "unknown"] {
            // A non-outward card would normally allow quick approval; declaring any state must turn every quick path off.
            let ix = try stateInteraction(#","outbound_review_state":"\#(raw)""#, tool: "custom_connector", outward: false)
            #expect(ix.outboundReviewState != nil)
            #expect(ix.requiresInput, "\(raw) must require input")
            #expect(!ix.allowsQuickApproval, "\(raw) must block quick approval")
            #expect(!NotificationActions.answerable(ix.id, action: NotificationActions.allow, among: [ix]))
            #expect(ApproveFirstIntent.resolution(for: ix) == nil)
        }
    }

    @Test func legacyHubMissingStateKeepsExactOwnerProposalAndBuiltInExemptions() throws {
        let bash = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_bash","machine_id":"m","session_id":"","kind":"permission","tool_name":"Bash","outward_write":true,"summary":"Run command"}"#.utf8
        ))
        #expect(bash.outboundReviewState == nil)
        #expect(bash.outboundMessageReview == nil)
        #expect(bash.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(bash.requiresInput)
        #expect(!bash.allowsQuickApproval)

        let owner = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix_owner","machine_id":"m","session_id":"","kind":"permission","tool_name":"owner_action_prepare","owner_proposal":true,"approval_batch_id":"batch-1","summary":"Approve?","outward_write":true}"#.utf8
        ))
        #expect(owner.outboundReviewState == nil)
        #expect(owner.isExactOwnerProposal)
        #expect(owner.outboundMessageReview == nil)
        #expect(owner.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(owner.requiresInput)
        #expect(!owner.allowsQuickApproval)
    }

    // MARK: - R2 same-occurrence snapshot merge refresh

    private func replacementInteraction(
        id: String,
        createdAt: String = "2027-01-15T08:00:05Z",
        fields: String = ""
    ) throws -> Interaction {
        let json = #"{"id":"\#(id)","machine_id":"m","session_id":"s1","kind":"permission","created_at":"\#(createdAt)","tool_name":"custom_connector","summary":"Create an item on the board"\#(fields)"# + "}"
        return try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    private func outboundReviewModel() -> AppModel {
        let folder = FileManager.default.temporaryDirectory
            .appending(path: "outbound-review-replace-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        return model
    }

    @Test func sameOccurrenceMergeRefreshesRestoredCardToExternalOperationComplete() throws {
        let model = outboundReviewModel()
        let restored = try replacementInteraction(id: "ix_r2_complete", fields: #","outward_write":true"#)
        #expect(restored.outboundReviewState == nil)
        #expect(restored.outboundMessageReview?.isBlocked == true)
        #expect(!restored.outboundApprovalAllowed(Resolution(allow: true)))

        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let t1 = Date(timeIntervalSince1970: 1_800_000_005)
        model.replaceInteractions("", [restored], askedAt: t0)
        let before = try #require(model.pendingInteractions.first { $0.id == restored.id })
        #expect(before.outboundReviewState == nil)
        #expect(before.outboundMessageReview?.isBlocked == true)
        #expect(!before.outboundApprovalAllowed(Resolution(allow: true)))

        let fresh = try replacementInteraction(
            id: "ix_r2_complete",
            fields: #","outward_write":true,"outbound_review_state":"external_operation_complete""#
        )
        model.replaceInteractions("", [fresh], askedAt: t1)
        let after = try #require(model.pendingInteractions.first { $0.id == restored.id })
        #expect(after.outboundReviewState == .externalOperationComplete)
        #expect(after.outboundMessageReview == nil)
        #expect(after.outboundApprovalAllowed(Resolution(allow: true)))
        #expect(after.requiresInput)
        #expect(!after.allowsQuickApproval)
        #expect(!NotificationActions.answerable(after.id, action: NotificationActions.allow, among: [after]))
        #expect(ApproveFirstIntent.resolution(for: after) == nil)
    }

    @Test func sameOccurrenceMergeRefreshesRestoredCardToStrictStatesAndBlocks() throws {
        let model = outboundReviewModel()
        let states = [
            ("ix_r2_opaque", "opaque_agent_proxy", OutboundReviewState.opaqueAgentProxy),
            ("ix_r2_unknown", "unknown", OutboundReviewState.unknown),
            ("ix_r2_incomplete", "external_operation_incomplete", OutboundReviewState.externalOperationIncomplete),
        ]
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let t1 = Date(timeIntervalSince1970: 1_800_000_005)
        let restored = try states.map { (id, _, _) in
            let ix = try replacementInteraction(id: id)
            #expect(ix.outboundReviewState == nil)
            #expect(!ix.isOutwardCard)
            #expect(ix.outboundMessageReview == nil)
            #expect(ix.allowsQuickApproval)
            return ix
        }
        model.replaceInteractions("", restored, askedAt: t0)

        let fresh = try states.map { (id, raw, _) in
            try replacementInteraction(id: id, fields: #","outbound_review_state":"\#(raw)""#)
        }
        model.replaceInteractions("", fresh, askedAt: t1)
        for (id, raw, expected) in states {
            let card = try #require(model.pendingInteractions.first { $0.id == id })
            #expect(card.outboundReviewState == expected, "\(raw) must merge into the restored card")
            #expect(card.outboundMessageReview?.isBlocked == true, "\(raw) must block the missing body")
            #expect(!card.outboundApprovalAllowed(Resolution(allow: true)), "\(raw) must block Allow")
            #expect(card.outboundApprovalAllowed(Resolution(allow: false)), "\(raw) keeps Deny")
            #expect(card.requiresInput, "\(raw) must require opening the card")
            #expect(!card.allowsQuickApproval, "\(raw) must block quick approval")
            #expect(!NotificationActions.answerable(card.id, action: NotificationActions.allow, among: [card]))
            #expect(ApproveFirstIntent.resolution(for: card) == nil)
        }
    }

    @Test func staleSnapshotDoesNotRegressRefreshedOutboundReviewState() throws {
        let model = outboundReviewModel()
        let restored = try replacementInteraction(id: "ix_r2_stale", fields: #","outward_write":true"#)
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let t1 = Date(timeIntervalSince1970: 1_800_000_005)
        model.replaceInteractions("", [restored], askedAt: t0)

        let fresh = try replacementInteraction(
            id: "ix_r2_stale",
            fields: #","outward_write":true,"outbound_review_state":"external_operation_complete""#
        )
        model.replaceInteractions("", [fresh], askedAt: t1)
        #expect(model.pendingInteractions.first { $0.id == restored.id }?.outboundReviewState == .externalOperationComplete)

        // An older snapshot arriving late must not move the refreshed state back to absent or to another declaration.
        model.replaceInteractions("", [restored], askedAt: t0)
        let afterStaleNil = try #require(model.pendingInteractions.first { $0.id == restored.id })
        #expect(afterStaleNil.outboundReviewState == .externalOperationComplete)
        #expect(afterStaleNil.outboundMessageReview == nil)
        #expect(afterStaleNil.outboundApprovalAllowed(Resolution(allow: true)))

        let staleStrict = try replacementInteraction(
            id: "ix_r2_stale",
            fields: #","outward_write":true,"outbound_review_state":"opaque_agent_proxy""#
        )
        model.replaceInteractions("", [staleStrict], askedAt: t0)
        let afterStaleStrict = try #require(model.pendingInteractions.first { $0.id == restored.id })
        #expect(afterStaleStrict.outboundReviewState == .externalOperationComplete)
        #expect(afterStaleStrict.outboundMessageReview == nil)
        #expect(afterStaleStrict.outboundApprovalAllowed(Resolution(allow: true)))
    }
}

/// Rendering in both form variants and both visual styles, plus direct-button submission on the plain style, where
/// the Allow/Deny buttons call the same shared guard.
@MainActor
@Suite(.serialized)
struct OutboundMessageCardUITests {
    private let resolvePath = "/api/v1/interactions/ix_outbound/resolve"

    private func json(_ extra: String) -> String {
        #"{"id":"ix_outbound","machine_id":"m","session_id":"","kind":"permission","tool_name":"message_send","summary":"Send note to Ops","outward_write":true"# + extra + "}"
    }

    private func host(_ ix: Interaction, agent: Bool = false) throws -> (UIWindow, AppModel, FakeHub) {
        var ix = ix
        if agent { ix.agent = "claude" }
        let hub = FakeHub()
        hub.on("POST", resolvePath, json: #"{"ok":true}"#)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "outbound-card-\(UUID().uuidString)"))
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.replaceInteractions("", [ix])
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        let root: AnyView = agent ? AnyView(AgentPermissionForm(interaction: ix)) : AnyView(PermissionForm(interaction: ix))
        window.rootViewController = UIHostingController(rootView: root.environment(model))
        window.isHidden = false
        window.layoutIfNeeded()
        return (window, model, hub)
    }

    private func elements(in window: UIWindow) -> [RuntimeCLI.Element] {
        RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    private func waitFor(in window: UIWindow, timeout: Int = 40, _ predicate: ([RuntimeCLI.Element]) -> Bool) async {
        for _ in 0..<timeout where !predicate(elements(in: window)) {
            try? await Task.sleep(for: .milliseconds(100))
        }
    }

    private func button(in window: UIWindow, containing text: String) -> RuntimeCLI.Element? {
        elements(in: window).first { $0.traits.contains(.button) && $0.label.contains(text) }
    }

    /// The actual Allow/Approve action button (not the question title), matched exactly or by its option-label
    /// prefix when the BeautifulUI choice also exposes its detail in the accessibility label.
    private func allowButton(in window: UIWindow, agent: Bool) -> RuntimeCLI.Element? {
        // The plain Agent form hardcodes "Approve"; the BeautifulUI choices follow agentName, which can be nil
        // without a loaded session, so accept either exact option label (with an optional detail suffix).
        let options = [
            String(localized: "Approve [Interaction Views 905819]"),
            String(localized: "Allow [Notification Actions ce7ef2]"),
        ]
        return elements(in: window).first { element in
            guard element.traits.contains(.button) else { return false }
            return options.contains { option in
                element.label == option
                    || element.label.hasPrefix(option + " ")
                    || element.label.hasPrefix(option + "\n")
                    || element.label.hasPrefix(option + "·")
            }
        }
    }

    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }

    private func capture(_ window: UIWindow, _ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"], !dir.isEmpty else { return }
        let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
        guard let data = image.pngData() else { return }
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        try? data.write(to: URL(fileURLWithPath: dir + "/\(name).png"))
    }

    private func decode(_ extra: String) throws -> Interaction {
        try JSON.decoder.decode(Interaction.self, from: Data(json(extra).utf8))
    }

    @Test(arguments: [(AppStyle.glass, false), (.beautiful, false), (.glass, true), (.beautiful, true)])
    func fullBodyVisibleAndAllowEnabledInBothStylesAndForms(style: AppStyle, agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let body = "First paragraph.\n\nSecond paragraph.\n\nLast paragraph marker ZEBRA."
        let escaped = body.replacingOccurrences(of: "\n", with: "\\n")
        let ix = try decode(#","message_preview":{"body":"\#(escaped)"}"#)
        let (window, _, hub) = try host(ix, agent: agent)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-body" } }
        try? await Task.sleep(for: .milliseconds(900))
        let labels = elements(in: window).map(\.label).joined(separator: "\n")
        #expect(labels.contains("Last paragraph marker ZEBRA."))
        let allow = try #require(allowButton(in: window, agent: agent), "the Allow action button is missing")
        #expect(!allow.traits.contains(.notEnabled))
        capture(window, "ios-full-\(style)-\(agent)")
        #expect(hub.sent("POST", resolvePath).isEmpty)
    }

    @Test(arguments: [(AppStyle.glass, false), (.beautiful, false), (.glass, true), (.beautiful, true)])
    func truncatedBodyDisablesAllowInBothStylesAndForms(style: AppStyle, agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let ix = try decode(#","message_preview":{"body":"prefix","truncated":true}"#)
        let (window, _, hub) = try host(ix, agent: agent)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-blocked" } }
        try? await Task.sleep(for: .milliseconds(900))
        let allow = try #require(allowButton(in: window, agent: agent), "the Allow action button is missing")
        #expect(allow.traits.contains(.button))
        #expect(allow.traits.contains(.notEnabled), "Allow must be disabled for a truncated body")
        allow.object.accessibilityActivate()
        try? await Task.sleep(for: .milliseconds(400))
        #expect(hub.sent("POST", resolvePath).isEmpty, "activating a disabled Allow sent a resolution")
        let deny = button(in: window, containing: String(localized: "Deny"))
        #expect(deny != nil)
        capture(window, "ios-truncated-\(style)-\(agent)")
    }

    @Test(arguments: [AppStyle.glass, .beautiful])
    func subjectAndAttachmentsVisibleInBothStyles(style: AppStyle) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let ix = try decode(#","message_preview":{"subject":"Weekly digest","attachments":["quarterly-report.pdf","budget.xlsx","quarterly-report.pdf"]}"#)
        let (window, _, _) = try host(ix)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-attachments" } }
        try? await Task.sleep(for: .milliseconds(900))
        let labels = elements(in: window).map(\.label).joined(separator: "\n")
        #expect(labels.contains("quarterly-report.pdf"))
        #expect(labels.contains("budget.xlsx"))
        #expect(labels.components(separatedBy: "quarterly-report.pdf").count - 1 == 2, "duplicate attachment names must both render")
        #expect(labels.contains("Weekly digest"))
        capture(window, "ios-textless-\(style)")
    }

    // Direct buttons are the plain-style (glass) form's approval entries; exercise the shared guard end to end.
    @Test(arguments: [false, true])
    func plainFormAllowAndDenySendTheRightResolution(agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = .glass
        defer { AppStyle.current = previous }

        let full = try decode(#","message_preview":{"body":"Complete body."}"#)
        let (window, _, hub) = try host(full, agent: agent)
        defer { window.isHidden = true }
        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-body" } }
        let allowLabel = String(localized: agent ? "Approve [Interaction Views 905819]" : "Allow [Notification Actions ce7ef2]")
        let allow = try #require(button(in: window, containing: allowLabel))
        allow.object.accessibilityActivate()
        var requests = hub.sent("POST", resolvePath)
        for _ in 0..<30 where requests.isEmpty {
            try? await Task.sleep(for: .milliseconds(100))
            requests = hub.sent("POST", resolvePath)
        }
        let request = try #require(requests.first)
        let answer = try JSON.decoder.decode(Resolution.self, from: try #require(request.body))
        #expect(answer.allow == true)
    }

    @Test(arguments: [false, true])
    func plainFormDenyStillSendsForATruncatedBody(agent: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = .glass
        defer { AppStyle.current = previous }

        let truncated = try decode(#","message_preview":{"body":"prefix","truncated":true}"#)
        let (window, _, hub) = try host(truncated, agent: agent)
        defer { window.isHidden = true }
        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-blocked" } }
        let deny = try #require(button(in: window, containing: String(localized: "Deny")))
        deny.object.accessibilityActivate()
        var requests = hub.sent("POST", resolvePath)
        for _ in 0..<30 where requests.isEmpty {
            try? await Task.sleep(for: .milliseconds(100))
            requests = hub.sent("POST", resolvePath)
        }
        let request = try #require(requests.first)
        let answer = try JSON.decoder.decode(Resolution.self, from: try #require(request.body))
        #expect(answer.allow == false)
        #expect(hub.sent("POST", resolvePath).count == 1)
    }

    @Test(arguments: [AppStyle.glass, .beautiful])
    func truncationNoticeRendersReasonAndOriginalLength(style: AppStyle) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let ix = try decode(#","message_preview":{"body":"prefix","truncated":true,"truncation_reason":"preview_cap","original_runes":8001}"#)
        #expect(ix.outboundMessageReview?.truncationReason == "preview_cap")
        #expect(ix.outboundMessageReview?.originalRunes == 8001)
        let (window, _, _) = try host(ix)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-truncation" } }
        try? await Task.sleep(for: .milliseconds(600))
        let notice = try #require(elements(in: window).first { $0.id == "outbound-message-truncation" })
        let reason = String(localized: "message too long for the preview")
        #expect(notice.label.contains(reason))
        #expect(notice.label == String(localized: "Part of this message is hidden (\(reason)). The full text is \(8001) characters."))
    }

    @Test(arguments: [AppStyle.glass, .beautiful])
    func readOnlyDefaultSenderRowRendersWithoutSenderOptions(style: AppStyle) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = style
        defer { AppStyle.current = previous }
        let ix = try decode(#","default_sender":"larkcli:bot","message_preview":{"body":"Complete body."}"#)
        #expect(!ix.hasSenderOptions)
        #expect(ix.hasDefaultSender)
        #expect(ix.usesOutboundPermissionForm)
        let (window, _, _) = try host(ix)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-sender.default" } }
        try? await Task.sleep(for: .milliseconds(600))
        let row = try #require(elements(in: window).first { $0.id == "outbound-sender.default" })
        let labels = elements(in: window).map(\.label).joined(separator: "\n")
        #expect(labels.contains("larkcli:bot"))
        #expect(row.label.contains("larkcli:bot"))
        #expect(labels.contains(String(localized: "Default sender")))
    }

    @Test(arguments: [false, true])
    func metadataRowsShowOnceWithAndWithoutEditableDraft(editable: Bool) async throws {
        try automation(true); defer { try? automation(false) }
        let previous = AppStyle.current
        AppStyle.current = .glass
        defer { AppStyle.current = previous }

        var extra = #","message_preview":{"target_name":"Ops room","target_id":"oc_1","mentions":["Alex"],"reply_preview":"Alex: quoted text","body":"Preview body."}"#
        if editable { extra += #","editable_text":"Draft body once""# }
        let ix = try decode(extra)
        let (window, _, _) = try host(ix)
        defer { window.isHidden = true }

        await waitFor(in: window) { $0.contains { $0.id == "outbound-message-target" } }
        let elements = elements(in: window)
        let labels = elements.map(\.label).joined(separator: "\n")
        #expect(labels.contains("Ops room"))
        #expect(labels.contains("@Alex"))
        #expect(labels.contains("Alex: quoted text"))
        #expect(elements.filter { $0.id == "outbound-message-target" }.count == 1)
        if editable {
            #expect(elements.filter { $0.id == "outbound-message-body" }.isEmpty)
            #expect(labels.components(separatedBy: "Draft body once").count - 1 == 1)
        } else {
            #expect(elements.filter { $0.id == "outbound-message-body" }.count == 1)
            #expect(labels.components(separatedBy: "Preview body.").count - 1 == 1)
        }
        capture(window, editable ? "ios-metadata-editable" : "ios-metadata-plain")
    }

}
