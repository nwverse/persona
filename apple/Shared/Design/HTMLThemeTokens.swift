import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

/// User-configurable visual density preference for assistant smart UI cards (`visual_answers_density`).
nonisolated enum VisualAnswersDensity: String, CaseIterable, Codable, Hashable, Sendable {
    /// Default: show interactive native cards and visualizations as appropriate.
    case auto
    /// Compact: collapse complex visuals behind a concise headline + expand trigger.
    case compact
    /// Text-only: render plain-text `fallback` summaries instead of rich cards.
    case textOnly = "text_only"

    static func parse(_ raw: String?) -> VisualAnswersDensity {
        guard let raw, !raw.isEmpty else { return .auto }
        return VisualAnswersDensity(rawValue: raw) ?? .auto
    }
}

/// Resolved semantic `--p-*` CSS design tokens exported from the active `StyleSpec` (`AppStyle`, `ThemeColor`,
/// `PersonaPalette`, and `ExtensionThemePalette`) for sandboxed HTML / MCP App cards.
nonisolated struct HTMLThemeTokens: Equatable, Hashable, Sendable {
    var dark: Bool
    var styleID: String
    var extensionThemeID: String?
    var variables: [String: String]

    /// All 25 canonical `--p-*` semantic variables from the Intelligent Chat UI specification.
    static let allVariableNames: [String] = [
        "--p-page", "--p-canvas", "--p-surface", "--p-inset", "--p-hover",
        "--p-ink", "--p-ink-2", "--p-ink-3", "--p-border", "--p-border-strong",
        "--p-accent", "--p-accent-ink", "--p-accent-tint",
        "--p-green", "--p-green-tint",
        "--p-orange", "--p-orange-tint",
        "--p-red", "--p-red-tint",
        "--p-ai", "--p-ai-tint",
        "--p-font-sans", "--p-font-mono", "--p-radius-card", "--p-radius-control",
    ]

    /// Exports the active `StyleSpec.current` resolved for `colorScheme`.
    static func current(for colorScheme: ColorScheme) -> HTMLThemeTokens {
        resolve(
            spec: StyleSpec.current,
            styleID: AppStyle.current.rawValue,
            extensionTheme: StyleSpec.current.extensionRoles ?? ExtensionThemePalette.current,
            dark: colorScheme == .dark
        )
    }

    /// Exports an explicit `(style, color, persona, extensionTheme)` combination resolved for light or dark mode.
    static func resolve(
        style: AppStyle,
        color: ThemeColor = .style,
        persona: PersonaPalette? = nil,
        extensionTheme: ExtensionThemePalette? = nil,
        dark: Bool
    ) -> HTMLThemeTokens {
        let colorSpec: ColorSpec
        if let extensionTheme, color == .extensionTheme {
            colorSpec = ColorSpec(extensionTheme: extensionTheme, over: style.component.colors)
        } else {
            colorSpec = color.colors(style: style, persona: persona)
        }
        let spec = StyleSpec(style.component, colorSpec, personaPrimary: persona?.primary?.color)
        return resolve(spec: spec, styleID: style.rawValue, extensionTheme: extensionTheme ?? spec.extensionRoles, dark: dark)
    }

    /// Exports a `StyleSpec` into all 25 `--p-*` semantic CSS variables.
    static func resolve(
        spec: StyleSpec,
        styleID: String,
        extensionTheme: ExtensionThemePalette?,
        dark: Bool
    ) -> HTMLThemeTokens {
        let page = cssColor(spec.page, dark: dark)
        let surface = cssColor(spec.card, dark: dark)
        let inset = cssColor(Theme.Fill.well, dark: dark)
        let hover = cssColor(Theme.Fill.chip, dark: dark)

        let ink = dark ? "#F2F2F7" : "#1C1C1E"
        let ink2 = dark ? "#AEAEB2" : "#636366"
        let ink3 = dark ? "#8E8E93" : "#8E8E93"

        let border = cssColor(spec.cardStroke, dark: dark)
        let borderStrong = dark ? "rgba(255,255,255,0.22)" : "rgba(0,0,0,0.18)"

        let accentColor = extensionTheme?.accent.color ?? spec.accent
        let positiveColor = extensionTheme?.positive?.color ?? spec.extensionColors?.positive ?? Theme.Role.positiveColor
        let cautionColor = extensionTheme?.caution?.color ?? spec.extensionColors?.caution ?? Theme.Role.cautionColor
        let dangerColor = extensionTheme?.danger?.color ?? spec.extensionColors?.danger ?? Theme.Role.dangerColor
        let aiColor = extensionTheme?.ai?.color ?? spec.extensionColors?.ai ?? Theme.Role.aiColor

        let accent = cssColor(accentColor, dark: dark)
        let accentInk = "#FFFFFF"
        let accentTint = cssTint(accentColor, dark: dark)
        let green = cssColor(positiveColor, dark: dark)
        let greenTint = cssTint(positiveColor, dark: dark)
        let orange = cssColor(cautionColor, dark: dark)
        let orangeTint = cssTint(cautionColor, dark: dark)
        let red = cssColor(dangerColor, dark: dark)
        let redTint = cssTint(dangerColor, dark: dark)
        let ai = cssColor(aiColor, dark: dark)
        let aiTint = cssTint(aiColor, dark: dark)

        let fontSans = spec.fontDesign == .rounded
            ? "ui-rounded, -apple-system, BlinkMacSystemFont, system-ui, sans-serif"
            : "-apple-system, BlinkMacSystemFont, system-ui, sans-serif"
        let fontMono = "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace"

        let vars: [String: String] = [
            "--p-page": page,
            "--p-canvas": page,
            "--p-surface": surface,
            "--p-inset": inset,
            "--p-hover": hover,
            "--p-ink": ink,
            "--p-ink-2": ink2,
            "--p-ink-3": ink3,
            "--p-border": border,
            "--p-border-strong": borderStrong,
            "--p-accent": accent,
            "--p-accent-ink": accentInk,
            "--p-accent-tint": accentTint,
            "--p-green": green,
            "--p-green-tint": greenTint,
            "--p-orange": orange,
            "--p-orange-tint": orangeTint,
            "--p-red": red,
            "--p-red-tint": redTint,
            "--p-ai": ai,
            "--p-ai-tint": aiTint,
            "--p-font-sans": fontSans,
            "--p-font-mono": fontMono,
            "--p-radius-card": "\(Int(Theme.Radius.card))px",
            "--p-radius-control": "\(Int(Theme.Radius.control))px",
        ]

        return HTMLThemeTokens(dark: dark, styleID: styleID, extensionThemeID: extensionTheme?.id, variables: vars)
    }

    /// Deterministic CSS `:root` declarations sorted by canonical variable order.
    var cssDeclarations: String {
        let scheme = dark ? "dark" : "light"
        let entries = Self.allVariableNames.compactMap { name -> String? in
            guard let val = variables[name] else { return nil }
            return "\(name):\(val)"
        }
        return "color-scheme:\(scheme);" + entries.joined(separator: ";")
    }

    /// Inline `<style>` text injected before card styles so card CSS can reference every `--p-*` variable.
    var rootStyleCSS: String {
        ":root{\(cssDeclarations)}html,body{height:auto}body{margin:0;background:transparent;color:var(--p-ink);font:-apple-system-body;font-family:var(--p-font-sans)}"
    }

    /// JavaScript snippet that live-syncs `--p-*` CSS variables inside a running WKWebView without reloading it.
    var liveSyncScript: String {
        let jsonData = (try? JSONSerialization.data(withJSONObject: variables, options: [.sortedKeys])) ?? Data("{}".utf8)
        let varsJSON = String(data: jsonData, encoding: .utf8) ?? "{}"
        let scheme = dark ? "dark" : "light"
        let escapedStyle = styleID.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
        return """
        (() => {
          const root = document.documentElement;
          if (!root) return;
          const vars = \(varsJSON);
          root.style.colorScheme = "\(scheme)";
          root.dataset.personaTheme = "\(scheme)";
          root.dataset.personaStyle = "\(escapedStyle)";
          for (const [k, v] of Object.entries(vars)) { root.style.setProperty(k, v); }
          if (typeof window.__personaNotifyHostContext === "function") {
            window.__personaNotifyHostContext({ theme: "\(scheme)", style: "\(escapedStyle)", variables: vars });
          }
        })();
        """
    }

    // MARK: - Color conversion helpers

    static func cssColor(_ color: Color, dark: Bool) -> String {
        let rgba = resolvedRGBA(color, dark: dark)
        if rgba.a >= 0.995 {
            return hexString(r: rgba.r, g: rgba.g, b: rgba.b)
        }
        let r = Int((rgba.r * 255).rounded())
        let g = Int((rgba.g * 255).rounded())
        let b = Int((rgba.b * 255).rounded())
        let a = String(format: "%.3f", rgba.a)
        return "rgba(\(r),\(g),\(b),\(a))"
    }

    static func cssTint(_ color: Color, dark: Bool, alpha: Double = 0.14) -> String {
        let rgba = resolvedRGBA(color, dark: dark)
        let r = Int((rgba.r * 255).rounded())
        let g = Int((rgba.g * 255).rounded())
        let b = Int((rgba.b * 255).rounded())
        let effectiveAlpha = dark ? min(1, alpha * 1.35) : alpha
        return String(format: "rgba(%d,%d,%d,%.3f)", r, g, b, effectiveAlpha)
    }

    private static func hexString(r: Double, g: Double, b: Double) -> String {
        let ri = max(0, min(255, Int((r * 255).rounded())))
        let gi = max(0, min(255, Int((g * 255).rounded())))
        let bi = max(0, min(255, Int((b * 255).rounded())))
        return String(format: "#%02X%02X%02X", ri, gi, bi)
    }

    private static func resolvedRGBA(_ color: Color, dark: Bool) -> (r: Double, g: Double, b: Double, a: Double) {
        #if canImport(UIKit) && !os(watchOS)
        let traits = UITraitCollection(userInterfaceStyle: dark ? .dark : .light)
        let uiColor = UIColor(color).resolvedColor(with: traits)
        var r: CGFloat = 0
        var g: CGFloat = 0
        var b: CGFloat = 0
        var a: CGFloat = 1
        if uiColor.getRed(&r, green: &g, blue: &b, alpha: &a) {
            return (Double(r), Double(g), Double(b), Double(a))
        }
        var white: CGFloat = 0
        if uiColor.getWhite(&white, alpha: &a) {
            return (Double(white), Double(white), Double(white), Double(a))
        }
        if let srgb = CGColorSpace(name: CGColorSpace.sRGB),
           let converted = uiColor.cgColor.converted(to: srgb, intent: .defaultIntent, options: nil),
           let components = converted.components, components.count >= 3 {
            let alpha = components.count >= 4 ? Double(components[3]) : Double(converted.alpha)
            return (Double(components[0]), Double(components[1]), Double(components[2]), alpha)
        }
        #endif
        return dark ? (0.11, 0.11, 0.12, 1.0) : (1.0, 1.0, 1.0, 1.0)
    }
}
