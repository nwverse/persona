import Foundation
import struct MarkdownUI.MarkdownContent
import PersonaKit
import Testing
import UIKit
@testable import Persona

@MainActor
struct PeopleLookupTests {
    private final class Clock {
        var now = Date(timeIntervalSince1970: 1_800_000_000)
    }

    private static let availableState = #"{"available":true,"providers":[{"extension":"github","contribution":"github","name":"GitHub","prefixes":["github"]}]}"#
    private static let unavailableState = #"{"available":false,"providers":[]}"#

    private func makeModel(
        _ hub: FakeHub,
        features: @escaping () -> Set<String> = { [PeopleLookupModel.feature] },
        clock: Clock = Clock(),
        language: String = "zh-Hans"
    ) -> PeopleLookupModel {
        let client = hub.client
        return PeopleLookupModel(deps: .init(
            api: { client },
            features: features,
            now: { clock.now },
            language: { language },
            debounce: .zero
        ))
    }

    @Test func inertWithoutFeatureFlag() async {
        let hub = FakeHub()
        hub.on("GET", PeopleLookupModel.statePath, json: Self.availableState)
        hub.on("POST", PeopleLookupModel.resolvePath, json: #"{"matches":[]}"#)

        let model = makeModel(hub, features: { [] })
        model.ask(["alice_lin", "@octocat"])
        await model.settle()

        #expect(hub.sent("GET", PeopleLookupModel.statePath).isEmpty)
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).isEmpty)
        #expect(model.resolved("alice_lin") == nil)
    }

    @Test func inertWhenStateUnavailableOrMissing() async {
        let hub = FakeHub()
        hub.on("GET", PeopleLookupModel.statePath, json: Self.unavailableState)
        hub.on("POST", PeopleLookupModel.resolvePath, json: #"{"matches":[]}"#)

        let model = makeModel(hub)
        model.ask(["alice_lin"])
        await model.settle()

        #expect(hub.sent("GET", PeopleLookupModel.statePath).count == 1)
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).isEmpty)
        #expect(model.resolved("alice_lin") == nil)
    }

    @Test func debouncesDeduplicatesAndChunksBatchesAtThirty() async throws {
        let hub = FakeHub()
        hub.on("GET", PeopleLookupModel.statePath, json: Self.availableState)
        var batchSizes: [Int] = []
        hub.on("POST", PeopleLookupModel.resolvePath) { req in
            let body = try #require(req.body)
            let obj = try #require(try JSONSerialization.jsonObject(with: body) as? [String: Any])
            let queries = try #require(obj["queries"] as? [String])
            batchSizes.append(queries.count)
            let matches: [[String: Any]] = queries.map { q in
                [
                    "query": q,
                    "extension": "github",
                    "contribution": "github",
                    "id": "id_\(q)",
                    "name": "Name \(q)",
                    "source_label": "GitHub",
                ]
            }
            return try JSONSerialization.data(withJSONObject: ["matches": matches])
        }

        let model = makeModel(hub)
        let queries = (1...45).map { "user_\($0)" }
        model.ask(queries)
        model.ask(["user_1", "user_2"]) // duplicate while waiting
        await model.settle()

        #expect(batchSizes.sorted() == [15, 30])
        #expect(model.resolved("user_1")?.name == "Name user_1")
        #expect(model.resolved("user_45")?.name == "Name user_45")
    }

    @Test func positiveAndNegativeCacheTTLsAndTransientFailureDoesNotPoisonNegativeCache() async throws {
        let hub = FakeHub()
        let clock = Clock()
        hub.on("GET", PeopleLookupModel.statePath, json: Self.availableState)
        var failNext = true
        var includeBob = false

        hub.on("POST", PeopleLookupModel.resolvePath) { req in
            if failNext {
                failNext = false
                throw APIError(status: 503, message: "temporary outage")
            }
            let body = try #require(req.body)
            let obj = try #require(try JSONSerialization.jsonObject(with: body) as? [String: Any])
            let queries = try #require(obj["queries"] as? [String])
            var matches: [[String: Any]] = []
            if queries.contains("alice") {
                matches.append([
                    "query": "alice", "extension": "lark", "contribution": "directory",
                    "id": "u_alice", "name": "Alice", "handle": "@alice", "source_label": "Lark",
                ])
            }
            if includeBob && queries.contains("bob") {
                matches.append([
                    "query": "bob", "extension": "lark", "contribution": "directory",
                    "id": "u_bob", "name": "Bob", "handle": "@bob", "source_label": "Lark",
                ])
            }
            return try JSONSerialization.data(withJSONObject: ["matches": matches])
        }

        let model = makeModel(hub, clock: clock)

        // 1. Transient error must not write negative cache.
        model.ask(["alice", "bob"])
        await model.settle()
        #expect(model.resolved("alice") == nil)
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 1)

        // 2. Immediate retry succeeds: alice positive-cached, bob negative-cached.
        model.ask(["alice", "bob"])
        await model.settle()
        #expect(model.resolved("alice")?.name == "Alice")
        #expect(model.resolved("bob") == nil)
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 2)

        // 3. Within 60s both positive and negative caches suppress network calls.
        clock.now = clock.now.addingTimeInterval(30)
        includeBob = true
        model.ask(["alice", "bob"])
        await model.settle()
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 2)

        // 4. Past 60s negative TTL expires (bob resolves), while alice remains cached (< 5m).
        clock.now = clock.now.addingTimeInterval(35)
        model.ask(["alice", "bob"])
        await model.settle()
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 3)
        #expect(model.resolved("bob")?.name == "Bob")

        // 5. Past 5m positive TTL expires and re-queries alice.
        clock.now = clock.now.addingTimeInterval(5 * 60)
        model.ask(["alice"])
        await model.settle()
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 4)
    }

    @Test func reconnectResumedKeepsCacheAndNonResumedOrChangedEventClearsCache() async {
        let hub = FakeHub()
        var available = true
        hub.on("GET", PeopleLookupModel.statePath) { _ in
            Data((available ? Self.availableState : Self.unavailableState).utf8)
        }
        hub.on("POST", PeopleLookupModel.resolvePath) { _ in
            let body = available
                ? #"{"matches":[{"query":"@alice","extension":"github","contribution":"github","id":"alice","name":"Alice","handle":"@alice","source_label":"GitHub"}]}"#
                : #"{"matches":[]}"#
            return Data(body.utf8)
        }

        let model = makeModel(hub)
        model.ask(["@alice"])
        await model.settle()
        #expect(model.resolved("@alice")?.name == "Alice")
        let revBefore = model.revision

        // Resumed hello keeps positive cache intact.
        model.handleHello(resumed: true)
        #expect(model.resolved("@alice")?.name == "Alice")
        #expect(model.revision == revBefore)

        // Non-resumed hello clears positive cache and bumps invalidationRevision.
        let invBefore = model.invalidationRevision
        available = false
        model.handleHello(resumed: false)
        #expect(model.resolved("@alice") == nil)
        #expect(model.revision > revBefore)
        #expect(model.invalidationRevision > invBefore)

        // LiveConnection decodes `people_lookup_changed` event.
        let event = ServerEvent.decode(Data(#"{"type":"people_lookup_changed"}"#.utf8))
        guard case .peopleLookupChanged? = event else {
            Issue.record("expected .peopleLookupChanged")
            return
        }
    }

    @Test func fetchCardPassesAcceptLanguageAndDirectChatEncodesRoute() async throws {
        let hub = FakeHub()
        hub.on("POST", PeopleLookupModel.cardPath) { req in
            #expect(req.headers["Accept-Language"] == "ja")
            let body = try #require(req.body)
            let sent = try #require(try JSONSerialization.jsonObject(with: body) as? [String: String])
            #expect(sent == ["extension": "larkx", "contribution": "directory", "id": "ou_123"])
            return Data(#"{"found":true,"name":"Alice Lin","handle":"@alice","source_label":"Lark","card_fields":[{"label":"部署","value":"Engineering"}],"actions":[{"kind":"open_chat","label":"メッセージ","messaging_source":"lark","user_id":"ou_123"}]}"#.utf8)
        }
        hub.on("POST", "/api/v1/messaging/lark/users/ou_123/chat", json: #"{"conversation_id":"oc_999"}"#)

        let model = makeModel(hub, language: "ja")
        let person = ResolvedPerson(
            query: "alice",
            extensionID: "larkx",
            contribution: "directory",
            id: "ou_123",
            name: "Alice",
            sourceLabel: "Lark",
            hasCard: true
        )
        let card = try await model.fetchCard(for: person)
        #expect(card.found)
        #expect(card.name == "Alice Lin")
        #expect(card.cardFields == [PeopleLookupField(label: "部署", value: "Engineering")])
        #expect(card.actions.first?.kind == .openChat)

        let conversationID = try await model.openDirectChat(source: "lark", userID: "ou_123")
        #expect(conversationID == "oc_999")
        #expect(PeopleLookupModel.directChatPath(source: "lark", userID: "a/b c") == "/api/v1/messaging/lark/users/a%2Fb%20c/chat")
    }

    @Test func cardPresentationMergesFullCardAndValidatesHTTPSURLs() {
        let summary = ResolvedPerson(
            query: "@octocat",
            extensionID: "github",
            contribution: "github",
            id: "octocat",
            name: "Octo",
            handle: "@octocat",
            url: "http://insecure.example.com/octocat",
            sourceLabel: "GitHub",
            cardFields: [PeopleLookupField(label: "Org", value: "Old")],
            actions: [
                PeopleLookupAction(kind: .openURL, label: "Bad", url: "javascript:alert(1)"),
            ],
            hasCard: true
        )
        let fullCard = PeopleLookupCard(
            found: true,
            name: "The Octocat",
            handle: "@octocat",
            subtitle: "Mascot",
            avatarURL: "/api/v1/avatars/github/octo",
            url: "https://github.com/octocat",
            sourceLabel: "GitHub",
            cardFields: [PeopleLookupField(label: "Company", value: "GitHub")],
            actions: [
                PeopleLookupAction(kind: .copyID, label: "Copy login", value: "octocat"),
                PeopleLookupAction(kind: .openChat, label: "Send message", messagingSource: "lark", userID: "ou_1"),
            ]
        )

        let merged = PersonCardPresentation.resolve(
            person: summary,
            card: fullCard,
            copyIDLabel: "Copy ID",
            copyHandleLabel: "Copy handle",
            openProfileLabel: "Open profile"
        )
        #expect(merged.displayName == "The Octocat")
        #expect(merged.secondaryIdentifier == "@octocat")
        #expect(merged.subtitle == "Mascot")
        #expect(merged.avatarURL == "/api/v1/avatars/github/octo")
        #expect(merged.fields == [PeopleLookupField(label: "Company", value: "GitHub")])
        #expect(merged.copyAction == .init(label: "Copy login", value: "octocat"))
        #expect(merged.externalAction == .init(label: "Open profile", url: URL(string: "https://github.com/octocat")!))
        #expect(merged.chatAction == .init(label: "Send message", messagingSource: "lark", userID: "ou_1"))

        #expect(PersonCardPresentation.safeHTTPSURL("https://example.com/u") != nil)
        #expect(PersonCardPresentation.safeHTTPSURL("http://example.com/u") == nil)
        #expect(PersonCardPresentation.safeHTTPSURL("https://user:pass@example.com/u") == nil)
        #expect(PersonCardPresentation.safeHTTPSURL("javascript:alert(1)") == nil)
    }

    @Test func unknownActionKindsAreGracefullyIgnoredAndOpenChatIsGatedByMessagingSource() throws {
        // Unknown action kinds decode cleanly without breaking the whole card.
        let json = """
        {
          "found": true,
          "name": "Alice",
          "actions": [
            {"kind": "future_action_v2", "label": "Future"},
            {"kind": "open_chat", "label": "Chat Slack", "messaging_source": "slack_unsupported", "user_id": "u_1"},
            {"kind": "copy_id", "label": "Copy ID", "value": "u_1"}
          ]
        }
        """
        let card = try JSONDecoder().decode(PeopleLookupCard.self, from: Data(json.utf8))
        #expect(card.found)
        #expect(card.actions.count == 3)
        #expect(card.actions[0].kind == .unknown("future_action_v2"))

        let summary = ResolvedPerson(
            query: "alice",
            extensionID: "dir",
            contribution: "dir",
            id: "u_1",
            name: "Alice",
            sourceLabel: "Directory",
            hasCard: true
        )
        // Unsupported messaging source is hidden on iOS.
        let gated = PersonCardPresentation.resolve(person: summary, card: card)
        #expect(gated.chatAction == nil)
        #expect(gated.copyAction == .init(label: "Copy ID", value: "u_1"))

        // Built-in lark/feishu sources and explicitly registered hub messaging sources are allowed.
        #expect(PersonCardPresentation.supportsOpenChat(source: "lark"))
        #expect(PersonCardPresentation.supportsOpenChat(source: "feishu"))
        #expect(!PersonCardPresentation.supportsOpenChat(source: "slack_unsupported"))
        #expect(PersonCardPresentation.supportsOpenChat(source: "slack_unsupported", registeredMessagingSources: ["slack_unsupported"]))
    }

    @Test func inlinePersonPillSeparatesFromWebLinksAndCopiesWithoutPillMark() {
        let person = ResolvedPerson(
            query: "alice_lin",
            extensionID: "larkx",
            contribution: "directory",
            id: "ou_alice",
            name: "Alice Lin",
            sourceLabel: "Lark"
        )
        let rewritten = PersonMarkdown.linked("Ask `alice_lin` today", resolved: ["alice_lin": "Alice Lin"]).markdown
        let words = DrawnWords.of(MarkdownContent(lines: rewritten))

        // Person pill links stay out of `words.links` (web/file long-press) and populate `words.personLinks` + `words.taken`.
        #expect(words.links.isEmpty)
        #expect(words.personLinks.count == 1)
        #expect(!words.taken.isEmpty)

        let runs = InlinePersonPills.runs(in: words, people: ["alice_lin": person], displayScale: 2)
        #expect(runs.count == 1)
        #expect(runs[0].pill.name == "Alice Lin")
        #expect(runs[0].pill.initial == "A")

        // Lifted text selection strips `PersonRefs.pillMark` when copied.
        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let attributed = ReplyText.attributed(rewritten, look: look, width: 320)
        #expect(ReplyText.copyText(attributed) == "Ask Alice Lin today")
    }

    @Test func presenterPromotesDirectConversationAfterCardSheetDismisses() {
        let presenter = PersonCardPresenter()
        let person = ResolvedPerson(
            query: "alice_lin",
            extensionID: "larkx",
            contribution: "directory",
            id: "ou_alice",
            name: "Alice Lin",
            sourceLabel: "Lark"
        )
        let chat = LarkConversation(id: "oc_123", name: "Alice Lin", isGroup: false, sourceID: "lark", sourceName: "Lark")

        presenter.open(person)
        #expect(presenter.activePerson == person)
        #expect(presenter.openedConversation == nil)

        presenter.openConversation(chat)
        #expect(presenter.activePerson == nil)
        #expect(presenter.openedConversation == nil, "waits for card sheet dismissal before presenting chat sheet")

        presenter.promotePendingConversation()
        #expect(presenter.openedConversation == chat)
    }

    @Test func transientStateFailureDoesNotWriteNegativeCacheAndImmediateRetryResolves() async {
        let hub = FakeHub()
        let clock = Clock()
        var failState = true
        hub.on("GET", PeopleLookupModel.statePath) { _ in
            if failState {
                failState = false
                throw APIError(status: 503, message: "state temporarily unavailable")
            }
            return Data(Self.availableState.utf8)
        }
        hub.on("POST", PeopleLookupModel.resolvePath, json: #"{"matches":[{"query":"alice_lin","extension":"github","contribution":"github","id":"alice","name":"Alice Lin","source_label":"GitHub"}]}"#)

        let model = makeModel(hub, clock: clock)

        // 1. First `/state` throws a transient 503: must NOT write a 60s negative cache entry.
        model.ask(["alice_lin"])
        await model.settle()
        #expect(hub.sent("GET", PeopleLookupModel.statePath).count == 1)
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).isEmpty)
        #expect(model.resolved("alice_lin") == nil)

        // 2. Without advancing the clock, next `ask` retries `/state` (now available) and resolves immediately.
        model.ask(["alice_lin"])
        await model.settle()
        #expect(hub.sent("GET", PeopleLookupModel.statePath).count == 2)
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 1)
        #expect(model.resolved("alice_lin")?.name == "Alice Lin")
    }

    @Test func inflightStateProbeDeduplicatesSameQueryAcrossDebounceWindows() async {
        let hub = FakeHub()
        var releaseState: CheckedContinuation<Data, Error>?
        hub.onAsync("GET", PeopleLookupModel.statePath) { _ in
            try await withCheckedThrowingContinuation { continuation in
                releaseState = continuation
            }
        }
        hub.on("POST", PeopleLookupModel.resolvePath, json: #"{"matches":[{"query":"alice_lin","extension":"github","contribution":"github","id":"alice","name":"Alice Lin","source_label":"GitHub"}]}"#)

        let client = hub.client
        let model = PeopleLookupModel(deps: .init(
            api: { client },
            features: { [PeopleLookupModel.feature] },
            now: { Date(timeIntervalSince1970: 1_800_000_000) },
            language: { "en" },
            debounce: .milliseconds(15)
        ))

        // First debounce window flushes and blocks inside `/state`.
        model.ask(["alice_lin"])
        for _ in 0..<20 where releaseState == nil {
            try? await Task.sleep(for: .milliseconds(10))
        }
        #expect(releaseState != nil)

        // Second debounce window asks for the same query while `/state` is still pending.
        model.ask(["alice_lin"])
        try? await Task.sleep(for: .milliseconds(35))

        // Release `/state` and wait for all batches to complete: only 1 `/resolve` call must be sent.
        releaseState?.resume(returning: Data(Self.availableState.utf8))
        await model.settle()

        #expect(hub.sent("GET", PeopleLookupModel.statePath).count == 1)
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 1)
        #expect(model.resolved("alice_lin")?.name == "Alice Lin")
    }

    @Test func expiredPositiveCacheRemainsReadableForCardTapAndTriggersSilentRefresh() async {
        let hub = FakeHub()
        let clock = Clock()
        var version = 1
        hub.on("GET", PeopleLookupModel.statePath, json: Self.availableState)
        hub.on("POST", PeopleLookupModel.resolvePath) { _ in
            let name = version == 1 ? "Alice Lin" : "Alice Lin Updated"
            return Data(#"{"matches":[{"query":"alice_lin","extension":"github","contribution":"github","id":"alice","name":"\#(name)","source_label":"GitHub","has_card":true}]}"#.utf8)
        }

        let model = makeModel(hub, clock: clock)
        model.ask(["alice_lin"])
        await model.settle()
        #expect(model.resolved("alice_lin")?.name == "Alice Lin")
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 1)

        // Advance past the 5-minute positive TTL: rendered pill remains visible and tappable.
        clock.now = clock.now.addingTimeInterval(PeopleLookupModel.positiveTTL + 30)
        version = 2
        #expect(model.resolvedMap(for: ["alice_lin"])["alice_lin"]?.name == "Alice Lin")

        let tapped = model.resolved("alice_lin", refreshIfExpired: true)
        #expect(tapped?.name == "Alice Lin")

        // Background silent refresh updates the cached summary once settled.
        await model.settle()
        #expect(hub.sent("POST", PeopleLookupModel.resolvePath).count == 2)
        #expect(model.resolved("alice_lin")?.name == "Alice Lin Updated")
    }
}
