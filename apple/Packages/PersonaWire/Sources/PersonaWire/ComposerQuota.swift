import Foundation

/// The effective selection on the composer's model button, scoped to one hub.
public nonisolated struct ComposerQuotaTarget: Equatable, Sendable {
    private let machineID: String
    private let machineName: String?
    private let launcher: String
    private let provider: String
    private let model: String?

    public init(machineID: String, machineName: String?, launcher: String, provider: String, model: String?) {
        self.machineID = machineID
        self.machineName = machineName
        self.launcher = launcher
        self.provider = Self.canonical(provider)
        self.model = model?.lowercased()
    }

    private static func canonical(_ name: String) -> String {
        switch name.lowercased() {
        case "agy", "antigravity-desktop": "antigravity"
        default: name.lowercased()
        }
    }

    /// Prefer the hub's launcher binding. Older hubs only identify the machine by name.
    public func reading(in live: [UsageAccount]) -> (account: UsageAccount, remaining: Double, tone: UsageWindows.Tone)? {
        let candidates = live.filter { $0.local && !$0.stale && Self.canonical($0.provider) == provider }
        let bound = candidates.filter { $0.machineLaunchers[machineID]?.contains(launcher) == true }
        let matches = bound.isEmpty ? candidates.filter { account in
            guard !launcher.hasPrefix("agy@"), account.machineLaunchers[machineID, default: []].isEmpty else { return false }
            guard let machineName, !account.machines.isEmpty else { return true }
            return account.machines.contains(machineName)
        } : bound
        guard matches.count == 1, let account = matches.first,
              let window = windows(in: account).max(by: { $0.usedPercent < $1.usedPercent }) else { return nil }
        return (account, UsageWindows.remainingPercent(window.usedPercent), UsageWindows.windowTone(window))
    }

    private func windows(in account: UsageAccount) -> [UsageWindow] {
        let plan = account.windows.filter { $0.model == nil }
        guard plan.isEmpty, let model else { return plan }
        let exact = account.windows.filter { $0.model?.lowercased() == model }
        guard exact.isEmpty, let family = Self.pool(model) else { return exact }
        return account.windows.filter { Self.pool($0.model?.lowercased() ?? "") == family }
    }

    private static func pool(_ name: String) -> String? {
        if name.contains("gemini") { return "gemini" }
        if ["claude", "opus", "sonnet", "haiku", "fable", "gpt", "openai", "anthropic"].contains(where: { name.contains($0) }) {
            return "claude_gpt"
        }
        return nil
    }
}
