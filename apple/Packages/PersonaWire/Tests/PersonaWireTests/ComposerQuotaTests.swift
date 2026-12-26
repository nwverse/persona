import Testing
@testable import PersonaWire

@Suite struct ComposerQuotaTests {
    private func target(_ launcher: String, provider: String = "codex", model: String? = nil) -> ComposerQuotaTarget {
        ComposerQuotaTarget(machineID: "desktop", machineName: "Desktop", launcher: launcher, provider: provider, model: model)
    }

    private let plus = UsageAccount(id: "plus", provider: "codex", name: "Plus", windows: [
        UsageWindow(label: "5h", windowMinutes: 300, usedPercent: 17, resetsAt: nil, protectPercent: 95),
        UsageWindow(label: "7d", windowMinutes: 10080, usedPercent: 92, resetsAt: nil)
    ], sampledAt: nil, local: true)

    @Test func prefersLauncherBindingAndTightestRemaining() {
        var work = plus
        work.id = "work"
        work.machineLaunchers = ["desktop": ["work"]]
        let reading = target("work").reading(in: [plus, work])
        #expect(reading?.account.id == "work")
        #expect(reading?.remaining == 8)
        #expect(target("codex").reading(in: [work]) == nil)
    }

    @Test func usesResourcesToneForTheWindowShown() {
        var account = plus
        account.windows[1].usedPercent = 80
        #expect(target("codex").reading(in: [account])?.tone == .caution)
        account.windows[1].usedPercent = 96
        #expect(target("codex").reading(in: [account])?.tone == .danger)

        account.windows[1].usedPercent = 66
        account.windows[1].protectPercent = 75
        let protected = target("codex").reading(in: [account])
        #expect(protected?.remaining == 34)
        #expect(protected?.tone == .caution)
        account.windows[1].protectPercent = nil
        #expect(target("codex").reading(in: [account])?.tone == .calm)
    }

    @Test func hidesUnavailableOrAmbiguousQuota() {
        var other = plus
        other.id = "other"
        #expect(target("codex").reading(in: [plus, other]) == nil)
        other.stale = true
        #expect(target("codex").reading(in: [other]) == nil)
        #expect(target("codex").reading(in: []) == nil)
    }

    @Test func switchesBetweenModelPools() {
        var google = plus
        google.provider = "antigravity"
        google.windows[0].model = "Claude"
        google.windows[1].model = "Gemini"
        #expect(target("agy", provider: "agy", model: "Opus").reading(in: [google])?.remaining == 83)
        #expect(target("agy", provider: "agy", model: "Gemini").reading(in: [google])?.remaining == 8)
    }
}
