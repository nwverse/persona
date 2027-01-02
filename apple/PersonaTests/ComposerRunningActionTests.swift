#if os(iOS)
import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Unit tests for running-state primary button resolution (Stop / Steer / Queue), per-session mode memory without
/// mutating global Hub preferences, and protocol safety downgrades (#53107).
@MainActor @Suite(.serialized) struct ComposerRunningActionTests {
    @Test func primaryActionResolvesAllFiveComposerStates() {
        // 1. Idle + empty
        #expect(ComposerPrimaryAction.resolve(
            isRunning: false, canSend: false, canInterrupt: false, canChooseMode: false, activeMode: .steer
        ) == .idleSend(enabled: false))

        // 2. Idle + text
        #expect(ComposerPrimaryAction.resolve(
            isRunning: false, canSend: true, canInterrupt: false, canChooseMode: false, activeMode: .steer
        ) == .idleSend(enabled: true))

        // 3. Running + empty (including uncommitted IME marked text)
        #expect(ComposerPrimaryAction.resolve(
            isRunning: true, canSend: false, canInterrupt: true, canChooseMode: true, activeMode: .steer
        ) == .stopRunning)

        // 4. Running + text + Steer mode
        #expect(ComposerPrimaryAction.resolve(
            isRunning: true, canSend: true, canInterrupt: true, canChooseMode: true, activeMode: .steer
        ) == .runningSend(mode: .steer, canChooseMode: true, canStop: true))

        // 5. Running + text + Queue mode
        #expect(ComposerPrimaryAction.resolve(
            isRunning: true, canSend: true, canInterrupt: true, canChooseMode: true, activeMode: .queue
        ) == .runningSend(mode: .queue, canChooseMode: true, canStop: true))

        // Guarded downgrade (blocked / needs_you): forces explicit Queue (`steer: false`) without menu.
        #expect(ComposerPrimaryAction.resolve(
            isRunning: true, canSend: true, canInterrupt: true, canChooseMode: false, forcesExplicitQueue: true, activeMode: .steer
        ) == .runningSend(mode: .queue, canChooseMode: false, canStop: true))

        // Omitted-steer fallback (older hub / queued ahead / background work): ordinary Send (never falsely labelled Queue).
        #expect(ComposerPrimaryAction.resolve(
            isRunning: true, canSend: true, canInterrupt: true, canChooseMode: false, forcesExplicitQueue: false, activeMode: .steer
        ) == .idleSend(enabled: true))

        // Exact maintenance commands (`/clear`, `/compact`) omit `steer` on the wire -> ordinary Send.
        // Once any quote, comment, file, video, or image rides along (`hasAttachments: true`), Steer/Queue applies.
        for cmd in ["/clear", "/compact", " /compact \n"] {
            #expect(ComposerPrimaryAction.resolve(
                isRunning: true, canSend: true, canInterrupt: true, canChooseMode: true, activeMode: .steer, draftText: cmd
            ) == .idleSend(enabled: true))
            #expect(ComposerPrimaryAction.resolve(
                isRunning: true, canSend: true, canInterrupt: true, canChooseMode: false, forcesExplicitQueue: true, activeMode: .queue, draftText: cmd
            ) == .idleSend(enabled: true))
            #expect(ComposerPrimaryAction.resolve(
                isRunning: true, canSend: true, canInterrupt: true, canChooseMode: true, activeMode: .steer, draftText: cmd, hasAttachments: true
            ) == .runningSend(mode: .steer, canChooseMode: true, canStop: true))
            #expect(ComposerPrimaryAction.resolve(
                isRunning: true, canSend: true, canInterrupt: true, canChooseMode: false, forcesExplicitQueue: true, activeMode: .queue, draftText: cmd, hasAttachments: true
            ) == .runningSend(mode: .queue, canChooseMode: false, canStop: true))
        }
    }

    @Test func runningSendModeUsesDistinctRegisteredIconsAndLabels() {
        #expect(ComposerRunningSendMode.steer.symbol == Theme.Icon.followOn)
        #expect(ComposerRunningSendMode.queue.symbol == Theme.Icon.listView)
        #expect(ComposerRunningSendMode.steer.steerChoice == true)
        #expect(ComposerRunningSendMode.queue.steerChoice == false)
        #expect(!ComposerRunningSendMode.steer.label.isEmpty)
        #expect(!ComposerRunningSendMode.queue.label.isEmpty)
    }

    @Test func perSessionOverrideDoesNotMutateGlobalHubPreferenceAndRespectsGuards() throws {
        let folder = FileManager.default.temporaryDirectory
            .appending(path: "persona-running-mode-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = AppModel(stateFolder: folder)
        let keyA = SessionKey(group: "", machineID: "m1", sessionID: "s-a")
        let keyB = SessionKey(group: "", machineID: "m1", sessionID: "s-b")

        let workingA = try makeSession(id: "s-a", state: "working", status: "working", queued: [])
        let workingB = try makeSession(id: "s-b", state: "working", status: "working", queued: [])
        let blockedA = try makeSession(id: "s-a", state: "needs_you", status: "blocked", queued: [])
        let queuedAheadA = try makeSession(id: "s-a", state: "working", status: "working", queued: ["already waiting"])

        // Older Hub omits `interjectBackground` -> cannot choose Steer, defaults to Queue.
        model.assistantConfig = try makeAssistantConfig(interjectBackground: nil)
        #expect(!model.canChooseRunningSendMode(for: keyA, session: workingA))
        #expect(model.runningSendMode(for: keyA, session: workingA) == .queue)

        // Hub supports follow-up preference (global default = false / Queue).
        model.assistantConfig = try makeAssistantConfig(interjectBackground: false)
        #expect(model.canChooseRunningSendMode(for: keyA, session: workingA))
        #expect(model.runningSendMode(for: keyA, session: workingA) == .queue)
        #expect(model.runningSendMode(for: keyB, session: workingB) == .queue)

        // Switching session A to Steer preserves session B as Queue and never mutates global `interjectBackground`.
        model.setRunningSendMode(.steer, for: keyA)
        #expect(model.runningSendMode(for: keyA, session: workingA) == .steer)
        #expect(model.runningSendMode(for: keyB, session: workingB) == .queue)
        #expect(model.assistantConfig?.interjectBackground == false)

        // Switching session A back to Queue sticks across recomputation (e.g. keyboard collapse/expand).
        model.setRunningSendMode(.queue, for: keyA)
        #expect(model.runningSendMode(for: keyA, session: workingA) == .queue)

        // Safety downgrades: pending confirmation (`needs_you`) or existing queued items disable Steer choice.
        #expect(!model.canChooseRunningSendMode(for: keyA, session: blockedA))
        #expect(!model.canChooseRunningSendMode(for: keyA, session: queuedAheadA))

        // Session with `queue_send_now: false` still preserves exact display/wire parity (no false Queue downgrade).
        let noQueueSendNow = try makeSession(id: "s-c", state: "working", status: "working", queued: [], queueSendNow: false)
        let keyC = SessionKey(group: "", machineID: "m1", sessionID: "s-c")
        model.applySessions([keyC.machineRef: [noQueueSendNow]])
        model.assistantConfig = try makeAssistantConfig(interjectBackground: true)
        #expect(model.canChooseRunningSendMode(for: keyC, session: noQueueSendNow))
        let displayMode = model.runningSendMode(for: keyC, session: noQueueSendNow)
        let wireSteer = model.composerDelivery.followUpSteer(keyC, text: "follow up", choice: model.runningSendModeOverride(for: keyC)?.steerChoice, in: model)
        #expect(displayMode == .steer)
        #expect(wireSteer == true)

        // Maintenance commands omit `steer` when alone, but honor Steer/Queue when an attachment rides along.
        #expect(model.followUpSteer(keyC, text: "/compact", choice: true, hasAttachments: false) == nil)
        #expect(model.followUpSteer(keyC, text: "/compact", choice: true, hasAttachments: true) == true)
        #expect(model.followUpSteer(keyC, text: "/clear", choice: false, hasAttachments: false) == nil)
        #expect(model.followUpSteer(keyC, text: "/clear", choice: false, hasAttachments: true) == false)

        // Active task route (`TasksStore.shared.routes`) suppresses Steer/Queue advertisement because routed sends omit `steer`.
        defer { TasksStore.shared.routes[keyC.sessionID] = nil }
        TasksStore.shared.routes[keyC.sessionID] = "todo-1"
        let routed = model.hasActiveTaskRoute(for: keyC)
        #expect(routed)
        #expect(!model.canChooseRunningSendMode(for: keyC, session: noQueueSendNow, isTaskRouted: routed))
        #expect(!model.forcesExplicitQueue(for: keyC, session: blockedA, isTaskRouted: routed))
        TasksStore.shared.routes[keyC.sessionID] = nil
        #expect(!model.hasActiveTaskRoute(for: keyC))
    }

    /// Bounded seeded model-based property test covering the 5-state Stop/Steer/Queue FSM, per-session override
    /// isolation, global Hub preference immutability, and strict display-vs-wire `steer` parity across 250 seeded
    /// 12-step transition sequences (3,000 transitions total; `REVIEW.md`).
    @Test func runningActionModelBasedSeededSequencesPreserveAllInvariants() throws {
        struct SplitMix64 {
            var state: UInt64
            mutating func next() -> UInt64 {
                state &+= 0x9E3779B97F4A7C15
                var z = state
                z = (z ^ (z >> 30)) &* 0xBF58476D1CE4E5B9
                z = (z ^ (z >> 27)) &* 0x94D049BB133111EB
                return z ^ (z >> 31)
            }
            mutating func nextBool() -> Bool { (next() & 1) == 1 }
            mutating func nextInt(_ bound: Int) -> Int { Int(next() % UInt64(bound)) }
        }

        let folder = FileManager.default.temporaryDirectory
            .appending(path: "persona-running-fsm-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = AppModel(stateFolder: folder)
        let keys = [
            SessionKey(group: "", machineID: "m1", sessionID: "fsm-a"),
            SessionKey(group: "", machineID: "m1", sessionID: "fsm-b"),
        ]
        var oracleOverrides: [SessionKey: ComposerRunningSendMode] = [:]
        var rng = SplitMix64(state: 0x53107_0000_0001)

        for _ in 0..<250 {
            let globalPref: Bool? = switch rng.nextInt(3) {
            case 0: nil
            case 1: false
            default: true
            }
            model.assistantConfig = try makeAssistantConfig(interjectBackground: globalPref)

            for _ in 0..<12 {
                let key = keys[rng.nextInt(keys.count)]
                let isWorking = rng.nextBool()
                let isBlocked = isWorking && rng.nextInt(4) == 0
                let hasQueued = isWorking && rng.nextInt(4) == 0
                let backgroundWorking = isWorking && rng.nextInt(4) == 0
                let queueSendNow = rng.nextBool()
                let canSend = rng.nextBool()
                let canInterrupt = isWorking && rng.nextBool()

                if rng.nextInt(3) == 0 {
                    let chosen: ComposerRunningSendMode = rng.nextBool() ? .steer : .queue
                    model.setRunningSendMode(chosen, for: key)
                    oracleOverrides[key] = chosen
                }

                // Global Hub preference must never be mutated by per-session mode selection.
                #expect(model.assistantConfig?.interjectBackground == globalPref)

                let stateStr = isBlocked ? "needs_you" : (isWorking ? "working" : "idle")
                let statusStr = isBlocked ? "blocked" : (isWorking ? "working" : "idle")
                let queued = hasQueued ? ["queued"] : []
                let session = try makeSession(
                    id: key.sessionID,
                    state: stateStr,
                    status: statusStr,
                    queued: queued,
                    backgroundWorking: backgroundWorking,
                    queueSendNow: queueSendNow
                )
                model.applySessions([key.machineRef: [session]])

                let canChoose = model.canChooseRunningSendMode(for: key, session: session)
                let expectedEligible = (globalPref != nil) && isWorking && !isBlocked && !hasQueued && !backgroundWorking
                #expect(canChoose == expectedEligible)

                let explicitQueue = model.forcesExplicitQueue(for: key, session: session)
                let expectedExplicitQueue = (globalPref != nil) && isBlocked
                #expect(explicitQueue == expectedExplicitQueue)

                let activeMode = model.runningSendMode(for: key, session: session)
                let oracleActive: ComposerRunningSendMode = oracleOverrides[key] ?? (globalPref == true ? .steer : .queue)
                #expect(activeMode == oracleActive)

                let action = ComposerPrimaryAction.resolve(
                    isRunning: isWorking,
                    canSend: canSend,
                    canInterrupt: canInterrupt,
                    canChooseMode: canChoose,
                    forcesExplicitQueue: explicitQueue,
                    activeMode: activeMode
                )

                // Verify production FSM oracle + strict 3-way display-vs-wire parity on every running send:
                // - Displayed Steer  <=> wire steer == true
                // - Displayed Queue  <=> wire steer == false (explicit false, never omitted nil)
                // - Ordinary Send    <=> wire steer == nil (omitted)
                if !isWorking {
                    #expect(action == .idleSend(enabled: canSend))
                } else if !canSend {
                    #expect(action == (canInterrupt ? .stopRunning : .idleSend(enabled: false)))
                } else {
                    let wireSteer = model.composerDelivery.followUpSteer(
                        key,
                        text: "hello",
                        choice: model.runningSendModeOverride(for: key)?.steerChoice,
                        in: model
                    )
                    if canChoose {
                        #expect(action == .runningSend(mode: activeMode, canChooseMode: true, canStop: canInterrupt))
                        #expect(wireSteer == activeMode.steerChoice, "Selectable Steer/Queue must match wire steer exactly")
                    } else if explicitQueue {
                        #expect(action == .runningSend(mode: .queue, canChooseMode: false, canStop: canInterrupt))
                        #expect(wireSteer == false, "Displayed Queue must send explicit steer=false, never omit steer")
                    } else {
                        #expect(action == .idleSend(enabled: true))
                        #expect(wireSteer == nil, "Omitted steer must display ordinary Send, never Queue")
                    }
                }
            }
        }
    }

    private func makeAssistantConfig(interjectBackground: Bool?) throws -> APIClient.AssistantState {
        let extra = interjectBackground.map { #", "interject_background": \#($0 ? "true" : "false")"# } ?? ""
        let json = #"{"machine_id": "m1", "launcher": "codex", "cwd": "/tmp", "conversations": []\#(extra)}"#
        return try JSONDecoder().decode(APIClient.AssistantState.self, from: Data(json.utf8))
    }

    private func makeSession(
        id: String,
        state: String,
        status: String,
        queued: [String],
        backgroundWorking: Bool = false,
        queueSendNow: Bool = true
    ) throws -> Session {
        let queuedJSON = try String(data: JSONEncoder().encode(queued), encoding: .utf8) ?? "[]"
        let json = """
        {
          "session_id": "\(id)",
          "machine_id": "m1",
          "agent": "codex",
          "state": "\(state)",
          "status": "\(status)",
          "background_working": \(backgroundWorking ? "true" : "false"),
          "can_send": true,
          "can_interrupt": true,
          "queued": \(queuedJSON),
          "own_queued_count": \(queued.count),
          "capabilities": { "send": true, "interrupt": true, "queue_send_now": \(queueSendNow ? "true" : "false") }
        }
        """
        return try JSONDecoder().decode(Session.self, from: Data(json.utf8))
    }
}
#endif
