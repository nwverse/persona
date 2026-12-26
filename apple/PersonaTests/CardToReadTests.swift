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

    // MARK: Flattened & structured ReadQuestions parsing

    @Test func readQuestionsParsesFlattenedOrcaMultiQuestionText() throws {
        let flat = """
        1. Which branch should receive the fix?
        • release — Backport to the release branch
        • main — Keep only on main

        2. Should we run the smoke suite?
        • Run now (Recommended) — Takes about two minutes
        • Skip for now
        """
        let q = Question(question: flat, header: nil, multiSelect: false, options: [])
        let blocks = ReadQuestions.parse([q])
        #expect(blocks.count == 2)
        #expect(ReadQuestions.isMulti([q]))
        #expect(blocks[0].question == "1. Which branch should receive the fix?")
        #expect(blocks[0].options.map(\.label) == ["release", "main"])
        #expect(blocks[0].options.map(\.description) == ["Backport to the release branch", "Keep only on main"])
        #expect(blocks[1].question == "2. Should we run the smoke suite?")
        #expect(blocks[1].options.map(\.label) == ["Run now (Recommended)", "Skip for now"])
        #expect(blocks[1].options.map(\.description) == ["Takes about two minutes", nil])

        let copy = ReadQuestions.plainText(blocks)
        #expect(copy.contains("1. Which branch should receive the fix?"))
        #expect(copy.contains("• release — Backport to the release branch"))
        #expect(copy.contains("2. Should we run the smoke suite?"))
        #expect(copy.contains("• Skip for now"))
    }

    @Test func readQuestionsHandlesStructuredSingleAndMultipleQuestions() {
        let q1 = Question(question: "Pick a format", header: "Output", multiSelect: false,
                          options: [QuestionOption(label: "JSON", description: "Machine-readable"),
                                    QuestionOption(label: "Text", description: "")])
        let q2 = Question(question: "Include timestamps?", header: "Timing", multiSelect: false,
                          options: [QuestionOption(label: "Yes"), QuestionOption(label: "No")])
        let multi = ReadQuestions.parse([q1, q2])
        #expect(multi.count == 2)
        #expect(ReadQuestions.isMulti([q1, q2]))
        #expect(multi[0].header == "Output")
        #expect(multi[0].options[1].description == nil)
        #expect(multi[1].header == "Timing")

        let single = ReadQuestions.parse([q1])
        #expect(single.count == 1)
        #expect(!ReadQuestions.isMulti([q1]))
        #expect(single[0].options.map(\.label) == ["JSON", "Text"])

        #expect(ReadQuestions.parse(nil).isEmpty)
        #expect(!ReadQuestions.isMulti(nil))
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
