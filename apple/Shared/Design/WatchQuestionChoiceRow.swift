import SwiftUI

/// Compact recommendation pill beside a watch question choice (localized via `watch.recommended`), shared by interactive
/// watch buttons and read-only watch choice rows so `terminal_only` cards preserve the recommendation mark (#42000).
/// Lives in `Shared/Design` like `WatchRowLabelStyle` so `PersonaTests` can render and verify it directly.
struct WatchRecommendedTag: View {
    var body: some View {
        Text(LocalizedStringResource(
            "watch.recommended",
            defaultValue: "Pick",
            comment: "Tag on the recommended answer, beside it on one watch button: as short as possible"
        ))
        .font(.caption2.weight(.semibold))
        .foregroundStyle(Theme.ai)
        .padding(Theme.Watch.recommendedTagPadding)
        .background(Theme.aiTint, in: .capsule)
        .fixedSize()
        .accessibilityIdentifier("watch.recommended-tag")
    }
}

/// One non-interactive choice row of a read-only question on Apple Watch (#41220, #42000): strips `(Recommended)`
/// through `QuestionOption.display` and renders `WatchRecommendedTag` beside the choice label when recommended.
struct WatchReadOnlyChoiceRow: View {
    var choice: ReadQuestions.Choice

    var body: some View {
        let (label, recommended) = QuestionOption.display(choice.label)
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                Text(verbatim: "• \(label)")
                    .font(.footnote)
                    .fixedSize(horizontal: false, vertical: true)
                if recommended {
                    WatchRecommendedTag()
                }
            }
            if let desc = choice.description, !desc.isEmpty {
                Text(desc)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }
}
