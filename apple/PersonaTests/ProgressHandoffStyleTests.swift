import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// Unit tests covering the Web-aligned HandoffCard & In Progress tray visual presentation on Apple:
/// 28pt `CodingAgentAvatar`, engine/role chip, computer name + offline badge, active time,
/// fallback/degradation on covered/ended/non-agent/failed rows, and `RowStepsView` indentation.
@MainActor
struct ProgressHandoffStyleTests {
    private func decode<T: Decodable>(_ json: [String: Any]) throws -> T {
        try JSON.decoder.decode(T.self, from: JSONSerialization.data(withJSONObject: json))
    }

    private func session(
        id: String = "s1",
        machineID: String = "mac",
        agent: String? = "claude",
        launcher: String? = nil,
        host: String? = "orca",
        state: String = "working",
        status: String = "working",
        activityAt: String? = "2026-12-31T14:00:00Z",
        updatedAt: String? = "2026-12-31T13:55:00Z",
        extra: [String: Any] = [:]
    ) throws -> Session {
        var payload: [String: Any] = [
            "machine_id": machineID,
            "session_id": id,
            "title": "Fix layout",
            "cwd": "/repo",
            "state": state,
            "status": status,
        ]
        if let agent { payload["agent"] = agent }
        if let launcher { payload["launcher"] = launcher }
        if let host { payload["host"] = host }
        if let activityAt { payload["activity_at"] = activityAt }
        if let updatedAt { payload["updated_at"] = updatedAt }
        payload.merge(extra) { _, new in new }
        return try decode(payload)
    }

    private func machine(id: String = "mac", name: String = "Studio Mac", online: Bool = true) -> Machine {
        Machine(id: id, name: name, kind: "link", online: online)
    }

    private func todo(
        id: String = "t1",
        title: String = "Align progress tray",
        agents: [TodoItem.Agent] = [],
        doneAt: Date? = nil,
        cancelledAt: Date? = nil,
        updatedAt: Date? = nil
    ) -> TodoItem {
        TodoItem(
            id: id,
            title: title,
            doneAt: doneAt,
            updatedAt: updatedAt,
            cancelledAt: cancelledAt,
            agents: agents
        )
    }

    private func linkedAgent(
        machineID: String = "mac",
        sessionID: String = "s1",
        agent: String? = "claude",
        startError: String? = nil,
        releasedAt: Date? = nil,
        linkedAt: Date? = Date(timeIntervalSince1970: 1_800_000_000)
    ) -> TodoItem.Agent {
        TodoItem.Agent(
            machineID: machineID,
            sessionID: sessionID,
            title: "Agent title",
            cwd: "/repo",
            agent: agent,
            startError: startError,
            releasedAt: releasedAt,
            linkedAt: linkedAt,
            source: nil,
            via: nil
        )
    }

    // MARK: - DispatchHandoffCard metadata & avatar resolution

    @Test func handoffCardResolvesAvatarChipDeviceOfflineAndActivityTime() throws {
        let s = try session(agent: "claude", host: "orca")
        let entry = DispatchedTasks.Entry(
            id: "mac/s1",
            todoID: "t1",
            title: "Align handoff card",
            machineID: "mac",
            sessionID: "s1",
            agent: "claude"
        )
        let activeAt = Date(timeIntervalSince1970: 1_800_000_000)
        let meta = DispatchHandoffCard.Meta.agent(at: activeAt, state: .working, limit: false, autoResumes: false)
        let onlineMeta = DispatchHandoffCard.resolveAgentMeta(
            entry: entry, meta: meta, session: s, showsRoles: false, machine: machine(name: "Studio Mac", online: true)
        )
        #expect(onlineMeta.avatarModel?.identity.brand == Theme.Brand.claude)
        #expect(onlineMeta.avatarModel?.engine == .orca)
        #expect(!onlineMeta.avatarDimmed)
        #expect(onlineMeta.chip == "Claude Code")
        #expect(onlineMeta.deviceName == "Studio Mac")
        #expect(!onlineMeta.deviceOffline)
        #expect(onlineMeta.activeAt == activeAt)
        #expect(!onlineMeta.showsNoActivity)
        #expect(DispatchHandoffCardBody.showsAvatar(for: meta, agentMeta: onlineMeta))
        #expect(DispatchHandoffCardBody.avatarStatus(for: meta)?.state == .working)

        let offlineMeta = DispatchHandoffCard.resolveAgentMeta(
            entry: entry, meta: meta, session: s, showsRoles: false, machine: machine(name: "Studio Mac", online: false)
        )
        #expect(offlineMeta.deviceName == "Studio Mac")
        #expect(offlineMeta.deviceOffline)
    }

    @Test func handoffCardCollaborationRoleShrinksBrandChipAndKeepsSpokenAgent() throws {
        let s = try session(agent: "codex", host: "herdr")
        let entry = DispatchedTasks.Entry(
            id: "mac/s1",
            todoID: "t1",
            title: "Review PR",
            machineID: "mac",
            sessionID: "s1",
            role: "reviewer",
            agent: "codex"
        )
        let meta = DispatchHandoffCard.Meta.agent(at: nil, state: .working, limit: false, autoResumes: false)
        let resolved = DispatchHandoffCard.resolveAgentMeta(
            entry: entry, meta: meta, session: s, showsRoles: true, roleName: "@Reviewer", machine: machine()
        )
        #expect(resolved.avatarModel?.identity.brand == Theme.Brand.openAI)
        #expect(resolved.chip == "@Reviewer")
        #expect(resolved.spokenAgent == "Codex")
        #expect(resolved.showsNoActivity)

        // Unknown/unmarked Agent keeps both role and agent name in the chip.
        let unmarked = try session(agent: "omp", launcher: "omp", host: nil, extra: ["agent_label": "Oh My Pi"])
        let unmarkedEntry = DispatchedTasks.Entry(
            id: "mac/s1", todoID: "t1", title: "Run check", machineID: "mac", sessionID: "s1", role: "reviewer", agent: "omp"
        )
        let unmarkedResolved = DispatchHandoffCard.resolveAgentMeta(
            entry: unmarkedEntry, meta: meta, session: unmarked, showsRoles: true, roleName: "@Reviewer", machine: machine()
        )
        #expect(unmarkedResolved.avatarModel?.identity.brand == nil)
        #expect(unmarkedResolved.chip == String(localized: "\("@Reviewer") · \("Oh My Pi")"))
        #expect(unmarkedResolved.spokenAgent == nil)
    }

    @Test func handoffCardPreSessionUsesPlannedMachineAndDimmedAvatarAndDegradesOnEndedOrCovered() {
        let startingEntry = DispatchedTasks.Entry(
            id: "plan:p:0",
            todoID: "t1",
            title: "Start task",
            plannedMachine: "devbox",
            agent: "codex",
            launcher: "codex"
        )
        let startingResolved = DispatchHandoffCard.resolveAgentMeta(
            entry: startingEntry,
            meta: .starting,
            session: nil,
            showsRoles: false,
            machine: machine(id: "devbox", name: "Devbox", online: true)
        )
        #expect(startingResolved.avatarModel?.identity.brand == Theme.Brand.openAI)
        #expect(startingResolved.avatarDimmed)
        #expect(startingResolved.chip == "Codex")
        #expect(startingResolved.deviceName == "Devbox")
        #expect(DispatchHandoffCardBody.showsAvatar(for: .starting, agentMeta: startingResolved))
        #expect(DispatchHandoffCardBody.avatarStatus(for: .starting)?.state == .working)

        // Covered, closed, closedEarly, and gone suppress the Agent avatar and metadata row.
        let suppressedMetas: [DispatchHandoffCard.Meta] = [
            .covered("Covered by another task"),
            .closed,
            .closedEarly,
            .gone,
        ]
        for terminal in suppressedMetas {
            let resolved = DispatchHandoffCard.resolveAgentMeta(
                entry: startingEntry, meta: terminal, session: nil, showsRoles: false, machine: machine()
            )
            #expect(resolved.isEmpty)
            #expect(!DispatchHandoffCardBody.showsAvatar(for: terminal, agentMeta: resolved))
            #expect(DispatchHandoffCardBody.avatarStatus(for: terminal) == nil)
        }

        // No Agent identity at all degrades to the fallback status mark.
        let bareEntry = DispatchedTasks.Entry(id: "todo:t2", todoID: "t2", title: "Plain task")
        let bareResolved = DispatchHandoffCard.resolveAgentMeta(
            entry: bareEntry, meta: .starting, session: nil, showsRoles: false, machine: nil
        )
        #expect(bareResolved.avatarModel == nil)
        #expect(!DispatchHandoffCardBody.showsAvatar(for: .starting, agentMeta: bareResolved))

        // Usage limit and interrupted map to waiting/error avatar corner badges.
        let limitMeta = DispatchHandoffCard.Meta.agent(at: nil, state: .followup, limit: true, autoResumes: false)
        let limitStatus = DispatchHandoffCardBody.avatarStatus(for: limitMeta)
        #expect(limitStatus?.state == .working && limitStatus?.waiting == true)
        let cutStatus = DispatchHandoffCardBody.avatarStatus(for: .interrupted(at: nil, reason: "Overloaded"))
        #expect(cutStatus?.error == true)
    }

    // MARK: - Bottom In Progress tray rows (task & standalone running agent)

    @Test func progressTaskRowShowsAvatarAndCompactMetaWhenActiveAndDegradesCleanly() throws {
        let s = try session(agent: "claude", host: "herdr", extra: ["execution_machine_id": "worker"])
        let item = todo(agents: [linkedAgent(machineID: "mac", sessionID: "s1", agent: "claude")])
        let meta = ActionTrayProgressLook.taskMeta(
            todo: item,
            status: .working,
            lead: s,
            planned: nil,
            showsRoles: false,
            machine: machine(id: "worker", name: "Worker Mac", online: false)
        )
        #expect(meta.avatarModel?.identity.brand == Theme.Brand.claude)
        #expect(meta.avatarModel?.engine == .herdr)
        #expect(meta.chip == "Claude Code")
        #expect(meta.deviceName == "Worker Mac")
        #expect(meta.deviceOffline)
        #expect(meta.activeAt != nil)
        #expect(ActionTrayProgressLook.showsTaskAvatar(todo: item, status: .working, isStarting: false, reviewing: false, meta: meta))
        #expect(ActionTrayProgressLook.taskMarkIdentifier(inNeedsYou: false, status: .working, activityActive: false, isStarting: false) == "action-tray.working-mark")
        #expect(ActionTrayProgressLook.taskMarkIdentifier(inNeedsYou: false, status: .waiting, activityActive: true, isStarting: false) == "action-tray.working-mark")
        #expect(ActionTrayProgressLook.taskMarkIdentifier(inNeedsYou: false, status: .waiting, activityActive: false, isStarting: false) == "action-tray.waiting-mark")
        #expect(ActionTrayProgressLook.taskMarkIdentifier(inNeedsYou: false, status: .usageLimit, activityActive: false, isStarting: false) == "action-tray.limit-mark")
        #expect(ActionTrayProgressLook.taskMarkIdentifier(inNeedsYou: false, status: .notStarted, activityActive: false, isStarting: true) == "action-tray.starting-mark")

        // Finished, reviewing, stopped/failed, non-agent, and plain not-started tasks never force an avatar.
        #expect(!ActionTrayProgressLook.showsTaskAvatar(todo: item, status: .done, isStarting: false, reviewing: false, meta: meta))
        #expect(!ActionTrayProgressLook.showsTaskAvatar(todo: item, status: .working, isStarting: false, reviewing: true, meta: meta))
        #expect(!ActionTrayProgressLook.showsTaskAvatar(todo: item, status: .failed, isStarting: false, reviewing: false, meta: meta))
        #expect(!ActionTrayProgressLook.showsTaskAvatar(todo: item, status: .interrupted, isStarting: false, reviewing: false, meta: meta))
        #expect(!ActionTrayProgressLook.showsTaskAvatar(todo: item, status: .notStarted, isStarting: false, reviewing: false, meta: meta))

        let plainTodo = todo(id: "plain", title: "Record decision", agents: [])
        let plainMeta = ActionTrayProgressLook.taskMeta(
            todo: plainTodo, status: .notStarted, lead: nil, planned: nil, showsRoles: false, machine: nil
        )
        #expect(plainMeta.isEmpty)
        #expect(!ActionTrayProgressLook.showsTaskAvatar(todo: plainTodo, status: .notStarted, isStarting: false, reviewing: false, meta: plainMeta))

        let doneTodo = todo(id: "done", title: "Done", agents: [linkedAgent()], doneAt: .now)
        let doneMeta = ActionTrayProgressLook.taskMeta(
            todo: doneTodo, status: .done, lead: s, planned: nil, showsRoles: false, machine: machine()
        )
        #expect(doneMeta.isEmpty)
        #expect(!ActionTrayProgressLook.showsTaskAvatar(todo: doneTodo, status: .done, isStarting: false, reviewing: false, meta: doneMeta))
    }

    @Test func standaloneRunningAgentRowShowsAvatarChipDeviceAndPreservesMarkID() throws {
        let s = try session(id: "free", machineID: "mac", agent: "codex", host: "orca")
        let dock = DockAgent(key: s.key, title: "Refactor core", state: .working, since: s.updatedAt)
        let meta = ActionTrayProgressLook.agentMeta(agent: dock, session: s, machine: machine(name: "Mac Studio", online: true))
        #expect(ActionTrayProgressLook.showsAgentAvatar(meta: meta))
        #expect(meta.avatarModel?.identity.brand == Theme.Brand.openAI)
        #expect(meta.avatarModel?.engine == .orca)
        #expect(meta.chip == "Codex")
        #expect(meta.deviceName == "Mac Studio")
        #expect(!meta.deviceOffline)
        #expect(meta.activeAt == s.activityAt)
        #expect(ActionTrayProgressLook.agentAvatarStatus(isWaiting: false, activityActive: false, backgroundWaiting: false, state: .working).state == .working)
        #expect(ActionTrayProgressLook.agentMarkIdentifier(isWaiting: false, activityActive: false, backgroundWaiting: false) == "action-tray.working-mark")
        #expect(ActionTrayProgressLook.agentMarkIdentifier(isWaiting: false, activityActive: false, backgroundWaiting: true) == "action-tray.waiting-mark")

        // When the session is not in memory yet, the standalone row falls back cleanly without forcing an avatar.
        let bareMeta = ActionTrayProgressLook.agentMeta(agent: dock, session: nil, machine: machine(name: "Mac Studio", online: false))
        #expect(!ActionTrayProgressLook.showsAgentAvatar(meta: bareMeta))
        #expect(bareMeta.deviceName == "Mac Studio")
        #expect(bareMeta.deviceOffline)
    }

    @Test func rowStepsIndentAlignsWithBothCompactMarkAndAvatarColumnWidths() {
        #expect(TrayOpenTaskButton.lead == Theme.Space.m + Theme.Size.markM + Theme.Space.s)
        #expect(TrayOpenTaskButton.lead(for: Theme.Size.markM) == TrayOpenTaskButton.lead)
        #expect(TrayOpenTaskButton.lead(for: Theme.Size.wellXS) == Theme.Space.m + Theme.Size.wellXS + Theme.Space.s)
        #expect(TrayOpenTaskButton.lead(for: Theme.Size.wellXS) > TrayOpenTaskButton.lead(for: Theme.Size.markM))
    }

    @Test func completedHandoffCardUsesTodoFallbackTimestampAndNeverShowsNoActivityYet() throws {
        let doneAt = Date(timeIntervalSince1970: 1_800_005_000)
        let releasedAt = Date(timeIntervalSince1970: 1_800_004_000)
        let updatedAt = Date(timeIntervalSince1970: 1_800_003_000)
        let entry = DispatchedTasks.Entry(
            id: "mac/s-old",
            todoID: "t-done",
            title: "Fix message action icon size",
            machineID: "mac",
            sessionID: "s-old",
            agent: "antigravity",
            releasedAt: releasedAt
        )
        let completedTodo = todo(id: "t-done", title: "Fix message action icon size", doneAt: doneAt, updatedAt: updatedAt)
        #expect(DispatchHandoffCard.fallbackActivityAt(entry: entry, todo: completedTodo) == doneAt)

        // When the completed session has no activity/updated timestamp, agentMeta falls back to todo.doneAt.
        let bareSession = try session(id: "s-old", agent: "antigravity", state: "idle", status: "idle", activityAt: nil, updatedAt: nil)
        let sessionMeta = DispatchHandoffCard.agentMeta(todo: completedTodo, session: bareSession)
        #expect(sessionMeta == .agent(at: doneAt, state: .done, limit: false, autoResumes: false))

        // Even when a completed card has no timestamp at all, resolveAgentMeta suppresses "No activity yet".
        let doneWithoutTime = DispatchHandoffCard.Meta.agent(at: nil, state: .done, limit: false, autoResumes: false)
        let resolvedDone = DispatchHandoffCard.resolveAgentMeta(
            entry: entry, meta: doneWithoutTime, session: nil, showsRoles: false, machine: machine(name: "Mac mini", online: true)
        )
        #expect(resolvedDone.activeAt == nil)
        #expect(!resolvedDone.showsNoActivity)
    }
}
