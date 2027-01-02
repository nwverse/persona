import PersonaChat
import PersonaDesign

/// The host resolves the copy and knows whether the command still needs a task.
public nonisolated struct LoopDraftPresentation: Equatable, Sendable {
    public let text: String
    public let isMuted: Bool

    public init(text: String, missingTask: Bool) {
        self.text = text
        self.isMuted = missingTask
    }
}

#if canImport(SwiftUI)
import SwiftUI

/// A read-only hint above the composer, independent of the single-slot banner priority.
@MainActor
public struct LoopDraftNote<Icon: View>: View {
    private let hint: LoopDraftPresentation
    private let icon: Icon
    private let tint: Color
    private let font: Font
    private let spacing: CGFloat
    private let horizontalPadding: CGFloat

    public init(hint: LoopDraftPresentation, icon: Icon, tint: Color, font: Font,
                spacing: CGFloat, horizontalPadding: CGFloat) {
        self.hint = hint
        self.icon = icon
        self.tint = tint
        self.font = font
        self.spacing = spacing
        self.horizontalPadding = horizontalPadding
    }

    public var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: spacing) {
            icon.foregroundStyle(hint.isMuted ? AnyShapeStyle(.tertiary) : AnyShapeStyle(tint))
            Text(hint.text).font(font)
                .foregroundStyle(hint.isMuted ? AnyShapeStyle(.tertiary) : AnyShapeStyle(.secondary))
                .lineLimit(2)
            Spacer(minLength: 0)
        }
        .padding(.horizontal, horizontalPadding)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("chat.loopHint")
    }
}
#endif
