import SwiftUI

extension PersonalAgentSession {
    /// Hub-relative avatar URL (the hub rasterizes SVGs to PNG); the version keys LarkMedia's memory and disk cache.
    var avatarPath: String? {
        guard hasAvatar == true else { return nil }
        return APIClient.agentPath(id) + "/avatar?v=" + (avatarVersion ?? "")
    }
}

/// A personal agent's avatar loaded with the hub's bearer auth through LarkMedia, else its provider's mark, else the
/// title's first letter. An Orca bot's letter stands on the assistants' disc, in a hue of its own that is the same on every
/// client (`Theme.Hue.avatarIndex`), with the mark of the agent it runs in the corner.
struct PersonalAgentAvatar: View {
    let session: PersonalAgentSession
    var size: CGFloat = 32
    /// What it sits on: a bot's letter and the ring around its agent's mark take this color.
    var surface: Color = Theme.card
    /// Draw what is left of its allowance as a ring around it (`PersonalAgentChargeRing`), when the source says.
    var showsCharge = false
    @State private var image: UIImage?

    var body: some View {
        let hue: Color? = session.bot == nil ? nil : Theme.Hue.avatars[Theme.Hue.avatarIndex(session.id)]
        ZStack {
            Circle().fill(hue ?? Color.secondary.opacity(0.15))
            if let image {
                Image(uiImage: image).resizable().scaledToFill()
            } else if let brand = PersonalAgentArrange.providerBrand(session.provider) {
                // No avatar of its own: its product's mark (Gemini for gemini_app, #31778), as the web's account heading.
                BrandMark(brand, side: size * 0.55).foregroundStyle(.secondary)
            } else {
                Text(initial).font(.system(size: size * 0.45, weight: hue == nil ? .medium : .semibold))
                    .foregroundStyle(hue == nil ? AnyShapeStyle(.secondary) : AnyShapeStyle(surface))
            }
        }
        .frame(width: size, height: size)
        .clipShape(Circle())
        .modifier(PersonalAgentChargeRing(charge: showsCharge ? session.charge : nil, size: size))
        .overlay(alignment: .bottomTrailing) {
            if let kind = session.bot?.kind { PersonalAgentBotMark(kind: kind, size: size, ring: surface) }
        }
        .accessibilityHidden(true)
        .task(id: session.avatarPath) {
            guard let path = session.avatarPath else { image = nil; return }
            if let hit = LarkMedia.shared.cached(path) { image = hit; return }
            image = await LarkMedia.shared.image(path, maxPixel: 256)
        }
    }

    private var initial: String {
        let t = session.title.trimmingCharacters(in: .whitespacesAndNewlines)
        return t.first.map { String($0).uppercased() } ?? "?"
    }
}

/// The agent a bot runs, where a coding Agent's avatar has its engine's mark and as large as that (`CodingAgentAvatar`),
/// ringed in the color the avatar sits on.
private struct PersonalAgentBotMark: View {
    let kind: AgentKind
    /// The avatar's.
    let size: CGFloat
    let ring: Color

    var body: some View {
        let offset = CodingAgentAvatar.badgeOffset(for: size)
        AgentMark(kind: kind, side: CodingAgentAvatar.badgeSide(for: size) - Theme.Size.lineMedium * 2)
            .dynamicTypeSize(.large) // the avatar stays its size with larger text, so its mark does too
            .padding(Theme.Size.lineMedium)
            .background(ring, in: .circle)
            .offset(x: offset, y: offset)
    }
}
