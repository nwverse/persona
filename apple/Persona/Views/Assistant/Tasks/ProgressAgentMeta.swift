import PersonaWire
import SwiftUI

/// Pure Agent presentation metadata shared by `DispatchHandoffCard` and the bottom In Progress tray rows
/// (`ActionTrayInProgressTaskRowView` and `ActionTrayAgentRowView`), matching Web's `HandoffCard` and
/// `ProgressAgentMetaLine` visual hierarchy (`CodingAgentAvatar` + engine/role chip + device monitor + last active).
nonisolated struct ProgressAgentMeta: Equatable, Sendable {
    var avatarModel: CodingAgentAvatarModel?
    var avatarDimmed: Bool = false
    /// Engine or collaboration `@role` chip shown first on the compact metadata row.
    var chip: String? = nil
    /// Brand name omitted from a brand-avatar `@role` chip, kept in VoiceOver's combined label.
    var spokenAgent: String? = nil
    /// Computer display name (resolved from `AppModel.machine` when available, else the raw machine id).
    var deviceName: String? = nil
    var deviceOffline: Bool = false
    /// When the Agent last moved; `nil` with `showsNoActivity == true` renders "No activity yet".
    var activeAt: Date? = nil
    var showsNoActivity: Bool = false

    var isEmpty: Bool {
        chip == nil && deviceName == nil && activeAt == nil && !showsNoActivity
    }

    /// Resolves avatar identity (including pre-session planned Agent/launcher fallback), engine/role chip, device label,
    /// and activity timestamp without touching `AppModel.allSessions`.
    static func resolve(
        session: Session?,
        agent: String? = nil,
        launcher: String? = nil,
        roleLabel: String? = nil,
        showsRoles: Bool = false,
        machineID: String? = nil,
        machineName: String? = nil,
        machineOnline: Bool? = nil,
        activeAt: Date? = nil,
        hasAgent: Bool = false,
        suppressed: Bool = false
    ) -> ProgressAgentMeta {
        guard !suppressed else { return ProgressAgentMeta() }
        let executionAgent = executionAgentName(session: session, agent: agent, launcher: launcher)
        let avatarModel = resolveAvatarModel(session: session, agent: agent, launcher: launcher, executionAgent: executionAgent)
        let hasBrandMark = avatarModel?.identity.brand != nil
        let cleanRole = showsRoles ? roleLabel.flatMap(nonBlank) : nil
        let chip: String?
        let spokenAgent: String?
        if let cleanRole, let executionAgent {
            if hasBrandMark {
                chip = cleanRole
                spokenAgent = executionAgent
            } else {
                chip = String(localized: "\(cleanRole) · \(executionAgent)")
                spokenAgent = nil
            }
        } else {
            chip = cleanRole ?? executionAgent
            spokenAgent = nil
        }

        let cleanMachineID = session.flatMap { nonBlank($0.effectiveMachineID) } ?? nonBlank(machineID)
        let resolvedDevice: String? = {
            if let explicit = nonBlank(machineName) { return explicit }
            guard let id = cleanMachineID, id.lowercased() != "auto" else { return nil }
            return id
        }()
        let offline = resolvedDevice != nil && machineOnline == false
        let resolvedActiveAt = activeAt.flatMap { $0.isMeaningful ? $0 : nil }
        let showsNoActivity = hasAgent && resolvedActiveAt == nil

        return ProgressAgentMeta(
            avatarModel: avatarModel,
            avatarDimmed: avatarModel != nil && session == nil,
            chip: chip,
            spokenAgent: spokenAgent,
            deviceName: resolvedDevice,
            deviceOffline: offline,
            activeAt: resolvedActiveAt,
            showsNoActivity: showsNoActivity
        )
    }

    /// Resolves a `CodingAgentAvatarModel` from a live `Session` when available, or from the dispatch's recorded
    /// agent/launcher before the session has arrived (matching Web's `avatarSession = session ?? { agent, launcher }`).
    static func resolveAvatarModel(
        session: Session?,
        agent: String?,
        launcher: String?,
        executionAgent: String? = nil
    ) -> CodingAgentAvatarModel? {
        if let session {
            return CodingAgentAvatarModel(session)
        }
        let cleanAgent = DispatchedTasks.reportedAgent(agent)
        let cleanLauncher = nonBlank(launcher)
        guard cleanAgent != nil || cleanLauncher != nil else { return nil }
        let lowerAgent = cleanAgent?.lowercased() ?? ""
        let brand = (!Session.providerEngines.contains(lowerAgent) ? AgentKind.brand(named: cleanAgent) : nil)
            ?? AgentKind.brand(named: cleanLauncher)
        let rawName = executionAgent
            ?? cleanAgent.map(AssistantModelChoice.otherEngineName)
            ?? cleanLauncher.map(AssistantModelChoice.otherEngineName)
            ?? "Agent"
        let displayName = brand.map { AgentKind.canonicalProductName(forBrand: $0, rawName: rawName) } ?? rawName
        return CodingAgentAvatarModel(
            identity: CodingAgentIdentity(brand: brand, name: displayName),
            engine: nil
        )
    }

    static func executionAgentName(session: Session?, agent: String?, launcher: String?) -> String? {
        if let session {
            if session.isCodex { return AgentKind(session).name }
            let label = DispatchedTasks.reportedAgent(session.agentLabelHint)
            if let sessionAgent = DispatchedTasks.reportedAgent(session.agent) {
                let name = Session.namesOnlyEngine(agent: sessionAgent, label: label)
                    ? DispatchedTasks.reportedAgent(session.launcher)
                    : DispatchedTasks.reportedAgent(AgentKind(session).name) ?? sessionAgent
                if let name { return AssistantModelChoice.otherEngineName(name) }
            } else if let label {
                return AssistantModelChoice.otherEngineName(label)
            }
        }
        if let agent = DispatchedTasks.reportedAgent(agent), !Session.providerEngines.contains(agent.lowercased()) {
            return AssistantModelChoice.otherEngineName(agent)
        }
        if let launcher = nonBlank(launcher),
           DispatchedTasks.reportedAgent(agent) != nil
               || AgentKind.brand(named: launcher) != nil
               || AssistantModelChoice.agentID(launcher) == "omp" {
            return AssistantModelChoice.otherEngineName(launcher)
        }
        return nil
    }

    private static func nonBlank(_ raw: String?) -> String? {
        guard let value = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else { return nil }
        return value
    }
}

/// Compact horizontal Agent metadata strip shared by `DispatchHandoffCard` and the bottom In Progress tray rows:
/// engine/role capsule + computer icon + machine name (with `· Offline` when offline) + relative active time.
struct ProgressAgentMetaLine: View, Equatable {
    var meta: ProgressAgentMeta
    /// Accessibility identifier prefix: `"dispatch"` for chat handoff cards, `"action-tray"` for progress tray rows.
    var idPrefix: String = "action-tray"

    var body: some View {
        if !meta.isEmpty {
            HStack(spacing: Theme.Space.sm) {
                if let chip = meta.chip {
                    Text(chip)
                        .font(Theme.Font.labelMedium)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .padding(.horizontal, Theme.Space.sm)
                        .padding(.vertical, Theme.Space.xxs)
                        .background(Theme.Fill.chip, in: .capsule)
                        .fixedSize(horizontal: true, vertical: true)
                        .accessibilityLabel(meta.spokenAgent.map { "\(chip), \($0)" } ?? chip)
                        .accessibilityIdentifier("\(idPrefix).agent-chip")
                }
                if let device = meta.deviceName {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.machine)
                            .font(Theme.Font.label)
                            .foregroundStyle(.tertiary)
                            .accessibilityHidden(true)
                        Text(device)
                            .lineLimit(1)
                            .truncationMode(.tail)
                        if meta.deviceOffline {
                            Text(verbatim: "·")
                                .foregroundStyle(.tertiary)
                                .accessibilityHidden(true)
                            Text("Offline")
                                .foregroundStyle(.tertiary)
                                .lineLimit(1)
                                .fixedSize()
                        }
                    }
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier(meta.deviceOffline ? "\(idPrefix).device-offline" : "\(idPrefix).device")
                }
                if let at = meta.activeAt {
                    VisibleTimelineView(interval: 60) { now in
                        Text(DispatchHandoffCardBody.activityTime(at, now: now))
                            .lineLimit(1)
                            .monospacedDigit()
                    }
                    .font(Theme.Font.caption)
                    .foregroundStyle(.tertiary)
                    .fixedSize(horizontal: true, vertical: true)
                    .accessibilityIdentifier("\(idPrefix).active-time")
                } else if meta.showsNoActivity {
                    Text("No activity yet")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.tertiary)
                        .lineLimit(1)
                        .fixedSize(horizontal: true, vertical: true)
                        .accessibilityIdentifier("\(idPrefix).active-time")
                }
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("\(idPrefix).agent-meta")
        }
    }
}
