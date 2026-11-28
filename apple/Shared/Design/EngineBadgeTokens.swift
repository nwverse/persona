import SwiftUI

/// Color and proportional layout tokens for `CodingAgentAvatar` and `HostingEngineBadge`
/// (docs/design/DESIGN_SYSTEM.md "Chips, badges, avatars, marks").
/// Every badge fill is paired with its high-contrast glyph token (>= 4.5:1 contrast in light and dark schemes),
/// matching `web/src/ui/engines/*.svg` and the web `--engine-*` palette.
nonisolated enum EngineBadgeTokens {
    static let orca = Color(light: 0x135EE0, dark: 0x1D65E6)
    static let herdr = Color(light: 0x26292E, dark: 0x30343A)
    static let herdrGlyph = Color(light: 0xF4F1E9, dark: 0xF4F1E9)
    static let herdrCore = Color(light: 0xF4F1E9, dark: 0xF4F1E9)
    static let herdrCoreGlyph = Color(light: 0x2C3035, dark: 0x2C3035)
    static let herdrCoreBorder = Color(light: 0xC9C6BD, dark: 0x8F8C84)
    static let paseo = Color(light: 0x0F766E, dark: 0x0E7C71)
    static let t3code = Color(light: 0x111214, dark: 0x1D1F24)
    static let cindy = Color(light: 0xBE185D, dark: 0xDB2777)
    static let tern = Color(light: 0x0369A1, dark: 0x0373B0)
    static let rex = Color(light: 0xB45309, dark: 0xB8560A)
    static let botmux = Color(light: 0x0E7490, dark: 0x0D83A1)
    static let custom = Color(light: 0x52525B, dark: 0x63636E)

    /// Share of the circular avatar occupied by the centered model/vendor brand mark.
    static let markRatio: CGFloat = 0.56
    /// Share of the circular avatar occupied by the bottom-trailing hosting engine badge.
    static let badgeRatio: CGFloat = 0.42
    /// Minimum point diameter for the hosting engine badge before Dynamic Type scaling.
    static let badgeMinSide: CGFloat = 12
    /// Maximum point diameter for the hosting engine badge before Dynamic Type scaling.
    static let badgeMaxSide: CGFloat = 20
    /// Share of the hosting engine badge occupied by inset geometric vector glyphs.
    static let glyphRatio: CGFloat = 0.62
    /// Outward corner overhang for the bottom-trailing engine badge (kept clear of the top-trailing status dot).
    static let cornerOffset: CGFloat = 2
    /// Stroke scale for geometric vector paths inside the badge (fraction of glyph box).
    static let strokeFactor: CGFloat = 0.125
}
