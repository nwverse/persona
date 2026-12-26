import Foundation
import os
import Testing
@testable import Persona
import PersonaWire

/// Cards only another app takes the answer to (`terminal_only: true` + `answer_in: "orca"`, #41220) and Claude
/// permission mode narrowing (`capabilities.permission_modes` alongside `modes: true`).
@MainActor
struct CardToReadTests {
    private func decodeInteraction(_ json: String) throws -> Interaction {
        try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    private func decodeSession(_ extra: String = "", status: String = "idle") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s1","status":"\#(status)","state":"needs_you","cwd":"/tmp/demo"\#(extra)}"#.utf8))
    }

    private func orcaCard(id: String = "ix-orca", kind: String, body: String, answerIn: String? = "orca",
                          terminalOnly: Bool? = true, minute: Int = 0) throws -> Interaction {
        var fields = [
            #""id":"\#(id)""#,
            #""machine_id":"box""#,
            #""session_id":"s1""#,
            #""kind":"\#(kind)""#,
            String(format: #""created_at":"2026-12-20T08:%02d:00Z""#, minute),
        ]
        if let terminalOnly { fields.append(#""terminal_only":\#(terminalOnly)"#) }
        if let answerIn { fields.append(#""answer_in":"\#(answerIn)""#) }
        if !body.isEmpty { fields.append(body) }
        return try decodeInteraction("{" + fields.joined(separator: ",") + "}")
    }

    // MARK: Model decoding, round-trip & older servers

    @Test func answerInDecodesRoundTripsAndHandlesUnknownOrAbsentValues() throws {
        let orca = try orcaCard(kind: "permission", body: #""tool_name":"Bash","summary":"git status""#)
        #expect(orca.terminalOnly == true)
        #expect(orca.answerIn == .orca)
        #expect(orca.answeredElsewhere)
        #expect(orca.readInApp == .orca)
        #expect(orca.codexSourceBlock == .answerInApp(.orca))

        // Survives snapshot cache round-trip.
        let roundTripped = try JSON.decoder.decode(Interaction.self, from: JSON.encoder.encode(orca))
        #expect(roundTripped.terminalOnly == true)
        #expect(roundTripped.answerIn == .orca)
        #expect(roundTripped.readInApp == .orca)

        // Unknown future app name: stays locked, answeredElsewhere is true, falls back to generic computer wording.
        let future = try orcaCard(kind: "permission", body: #""tool_name":"Bash","summary":"ls""#, answerIn: "future-app")
        #expect(future.answerIn == .unknown("future-app"))
        #expect(future.answeredElsewhere)
        #expect(future.readInApp == nil)
        #expect(future.codexSourceBlock == .computer)
        let futureRT = try JSON.decoder.decode(Interaction.self, from: JSON.encoder.encode(future))
        #expect(futureRT.answerIn == .unknown("future-app"))

        // Empty or whitespace answer_in is ignored.
        let blank = try orcaCard(kind: "permission", body: #""tool_name":"Bash","summary":"ls""#, answerIn: "  ")
        #expect(blank.answerIn == nil)
        #expect(!blank.answeredElsewhere)
        #expect(blank.readInApp == nil)
        #expect(blank.codexSourceBlock == .computer)

        // Malformed non-string answer_in never drops the interaction.
        let malformed = try decodeInteraction(
            #"{"id":"ix-odd","machine_id":"box","session_id":"s1","kind":"permission","tool_name":"Bash","summary":"ls","terminal_only":true,"answer_in":42}"#)
        #expect(malformed.terminalOnly == true)
        #expect(malformed.answerIn == nil)
        #expect(malformed.codexSourceBlock == .computer)

        // Older server without terminal_only or answer_in: everything behaves as before.
        let legacy = try orcaCard(kind: "permission", body: #""tool_name":"Bash","summary":"ls""#, answerIn: nil, terminalOnly: nil)
        #expect(legacy.terminalOnly == nil)
        #expect(legacy.answerIn == nil)
        #expect(!legacy.answeredElsewhere)
        #expect(legacy.readInApp == nil)
        #expect(legacy.codexSourceBlock == nil)

        // answer_in without terminal_only is NOT treated as answeredElsewhere or readInApp.
        let notLocked = try orcaCard(kind: "permission", body: #""tool_name":"Bash","summary":"ls""#, answerIn: "orca", terminalOnly: false)
        #expect(!notLocked.answeredElsewhere)
        #expect(notLocked.readInApp == nil)
        #expect(notLocked.codexSourceBlock == nil)
    }

    @Test func answerInOrcaMessageMatchesLocalizedWordingAndBlocksResolving() throws {
        let orca = try orcaCard(kind: "permission", body: #""tool_name":"Bash","summary":"git status""#)
        let approveSession = try decodeSession(#","agent":"claude","capabilities":{"read":true,"send":true,"approve":true,"interrupt":true}"#)
        #expect(!orca.canAnswer(session: approveSession))
        #expect(orca.answerBlock(session: approveSession) == .answerInApp(.orca))
        let block = try #require(orca.answerBlock(session: approveSession))
        #expect(block.isAnswerInApp)
        #expect(block.message.contains("Orca"))
        #expect(block.message == String(localized: "This version of \("Orca") takes the answer only in \("Orca") itself, on the computer or in its phone app."))

        // Even sessionless cards with terminal_only + answer_in cannot be answered here.
        let sessionless = try decodeInteraction(
            #"{"id":"ix-sl","machine_id":"box","session_id":"","kind":"permission","tool_name":"Bash","summary":"ls","terminal_only":true,"answer_in":"orca"}"#)
        #expect(!sessionless.canAnswer(session: nil))
        #expect(sessionless.answerBlock(session: nil) == .answerInApp(.orca))
    }

    @Test func replaceInteractionsPreservesAndUpdatesAnswerIn() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "card-to-read-replace-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()

        let initial = try orcaCard(id: "ix-same", kind: "permission", body: #""tool_name":"Bash","summary":"git status""#,
                                   answerIn: nil, terminalOnly: nil)
        model.replaceInteractions("", [initial])
        #expect(model.pendingInteractions.first?.answerIn == nil)

        let updated = try orcaCard(id: "ix-same", kind: "permission", body: #""tool_name":"Bash","summary":"git status""#,
                                   answerIn: "orca", terminalOnly: true)
        model.replaceInteractions("", [updated])
        #expect(model.pendingInteractions.first?.terminalOnly == true)
        #expect(model.pendingInteractions.first?.answerIn == .orca)
        #expect(model.pendingInteractions.first?.readInApp == .orca)
    }

    // MARK: Flattened & structured ReadQuestions parsing (#41220, #42000)

    private func questionInteraction(
        id: String = "ix-q",
        questions: [Question]?,
        terminalOnly: Bool? = true,
        answerIn: AnswerApp? = .orca
    ) -> Interaction {
        Interaction(
            id: id,
            machineID: "box",
            sessionID: "s1",
            kind: .question,
            questions: questions,
            terminalOnly: terminalOnly,
            answerIn: answerIn
        )
    }

    @Test func readQuestionsParsesExactFlattenedOrcaThreeQuestionPayload() throws {
        let flat = """
        1. Which branch should receive the fix?
        • release — Backport to the release branch
        • main — Keep only on main

        2. Should we run the smoke suite?
        • Run now (Recommended) — Takes about two minutes
        • Skip for now

        3. Include a release note?
        • Add entry — Short user-facing summary
        • Internal only
        """
        let q = Question(question: flat, header: nil, multiSelect: false, options: [])
        let card = questionInteraction(questions: [q], terminalOnly: true, answerIn: .orca)
        let blocks = ReadQuestions.parse(card)
        #expect(blocks.count == 3)
        #expect(ReadQuestions.isMulti(card))
        #expect(blocks[0].question == "1. Which branch should receive the fix?")
        #expect(blocks[0].options.map(\.label) == ["release", "main"])
        #expect(blocks[0].options.map(\.description) == ["Backport to the release branch", "Keep only on main"])
        #expect(blocks[1].question == "2. Should we run the smoke suite?")
        #expect(blocks[1].options.map(\.label) == ["Run now (Recommended)", "Skip for now"])
        #expect(blocks[1].options.map(\.description) == ["Takes about two minutes", nil])
        #expect(blocks[2].question == "3. Include a release note?")
        #expect(blocks[2].options.map(\.label) == ["Add entry", "Internal only"])
        #expect(blocks[2].options.map(\.description) == ["Short user-facing summary", nil])

        let copy = ReadQuestions.plainText(blocks)
        #expect(copy.contains("1. Which branch should receive the fix?"))
        #expect(copy.contains("• release — Backport to the release branch"))
        #expect(copy.contains("2. Should we run the smoke suite?"))
        #expect(copy.contains("• Skip for now"))
        #expect(copy.contains("3. Include a release note?"))
        #expect(copy.contains("• Internal only"))

        // Exact server format with zero options per question and multiline prompts also parses cleanly.
        let openEnded = Question(
            question: "1. First line\ncontinued\n\n2. Second question?",
            header: nil,
            multiSelect: false,
            options: []
        )
        let openBlocks = ReadQuestions.parse(questionInteraction(questions: [openEnded], terminalOnly: true, answerIn: .orca))
        #expect(openBlocks.count == 2)
        #expect(openBlocks[0].question == "1. First line\ncontinued")
        #expect(openBlocks[0].options.isEmpty)
        #expect(openBlocks[1].question == "2. Second question?")
        #expect(openBlocks[1].options.isEmpty)
    }

    @Test func readQuestionsKeepsThreeParagraphQuestionWithHeaderAndBodyIntact() {
        let threeParagraphs = """
        First paragraph sets the context.

        Second paragraph explains the trade-off.

        Third paragraph asks what you prefer?
        """
        let q = Question(
            question: threeParagraphs,
            header: "Release plan",
            multiSelect: false,
            options: [],
            body: "Supporting rollout details",
            bodyFormat: "markdown"
        )
        for (terminalOnly, answerIn) in [(Optional(true), Optional(AnswerApp.orca)), (nil, nil), (Optional(true), nil)] {
            let card = questionInteraction(questions: [q], terminalOnly: terminalOnly, answerIn: answerIn)
            let blocks = ReadQuestions.parse(card)
            #expect(blocks.count == 1)
            #expect(!ReadQuestions.isMulti(card))
            #expect(blocks[0].header == "Release plan")
            #expect(blocks[0].question == threeParagraphs)
            #expect(blocks[0].body == "Supporting rollout details")
            #expect(blocks[0].bodyFormat == "markdown")
            #expect(blocks[0].options.isEmpty)
        }

        // Even without header or body, an ordinary multi-paragraph question on an Orca card is never split.
        let plainThree = Question(question: threeParagraphs, header: nil, multiSelect: false, options: [])
        let orcaPlain = questionInteraction(questions: [plainThree], terminalOnly: true, answerIn: .orca)
        #expect(ReadQuestions.parse(orcaPlain).count == 1)
        #expect(ReadQuestions.parse(orcaPlain).first?.question == threeParagraphs)
        #expect(!ReadQuestions.isMulti(orcaPlain))

        // Numbered text on a card NOT answered elsewhere (ordinary or terminal_only without answer_in) stays intact.
        let numbered = Question(question: "1. First\n• A\n\n2. Second\n• B", header: nil, multiSelect: false, options: [])
        let ordinaryCard = questionInteraction(questions: [numbered], terminalOnly: nil, answerIn: nil)
        #expect(ReadQuestions.parse(ordinaryCard).count == 1)
        #expect(!ReadQuestions.isMulti(ordinaryCard))
        let terminalOnlyNoApp = questionInteraction(questions: [numbered], terminalOnly: true, answerIn: nil)
        #expect(ReadQuestions.parse(terminalOnlyNoApp).count == 1)
        #expect(!ReadQuestions.isMulti(terminalOnlyNoApp))

        // Non-exact payloads on an Orca card fall back to the structured question without losing header or body.
        let nonExactPayloads: [Question] = [
            Question(question: "1. First\n• A\n\n2. Second\n• B", header: "Notes", multiSelect: false, options: []),
            Question(question: "1. First\n• A\n\n2. Second\n• B", header: nil, multiSelect: false, options: [], body: "Context"),
            Question(question: "1. First\n• A\n\n2. Second\n• B", header: nil, multiSelect: true, options: []),
            Question(question: "1. First\n• A\n\n3. Third\n• C", header: nil, multiSelect: false, options: []),
            Question(question: "2. Second\n• A\n\n3. Third\n• B", header: nil, multiSelect: false, options: []),
            Question(question: "1. First\n• A\nTrailing prose\n\n2. Second\n• B", header: nil, multiSelect: false, options: []),
            Question(question: "1. First\n•   \n\n2. Second\n• B", header: nil, multiSelect: false, options: []),
            Question(question: "1. First\n•  — desc\n\n2. Second\n• B", header: nil, multiSelect: false, options: []),
            Question(question: "1. First\n• A —   \n\n2. Second\n• B", header: nil, multiSelect: false, options: []),
            Question(question: "1.   \n• A\n\n2. Second\n• B", header: nil, multiSelect: false, options: []),
            Question(question: "1. Only one\n• Choice A", header: nil, multiSelect: false, options: []),
        ]
        for candidate in nonExactPayloads {
            let card = questionInteraction(questions: [candidate], terminalOnly: true, answerIn: .orca)
            let blocks = ReadQuestions.parse(card)
            #expect(blocks.count == 1, "unexpected split for: \(candidate.question)")
            #expect(!ReadQuestions.isMulti(card))
            #expect(blocks[0].question == candidate.question)
            #expect(blocks[0].header == candidate.header)
            #expect(blocks[0].body == candidate.body)
        }
    }

    @Test func readQuestionsHandlesStructuredSingleAndMultipleQuestions() {
        let q1 = Question(question: "Pick a format", header: "Output", multiSelect: false,
                          options: [QuestionOption(label: "JSON", description: "Machine-readable"),
                                    QuestionOption(label: "Text", description: "")])
        let q2 = Question(question: "Include timestamps?", header: "Timing", multiSelect: false,
                          options: [QuestionOption(label: "Yes"), QuestionOption(label: "No")])
        let multiCard = questionInteraction(questions: [q1, q2])
        let multi = ReadQuestions.parse(multiCard)
        #expect(multi.count == 2)
        #expect(ReadQuestions.isMulti(multiCard))
        #expect(multi[0].header == "Output")
        #expect(multi[0].options[1].description == nil)
        #expect(multi[1].header == "Timing")

        let singleCard = questionInteraction(questions: [q1])
        let single = ReadQuestions.parse(singleCard)
        #expect(single.count == 1)
        #expect(!ReadQuestions.isMulti(singleCard))
        #expect(single[0].options.map(\.label) == ["JSON", "Text"])

        let emptyCard = questionInteraction(questions: nil)
        #expect(ReadQuestions.parse(emptyCard).isEmpty)
        #expect(!ReadQuestions.isMulti(emptyCard))
    }

    // MARK: Non-resolve card actions refuse locked & supervisor-held cards (#42000)

    private func makeWebPublishCard(
        id: String = "ix-wp",
        terminalOnly: Bool? = nil,
        answerIn: AnswerApp? = nil,
        questionSourceUnavailable: Bool? = nil,
        answerDelivery: String? = nil
    ) -> Interaction {
        let input: [String: JSONValue] = [
            "draft_id": .string("draft_1"),
            "revision": .number(7),
            "content_sha256": .string("sha-v1"),
            "preview_url": .string("https://pages.example.com/p/fixture/"),
            "title": .string("Trip itinerary"),
            "summary": .string("Interactive guide"),
            "network_level": .string("open"),
            "allow_downloads": .bool(false),
            "suggested_expiry_days": .number(7),
            "allow_auto_update_opt_in": .bool(true),
            "file_count": .number(2),
            "total_bytes": .number(512),
            "warnings": .array([]),
        ]
        return Interaction(
            id: id,
            machineID: "box",
            sessionID: "s1",
            kind: .question,
            toolName: WebPublishing.toolName,
            terminalOnly: terminalOnly,
            answerIn: answerIn,
            questionSourceUnavailable: questionSourceUnavailable,
            answerDelivery: answerDelivery,
            toolInput: .object(input)
        )
    }

    @Test func webPublishActionsRefuseLockedCardsAndAllowUnlockedCards() async throws {
        let artifactJSON = """
        {"artifact":{"artifact_id":"art_1","title":"Trip itinerary","summary":"Interactive guide","status":"active","expired":false,
        "current_version":1,"revision":8,"network_level":"open","allow_downloads":false,"entry_path":"index.html",
        "content_sha256":"sha-v1","total_bytes":512,"file_count":2,"auto_update_enabled":false,"can_toggle_auto_update":true,
        "view_count":0,"url":"https://pages.example.com/s/live_token/","expires_at":"2027-01-07T08:00:00Z",
        "created_at":"2026-12-06T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"}}
        """
        let declinedJSON = """
        {"draft":{"draft_id":"draft_1","source_kind":"assistant_tool","allow_auto_update_opt_in":false,"status":"declined",
        "title":"Trip itinerary","network_level":"open","allow_downloads":false,"entry_path":"index.html",
        "content_sha256":"sha-v1","total_bytes":512,"file_count":2,"warnings":[],"suggested_expiry_days":7,
        "revision":8,"expires_at":"2026-12-14T08:00:00Z","created_at":"2026-12-07T08:00:00Z","updated_at":"2026-12-07T08:00:00Z"}}
        """
        let configJSON = """
        {"enabled":true,"public_origin":"https://pages.example.com","mode":"path","default_network":"standard",
        "default_allow_downloads":false,"default_expiry_days":7,"globally_paused":false,"limits":{
        "max_site_bytes":52428800,"max_file_bytes":10485760,"max_files_per_site":1000}}
        """
        let config = try JSON.decoder.decode(WebPublishing.Config.self, from: Data(configJSON.utf8))
        let approveSession = try decodeSession(#","agent":"claude","capabilities":{"read":true,"send":true,"approve":true}"#)
        let lockedSession = try decodeSession(#","agent":"claude","capabilities":{"read":true,"send":true,"approve":false}"#)

        let lockedCases: [(String, Session, Interaction)] = [
            ("orca", approveSession, makeWebPublishCard(id: "ix-wp-orca", terminalOnly: true, answerIn: .orca)),
            ("terminal_only", approveSession, makeWebPublishCard(id: "ix-wp-term", terminalOnly: true, answerIn: nil)),
            ("source_gone", approveSession, makeWebPublishCard(id: "ix-wp-gone", questionSourceUnavailable: true)),
            ("session_no_approve", lockedSession, makeWebPublishCard(id: "ix-wp-sess")),
            ("queued_delivery", approveSession, makeWebPublishCard(id: "ix-wp-queued", answerDelivery: "queued")),
        ]

        for (label, session, card) in lockedCases {
            let hub = FakeHub()
            hub.on("POST", "/api/v1/artifact-drafts/draft_1/publish", json: artifactJSON)
            hub.on("POST", "/api/v1/artifact-drafts/draft_1/decline", json: declinedJSON)
            let folder = FileManager.default.temporaryDirectory.appending(path: "wp-lock-\(label)-\(UUID().uuidString)")
            defer { try? FileManager.default.removeItem(at: folder) }
            let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
            model.forgetRestoredForTests()
            model.apiForTests = hub.client
            model.applySessions([MachineRef(group: "", id: "box"): [session]])
            model.replaceInteractions("", [card])

            #expect(!model.canActOnCard(card), "\(label)")
            let directPublish = try await model.publishArtifactDraft(
                for: card,
                id: WebPublishing.DraftID("draft_1"),
                expectedRevision: 7,
                contentSHA256: "sha-v1",
                lifetime: .sevenDays,
                autoUpdate: false
            )
            #expect(directPublish == nil, "\(label)")
            let directDecline = try await model.declineArtifactDraft(
                for: card,
                id: WebPublishing.DraftID("draft_1"),
                expectedRevision: 7
            )
            #expect(directDecline == nil, "\(label)")

            let payload = try #require(card.webPublishPayload)
            let confirm = WebPublishConfirmModel(
                payload: payload,
                config: config,
                deps: .init(
                    api: { hub.client },
                    appURL: { URL(string: "https://app.example.com") },
                    canAct: { model.canActOnCard(card) },
                    publishDraft: { id, rev, sha, life, auto in
                        try await model.publishArtifactDraft(
                            for: card, id: id, expectedRevision: rev, contentSHA256: sha, lifetime: life, autoUpdate: auto
                        )
                    },
                    declineDraft: { id, rev in
                        try await model.declineArtifactDraft(for: card, id: id, expectedRevision: rev)
                    }
                )
            )
            #expect(!confirm.canAct, "\(label)")
            let publishResult = await confirm.publish()
            #expect(publishResult == nil, "\(label)")
            let declineResult = await confirm.decline()
            #expect(!declineResult, "\(label)")
            #expect(confirm.phase == .pending, "\(label)")
            #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/publish").isEmpty, "\(label)")
            #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/decline").isEmpty, "\(label)")
        }

        // Stale unlocked copy passed after the model received a locked update is still refused.
        do {
            let hub = FakeHub()
            hub.on("POST", "/api/v1/artifact-drafts/draft_1/publish", json: artifactJSON)
            let folder = FileManager.default.temporaryDirectory.appending(path: "wp-lock-stale-\(UUID().uuidString)")
            defer { try? FileManager.default.removeItem(at: folder) }
            let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
            model.forgetRestoredForTests()
            model.apiForTests = hub.client
            model.applySessions([MachineRef(group: "", id: "box"): [approveSession]])
            let staleOpen = makeWebPublishCard(id: "ix-wp-stale")
            let nowLocked = makeWebPublishCard(id: "ix-wp-stale", terminalOnly: true, answerIn: .orca)
            model.replaceInteractions("", [nowLocked])
            let result = try await model.publishArtifactDraft(
                for: staleOpen,
                id: WebPublishing.DraftID("draft_1"),
                expectedRevision: 7,
                contentSHA256: "sha-v1",
                lifetime: .sevenDays,
                autoUpdate: false
            )
            #expect(result == nil)
            #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/publish").isEmpty)
        }

        // Contrast control: an unlocked card on an approvable session publishes and declines through AppModel.
        do {
            let hub = FakeHub()
            hub.on("POST", "/api/v1/artifact-drafts/draft_1/publish", json: artifactJSON)
            hub.on("POST", "/api/v1/artifact-drafts/draft_1/decline", json: declinedJSON)
            let folder = FileManager.default.temporaryDirectory.appending(path: "wp-open-\(UUID().uuidString)")
            defer { try? FileManager.default.removeItem(at: folder) }
            let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
            model.forgetRestoredForTests()
            model.apiForTests = hub.client
            model.applySessions([MachineRef(group: "", id: "box"): [approveSession]])
            let open = makeWebPublishCard(id: "ix-wp-open")
            model.replaceInteractions("", [open])
            #expect(model.canActOnCard(open))
            let published = try await model.publishArtifactDraft(
                for: open,
                id: WebPublishing.DraftID("draft_1"),
                expectedRevision: 7,
                contentSHA256: "sha-v1",
                lifetime: .sevenDays,
                autoUpdate: false
            )
            #expect(published?.id == WebPublishing.ArtifactID("art_1"))
            #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/publish").count == 1)
            let declined = try await model.declineArtifactDraft(for: open, id: WebPublishing.DraftID("draft_1"), expectedRevision: 7)
            #expect(declined?.status == .declined)
            #expect(hub.sent("POST", "/api/v1/artifact-drafts/draft_1/decline").count == 1)
        }
    }

    @Test func screenStepRuleSuggestionsAndResolveRefuseLockedAndHeldCards() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/interactions/ix-screen-locked/resolve", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/interactions/ix-held/resolve", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/assistant/rule-suggestions/rs_delegate/always", json: #"{"kind":"delegate","creates":"","setting":"agents.delegate"}"#)
        hub.on("POST", "/api/v1/assistant/rule-suggestions/rs_delegate/not-now", json: #"{"ok":true}"#)

        let folder = FileManager.default.temporaryDirectory.appending(path: "non-resolve-lock-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        let approveSession = try decodeSession(#","agent":"claude","capabilities":{"read":true,"send":true,"approve":true}"#)
        model.applySessions([MachineRef(group: "", id: "box"): [approveSession]])

        // Locked multi-step screen card: answerScreen and walkScreen refuse without touching screenTrails / screenMoves.
        let screenLocked = try decodeInteraction(#"""
        {"id":"ix-screen-locked","machine_id":"box","session_id":"s1","kind":"screen","terminal_only":true,
         "screen":"Step 1\n1. Yes\n2. No",
         "dialog":{"question":"Step 1","rev":"r1",
                   "steps":[{"label":"One","done":false},{"label":"Two","done":false}],
                   "options":[{"key":"1","label":"Yes"},{"key":"2","label":"No"}]}}
        """#)
        let heldPerm = try decodeInteraction(
            #"{"id":"ix-held","machine_id":"box","session_id":"s1","kind":"permission","tool_name":"Bash","summary":"rm -rf build","delegating":true}"#)
        let suggestionJSON = #"{"id":"rs_delegate","kind":"delegate","text":"Let Persona answer?","scope":{},"creates":"","setting":"agents.delegate","count":3}"#
        let suggestion = try JSON.decoder.decode(TodoDecisionRuleSuggestion.self, from: Data(suggestionJSON.utf8))
        let lockedWithSuggestion = try decodeInteraction(
            #"{"id":"ix-sug-locked","machine_id":"box","session_id":"s1","kind":"question","terminal_only":true,"suggestion":\#(suggestionJSON),"questions":[{"question":"Pick","options":[{"label":"A"}]}]}"#)

        model.replaceInteractions("", [screenLocked, heldPerm, lockedWithSuggestion])

        // The card's arrival alone starts its dialog's trail (`noteScreenCard`): a refused answer leaves it as it was.
        let arrived = try #require(model.screenTrails[screenLocked.sessionKey])
        await model.answerScreen(screenLocked, Resolution(option: "1"), move: 1, answer: "Yes")
        await model.walkScreen(screenLocked, to: 0)
        #expect(model.screenTrails[screenLocked.sessionKey] == arrived)
        #expect(model.screenMoves[screenLocked.sessionKey] == nil)
        #expect(hub.sent("POST", "/api/v1/interactions/ix-screen-locked/resolve").isEmpty)

        // Supervisor-held card is refused by resolve too.
        #expect(!model.canActOnCard(heldPerm))
        await model.resolve(heldPerm, Resolution(allow: true))
        #expect(hub.sent("POST", "/api/v1/interactions/ix-held/resolve").isEmpty)

        // Rule suggestions attached to a locked interaction card send nothing.
        let rules = RuleSuggestions(
            api: { _ in hub.client },
            failed: { _ in },
            changed: { _, _ in },
            named: { _ in nil },
            feedManager: { _, _ in nil },
            canAnswerInteraction: { uid in model.interactions[uid].map { model.canActOnCard($0) } ?? true }
        )
        let sugCard = RuleSuggestions.Card.interaction(uid: lockedWithSuggestion.uid, manager: nil)
        await rules.always(suggestion, card: sugCard, group: "")
        await rules.notNow(suggestion, card: sugCard, group: "")
        #expect(hub.sent("POST", "/api/v1/assistant/rule-suggestions/rs_delegate/always").isEmpty)
        #expect(hub.sent("POST", "/api/v1/assistant/rule-suggestions/rs_delegate/not-now").isEmpty)
    }

    // MARK: Non-answerable surfaces & Needs You counts

    @Test func notificationsAndLiveActivityRefuseTerminalOnlyCards() async throws {
        let perm = try orcaCard(id: "ix-p", kind: "permission", body: #""tool_name":"Bash","summary":"rm -rf build""#)
        let plan = try orcaCard(id: "ix-pl", kind: "plan", body: ##""plan":"# Rollout\n\nStep 1""##)
        let normal = try orcaCard(id: "ix-ok", kind: "permission", body: #""tool_name":"Bash","summary":"ls""#,
                                  answerIn: nil, terminalOnly: nil)

        #expect(!NotificationActions.answerable("ix-p", among: [perm, normal]))
        #expect(!NotificationActions.answerable("ix-pl", among: [plan, normal]))
        #expect(NotificationActions.answerable("ix-ok", among: [perm, normal]))

        // FleetActions verdict & settle: refuses without ever calling hub.resolve.
        #expect(FleetActions.verdict(.allow, "ix-p", group: "", occurrence: perm.createdAtWire, among: [perm]) == .readOnly(.answerInApp(.orca)))
        #expect(FleetActions.verdict(.approvePlan, "ix-pl", group: "", occurrence: plan.createdAtWire, among: [plan]) == .readOnly(.answerInApp(.orca)))

        let resolved = OSAllocatedUnfairLock(initialState: 0) // how often the hub was asked
        await #expect(throws: FleetActions.ReadOnlyError(block: .answerInApp(.orca))) {
            try await FleetActions.settle(.allow, "ix-p", group: "", occurrence: perm.createdAtWire, loaded: [perm]) { work in
                try await work(.init(cards: { [perm] }, resolve: { _ in resolved.withLock { $0 += 1 } }))
            }
        }
        #expect(resolved.withLock { $0 } == 0)

        // Even when unloaded locally, fetching from hub.cards() refuses before resolve.
        await #expect(throws: FleetActions.ReadOnlyError(block: .answerInApp(.orca))) {
            try await FleetActions.settle(.approvePlan, "ix-pl", group: "", occurrence: plan.createdAtWire, loaded: []) { work in
                try await work(.init(cards: { [plan] }, resolve: { _ in resolved.withLock { $0 += 1 } }))
            }
        }
        #expect(resolved.withLock { $0 } == 0)

        // FleetState.firstActionable ignores items with nil or empty interaction id (what server sends for terminal_only).
        let readOnlyItem = FleetState.Item(id: "box/s1", title: "Demo", place: "Box", kind: .permission,
                                           detail: "Bash: git status", interaction: nil)
        let blankIDItem = FleetState.Item(id: "box/s2", title: "Demo 2", place: "Box", kind: .plan,
                                          detail: "Plan", interaction: "")
        let state = FleetState(phase: .needsYou, needsYou: 2, working: 0, unread: 0, items: [readOnlyItem, blankIDItem])
        #expect(state.firstActionable == nil)
    }

    @Test func siriVoiceUrgentCallRefuseTerminalOnlyWhileNeedsYouCountsKeepThem() throws {
        let perm = try orcaCard(id: "ix-p", kind: "permission", body: #""tool_name":"Bash","summary":"git push""#)
        let plan = try orcaCard(id: "ix-pl", kind: "plan", body: ##""plan":"# Ship\n\nDeploy""##, minute: 1)
        let session = try decodeSession(#","agent":"claude","capabilities":{"read":true,"send":true,"approve":true,"interrupt":true}"#)

        // Siri refuses to resolve terminal_only cards.
        #expect(ApproveFirstIntent.resolution(for: perm) == nil)
        #expect(ApproveFirstIntent.resolution(for: plan) == nil)

        // VoiceBar & VoiceBarLine exclude terminal_only cards from actionable cards and plan feedback.
        #expect(VoiceBar.answerableCards([perm, plan]).isEmpty)
        #expect(VoiceBar.returnablePlan(id: "ix-pl", in: [plan]) == nil)
        let refused = VoiceRun(id: "v1", task: "change step 2", state: .refused, msgIDs: ["v1"], baseSeq: 1,
                               startedAt: nil, code: "dialog_open", message: nil, draft: nil, clearable: nil)
        let voiceLine = VoiceBarLine.make(phase: .live(.listening), link: .live, runs: [refused], session: session,
                                          cards: [plan], muted: false, label: "Claude")
        #expect(voiceLine.actions == [.dismiss(run: "v1")])
        let steadyLine = VoiceBarLine.make(phase: .live(.listening), link: .live, runs: [], session: session,
                                           cards: [perm, plan], muted: false, asking: "ix-p", label: "Claude")
        #expect(steadyLine.kind == .ready)

        #if os(iOS)
        final class SilentUrgentSpeech: UrgentCallSpeech {
            func say(_ text: String) async {}
            func listen() async -> String? { nil }
            func stop() {}
            func stopListening() {}
            var canHear: Bool { false }
        }
        // Urgent call never offers or resolves a terminal_only card.
        #expect(UrgentCallSession.answerableCard(id: "ix-p", group: "", in: [perm, plan]) == nil)
        let ring = UrgentCallRing(id: "c1", title: "Demo", manager: "", conversationID: "s1", attempt: 1, group: "")
        let call = UrgentCallSession(ring: ring, voice: SilentUrgentSpeech(), card: plan, resolve: { _, _ in }, ended: { _ in })
        #expect(call.card == nil)
        call.hangUp()
        #endif

        // Needs You counts KEEP Orca cards because they are still the owner's waiting requests.
        #expect(perm.answerableHere)
        #expect(PendingCards.owed([PendingCards.Card(interaction: perm, enabled: false, blocked: .answerInApp(.orca))]) == 1)
        let waiting = AgentsNeedsYou.waiting([session])
        #expect(AgentsNeedsYou.rows(cards: [perm], waiting: waiting).first?.cards.map(\.id) == ["ix-p"])
        #expect(WatchInteractions.leavingMuted([perm]).map(\.id) == ["ix-p"])
        #expect(IntentPicker.visible([perm], sessions: [session], mutes: [:]).map(\.id) == ["ix-p"])
    }

    // MARK: Claude permission modes narrowing (#41220)

    @Test func claudePermissionModesNarrowWhenRowDeclaresPermissionModes() throws {
        // Orca 1.4.321+ Claude chat in Ask First: modes=true, bypass_available=true, permission_modes=["default","plan"].
        let askAndPlan = try decodeSession(
            #","agent":"claude","permission_mode":"default","bypass_available":true,"capabilities":{"read":true,"send":true,"modes":true,"permission_modes":["default","plan"]}"#)
        #expect(askAndPlan.canChangeModes)
        #expect(askAndPlan.listedModes == nil)
        #expect(SessionModes.switchableModes(askAndPlan).map(\.id) == ["default", "plan"])
        #expect(SessionModes.menuOptions(askAndPlan).map(\.id) == ["default", "plan"])
        #expect(SessionModes.commandRows(askAndPlan).map(\.option.id) == ["default", "plan"])
        #expect(SessionModes.bypassUnavailable(askAndPlan) == nil)
        #expect(SessionModes.offersPermissionsCommand(askAndPlan))

        // Orca Claude chat in Full Access: permission_modes=["plan","bypassPermissions"].
        let planAndBypass = try decodeSession(
            #","agent":"claude","permission_mode":"bypassPermissions","bypass_available":true,"capabilities":{"read":true,"send":true,"modes":true,"permission_modes":["plan","bypassPermissions"]}"#)
        #expect(SessionModes.switchableModes(planAndBypass).map(\.id) == ["plan", "bypassPermissions"])
        #expect(SessionModes.menuOptions(planAndBypass).map(\.id) == ["plan", "bypassPermissions"])
        #expect(SessionModes.commandRows(planAndBypass).map(\.option.id) == ["plan", "bypassPermissions"])

        // Claude without bypass_available whose row excludes bypassPermissions does not show disabled bypass row.
        let noBypass = try decodeSession(
            #","agent":"claude","permission_mode":"default","capabilities":{"read":true,"send":true,"modes":true,"permission_modes":["default","plan"]}"#)
        #expect(SessionModes.bypassUnavailable(noBypass) == nil)
        #expect(SessionModes.commandRows(noBypass).map(\.option.id) == ["default", "plan"])

        // Single allowed mode hides /permissions command.
        let onlyPlan = try decodeSession(
            #","agent":"claude","permission_mode":"plan","bypass_available":true,"capabilities":{"read":true,"send":true,"modes":true,"permission_modes":["plan"]}"#)
        #expect(SessionModes.switchableModes(onlyPlan).map(\.id) == ["plan"])
        #expect(!SessionModes.offersPermissionsCommand(onlyPlan))

        // HeaderModeButton.== detects when capabilities.permission_modes changes.
        let allFive = try decodeSession(
            #","agent":"claude","permission_mode":"default","bypass_available":true,"capabilities":{"read":true,"send":true,"modes":true}"#)
        #expect(SessionModes.switchableModes(allFive).map(\.id) == ["default", "acceptEdits", "plan", "auto", "bypassPermissions"])
        let b1 = HeaderModeButton(session: allFive) { _ in }
        let b2 = HeaderModeButton(session: askAndPlan) { _ in }
        #expect(b1 != b2)
    }
}
