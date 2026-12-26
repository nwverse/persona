import SwiftUI

/// Small "Bot" mark on a bot's session row on Apple Watch (#42034): uses the Bots icon (`Theme.Icon.personalAgents`)
/// and localized "Bot" wording, spoken by VoiceOver. Lives in `Shared/Design` so `PersonaTests` can render and verify
/// it directly alongside `WatchRecommendedTag`.
struct WatchBotBadge: View {
    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            Theme.Icon.image(Theme.Icon.personalAgents)
                .accessibilityHidden(true)
            Text(String(localized: "Bot")).lineLimit(1)
        }
        .font(.caption2.weight(.semibold))
        .foregroundStyle(.secondary)
        .padding(Theme.Watch.recommendedTagPadding)
        .background(Theme.Fill.chip, in: .capsule)
        .fixedSize()
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(String(localized: "Bot"))
        .accessibilityIdentifier("watch.bot-tag")
    }
}
