import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Regression tests for #42000:
/// - Every special form (`SessionReviewCard`, `WebPublishConfirmCard`, `ElicitationForm` form & link,
///   `PermissionInputForm`, `SecretRunForm`, `SecretHandoffForm`, `OutboundPermissionForm`, plus `HeldMessageForm`
///   and `RuleSuggestionLine`) exposes zero enabled answer controls when locked and sends nothing to the hub, while
///   keeping card folding and reading disclosures usable.
/// - Watch read-only question choices (`WatchReadOnlyChoiceRow`) preserve the watch recommendation tag.
@MainActor @Suite(.serialized)
struct LockedSpecialFormsTests {
    private static let nonApproveSessionJSON =
        #"{"machine_id":"box","session_id":"s1","status":"idle","state":"needs_you","cwd":"/tmp/demo","agent":"claude","capabilities":{"read":true,"send":true,"approve":false}}"#

    private static let webPublishConfigJSON = """
    {"enabled":true,"public_origin":"https://pages.example.com","mode":"path","default_network":"standard",
    "default_allow_downloads":false,"default_expiry_days":7,"globally_paused":false,"limits":{
    "max_site_bytes":52428800,"max_file_bytes":10485760,"max_files_per_site":1000}}
    """

    // MARK: Locked special forms (#42000)

    @Test func lockedSessionReviewCardDisablesAnswersAndKeepsReadingUsable() async throws {
        let reportLines = (1...24).map { "Finding \($0): check lock ordering across concurrent handlers." }
            .joined(separator: "\n\n")
        let payload: [String: Any] = [
            "id": "ix-lock-review",
            "machine_id": "box",
            "session_id": "s1",
            "kind": "question",
            "tool_name": "persona_session_review",
            "summary": "2 findings · codex",
            "review_report": reportLines,
            "review_count": 2,
            "blocking_count": 1,
            "review_kind": "plan",
            "questions": [[
                "question": "Send review findings to agent?",
                "header": "Review",
                "multi_select": false,
                "options": [
                    ["label": "Send to agent"],
                    ["label": "Dismiss", "action": "defer"],
                ],
            ]],
        ]
        let card = try decodeObject(payload)
        let hub = FakeHub()
        let result = try await renderLockedPanel(card, hub: hub) { elements in
            hasButton("Send to agent", in: elements) && hasButton("Dismiss", in: elements)
        }
        // The card's own identifier replaces its footer buttons' (#42080), so they are found by label.
        assertLocked(
            result,
            requiredDisabledIDs: [],
            requiredDisabledLabels: ["Send to agent", "Dismiss"],
            allowedEnabledIDs: ["interaction-fold", "session-review-card.toggle"]
        )
        #expect(hub.sent("POST", "/api/v1/interactions/ix-lock-review/resolve").isEmpty)
    }

    @Test func lockedWebPublishConfirmCardDisablesInputsAndPublishActions() async throws {
        let payload: [String: Any] = [
            "id": "ix-lock-wp",
            "machine_id": "box",
            "session_id": "s1",
            "kind": "question",
            "tool_name": WebPublishing.toolName,
            "tool_input": [
                "draft_id": "draft_1",
                "revision": 7,
                "content_sha256": "sha-v1",
                "preview_url": "https://pages.example.com/p/fixture/",
                "title": "Trip itinerary",
                "summary": "Interactive guide",
                "network_level": "open",
                "allow_downloads": false,
                "suggested_expiry_days": 7,
                "allow_auto_update_opt_in": true,
                "file_count": 2,
                "total_bytes": 512,
                "warnings": [] as [Any],
            ],
        ]
        let card = try decodeObject(payload)
        let hub = FakeHub()
        hub.on("GET", "/api/v1/artifacts/config", json: Self.webPublishConfigJSON)
        // The card's own identifier replaces its footer buttons' (#42080), so they are found by label.
        let publish = String(localized: "Publish [Web Publishing]")
        let decline = String(localized: "Don't Publish [Web Publishing]")
        let result = try await renderLockedPanel(card, hub: hub) { elements in
            hasButton(publish, in: elements)
                && hasButton(decline, in: elements)
                && elements.contains { $0.id == "web-publish.auto-update-toggle" }
        }
        assertLocked(
            result,
            requiredDisabledIDs: ["web-publish.auto-update-toggle"],
            requiredDisabledLabels: [publish, decline],
            allowedEnabledIDs: ["interaction-fold", "web-publish.open-preview"]
        )
        #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/publish").isEmpty)
        #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/decline").isEmpty)
    }

    @Test func lockedElicitationFormDisablesFieldsChoicesAndButtons() async throws {
        let formCard = try decodeJSON(#"""
        {"id":"ix-lock-elicit-form","machine_id":"box","session_id":"s1","kind":"elicitation",
         "mcp_server_name":"example-mcp",
         "elicitation":{"mode":"form","message":"Fill in deployment settings",
                        "requested_schema":{"type":"object","required":["name"],"properties":{
                          "name":{"type":"string","title":"Name","default":"demo"},
                          "color":{"type":"string","title":"Color","enum":["r","g"],"enumNames":["Red","Green"]},
                          "token":{"type":"string","title":"Token","format":"password"}}}}}
        """#)
        let formHub = FakeHub()
        let formResult = try await renderLockedPanel(formCard, hub: formHub) { elements in
            elements.contains { $0.id == "elicitation.decline" }
                && elements.contains { $0.id == "elicitation.submit" }
                && elements.contains { $0.id == "elicitation.cancel" }
                && elements.contains { $0.id == "elicitation.choice.color.0" }
        }
        assertLocked(
            formResult,
            requiredDisabledIDs: [
                "elicitation.decline",
                "elicitation.submit",
                "elicitation.cancel",
                "elicitation.choice.color.0",
                "elicitation.field.name",
                "elicitation.field.token",
            ]
        )
        #expect(formHub.sent("POST", "/api/v1/interactions/ix-lock-elicit-form/resolve").isEmpty)

        let linkCard = try decodeJSON(#"""
        {"id":"ix-lock-elicit-link","machine_id":"box","session_id":"s1","kind":"elicitation",
         "mcp_server_name":"example-mcp",
         "elicitation":{"mode":"url","message":"Authorize on the page","url":"https://example.com/authorize"}}
        """#)
        let linkHub = FakeHub()
        let linkResult = try await renderLockedPanel(linkCard, hub: linkHub) { elements in
            elements.contains { $0.id == "elicitation.open" }
                && elements.contains { $0.id == "elicitation.decline" }
                && elements.contains { $0.id == "elicitation.continue" }
                && elements.contains { $0.id == "elicitation.cancel" }
        }
        assertLocked(
            linkResult,
            requiredDisabledIDs: [
                "elicitation.open",
                "elicitation.decline",
                "elicitation.continue",
                "elicitation.cancel",
            ]
        )
        #expect(linkHub.sent("POST", "/api/v1/interactions/ix-lock-elicit-link/resolve").isEmpty)
    }

    @Test func lockedPermissionInputFormDisablesFieldsAndButtons() async throws {
        let card = try decodeJSON(#"""
        {"id":"ix-lock-input","machine_id":"box","session_id":"s1","kind":"permission",
         "tool_name":"settings_change","summary":"Enter endpoint and token",
         "fields":[
           {"key":"endpoint","label":"Endpoint","placeholder":"https://example.com","secret":false,"optional":false},
           {"key":"api_key","label":"API Key","placeholder":"Enter key","secret":true,"optional":false}
         ]}
        """#)
        let hub = FakeHub()
        let denyLabel = String(localized: "Deny")
        let allowLabel = String(localized: "Fill In & Allow")
        let result = try await renderLockedPanel(card, hub: hub) { elements in
            elements.contains { $0.id == "interaction.field.endpoint" }
                && elements.contains { $0.id == "interaction.field.api_key" }
                && elements.contains { $0.traits.contains(.button) && $0.label == denyLabel }
        }
        assertLocked(
            result,
            requiredDisabledIDs: ["interaction.field.endpoint", "interaction.field.api_key"],
            requiredDisabledLabels: [denyLabel, allowLabel]
        )
        #expect(hub.sent("POST", "/api/v1/interactions/ix-lock-input/resolve").isEmpty)
    }

    @Test func lockedSecretRunFormDisablesPasswordFieldAndButtons() async throws {
        let card = try decodeJSON(#"""
        {"id":"ix-lock-secret-run","machine_id":"box","session_id":"s1","kind":"permission",
         "tool_name":"secret_run","summary":"sudo apt update",
         "tool_input":{"purpose":"Update packages","commands":["sudo apt update"]},
         "fields":[{"key":"password","label":"Password","secret":true}]}
        """#)
        let hub = FakeHub()
        let declineLabel = String(localized: "Decline")
        let result = try await renderLockedPanel(card, hub: hub) { elements in
            elements.contains { $0.id == "secret-run.run" }
                && elements.contains { $0.id == "interaction.field.password" }
                && elements.contains { $0.traits.contains(.button) && $0.label == declineLabel }
        }
        assertLocked(
            result,
            requiredDisabledIDs: ["secret-run.run", "interaction.field.password"],
            requiredDisabledLabels: [declineLabel]
        )
        #expect(hub.sent("POST", "/api/v1/interactions/ix-lock-secret-run/resolve").isEmpty)
    }

    @Test func lockedSecretHandoffFormDisablesAllApprovalButtons() async throws {
        let card = try decodeJSON(#"""
        {"id":"ix-lock-handoff","machine_id":"box","session_id":"s1","kind":"permission",
         "tool_name":"secret_handoff","summary":"Hand off credentials",
         "always_label":"this workspace",
         "tool_input":{"variables":[{"name":"API_TOKEN","provider":"vault","provider_name":"Example Vault","title":"Token"}],
                       "agent":"Build","machine_name":"Box"}}
        """#)
        let hub = FakeHub()
        let denyLabel = String(localized: "Deny")
        let result = try await renderLockedPanel(card, hub: hub) { elements in
            elements.contains { $0.id == "secret-handoff.allow" }
                && elements.contains { $0.id == "secret-handoff.always" }
                && elements.contains { $0.traits.contains(.button) && $0.label == denyLabel }
        }
        assertLocked(
            result,
            requiredDisabledIDs: ["secret-handoff.allow", "secret-handoff.always"],
            requiredDisabledLabels: [denyLabel]
        )
        #expect(hub.sent("POST", "/api/v1/interactions/ix-lock-handoff/resolve").isEmpty)
    }

    @Test func lockedOutboundPermissionFormDisablesInputsAndAnswersAndKeepsCommandExpand() async throws {
        let longCommand = (1...14).map { "line \($0): send outbound update" }.joined(separator: "\n")
        let payload: [String: Any] = [
            "id": "ix-lock-outbound",
            "machine_id": "box",
            "session_id": "s1",
            "kind": "permission",
            "tool_name": "message_send",
            "summary": longCommand,
            "editable_text": "We will ship tomorrow",
            "draft_sha256": "deadbeef",
            "default_sender": "larkcli:bot",
            "sender_options": [[
                "key": "larkcli:bot",
                "label": "Alpha Bot",
                "connector": "larkcli",
                "identity": "bot",
                "chat_scope": "group",
                "disabled": false,
            ]],
            "lint_report": [
                "lang": "en",
                "hard_blocks": [[
                    "code": "UNPROMPTED_COMMITMENT",
                    "msg": "Draft adds a commitment not in the source",
                ]],
            ],
        ]
        let card = try decodeObject(payload)
        let hub = FakeHub()
        let result = try await renderLockedPanel(card, hub: hub) { elements in
            elements.contains { $0.id == "permission.outbound.deny" }
                && elements.contains { $0.id == "permission.outbound.allow" }
                && elements.contains { $0.id == "permission.outbound.deny-explain" }
                && elements.contains { $0.id == "permission.edit-text.toggle" }
                && elements.contains { $0.id == "outbound-sender.option.larkcli:bot" }
                && elements.contains { $0.id == "voice-lint.ack" }
        }
        assertLocked(
            result,
            requiredDisabledIDs: [
                "permission.outbound.deny",
                "permission.outbound.allow",
                "permission.outbound.deny-explain",
                "permission.edit-text.toggle",
                "outbound-sender.option.larkcli:bot",
                "voice-lint.ack",
            ],
            allowedEnabledIDs: ["interaction-fold", "permission-command.expand"]
        )
        #expect(hub.sent("POST", "/api/v1/interactions/ix-lock-outbound/resolve").isEmpty)
    }

    @Test func lockedHeldMessageFormAndRuleSuggestionLineDisableActions() async throws {
        let longText = (1...12).map { "Held message line \($0) from peer session." }.joined(separator: "\n")
        let heldPayload: [String: Any] = [
            "id": "ix-lock-held-msg",
            "machine_id": "box",
            "session_id": "s1",
            "kind": "screen",
            "screen": longText,
            "dialog": [
                "question": "Held message",
                "rev": "rev1",
                "options": [
                    ["key": "1", "label": "Don't deliver"],
                    ["key": "2", "label": "Deliver"],
                ],
                "held": [
                    "cause": "mismatch",
                    "deliver": "2",
                    "deny": "1",
                    "from": "Reviewer",
                    "text": longText,
                ],
            ],
        ]
        let heldCard = try decodeObject(heldPayload)
        let heldHub = FakeHub()
        let heldResult = try await renderLockedPanel(heldCard, hub: heldHub) { elements in
            elements.contains { $0.id == "held-deny" } && elements.contains { $0.id == "held-deliver" }
        }
        assertLocked(
            heldResult,
            requiredDisabledIDs: ["held-deny", "held-deliver"],
            allowedEnabledIDs: ["interaction-fold", "held-text.expand"]
        )
        #expect(heldHub.sent("POST", "/api/v1/interactions/ix-lock-held-msg/resolve").isEmpty)

        let suggestionCard = try decodeJSON(#"""
        {"id":"ix-lock-sug","machine_id":"box","session_id":"s1","kind":"question",
         "suggestion":{"id":"rs_lock_ui","kind":"delegate","text":"Let Persona answer?","scope":{},"creates":"","setting":"agents.delegate","count":3},
         "questions":[{"question":"Pick one","options":[{"label":"Alpha"},{"label":"Beta"}]}]}
        """#)
        let sugHub = FakeHub()
        let sugResult = try await renderLockedPanel(suggestionCard, hub: sugHub) { elements in
            elements.contains { $0.id == "rule-suggestion.always" }
                && elements.contains { $0.id == "rule-suggestion.not-now" }
        }
        assertLocked(
            sugResult,
            requiredDisabledIDs: ["rule-suggestion.always", "rule-suggestion.not-now"]
        )
    }

    @Test func ruleSuggestionLineFollowsCanActOnCardWhenNotCallerLocked() async throws {
        let queuedCard = try decodeJSON(#"""
        {"id":"ix-queued-sug","machine_id":"box","session_id":"s1","kind":"question",
         "answer_delivery":"queued",
         "suggestion":{"id":"rs_queued_ui","kind":"delegate","text":"Let Persona answer?","scope":{},"creates":"","setting":"agents.delegate","count":3},
         "questions":[{"question":"Pick one","options":[{"label":"Alpha"},{"label":"Beta"}]}]}
        """#)
        let approveSessionJSON =
            #"{"machine_id":"box","session_id":"s1","status":"idle","state":"needs_you","cwd":"/tmp/demo","agent":"claude","capabilities":{"read":true,"send":true,"approve":true}}"#
        let queuedResult = try await renderPanel(
            queuedCard,
            sessionJSON: approveSessionJSON,
            locked: false,
            expectCanAnswer: true,
            hub: FakeHub()
        ) { elements in
            elements.contains { $0.id == "rule-suggestion.always" }
                && elements.contains { $0.id == "rule-suggestion.not-now" }
        }
        for id in ["rule-suggestion.always", "rule-suggestion.not-now"] {
            let button = try #require(queuedResult.elements.first { $0.id == id })
            #expect(button.traits.contains(.notEnabled), "Queued card must disable \(id)")
        }

        let readOnlyCard = try decodeJSON(#"""
        {"id":"ix-readonly-sug","machine_id":"box","session_id":"s1","kind":"question",
         "suggestion":{"id":"rs_readonly_ui","kind":"delegate","text":"Let Persona answer?","scope":{},"creates":"","setting":"agents.delegate","count":3},
         "questions":[{"question":"Pick one","options":[{"label":"Alpha"},{"label":"Beta"}]}]}
        """#)
        let readOnlyResult = try await renderPanel(
            readOnlyCard,
            sessionJSON: Self.nonApproveSessionJSON,
            locked: false,
            expectCanAnswer: false,
            hub: FakeHub()
        ) { elements in
            elements.contains { $0.id == "rule-suggestion.always" }
                && elements.contains { $0.id == "rule-suggestion.not-now" }
        }
        for id in ["rule-suggestion.always", "rule-suggestion.not-now"] {
            let button = try #require(readOnlyResult.elements.first { $0.id == id })
            #expect(button.traits.contains(.notEnabled), "Read-only session card must disable \(id)")
        }
    }

    // MARK: Watch recommendation mark (#42000)

    @Test func watchReadOnlyChoiceRowShowsRecommendationMarkWhenRecommended() async throws {
        let pickWord = String(localized: LocalizedStringResource("watch.recommended", defaultValue: "Pick"))

        let recommendedElements = try await renderView(
            WatchReadOnlyChoiceRow(choice: ReadQuestions.Choice(
                id: 0,
                label: "Run now (Recommended)",
                description: "Takes two minutes"
            ))
        ) { elements in
            elements.contains { $0.id == "watch.recommended-tag" }
                && elements.contains { $0.label.contains("Run now") }
        }
        let tag = try #require(recommendedElements.first { $0.id == "watch.recommended-tag" })
        #expect(tag.label == pickWord)
        #expect(recommendedElements.contains { $0.label.contains("• Run now") && !$0.label.contains("(Recommended)") })
        #expect(recommendedElements.contains { $0.label.contains("Takes two minutes") })

        let plainElements = try await renderView(
            WatchReadOnlyChoiceRow(choice: ReadQuestions.Choice(
                id: 1,
                label: "Skip for now",
                description: nil
            ))
        ) { elements in
            elements.contains { $0.label.contains("Skip for now") }
        }
        #expect(!plainElements.contains { $0.id == "watch.recommended-tag" })
        #expect(plainElements.contains { $0.label.contains("• Skip for now") })
    }

    // MARK: Helpers

    private struct RenderResult {
        var elements: [RuntimeCLI.Element]
        var enabledControlIDs: [String]
        /// The selected segment of each segmented control. UIKit leaves it without the "not enabled" trait when the
        /// control is disabled (#42080); whether the control is enabled shows in `enabledControlIDs`.
        var selectedSegments: Set<ObjectIdentifier>
    }

    private func decodeJSON(_ json: String) throws -> Interaction {
        try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    private func decodeObject(_ obj: [String: Any]) throws -> Interaction {
        let data = try JSONSerialization.data(withJSONObject: obj)
        return try JSON.decoder.decode(Interaction.self, from: data)
    }

    private func renderLockedPanel(
        _ fixture: Interaction,
        hub: FakeHub,
        waitFor: ([RuntimeCLI.Element]) -> Bool
    ) async throws -> RenderResult {
        try await renderPanel(fixture, sessionJSON: Self.nonApproveSessionJSON, locked: true, expectCanAnswer: false, hub: hub, waitFor: waitFor)
    }

    private func renderPanel(
        _ fixture: Interaction,
        sessionJSON: String,
        locked: Bool,
        expectCanAnswer: Bool,
        hub: FakeHub,
        waitFor: ([RuntimeCLI.Element]) -> Bool
    ) async throws -> RenderResult {
        let folder = FileManager.default.temporaryDirectory.appending(path: "locked-special-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        let session = try JSON.decoder.decode(Session.self, from: Data(sessionJSON.utf8))
        model.applySessions([MachineRef(group: "", id: fixture.machineID): [session]])
        model.replaceInteractions("", [fixture])
        let card = try #require(model.interactions(for: fixture.sessionKey).first)
        #expect(model.canAnswer(card) == expectCanAnswer)
        #expect(!model.canActOnCard(card))

        try automation(true)
        defer { try? automation(false) }
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        defer { window.isHidden = true }
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 760)

        let view = InteractionPanel(interaction: card, locked: locked)
            .environment(model)
            .environment(\.cardRoom, 844)
            .environment(\.cardArea, 560)
            .dynamicTypeSize(.large)
            .padding(Theme.Space.l)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .background(Theme.pageBackground)
        let host = UIHostingController(rootView: view)
        host.safeAreaRegions = []
        window.rootViewController = host
        window.isHidden = false
        window.layoutIfNeeded()

        var elements: [RuntimeCLI.Element] = []
        for _ in 0..<30 {
            try await Task.sleep(for: .milliseconds(100))
            elements = RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
            if waitFor(elements) { break }
        }
        let enabledControls = allControls(in: window)
            .filter(\.isEnabled)
            .map { $0.accessibilityIdentifier ?? String(describing: type(of: $0)) }
        let selectedSegments = elements
            .filter { $0.traits.contains(.selected) && isInSegmentedControl($0) }
            .map { ObjectIdentifier($0.object) }
        return RenderResult(elements: elements, enabledControlIDs: enabledControls, selectedSegments: Set(selectedSegments))
    }

    private func renderView<V: View>(
        _ content: V,
        waitFor: ([RuntimeCLI.Element]) -> Bool
    ) async throws -> [RuntimeCLI.Element] {
        try automation(true)
        defer { try? automation(false) }
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        defer { window.isHidden = true }
        window.frame = CGRect(x: 0, y: 0, width: 220, height: 180)
        let host = UIHostingController(rootView: content.padding().dynamicTypeSize(.large))
        host.safeAreaRegions = []
        window.rootViewController = host
        window.isHidden = false
        window.layoutIfNeeded()

        var elements: [RuntimeCLI.Element] = []
        for _ in 0..<30 {
            try await Task.sleep(for: .milliseconds(100))
            elements = RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
            if waitFor(elements) { break }
        }
        return elements
    }

    private func assertLocked(
        _ result: RenderResult,
        requiredDisabledIDs: [String],
        requiredDisabledLabels: [String] = [],
        allowedEnabledIDs: Set<String> = ["interaction-fold"]
    ) {
        let elements = result.elements
        #expect(
            elements.contains { $0.id == "interaction-fold" && $0.traits.contains(.button) && !$0.traits.contains(.notEnabled) },
            "Card fold button must stay enabled on a locked card"
        )
        for id in requiredDisabledIDs {
            let match = elements.first { $0.id == id }
            #expect(match != nil, "Expected locked control with id \(id)")
            if let match {
                #expect(match.traits.contains(.notEnabled), "Control \(id) must be disabled when locked")
            }
        }
        for label in requiredDisabledLabels {
            let match = elements.first { $0.traits.contains(.button) && $0.label == label }
            #expect(match != nil, "Expected locked button with label \(label)")
            if let match {
                #expect(match.traits.contains(.notEnabled), "Button \(label) must be disabled when locked")
            }
        }
        for el in elements where el.traits.contains(.button) && !allowedEnabledIDs.contains(el.id)
            && !result.selectedSegments.contains(ObjectIdentifier(el.object)) {
            #expect(el.traits.contains(.notEnabled), "Unexpected enabled button: id=\(el.id) label=\(el.label)")
        }
        #expect(result.enabledControlIDs.isEmpty, "Unexpected enabled UIControls: \(result.enabledControlIDs)")
    }

    private func hasButton(_ label: String, in elements: [RuntimeCLI.Element]) -> Bool {
        elements.contains { $0.traits.contains(.button) && $0.label == label }
    }

    private func isInSegmentedControl(_ element: RuntimeCLI.Element) -> Bool {
        var view = RuntimeCLI.view(of: element.object)
        while let current = view {
            if current is UISegmentedControl { return true }
            view = current.superview
        }
        return false
    }

    private func allControls(in view: UIView) -> [UIControl] {
        var out: [UIControl] = []
        if let control = view as? UIControl { out.append(control) }
        for subview in view.subviews { out.append(contentsOf: allControls(in: subview)) }
        return out
    }

    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(handle) }
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }
}
