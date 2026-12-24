import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Chats the web's sidebar leaves out of Recent and the iPhone's did not (#25987's comparison of the two): a side chat,
/// which is its conversation's (`docs/protocol/protocol.md` "Assistant side chats"); a Lark chat the owner moved to
/// Agents (#37843), which stays in All Chats; and a chat a direction drawn above already lists (#38799). Made-up chats.
struct SidebarStrayChatsTests {
    private func chat(_ id: String, _ minutesAgo: Double, machine: String = "hub", _ extra: String = "") -> Session {
        let at = ISO8601DateFormatter().string(from: Date(timeIntervalSince1970: 1_796_900_000 - minutesAgo * 60))
        let json = """
        {"machine_id":"\(machine)","session_id":"\(id)","title":"\(id)","cwd":"/p","status":"idle","state":"idle",
         "assistant":true,"updated_at":"\(at)"\(extra.isEmpty ? "" : "," + extra)}
        """
        do { return try JSON.decoder.decode(Session.self, from: Data(json.utf8)) } catch { fatalError("bad fixture: \(error)") }
    }

    private func recent(_ all: [Session], leaders: [String] = [], filed: Set<SessionKey> = []) -> AssistantSidebarGroups.Sections {
        AssistantSidebarGroups.sections(AssistantLists(all, group: "").open, leaders: leaders, main: nil, background: nil,
                                        filed: filed)
    }

    @Test func aSideChatIsInNoList() {
        let all = [chat("side", 1, #""origin":"aside","origin_ref":"trip""#), chat("trip", 2, #""origin":"user""#),
                   chat("old-side", 3, #""origin":"aside","archived":true"#), chat("old", 4, #""archived":true"#)]
        let lists = AssistantLists(all, group: "")
        #expect(lists.open.map(\.sessionID) == ["trip"])
        #expect(lists.archived.map(\.sessionID) == ["old"])
        // An Agent's session can carry any origin: only Persona's own side chats are meant.
        #expect(!chat("x", 1).isAsideChat)
    }

    @Test func aChatMovedToAgentsLeavesRecentAndStaysInAllChats() {
        let all = [chat("moved", 1, #""origin":"lark_agent","listed_in_agents":true"#), chat("lark", 2, #""origin":"lark_agent""#),
                   chat("moved-waiting", 3, #""state":"needs_you","listed_in_agents":true"#)]
        #expect(AssistantLists(all, group: "").open.map(\.sessionID) == ["moved", "lark", "moved-waiting"])
        let sections = recent(all)
        #expect(sections.recent.map(\.sessionID) == ["lark"] && sections.waiting.isEmpty)
        // A hub from before the move says nothing, and one that says something else never drops the chat.
        #expect(chat("a", 1).listedInAgents == nil && chat("a", 1, #""listed_in_agents":"yes""#).listedInAgents == nil)
    }

    @Test func aChatListedUnderAShownDirectionLeavesRecent() {
        let all = [chat("filed", 1), chat("plain", 2), chat("filed-waiting", 3, #""state":"needs_you""#)]
        let filed = AssistantSidebarGroups.filed(all, under: ["dir"], chats: [
            "dir": [FiledChat(machineID: "hub", sessionID: "filed"), FiledChat(machineID: "hub", sessionID: "filed-waiting")],
        ], assistantMachine: "hub")
        let sections = recent(all, filed: filed)
        #expect(sections.recent.map(\.sessionID) == ["plain"])
        #expect(sections.waiting.map(\.sessionID) == ["filed-waiting"], "what needs you never moves out of sight")
        // Not while its direction is not drawn.
        #expect(AssistantSidebarGroups.filed(all, under: ["other"], chats: ["dir": [FiledChat(machineID: "hub", sessionID: "filed")]],
                                             assistantMachine: "hub").isEmpty)
    }

    @Test func onlyTheSameChatIsMeant() {
        let moved = chat("a", 1, machine: "hub", #""execution_machine_id":"laptop""#)
        #expect(FiledChat(machineID: "laptop", sessionID: "a").names(moved, assistantMachine: "hub"))
        #expect(!FiledChat(machineID: "studio", sessionID: "a").names(moved, assistantMachine: "hub"), "another computer's session")
        let elsewhere = chat("a", 1, machine: "studio")
        #expect(FiledChat(machineID: "hub", sessionID: "a", assistant: true).names(elsewhere, assistantMachine: "hub"))
        #expect(!FiledChat(machineID: "hub", sessionID: "a").names(elsewhere, assistantMachine: "hub"))
    }

    /// The sidebar reads which chats are filed, not their states: a turn's step leaves the value equal (P5).
    @MainActor @Test func filedChatsChangeOnlyWithTheirMembers() throws {
        func tree(_ rows: String) throws -> DirectionTree {
            try JSON.decoder.decode(DirectionTree.self, from: Data(#"{"directions":[{"id":"dir","name":"D","tasks":[],"sessions":[\#(rows)]}]}"#.utf8))
        }
        let filings = DirectionFilings(env: DirectionFilings.Env(api: { nil }, reachable: { true }, networkUp: { true },
                                                                 toast: { _ in }, rereadTree: {}))
        _ = filings.takeFiled(try tree(#"{"machine_id":"hub","session_id":"a","state":"working","assistant":true}"#))
        #expect(filings.filedChats == ["dir": [FiledChat(machineID: "hub", sessionID: "a", assistant: true)]])
        nonisolated(unsafe) var changed = false
        withObservationTracking { _ = filings.filedChats } onChange: { changed = true }
        _ = filings.takeFiled(try tree(#"{"machine_id":"hub","session_id":"a","state":"needs_you","assistant":true}"#))
        #expect(!changed, "a new state is not a new member")
        _ = filings.takeFiled(try tree(""))
        #expect(changed && filings.filedChats.isEmpty)
        filings.forget()
        #expect(filings.filedChats.isEmpty)
    }
}
