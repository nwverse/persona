import SwiftUI

extension Theme {
    /// Shared geometry for the iPhone reading layout. The two fields have the same resting baseline.
    nonisolated enum PhoneChats {
        static let inset = Space.l + Space.xs
        static let historyLead = Size.box50
        static let historyTravel: CGFloat = 0.68
        static let tabHeight = Size.searchBand
        static let tabWidth = Size.box72 + Space.xl
        static let cardHeight = Size.box120 + Space.s
        static let liftHeight = Space.xl
        static let snapDistance = Size.tapTarget
        static let cardShade = Color.primary.opacity(0.065)
        static let liftShade = Color.black.opacity(0.2)
        static let hold: TimeInterval = 0.4
        static let editHold: TimeInterval = 0.18
    }
}

/// A two-stroke history mark, also used at the top of More and the preview in Settings.
struct HistoryMark: View {
    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            Capsule().fill(Theme.primaryText).frame(width: Theme.Size.iconXS, height: Theme.Size.rule)
            Capsule().fill(Theme.primaryText).frame(width: Theme.Size.markXS, height: Theme.Size.rule)
        }
        .accessibilityHidden(true)
    }
}

#if os(iOS)
struct PhoneBarEditActions: View {
    var disabled: Bool
    var onCancel: () -> Void
    var onConfirm: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Button(action: onCancel) {
                Text("Cancel").font(Theme.Font.bodyStrong).tapTargetHeight().frame(minWidth: Theme.Size.tapTarget)
            }
            .buttonStyle(.plain).foregroundStyle(.secondary)
            .accessibilityIdentifier("phone-bar-cancel")
            Spacer(minLength: Theme.Space.s)
            Button(action: onConfirm) {
                Text("Done").font(Theme.Font.bodyStrong).padding(.horizontal, Theme.Space.m).tapTargetHeight()
            }
            .buttonStyle(.plain)
            .foregroundStyle(Color.white).background(Theme.accent, in: Capsule())
            .disabled(disabled).accessibilityIdentifier("phone-bar-done")
        }
    }
}

struct PhoneTileFace: View {
    let card: MorePage.Card
    var adding: Bool
    @Environment(\.colorScheme) private var scheme
    @Environment(\.accessibilityReduceTransparency) private var solid

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Theme.Radius.panel, style: .continuous)
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .top, spacing: Theme.Space.xs) {
                Text(card.title).font(Theme.Font.bodyStrong).foregroundStyle(.primary)
                    .lineLimit(1).minimumScaleFactor(0.8)
                Spacer(minLength: Theme.Space.xs)
                if adding {
                    ThemedIcon(Theme.Icon.add).font(Theme.Font.captionStrong).foregroundStyle(Theme.accent)
                        .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                        .background(Theme.accentTint, in: Circle())
                } else if card.needs && card.count > 0 {
                    TabBarCount(count: card.count)
                }
            }
            Spacer(minLength: Theme.Space.l)
            IconTile(card.symbol, tint: card.color)
        }
        .padding(Theme.Space.l)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .scaledFrame(minHeight: Theme.PhoneChats.cardHeight)
        .background(scheme == .dark ? Theme.card : Theme.pageBackground, in: shape)
        .overlay { shape.strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline) }
        .shadow(color: solid || scheme == .dark ? .clear : Theme.PhoneChats.cardShade,
                radius: Theme.Space.m, y: Theme.Space.xs)
        .contentShape(shape)
    }
}

struct PhoneTabFace: View {
    let card: MorePage.Card
    let bar: PhoneBarEditor
    let selected: Bool

    var body: some View {
        VStack(spacing: Theme.Space.xxs) {
            ThemedIcon(card.symbol).font(Theme.Font.heading)
                .symbolVariant(selected ? .fill : .none)
                .frame(height: Theme.Size.icon)
                .overlay(alignment: .topTrailing) {
                    if bar.editing {
                        if bar.lift == nil && bar.canMove(card) {
                            ThemedIcon(Theme.Icon.partlyChecked).font(Theme.Font.captionStrong)
                                .foregroundStyle(.secondary).tabBarBadgeSpot()
                        }
                    } else if card.needs && card.count > 0 {
                        TabBarCount(count: card.count).tabBarBadgeSpot()
                    } else if card.id == "more" && bar.waiting {
                        ThemedIcon(Theme.Icon.needsYou).font(Theme.Font.label).foregroundStyle(Theme.accent).tabBarBadgeSpot()
                    }
                }
            Text(card.title).font(selected ? Theme.Font.labelStrong : Theme.Font.label)
                .lineLimit(1).minimumScaleFactor(0.8)
        }
        .foregroundStyle(selected ? Color.primary : Color.secondary)
        .dynamicTypeSize(...DynamicTypeSize.large)
        .frame(minWidth: Theme.Size.tapTarget, maxWidth: Theme.Size.box72, minHeight: Theme.PhoneChats.tabHeight)
        .background(selected ? Theme.Fill.well : .clear, in: Capsule())
        .frame(maxWidth: .infinity)
        .contentShape(.rect)
        .accessibilityShowsLargeContentViewer()
    }
}
#endif

struct PhoneHistoryGlass: View {
    @Environment(\.accessibilityReduceTransparency) private var solid

    var body: some View {
        if solid {
            Theme.pageBackground
        } else {
            Rectangle().fill(.thinMaterial).overlay(Theme.pageBackground.opacity(0.36))
        }
    }
}
