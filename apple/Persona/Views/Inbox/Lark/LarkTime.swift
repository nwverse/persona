import SwiftUI
import PersonaWire

/// A small tag after a chat's name: External, Bot, Public, Meeting…
struct LarkNameTag: View {
    var text: String

    var body: some View {
        let hue: Color = switch text {
        case String(localized: "Bot"), "AI": LarkColor.hue("orange")
        case String(localized: "Public"): LarkColor.hue("green")
        default: LarkColor.blue
        }
        Text(text)
            .font(Theme.Font.labelMedium)
            .foregroundStyle(hue)
            .lineLimit(1)
            .padding(.horizontal, Theme.Space.xs)
            .padding(.vertical, 1.5)
            .background(hue.opacity(0.13), in: .rect(cornerRadius: 4, style: .continuous))
            .fixedSize()
    }
}

/// Feishu's time tiers, for the time separators inside a chat (`LarkChatLayout.dayLabel`). A list's times say when
/// something happened through `WhenText` instead (`docs/design/DESIGN_SYSTEM.md` "5.8 Times", #25677).
nonisolated enum LarkTime {
    /// How far back a time is, as Feishu tiers it: the chat's separators word each tier their own way.
    enum Tier: Equatable { case today, yesterday, thisWeek, thisYear, older }

    /// Today, yesterday, two to six days back (a weekday), earlier this year, or before that. Days are calendar
    /// days in `calendar`'s time zone; a time after today counts as this year or older.
    static func tier(of d: Date, now: Date = AppClock.now, calendar cal: Calendar = .current) -> Tier {
        let days = cal.dateComponents([.day], from: cal.startOfDay(for: d), to: cal.startOfDay(for: now)).day ?? 0
        switch days {
        case 0: return .today
        case 1: return .yesterday
        case 2...6: return .thisWeek
        default: return cal.component(.year, from: d) == cal.component(.year, from: now) ? .thisYear : .older
        }
    }
}
