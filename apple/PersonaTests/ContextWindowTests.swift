import Foundation
import Testing

@testable import Persona
import PersonaWire

/// `<base>` and `<base>[1m]` are one model with an independent context-window choice, on the running session's menu
/// and in the model lists. The wire keeps both IDs, so an older app still switches the 1M variant.
@MainActor @Suite struct ContextWindowTests {
    private let levels = ["low", "medium", "high", "xhigh"]

    private func cursorCatalog() -> [AgentModel] {
        [
            AgentModel(id: "gemini-4-neon", name: "Gemini Neon", efforts: levels, defaultEffort: "high",
                       aliases: levels.map { "gemini-4-neon-\($0)" }, contextWindow: 300_000),
            AgentModel(id: "gemini-4-neon[1m]", name: "Gemini Neon (1M)", efforts: levels, defaultEffort: "high",
                       aliases: levels.map { "gemini-4-neon-\($0)[1m]" }, contextWindow: 1_000_000),
        ]
    }

    private func session(_ extra: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s1","status":"idle","state":"idle","pane_id":"p1"\(extra)}"#.utf8))
    }

    @Test func foldsCursorWindowsIntoOneRowAndKeepsBothIDs() throws {
        let entries = ModelContextWindow.fold(cursorCatalog())
        #expect(entries.count == 1)
        #expect(entries[0].model.id == "gemini-4-neon")
        #expect(entries[0].contexts?.map(\.id) == ["gemini-4-neon", "gemini-4-neon[1m]"])
        #expect(entries[0].contexts?.map(\.label) == ["300K", "1M"])

        let rows = PromptItems.runningModels("gemini-4-neon-high[1m]", list: cursorCatalog())
        #expect(rows.count == 1)
        #expect(rows[0].id == "gemini-4-neon[1m]")
        #expect(!rows[0].name.contains("(1M)"))
        #expect(PromptItems.runningModelID("gemini-4-neon-high[1m]", list: cursorCatalog()) == "gemini-4-neon[1m]")
        #expect(PromptItems.runningModelID("gemini-4-neon-high", list: cursorCatalog()) == "gemini-4-neon")
        #expect(PromptItems.unlistedModel("gemini-4-neon-high[1m]", list: cursorCatalog()) == nil)
    }

    @Test func foldsAntigravityLevelsWithTheirOwnWindowIDs() throws {
        let level: (String, String) -> AgentModel = { effort, window in
            AgentModel(id: "gemini-4-neon-\(effort)\(window)", name: "Gemini 4 Neon (\(effort))",
                       efforts: self.levels, defaultEffort: effort,
                       contextWindow: window.isEmpty ? 300_000 : 1_000_000)
        }
        let models = ["high", "high[1m]", "medium", "medium[1m]", "low", "low[1m]"].map { suffix in
            level(suffix.replacingOccurrences(of: "[1m]", with: ""), suffix.hasSuffix("[1m]") ? "[1m]" : "")
        }
        let entries = ModelContextWindow.fold(models)
        #expect(entries.count == 3)
        let high = try #require(entries.first { $0.model.id == "gemini-4-neon-high" })
        #expect(high.contexts?.map(\.id) == ["gemini-4-neon-high", "gemini-4-neon-high[1m]"])
        #expect(PromptItems.runningModels("gemini-4-neon-high[1m]", list: models).count == 3)
        #expect(PromptItems.runningModelID("gemini-4-neon-high[1m]", list: models) == "gemini-4-neon-high[1m]")
    }

    @Test func contextMenuOffersBothWindowsAndKeepsCompatibleEffort() throws {
        let s = try session(#","model":"gemini-4-neon-high[1m]","effort":"high""#)
        let choices = SessionModes.contextChoices(s, list: cursorCatalog())
        #expect(choices.options.map(\.label) == ["300K", "1M"])
        #expect(choices.selected?.id == "gemini-4-neon[1m]")
        #expect(SessionModes.keptEffort(current: s.effort, targetID: choices.options[0].id, list: cursorCatalog()) == "high")
    }

    @Test func unknownStandardWindowGetsAClearLabel() {
        let models = [
            AgentModel(id: "vendor/model-x", name: "Model X"),
            AgentModel(id: "vendor/model-x[1m]", name: "Model X (1M)", contextWindow: 1_000_000),
        ]
        let entries = ModelContextWindow.fold(models)
        #expect(entries.count == 1)
        #expect(entries[0].contexts?.map(\.label) == ["Standard", "1M"])
    }

    @Test func loneCustomAndDefaultRowsStayAsTheyAre() {
        let models = [
            AgentModel(id: "default", name: "Default", isDefault: true),
            AgentModel(id: "vendor/typed[1m]", name: "Typed", custom: true),
            AgentModel(id: "claude-fable-5-2", name: "Fable 5.2"),
        ]
        let entries = ModelContextWindow.fold(models)
        #expect(entries.map(\.model.id) == ["default", "vendor/typed[1m]", "claude-fable-5-2"])
        #expect(entries.allSatisfy { $0.contexts == nil })
    }
}