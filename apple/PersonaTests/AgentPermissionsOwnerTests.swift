import Foundation
import PersonaWire
import Testing
@testable import Persona

/// A tap whose job starts at once, on the page as it is.
extension AgentPermissionsModel {
    func chooseUnifiedTier(_ tier: UnifiedPermissionTier) async {
        await chooseUnifiedTier(tier, for: assistant?.manager)
    }

    @discardableResult func savePolicyDraft() async -> Bool {
        await savePolicyDraft(for: assistant?.manager)
    }
}

/// Settings › Permissions of the default assistant (#53007). Its requests name none, so once the hub's default changes
/// the open page's next read answers for another assistant. What was chosen, drafted or being confirmed for the first
/// one must not reach the other, and a late answer must not bring the first one back.
@MainActor struct AgentPermissionsOwnerTests {
    /// Keeps requests waiting until the test lets them go.
    @MainActor private final class Hold {
        private var waiting: [CheckedContinuation<Void, Never>] = []
        private var arrival: CheckedContinuation<Void, Never>?

        func wait() async {
            await withCheckedContinuation { waiting.append($0); arrival?.resume(); arrival = nil }
        }

        func started() async {
            if waiting.isEmpty { await withCheckedContinuation { arrival = $0 } }
        }

        func release() {
            waiting.forEach { $0.resume() }
            waiting = []
        }
    }

    /// The network of a random order. Each answer waits here until the order lets it through, and each step ends with one
    /// thing: its job is done, or the hub has what the job asks next.
    @MainActor private final class Network {
        var waiting: [(read: Int?, answer: CheckedContinuation<Void, any Error>)] = []
        private(set) var reads = 0
        private var arrived = 0
        private var ended = false
        private var step: CheckedContinuation<Void, Never>?

        func answer(read: Bool) async throws {
            if read { reads += 1 }
            try await withCheckedThrowingContinuation {
                waiting.append((read ? reads : nil, $0))
                if read { half() } else { endStep() }
            }
        }

        /// A refresh asks twice, for the settings and for the catalog.
        func half() {
            arrived += 1
            if arrived == 2 { arrived = 0; endStep() }
        }

        func endStep() {
            if let step { self.step = nil; step.resume() } else { ended = true }
        }

        func stepEnd() async {
            if ended { ended = false } else { await withCheckedContinuation { step = $0 } }
        }
    }

    /// A hub with the assistants "assistant" and "work", whose default a test changes. Like the real one it answers a
    /// request that names none for its default, refuses such a permission write, and asks to confirm an escalation.
    @MainActor private final class TwoAssistants {
        enum Answer { case saved, refused, unconfirmed, confirmationNeeded }

        let hub = FakeHub()
        var defaultID = "assistant"
        var tiers = ["assistant": "auto", "work": "acceptEdits"]
        var explicit: Set<String> = ["assistant", "work"]
        var presets: [String: PermissionPreset] = [:]
        /// The page's other two controls: AI explanations and who handles approvals.
        private var others: [String: [String: Any]] = [:]
        /// Assistants whose policy the hub derived from older settings: the owner has yet to confirm it.
        var unreconciled: Set<String> = []
        /// An older hub doesn't say whose settings it answers with, and takes a write that names none.
        var namesManagers = true
        var readHold: Hold?
        var writeHold: Hold?
        var network: Network?
        var writeAnswer = Answer.saved
        var readsFail = false
        var catalogFails = false
        private(set) var writes: [(manager: String, body: [String: Any])] = []
        private(set) var savedFor: [String?] = []
        private(set) var toasts: [Toast.Style] = []

        init(presets: [String: PermissionPreset] = [:]) {
            self.presets = presets
            hub.onAsync("GET", "/api/v1/assistant") { [unowned self] request in
                await readHold?.wait()
                if readsFail { throw APIError(status: 503, message: "Unavailable") }
                let answer = try settings(of: request.headers[APIClient.managerHeader] ?? defaultID)
                try await network?.answer(read: true)
                return answer
            }
            hub.onAsync("GET", "/api/v1/model-config") { [unowned self] request in
                await readHold?.wait()
                if readsFail || catalogFails { throw APIError(status: 503, message: "Unavailable") }
                let id = request.headers[APIClient.managerHeader] ?? defaultID
                let tier = explicit.contains(id) ? #","permission_tier":"\#(tiers[id]!)""# : ""
                network?.half()
                return Data(#"{"purposes":[],"providers":[]\#(tier)}"#.utf8)
            }
            hub.onAsync("PUT", "/api/v1/assistant") { [unowned self] request in
                guard let id = request.headers[APIClient.managerHeader] ?? (namesManagers ? nil : defaultID) else {
                    throw APIError(status: 400, message: "Name the assistant", fields: ["code": "manager_required"])
                }
                let body = try JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any] ?? [:]
                writes.append((id, body))
                await writeHold?.wait()
                try await network?.answer(read: false)
                if writeAnswer == .refused { throw APIError(status: 503, message: "Unavailable") }
                if let policy = body["permission_policy"] as? [String: Any] {
                    guard body["confirm_autonomous"] as? Bool == true else {
                        throw APIError(status: 400, message: "Confirm", fields: ["code": "permission_policy_confirmation_required"])
                    }
                    if writeAnswer == .saved { self.presets[id] = (policy["preset"] as? String).map(PermissionPreset.init(rawValue:)) }
                } else if let tier = body["permission_tier"] as? String, writeAnswer == .saved {
                    tiers[id] = tier
                    explicit.insert(id)
                } else if writeAnswer == .saved {
                    others[id] = body
                }
                return try settings(of: id)
            }
        }

        private func settings(of id: String) throws -> Data {
            var object: [String: Any] = [
                "machine_id": "m1", "launcher": "claude", "cwd": "/a", "conversations": [],
                "permission_tier": tiers[id]!, "permission_tier_explicit": explicit.contains(id),
                "permission_tiers": ["default", "acceptEdits", "auto", "bypassPermissions"],
                "approval_plain_explain": false, "agent_card_supervision": "main_only",
            ]
            object.merge(others[id] ?? [:]) { $1 }
            if namesManagers { object["manager"] = id }
            if let preset = presets[id], let policy = PermissionPolicy.preset(preset) {
                let projection = PermissionPolicyProjection(preset: preset, policy: policy)
                object["permission_policy"] = try JSONSerialization.jsonObject(with: JSONEncoder().encode(projection))
                if unreconciled.contains(id) {
                    object["permission_migration"] = ["source": "legacy_migration", "legacy_mixed": false, "reconciliation_required": true]
                }
            }
            return try JSONSerialization.data(withJSONObject: object)
        }

        /// The page as it opens: it shows what the app already holds for "assistant" while its first read is out.
        func page() throws -> AgentPermissionsModel {
            let held = try JSON.decoder.decode(APIClient.AssistantState.self, from: settings(of: "assistant"))
            return AgentPermissionsModel(deps: .init(
                api: { self.hub.client },
                hubFeatures: { [] },
                heldAssistant: { held },
                savedAssistant: { self.savedFor.append($0.manager) },
                toast: { self.toasts.append($0.style) }))
        }

        /// Opens the page, lets `act` use it while its first read is out, then answers that read for `id`.
        func switchDefault(on model: AgentPermissionsModel, to id: String = "work", while act: () async throws -> Void) async throws {
            let hold = Hold()
            readHold = hold
            let opening = Task { await model.load() }
            await hold.started()
            try await act()
            readHold = nil
            defaultID = id
            hold.release()
            await opening.value
        }
    }

    @Test func fullAccessConfirmedForOneAssistantIsNotGivenToAnother() async throws {
        let rig = TwoAssistants()
        let model = try rig.page()
        var confirmation: AgentPermissionsModel.FullAccessConfirmation?
        try await rig.switchDefault(on: model) {
            await model.chooseUnifiedTier(.bypassPermissions)
            confirmation = try #require(model.fullAccessConfirmation)
        }

        #expect(!model.fullAccessConfirmShown)
        // The alert's button can still run while the alert closes.
        await model.confirmFullAccess(try #require(confirmation))
        #expect(rig.writes.isEmpty)
        #expect(model.unifiedTier == .acceptEdits)
    }

    @Test func aPolicyDraftIsNotSavedForAnotherAssistant() async throws {
        let rig = TwoAssistants(presets: ["assistant": .strictControl, "work": .strictControl])
        let model = try rig.page()
        try await rig.switchDefault(on: model) {
            model.selectPreset(.developerVelocity)
            rig.writeAnswer = .refused
            await model.savePolicyDraft()
            #expect(model.hasUnsavedPolicyChanges)
            #expect(model.policyError != nil)
        }

        #expect(model.draftPreset == .strictControl)
        #expect(!model.hasUnsavedPolicyChanges)
        #expect(model.policyError == nil)
        #expect(await model.savePolicyDraft() == false)
        #expect(rig.writes.map(\.manager) == ["assistant"])
    }

    @Test func aPolicyConfirmedForOneAssistantIsNotGivenToAnother() async throws {
        let rig = TwoAssistants(presets: ["assistant": .strictControl, "work": .strictControl])
        let model = try rig.page()
        var confirmation: AgentPermissionsModel.PolicyConfirmation?
        try await rig.switchDefault(on: model) {
            model.selectPreset(.developerVelocity)
            await model.savePolicyDraft()
            confirmation = try #require(model.policyConfirmation)
        }

        #expect(!model.policyConfirmShown)
        await model.confirmPolicyEscalation(try #require(confirmation))
        #expect(rig.writes.map(\.manager) == ["assistant"])
        #expect(rig.presets["work"] == .strictControl)
    }

    /// Every way a tier write can end, after the page went on to another assistant.
    @Test(arguments: [TwoAssistants.Answer.saved, .refused, .unconfirmed])
    private func aLateTierAnswerIsDropped(_ answer: TwoAssistants.Answer) async throws {
        let rig = TwoAssistants()
        rig.writeAnswer = answer
        let hold = Hold()
        rig.writeHold = hold
        let model = try rig.page()
        var saving: Task<Void, Never>?
        try await rig.switchDefault(on: model) {
            saving = Task { await model.chooseUnifiedTier(.default) }
            await hold.started()
        }
        // A refresh after the answer could not hide what it did.
        rig.readsFail = true
        hold.release()
        await saving?.value

        #expect(rig.writes.map(\.manager) == ["assistant"])
        #expect(model.assistant?.manager == "work")
        #expect(model.unifiedTier == .acceptEdits)
        #expect(model.error == nil)
        #expect(rig.savedFor.isEmpty)
        #expect(rig.toasts.isEmpty)

        rig.readsFail = false
        rig.writeHold = nil
        rig.writeAnswer = .saved
        await model.chooseUnifiedTier(.auto)
        #expect(rig.writes.map(\.manager) == ["assistant", "work"])
        #expect(rig.tiers["work"] == "auto")
    }

    /// The same for a 3+1 policy, whose answer can also ask for a confirmation.
    @Test(arguments: [TwoAssistants.Answer.saved, .refused, .unconfirmed, .confirmationNeeded])
    private func aLatePolicyAnswerIsDropped(_ answer: TwoAssistants.Answer) async throws {
        let rig = TwoAssistants(presets: ["assistant": .strictControl, "work": .strictControl])
        let hold = Hold()
        let model = try rig.page()
        var saving: Task<Void, Never>?
        try await rig.switchDefault(on: model) {
            model.selectPreset(.developerVelocity)
            if answer != .confirmationNeeded { await model.savePolicyDraft() }
            rig.writeAnswer = answer
            rig.writeHold = hold
            let confirmation = model.policyConfirmation
            saving = Task {
                if let confirmation { await model.confirmPolicyEscalation(confirmation) } else { await model.savePolicyDraft() }
            }
            await hold.started()
        }
        rig.readsFail = true
        hold.release()
        await saving?.value

        #expect(rig.writes.allSatisfy { $0.manager == "assistant" })
        #expect(model.assistant?.manager == "work")
        #expect(model.savedPreset == .strictControl)
        #expect(model.draftPreset == .strictControl)
        #expect(!model.policyConfirmShown)
        #expect(model.policyConfirmation == nil)
        #expect(model.policyError == nil)
        #expect(rig.savedFor.isEmpty)
        #expect(rig.toasts.isEmpty)
    }

    /// The page's other two controls. A late answer to one put "assistant" back: "work"'s own policy then counted as an
    /// unsaved change, and Save wrote it for "assistant", as did a dialog opened for "work".
    @Test(arguments: [TwoAssistants.Answer.saved, .refused], [false, true])
    private func aLateAnswerOfAnotherControlIsDropped(_ answer: TwoAssistants.Answer, routing: Bool) async throws {
        let rig = TwoAssistants(presets: ["assistant": .strictControl, "work": .developerVelocity])
        let hold = Hold()
        rig.writeAnswer = answer
        rig.writeHold = hold
        let model = try rig.page()
        var saving: Task<Void, Never>?
        try await rig.switchDefault(on: model) {
            saving = Task {
                if routing { await model.saveApprovalRouting("all") } else { await model.saveApprovalPlainExplain(true) }
            }
            await hold.started()
        }
        #expect(model.draftPreset == .developerVelocity)
        await model.chooseUnifiedTier(.bypassPermissions)
        let confirmation = try #require(model.fullAccessConfirmation)
        hold.release()
        await saving?.value

        #expect(model.assistant?.manager == "work")
        #expect(!model.hasUnsavedPolicyChanges)
        #expect(rig.savedFor.isEmpty)
        #expect(rig.toasts.isEmpty)

        rig.writeHold = nil
        rig.writeAnswer = .saved
        await model.savePolicyDraft()
        #expect(rig.writes.map(\.manager) == ["assistant"], "only the control itself was written for \"assistant\"")
        await model.confirmFullAccess(confirmation)
        #expect(rig.writes.map(\.manager) == ["assistant", "work"])
    }

    // MARK: Taps whose job starts late

    /// What the page's buttons do: each keeps the assistant it was drawn for, and a tap only queues a job.
    private func tierButton(_ tier: UnifiedPermissionTier, of model: AgentPermissionsModel) -> () async -> Void {
        let manager = model.assistant?.manager
        return { await model.chooseUnifiedTier(tier, for: manager) }
    }

    private func saveButton(of model: AgentPermissionsModel) -> () async -> Void {
        let manager = model.assistant?.manager
        return { await model.savePolicyDraft(for: manager) }
    }

    /// A level, Full access, whose dialog must not open either, and Apply, offered while the level shown isn't saved.
    @Test(arguments: [(UnifiedPermissionTier.default, true), (.bypassPermissions, true), (.auto, false)])
    private func aTierTapDoesNotReachAnAssistantThatArrivesFirst(_ tier: UnifiedPermissionTier, saved: Bool) async throws {
        let rig = TwoAssistants()
        if !saved { rig.explicit = ["work"] }
        let model = try rig.page()
        var tap: (() async -> Void)?
        try await rig.switchDefault(on: model) {
            #expect(model.unifiedTierExplicit == saved)
            tap = tierButton(tier, of: model)
        }
        await tap?()

        #expect(rig.writes.isEmpty)
        #expect(!model.fullAccessConfirmShown)
        #expect(model.fullAccessConfirmation == nil)
        #expect(rig.tiers["work"] == "acceptEdits")
    }

    /// An edit of each kind the 3+1 page offers, made on a page that was drawn for the first assistant.
    @Test func anEditOfThePolicyDoesNotReachAnAssistantThatArrivesFirst() async throws {
        let edits: [@MainActor (AgentPermissionsModel?) -> Void] = [
            { $0?.selectPreset(.developerVelocity) },
            { $0?.setWorkspaceTier(.askEveryTime) },
            { $0?.setConfirmHighRisk(true) },
            { $0?.setPersonalTier(.moneySpending, .disabled) },
            { $0?.setCredentialTier(.passwordsLogin, .disabled) },
            { $0?.setAutomationTier(.draft) },
            { $0?.setExternalTier(.ignore) },
        ]
        for (number, edit) in edits.enumerated() {
            let rig = TwoAssistants(presets: ["assistant": .fullCustody, "work": .fullCustody])
            let model = try rig.page()
            var drawnFor: String?
            try await rig.switchDefault(on: model) { drawnFor = model.assistant?.manager }
            edit(model.editing(for: drawnFor))
            #expect(!model.hasUnsavedPolicyChanges, "edit \(number)")
            await saveButton(of: model)()
            #expect(rig.writes.isEmpty, "edit \(number)")

            // The page drawn for "work" edits and saves, and the first one's Discard does not undo it.
            edit(model.editing(for: "work"))
            model.editing(for: drawnFor)?.discardPolicyDraft()
            #expect(model.hasUnsavedPolicyChanges, "edit \(number)")
            await saveButton(of: model)()
            #expect(rig.writes.map(\.manager) == ["work"], "edit \(number)")
        }
    }

    @Test func aPolicySaveDoesNotReachAnAssistantThatArrivesFirst() async throws {
        let rig = TwoAssistants(presets: ["assistant": .strictControl, "work": .strictControl])
        rig.unreconciled = ["work"]
        let model = try rig.page()
        var tap: (() async -> Void)?
        try await rig.switchDefault(on: model) {
            model.selectPreset(.developerVelocity)
            tap = saveButton(of: model)
        }
        #expect(model.policySaveEnabled, "\"work\" has settings of its own to confirm")
        await tap?()

        #expect(rig.writes.isEmpty)
        #expect(!model.policyConfirmShown)
        #expect(model.policyReconciliationPending)
    }

    /// Also on a hub that never says whose settings it answers with.
    @Test(arguments: [true, false])
    private func aTapStillCountsAfterARefreshOfTheSameAssistant(named: Bool) async throws {
        let rig = TwoAssistants()
        rig.namesManagers = named
        let model = try rig.page()
        var tap: (() async -> Void)?
        try await rig.switchDefault(on: model, to: "assistant") { tap = tierButton(.default, of: model) }
        #expect(model.assistant?.manager == (named ? "assistant" : nil))
        await tap?()
        #expect(rig.tiers["assistant"] == "default")

        rig.presets = ["assistant": .strictControl]
        await model.load()
        let drawnFor = model.assistant?.manager
        await model.load()
        model.editing(for: drawnFor)?.selectPreset(.developerVelocity)
        tap = saveButton(of: model)
        await model.load()
        await tap?()
        await model.confirmPolicyEscalation(try #require(model.policyConfirmation))
        #expect(rig.presets["assistant"] == .developerVelocity)
        #expect(rig.writes.allSatisfy { $0.manager == "assistant" })
    }

    @Test func anotherAssistantIsNotShownWithTheCatalogOfTheFirst() async throws {
        let rig = TwoAssistants()
        rig.tiers["work"] = "default"
        rig.explicit = ["assistant"]
        let model = try rig.page()
        await model.load()
        #expect(model.unifiedTier == .auto)

        rig.defaultID = "work"
        rig.catalogFails = true
        await model.load()
        #expect(model.unifiedTier == .default)
        #expect(!model.unifiedTierExplicit, "\"work\" has no saved tier, so its default can still be applied")
        await model.chooseUnifiedTier(.default)
        #expect(rig.writes.map(\.manager) == ["work"])
    }

    @Test func aTierChangedElsewhereShowsWhenOnlyTheCatalogFailsToRefresh() async throws {
        let rig = TwoAssistants()
        let model = try rig.page()
        await model.load()
        #expect(model.unifiedTier == .auto)

        rig.tiers["assistant"] = "bypassPermissions"
        rig.catalogFails = true
        await model.load()
        #expect(model.unifiedTier == .bypassPermissions)
        await model.chooseUnifiedTier(.auto)
        #expect(rig.tiers["assistant"] == "auto")
    }

    // MARK: Random orders

    /// The same numbers for the same seed, so that an order that fails can be run again.
    private struct Seeded: RandomNumberGenerator {
        var state: UInt64

        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var mixed = (state ^ (state >> 30)) &* 0xBF58_476D_1CE4_E5B9
            mixed = (mixed ^ (mixed >> 27)) &* 0x94D0_49BB_1331_11EB
            return mixed ^ (mixed >> 31)
        }
    }

    /// Seeded random orders of refreshes, taps on what was drawn last, a default that changes, and answers that come late,
    /// out of order or as failures. In every order a save goes only to the assistant its page showed, and only the newest
    /// refresh decides which one is shown.
    @Test(arguments: [false, true])
    func noOrderOfEventsMixesTheTwoAssistants(policy: Bool) async throws {
        for seed in UInt64(1)...100 {
            var random = Seeded(state: seed)
            let rig = TwoAssistants(presets: policy ? ["assistant": .strictControl, "work": .strictControl] : [:])
            let model = try rig.page()
            await model.load()
            let network = Network()
            rig.network = network
            func saved(_ id: String) -> String? { policy ? rig.presets[id]?.rawValue : rig.tiers[id] }
            func shown() -> String? { policy ? model.savedPreset?.rawValue : model.unifiedTier.rawValue }
            func draw() -> (manager: String?, fullAccess: AgentPermissionsModel.FullAccessConfirmation?, policy: AgentPermissionsModel.PolicyConfirmation?) {
                (model.assistant?.manager, model.fullAccessConfirmation, model.policyConfirmation)
            }
            var everSaved = ["assistant": Set([saved("assistant")]), "work": Set([saved("work")])]
            var drawn = draw()

            func step(newestRead: Bool = false, _ start: () -> Void) async throws {
                let before = model.assistant?.manager, sent = rig.writes.count
                start()
                await network.stepEnd()
                let now = try #require(model.assistant?.manager)
                if now != before {
                    try #require(newestRead, "seed \(seed): only the newest refresh brings in another assistant")
                    try #require(model.fullAccessConfirmation == nil && model.policyConfirmation == nil, "seed \(seed)")
                    try #require(!model.hasUnsavedPolicyChanges && model.policyError == nil, "seed \(seed)")
                }
                for id in ["assistant", "work"] { everSaved[id]?.insert(saved(id)) }
                try #require(everSaved[now]?.contains(shown()) == true, "seed \(seed): shows what was saved for its assistant")
                try #require(rig.writes.dropFirst(sent).allSatisfy { $0.manager == drawn.manager }, "seed \(seed): saved for its page")
            }
            func run(_ job: @escaping @MainActor () async -> Void) async throws {
                try await step { Task { await job(); network.endStep() } }
            }
            func answer() async throws {
                let next = network.waiting.remove(at: .random(in: 0..<network.waiting.count, using: &random))
                let fails = Int.random(in: 0..<4, using: &random) == 0
                try await step(newestRead: next.read == network.reads) {
                    if fails { next.answer.resume(throwing: APIError(status: 503, message: "Unavailable")) } else { next.answer.resume() }
                }
            }
            func tap() async throws {
                let page = drawn, button = Int.random(in: 0..<4, using: &random)
                let tier = try #require(UnifiedPermissionTier.allCases.randomElement(using: &random))
                let preset = try #require(PermissionPreset.selectable.randomElement(using: &random))
                try await run {
                    switch (policy, button) {
                    case (false, 0), (false, 1): await model.chooseUnifiedTier(tier, for: page.manager)
                    case (false, 2): if let dialog = page.fullAccess { await model.confirmFullAccess(dialog) }
                    case (false, _): model.cancelFullAccess()
                    case (true, 0): model.editing(for: page.manager)?.selectPreset(preset)
                    case (true, 1): await model.savePolicyDraft(for: page.manager)
                    case (true, 2): if let dialog = page.policy { await model.confirmPolicyEscalation(dialog) }
                    case (true, _): model.cancelPolicyEscalation()
                    }
                }
            }
            for _ in 0..<60 {
                switch Int.random(in: 0..<8, using: &random) {
                case 0: try await run { await model.load() }
                case 1: rig.defaultID = rig.defaultID == "work" ? "assistant" : "work"
                case 2: drawn = draw()
                case 3, 4, 5: try await tap()
                default: if !network.waiting.isEmpty { try await answer() }
                }
            }
            while !network.waiting.isEmpty { try await answer() }

            rig.network = nil
            await model.load()
            #expect(model.assistant?.manager == rig.defaultID)
            #expect(shown() == saved(rig.defaultID))
            #expect(!model.loading && !model.savingTier && !model.savingPolicy)
        }
    }
}
