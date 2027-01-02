import PersonaAssistant
import PersonaDesign

/// The visible words of one All Chats row. Neither the title nor the position identifies the row.
public nonisolated struct ConversationRowPresentation: Equatable, Sendable {
    public let title: String
    public let detail: String?

    public init(title: String, sourceName: String?, stateText: String?) {
        self.title = title
        let detail = [sourceName, stateText].compactMap { $0 }.joined(separator: " · ")
        self.detail = detail.isEmpty ? nil : detail
    }
}

#if canImport(SwiftUI)
import SwiftUI

/// The label inside the movable row, not a second control. Build the host's styled title and marks
/// once without retaining their builders or the conversation that supplied them.
@MainActor
public struct ConversationRowLabel<SourceMark: View, StateMark: View>: View {
    private let title: Text
    private let detail: String?
    private let titleFont: Font
    private let detailFont: Font
    private let rowSpacing: CGFloat
    private let lineSpacing: CGFloat
    private let markSpacing: CGFloat
    private let sourceMark: SourceMark
    private let stateMark: StateMark

    public init(
        _ presentation: ConversationRowPresentation,
        titleFont: Font, detailFont: Font,
        rowSpacing: CGFloat, lineSpacing: CGFloat, markSpacing: CGFloat,
        title: @MainActor (String) -> Text,
        @ViewBuilder sourceMark: @MainActor () -> SourceMark,
        @ViewBuilder stateMark: @MainActor () -> StateMark
    ) {
        self.title = title(presentation.title)
        self.detail = presentation.detail
        self.titleFont = titleFont
        self.detailFont = detailFont
        self.rowSpacing = rowSpacing
        self.lineSpacing = lineSpacing
        self.markSpacing = markSpacing
        self.sourceMark = sourceMark()
        self.stateMark = stateMark()
    }

    public var body: some View {
        HStack(spacing: rowSpacing) {
            VStack(alignment: .leading, spacing: lineSpacing) {
                HStack(spacing: markSpacing) {
                    title.font(titleFont).foregroundStyle(Color.primary).lineLimit(1)
                    sourceMark
                }
                if let detail { subtitle(detail) }
            }
            Spacer(minLength: markSpacing)
            stateMark
        }
    }

    private func subtitle(_ detail: String) -> some View {
        Text(detail).font(detailFont).foregroundStyle(.secondary).lineLimit(1)
    }
}
#endif
