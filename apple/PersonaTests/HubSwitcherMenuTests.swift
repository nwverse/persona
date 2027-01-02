import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The rows of the menus that switch hubs (`HubGroupOption`, #16487): every group in order, one of them current, each
/// with an identifier that stays the same whatever the group is called.
@MainActor struct HubSwitcherMenuTests {
    /// The rows as `HubGroupMenuItems` lists them, and those its selection (the current group) checks.
    private func rows(_ model: AppModel) -> (all: [String], checked: [String]) {
        let options = HubGroupOption.options(groups: model.groupIDs, name: model.groupName)
        return (options.map(\.id), options.map(\.id).filter { $0 == model.hub?.group })
    }

    @Test func rowsKeepTheOrderGiven() {
        let names = ["": "Home", "g2": "Studio", "g1": "Work"]
        let options = HubGroupOption.options(groups: ["", "g2", "g1"]) { names[$0] ?? "?" }
        #expect(options.map(\.id) == ["", "g2", "g1"])
        #expect(options.map(\.name) == ["Home", "Studio", "Work"])
    }

    @Test func identifiersComeFromTheGroupNotItsName() {
        let before = HubGroupOption.options(groups: ["", "g1"]) { _ in "Same name" }
        let renamed = HubGroupOption.options(groups: ["", "g1"]) { "Renamed " + $0 }
        #expect(before.map(\.accessibilityID) == ["hub.switcher.", "hub.switcher.g1"])
        #expect(renamed.map(\.accessibilityID) == before.map(\.accessibilityID))
    }

    @Test func oneRowIsCurrentAndFollowsTheHubPicked() throws {
        let hub = FakeHub()
        let suite = "HubSwitcherMenuTests." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let stateFolder = FileManager.default.temporaryDirectory.appending(path: "hub-switcher-menu-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: stateFolder) }
        let model = AppModel(stateFolder: stateFolder, readHubRegistry: { .registry(HubRegistry()) }, hubSelectionDefaults: defaults)
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [("home", "", 1), ("work", "g1", 2)].map { id, group, port in
            PairedHub(id: id, config: ServerConfig(url: URL(string: "http://127.0.0.1:\(port)")!, token: "t-\(id)"), group: group, hubID: id)
        })
        model.buildLinks()
        defer { for link in model.links { link.live.disconnect() } }

        #expect(rows(model) == (["", "g1"], [""]), "the default group first, and current")
        model.selectHub("g1")
        #expect(rows(model) == (["", "g1"], ["g1"]), "picking a hub moves the check, not the rows")
        model.selectHub("g1")
        #expect(rows(model).checked == ["g1"], "the current row picked again changes nothing")
    }
}
