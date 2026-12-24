import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The sidebar's order and groups of Persona chats, from the cases the web replays too
/// (`spec/fixtures/sidebar-chats/README.md`, `web/src/views/sidebar-chats.fixture.test.ts`).
struct SidebarChatsFixtureTests {
    private struct Root: Decodable {
        var schema_version: Int
        var cases: [Case]
    }
    private struct Case: Decodable {
        struct Input: Decodable {
            var assistant: APIClient.AssistantState
            var conversations: [Session]
            var running: [String]?
            var needs_you: [String]?
            var recent_limit: Int?
        }
        struct Expected: Decodable, Equatable {
            struct Group: Decodable, Equatable { var tag: String, color: String, chats: [String] }
            var directions: [String], pinned: [String], groups: [Group], waiting: [String], recent: [String]
        }
        var name: String
        var input: Input
        var expected: Expected
    }

    private static func cases() throws -> [Case] {
        let repo = URL(filePath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let root = try JSON.decoder.decode(Root.self, from: Data(contentsOf: repo.appending(path: "spec/fixtures/sidebar-chats/cases.json")))
        #expect(root.schema_version == 1)
        return root.cases
    }

    private func drawn(_ input: Case.Input) -> Case.Expected {
        let a = input.assistant
        let all = AssistantLists(input.conversations, group: "").open
        let orthogonal = a.conversationPinsOrthogonal, leaders = a.leaders ?? [], main = a.mainKey()
        let pinned = AssistantSidebarGroups.pinned(all, pinnedIDs: a.pinnedConversations.map(\.conversationId), leaders: leaders,
                                                   main: main, background: a.backgroundSupervisor, orthogonal: orthogonal)
        let excluded = orthogonal ? [] : leaders, pinnedIDs = pinned.map(\.sessionID)
        let withTasks = a.recentTaskChats == true, order = a.conversationOrder ?? []
        let listed = AssistantSidebarGroups.ordered(all, leaders: excluded, pinned: pinnedIDs, main: main,
                                                    background: a.backgroundSupervisor, withTasks: withTasks, order: order)
        let split = ConversationGroups.split(listed, into: a.sidebarGroups)
        let sections = AssistantSidebarGroups.sections(split.ungrouped, leaders: excluded, pinned: pinnedIDs, main: main,
                                                       background: a.backgroundSupervisor, withTasks: withTasks, order: order,
                                                       recentLimit: AssistantSidebarGroups.recentLimit(placement: input.recent_limit),
                                                       runningConversationHomes: Set(input.running ?? []),
                                                       needsYouConversationHomes: Set(input.needs_you ?? []))
        return Case.Expected(
            directions: AssistantSidebarGroups.directions(all, leaders: leaders, main: main).map(\.id), pinned: pinnedIDs,
            groups: split.sections.map { .init(tag: $0.group.tag, color: $0.group.color, chats: $0.sessions.map(\.sessionID)) },
            waiting: sections.waiting.map(\.sessionID), recent: sections.recent.map(\.sessionID))
    }

    @Test func everyCaseIsDrawnAsOnTheWeb() throws {
        let cases = try Self.cases()
        #expect(cases.count >= 25)
        for c in cases { #expect(drawn(c.input) == c.expected, "\(c.name)") }
    }

    // MARK: Reading

    private func state(_ fields: String) throws -> APIClient.AssistantState {
        try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(#"""
        {"machine_id":"hub","launcher":"claude","cwd":"/p","conversations":[]\#(fields)}
        """#.utf8))
    }

    /// A saved empty list is a choice; no list, a null one and a hub from before groups are not.
    @Test func aSavedListIsToldFromNone() throws {
        #expect(try state(#","conversation_groups":[],"conversation_tag_filters":["a"]"#).sidebarGroups.isEmpty)
        #expect(try state(#","conversation_groups":null,"conversation_tag_filters":["a"]"#).sidebarGroups.map(\.tag) == ["a"])
        let old = try state("")
        #expect(old.conversationGroups == nil && !old.conversationGroupsConditional && old.sidebarGroups.isEmpty)
    }

    /// Editing is offered only by a hub that is there now: a snapshot from the last run draws the groups and says no.
    @Test func aSnapshotKeepsTheGroupsAndNotTheirEditing() throws {
        let live = try state(#","conversation_groups":[{"tag":"a","color":"teal"}],"conversation_groups_conditional":true"#)
        #expect(live.conversationGroupsConditional)
        let kept = try JSON.decoder.decode(APIClient.AssistantState.self, from: JSON.encoder.encode(live.strippingLiveFields()))
        #expect(kept.sidebarGroups == [ConversationGroup(tag: "a", color: "teal")] && !kept.conversationGroupsConditional)
    }

    /// A color this app does not know is kept as the hub said it: an edit is checked against the exact list.
    @Test func anUnknownColorIsKept() throws {
        #expect(try state(#","conversation_groups":[{"tag":"a","color":"mauve"}]"#).sidebarGroups.first?.color == "mauve")
    }

    @Test func newColorsGoRoundAndGrayComesLast() {
        var groups: [ConversationGroup] = []
        for i in 0..<9 { groups.append(ConversationGroup(tag: "\(i)", color: ConversationGroups.nextColor(groups))) }
        #expect(groups.map(\.color) == ["blue", "green", "amber", "orange", "pink", "purple", "teal", "gray", "blue"])
    }

    /// Tags ride the session rows the hub pushes; none is no field, and an odd one never drops the chat.
    @Test func aRowCarriesItsTags() throws {
        func tags(_ field: String) throws -> [String]? {
            try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m","session_id":"s"\#(field)}"#.utf8)).tags
        }
        #expect(try tags(#","tags":["旅行","家庭"]"#) == ["旅行", "家庭"])
        #expect(try tags("") == nil && tags(#","tags":"x""#) == nil)
    }
}
