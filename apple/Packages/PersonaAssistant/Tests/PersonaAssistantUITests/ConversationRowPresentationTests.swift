import PersonaAssistant
import PersonaAssistantUI
import Testing

nonisolated struct ConversationRowPresentationTests {
    @Test func onlyVisibleWordsTakeSpace() {
        let title = " 0102 | chat | A | B "
        func row(_ source: String?, _ state: String?) -> ConversationRowPresentation {
            ConversationRowPresentation(title: title, sourceName: source, stateText: state)
        }
        #expect(row(nil, nil).detail == nil)
        #expect(row(nil, "").detail == nil)
        #expect(row("Inbox", nil).detail == "Inbox")
        #expect(row(nil, "Yesterday").detail == "Yesterday")
        #expect(row("Inbox", "Unread").detail == "Inbox · Unread")
        #expect(row("Inbox", "Unread").title == title)
    }

    @Test func identicalLabelsKeepDistinctPlacesAcrossAFilteredMove() throws {
        let label = ConversationRowPresentation(title: "Notes", sourceName: nil, stateText: nil)
        let rows = ["new", "a", "b"].map { (id: $0, label: label) }
        let saved = ["b", "offline", "a"]
        let ordered = ConversationOrder.sorted(rows, by: saved, id: \.id)
        #expect(ordered.map(\.id) == ["b", "a", "new"])
        let moved = try #require(ConversationOrder.afterStep(
            ordered.map(\.id), shown: ["b", "new"], saved: saved, id: "new", by: -1
        ))
        #expect(moved == ["new", "b", "a", "offline"])
        #expect(ConversationOrder.sorted(rows, by: moved, id: \.id).map(\.id) == ["new", "b", "a"])
        #expect(ConversationOrder.sorted(rows, by: [], id: \.id).map(\.id) == rows.map(\.id))
    }
}
