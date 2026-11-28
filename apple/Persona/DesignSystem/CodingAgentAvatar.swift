import SwiftUI

/// Primary contact identity for a coding Agent: resolves a model or Agent vendor brand mark (`Theme.Brand`)
/// and falls back gracefully to a single uppercase monogram letter when neither the harness nor model is known.
/// Pure data, testable without SwiftUI rendering and aligned with Web's `resolveCodingAgentAvatar`.
nonisolated struct CodingAgentIdentity: Equatable, Sendable {
    var brand: String?
    var name: String
    var letter: String
    var model: String?

    /// Product-branded harnesses whose own mark stays primary even when running another vendor's model.
    private static let productHarnesses: Set<String> = [
        Theme.Brand.agy,
        Theme.Brand.cursor,
        Theme.Brand.pi,
        Theme.Brand.trae,
        Theme.Brand.opencode,
        Theme.Brand.copilot,
        Theme.Brand.gemini,
        Theme.Brand.grok,
        Theme.Brand.kimi,
        Theme.Brand.dsh,
    ]

    init(brand: String?, name: String, model: String? = nil) {
        self.brand = brand
        self.name = name
        self.letter = Self.firstLetter(of: name)
        self.model = model
    }

    init(_ session: Session) {
        let kind = AgentKind(session)
        let rawAgent = (session.agent ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let trimmedModel = session.model?.trimmingCharacters(in: .whitespacesAndNewlines)
        let modelValue = trimmedModel?.isEmpty == false ? trimmedModel : nil
        self.model = modelValue

        if let brand = kind.brand, Self.productHarnesses.contains(brand) {
            let displayName = Self.preferredProductName(brand: brand, rawName: kind.name, explicitHint: session.agentLabelHint)
            self.brand = brand
            self.name = displayName
            self.letter = Self.firstLetter(of: displayName)
            return
        }

        if let vendor = Self.modelVendor(named: modelValue) {
            let sameVendor = kind.brand == vendor.brand
            let displayName = sameVendor ? kind.name : vendor.name
            self.brand = vendor.brand
            self.name = displayName
            self.letter = Self.firstLetter(of: displayName)
            return
        }

        if let brand = kind.brand,
            rawAgent != MachineEngine.paseo.rawValue
                || AgentKind.brand(named: session.launcher) != nil
                || AgentKind.brand(named: session.agentLabelHint) != nil {
            self.brand = brand
            self.name = kind.name
            self.letter = Self.firstLetter(of: kind.name)
            return
        }

        let fallbackName = kind.name.trimmingCharacters(in: .whitespacesAndNewlines)
        let letterSource = !fallbackName.isEmpty ? fallbackName
            : (session.launcher?.trimmingCharacters(in: .whitespacesAndNewlines) ?? modelValue ?? "?")
        self.brand = nil
        self.name = fallbackName.isEmpty ? "Agent" : fallbackName
        self.letter = Self.firstLetter(of: letterSource)
    }

    /// Maps a model ID (including vendor-prefixed gateway IDs like `google-antigravity/gemini-4-argon:high`
    /// or `anthropic/claude-sonnet-4-6[1m]`) to a bundled vendor mark when available.
    static func modelVendor(named model: String?) -> (brand: String, name: String)? {
        guard let raw = model?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(), !raw.isEmpty else {
            return nil
        }
        let withoutContext: String
        if let bracket = raw.firstIndex(of: "["), raw.hasSuffix("]") {
            withoutContext = String(raw[..<bracket])
        } else {
            withoutContext = raw
        }
        let parts = withoutContext.split(separator: "/").map(String.init)
        let last = parts.last ?? withoutContext
        let stem = String(last.split(separator: ":", maxSplits: 1).first ?? Substring(last))
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let prefix = parts.count > 1 ? parts.dropLast().joined(separator: "/") : ""

        if stem.hasPrefix("claude") || prefix.contains("anthropic") {
            return (Theme.Brand.claude, "Claude")
        }
        if stem.hasPrefix("gpt") || stem.hasPrefix("chatgpt") || stem.hasPrefix("codex")
            || Self.isOpenAIReasoningModel(stem) || prefix.contains("openai") {
            return (Theme.Brand.openAI, "OpenAI")
        }
        if stem.hasPrefix("gemini") || prefix.contains("gemini") {
            return (Theme.Brand.gemini, "Gemini")
        }
        if stem.hasPrefix("deepseek") || prefix.contains("deepseek") {
            return (Theme.Brand.dsh, "DeepSeek")
        }
        if stem.hasPrefix("kimi") || prefix.contains("moonshot") || prefix.contains("kimi") {
            return (Theme.Brand.kimi, "Kimi")
        }
        if stem.hasPrefix("grok") || prefix.contains("xai") || prefix.contains("grok") {
            return (Theme.Brand.grok, "Grok")
        }
        return nil
    }

    private static func preferredProductName(brand: String, rawName: String, explicitHint: String?) -> String {
        if let hint = explicitHint?.trimmingCharacters(in: .whitespacesAndNewlines), !hint.isEmpty {
            return hint
        }
        switch brand {
        case Theme.Brand.agy: return "Antigravity CLI"
        case Theme.Brand.cursor: return "Cursor"
        case Theme.Brand.gemini: return "Gemini CLI"
        case Theme.Brand.grok: return "Grok"
        case Theme.Brand.kimi: return "Kimi"
        case Theme.Brand.dsh: return "DSH"
        case Theme.Brand.copilot: return "GitHub Copilot"
        case Theme.Brand.opencode: return "opencode"
        case Theme.Brand.pi: return "pi"
        default: return rawName
        }
    }

    private static func isOpenAIReasoningModel(_ stem: String) -> Bool {
        for p in ["o1", "o3", "o4"] where stem == p || stem.hasPrefix(p + "-") || stem.hasPrefix(p + ".") {
            return true
        }
        return false
    }

    private static func firstLetter(of text: String) -> String {
        text.first(where: { $0.isLetter || $0.isNumber }).map { String($0).uppercased() } ?? "?"
    }
}

/// Hosting software / engine that owns a coding Agent session (`orca`, `herdr`, `herdr-core`, `paseo`,
/// `t3code`, `cindy`, `tern`, `rex`, `botmux`, or a future custom host).
nonisolated enum HostingEngine: Equatable, Hashable, Sendable {
    case orca
    case herdr
    case herdrCore
    case paseo
    case t3code
    case cindy
    case tern
    case rex
    case botmux
    case custom(String)

    static let allKnown: [HostingEngine] = [
        .orca, .herdr, .herdrCore, .paseo, .t3code, .cindy, .tern, .rex, .botmux,
    ]

    init?(id raw: String?) {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(), !trimmed.isEmpty else {
            return nil
        }
        switch trimmed {
        case "orca": self = .orca
        case "herdr": self = .herdr
        case "herdr-core": self = .herdrCore
        case "paseo": self = .paseo
        case "t3code": self = .t3code
        case "cindy": self = .cindy
        case "tern": self = .tern
        case "rex": self = .rex
        case "botmux": self = .botmux
        default: self = .custom(trimmed)
        }
    }

    /// Resolves the hosting engine from a session's `host`, known `spaceKind`, `paneID` prefix (`hostKind`),
    /// or runtime `sourceInstanceID`. Returns nil for unhosted/standalone sessions.
    static func of(_ session: Session) -> HostingEngine? {
        if let explicit = HostingEngine(id: session.host) {
            return explicit
        }
        if let space = HostingEngine(id: session.spaceKind), !space.isCustom {
            return space
        }
        if let paneHost = HostingEngine(id: session.hostKind) {
            return paneHost
        }
        if session.sourceKind == "runtime",
           let runtimeHost = HostingEngine(id: session.sourceInstanceID),
           !runtimeHost.isCustom {
            return runtimeHost
        }
        return nil
    }

    var isCustom: Bool {
        if case .custom = self { return true }
        return false
    }

    var id: String {
        switch self {
        case .orca: "orca"
        case .herdr: "herdr"
        case .herdrCore: "herdr-core"
        case .paseo: "paseo"
        case .t3code: "t3code"
        case .cindy: "cindy"
        case .tern: "tern"
        case .rex: "rex"
        case .botmux: "botmux"
        case .custom(let raw): raw
        }
    }

    var displayName: String {
        switch self {
        case .orca: "Orca"
        case .herdr: "herdr"
        case .herdrCore: "Herdr App"
        case .paseo: "Paseo"
        case .t3code: "T3 Code"
        case .cindy: "Cindy"
        case .tern: "Tern"
        case .rex: "Rex"
        case .botmux: "botmux"
        case .custom(let raw): raw
        }
    }

    var letter: String {
        displayName.first(where: { $0.isLetter || $0.isNumber }).map { String($0).uppercased() } ?? "?"
    }

    var badgeColor: Color {
        switch self {
        case .orca: EngineBadgeTokens.orca
        case .herdr: EngineBadgeTokens.herdr
        case .herdrCore: EngineBadgeTokens.herdrCore
        case .paseo: EngineBadgeTokens.paseo
        case .t3code: EngineBadgeTokens.t3code
        case .cindy: EngineBadgeTokens.cindy
        case .tern: EngineBadgeTokens.tern
        case .rex: EngineBadgeTokens.rex
        case .botmux: EngineBadgeTokens.botmux
        case .custom: EngineBadgeTokens.custom
        }
    }
}

/// Pure view model for `CodingAgentAvatar`, combining the model/vendor identity and optional hosting engine.
nonisolated struct CodingAgentAvatarModel: Equatable, Sendable {
    var identity: CodingAgentIdentity
    var engine: HostingEngine?

    init(identity: CodingAgentIdentity, engine: HostingEngine?) {
        self.identity = identity
        self.engine = engine
    }

    init(_ session: Session, showEngineBadge: Bool = true) {
        self.identity = CodingAgentIdentity(session)
        self.engine = showEngineBadge ? HostingEngine.of(session) : nil
    }

    /// Accessible name combining model/Agent and hosting engine (e.g. "Claude Code · Orca").
    var spokenLabel: String {
        if let engine {
            return "\(identity.name) · \(engine.displayName)"
        }
        return identity.name
    }
}

/// Reusable contact-style circular avatar for a coding Agent:
/// - Main circular disc: model or Agent vendor mark (or uppercase single-letter fallback).
/// - Bottom-trailing corner: compact circular outlined hosting-engine badge (`HostingEngineBadge`).
/// - Top-trailing corner: optional live `StatusDot`, positioned opposite the engine badge so neither overlaps.
struct CodingAgentAvatar: View {
    struct Status: Equatable {
        var state: AgentState
        var size: CGFloat
        var waiting: Bool
        var justFinished: Bool
    }

    var model: CodingAgentAvatarModel
    var side: CGFloat = Theme.Size.avatar
    var ringColor: Color = Theme.card
    var status: Status? = nil
    var decorative = false

    init(session: Session, side: CGFloat = Theme.Size.avatar, ringColor: Color = Theme.card, status: Status? = nil, showEngineBadge: Bool = true, decorative: Bool = false) {
        self.model = CodingAgentAvatarModel(session, showEngineBadge: showEngineBadge)
        self.side = side
        self.ringColor = ringColor
        self.status = status
        self.decorative = decorative
    }

    init(model: CodingAgentAvatarModel, side: CGFloat = Theme.Size.avatar, ringColor: Color = Theme.card, status: Status? = nil, decorative: Bool = false) {
        self.model = model
        self.side = side
        self.ringColor = ringColor
        self.status = status
        self.decorative = decorative
    }

    private var badgeSide: CGFloat {
        min(EngineBadgeTokens.badgeMaxSide, max(EngineBadgeTokens.badgeMinSide, side * EngineBadgeTokens.badgeRatio))
    }

    var body: some View {
        ZStack {
            if let brand = model.identity.brand {
                BrandMark(brand, side: side * EngineBadgeTokens.markRatio)
                    .foregroundStyle(.primary)
            } else {
                Text(model.identity.letter)
                    .font(side >= Theme.Size.avatar ? Theme.Font.secondaryStrong : Theme.Font.labelHeavy)
                    .minimumScaleFactor(0.5)
                    .lineLimit(1)
                    .foregroundStyle(.secondary)
                    .dynamicTypeSize(...DynamicTypeSize.xLarge)
            }
        }
        .scaledFrame(width: side, height: side)
        .background(Theme.Fill.well, in: Circle())
        .overlay(Circle().stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline))
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(model.spokenLabel)
        .accessibilityHidden(decorative)
        .accessibilityIdentifier("agent.mark")
        .overlay(alignment: .topTrailing) {
            if let status {
                StatusDot(state: status.state, size: status.size, waiting: status.waiting, justFinished: status.justFinished)
                    .padding(Theme.Size.rule)
                    .background(ringColor, in: Circle())
                    .offset(x: EngineBadgeTokens.cornerOffset, y: -EngineBadgeTokens.cornerOffset)
                    .accessibilityHidden(decorative)
            }
        }
        .overlay(alignment: .bottomTrailing) {
            if let engine = model.engine {
                HostingEngineBadge(engine: engine, side: badgeSide, ringColor: ringColor)
                    .offset(x: EngineBadgeTokens.cornerOffset, y: EngineBadgeTokens.cornerOffset)
            }
        }
    }
}

/// Compact circular outlined badge logo for a coding Agent's hosting engine.
struct HostingEngineBadge: View {
    var engine: HostingEngine
    var side: CGFloat = Theme.Size.markM
    var ringColor: Color = Theme.card

    var body: some View {
        ZStack {
            Circle().fill(engine.badgeColor)
            if engine.usesFullBadgeArtwork {
                engineGlyph
                    .scaledFrame(width: side, height: side)
                    .clipShape(Circle())
            } else {
                engineGlyph
                    .scaledFrame(width: side * EngineBadgeTokens.glyphRatio, height: side * EngineBadgeTokens.glyphRatio)
            }
        }
        .scaledFrame(width: side, height: side)
        .overlay {
            if engine == .herdrCore {
                Circle().strokeBorder(EngineBadgeTokens.herdrCoreBorder, lineWidth: Theme.Size.hairline)
            } else if engine == .herdr {
                Circle().strokeBorder(EngineBadgeTokens.herdr, lineWidth: Theme.Size.line)
            }
        }
        .overlay(Circle().strokeBorder(ringColor, lineWidth: Theme.Size.lineMedium))
        .accessibilityHidden(true)
    }

    @ViewBuilder private var engineGlyph: some View {
        switch engine {
        case .orca:
            OrcaLogoShape().fill(Theme.onSolid)
        case .herdr:
            HerdrRamShape().fill(EngineBadgeTokens.herdrGlyph)
        case .herdrCore:
            HerdrRamShape().fill(EngineBadgeTokens.herdrCoreGlyph)
        case .paseo:
            PaseoLogoShape().fill(Theme.onSolid)
        case .t3code:
            T3CodeLogoShape().fill(Theme.onSolid)
        case .cindy:
            CindyGlyph().foregroundStyle(Theme.onSolid)
        case .tern:
            TernGlyph().stroke(Theme.onSolid, style: strokeStyle)
        case .rex:
            RexGlyph().stroke(Theme.onSolid, style: strokeStyle)
        case .botmux:
            BotmuxGlyph().foregroundStyle(Theme.onSolid)
        case .custom:
            Text(engine.letter)
                .font(Theme.Font.labelHeavy)
                .minimumScaleFactor(0.4)
                .lineLimit(1)
                .foregroundStyle(Theme.onSolid)
                .dynamicTypeSize(...DynamicTypeSize.large)
        }
    }

    private var strokeStyle: StrokeStyle {
        StrokeStyle(
            lineWidth: max(Theme.Size.line, side * EngineBadgeTokens.glyphRatio * EngineBadgeTokens.strokeFactor),
            lineCap: .round,
            lineJoin: .round
        )
    }
}

private nonisolated extension HostingEngine {
    /// Engines whose vector logo paths are authored in the full 16x16 circular badge coordinate space.
    var usesFullBadgeArtwork: Bool {
        switch self {
        case .orca, .herdr, .herdrCore, .paseo, .t3code: true
        case .cindy, .tern, .rex, .botmux, .custom: false
        }
    }
}

// MARK: - Hosting engine vector glyphs (16x16 normalized coordinates matching Web's CodingAgentAvatar)

/// Official Orca whale mark adapted from https://github.com/stablyai/orca (MIT).
private nonisolated struct OrcaLogoShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 8.35 * s, y: 10.7 * s))
            p.addCurve(to: CGPoint(x: 10.09 * s, y: 8.02 * s), control1: CGPoint(x: 9.19 * s, y: 9.24 * s), control2: CGPoint(x: 9.78 * s, y: 8.34 * s))
            p.addCurve(to: CGPoint(x: 10.8 * s, y: 7.58 * s), control1: CGPoint(x: 10.34 * s, y: 7.79 * s), control2: CGPoint(x: 10.45 * s, y: 7.71 * s))
            p.addCurve(to: CGPoint(x: 13.36 * s, y: 6.26 * s), control1: CGPoint(x: 12.02 * s, y: 7.12 * s), control2: CGPoint(x: 12.96 * s, y: 6.63 * s))
            p.addCurve(to: CGPoint(x: 12.53 * s, y: 5.91 * s), control1: CGPoint(x: 13.7 * s, y: 5.95 * s), control2: CGPoint(x: 13.69 * s, y: 5.95 * s))
            p.addCurve(to: CGPoint(x: 10.34 * s, y: 6.31 * s), control1: CGPoint(x: 11.27 * s, y: 5.88 * s), control2: CGPoint(x: 10.99 * s, y: 5.93 * s))
            p.addCurve(to: CGPoint(x: 8.83 * s, y: 8.06 * s), control1: CGPoint(x: 9.75 * s, y: 6.66 * s), control2: CGPoint(x: 9.13 * s, y: 7.38 * s))
            p.addCurve(to: CGPoint(x: 7.84 * s, y: 11.17 * s), control1: CGPoint(x: 8.73 * s, y: 8.27 * s), control2: CGPoint(x: 8.3 * s, y: 9.63 * s))
            p.addCurve(to: CGPoint(x: 7.81 * s, y: 11.58 * s), control1: CGPoint(x: 7.74 * s, y: 11.5 * s), control2: CGPoint(x: 7.73 * s, y: 11.58 * s))
            p.addCurve(to: CGPoint(x: 8.35 * s, y: 10.7 * s), control1: CGPoint(x: 7.82 * s, y: 11.58 * s), control2: CGPoint(x: 8.07 * s, y: 11.18 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 6.04 * s, y: 10.4 * s))
            p.addCurve(to: CGPoint(x: 6.87 * s, y: 10.26 * s), control1: CGPoint(x: 6.3 * s, y: 10.38 * s), control2: CGPoint(x: 6.67 * s, y: 10.31 * s))
            p.addCurve(to: CGPoint(x: 7.4 * s, y: 10.13 * s), control1: CGPoint(x: 7.06 * s, y: 10.2 * s), control2: CGPoint(x: 7.3 * s, y: 10.15 * s))
            p.addCurve(to: CGPoint(x: 7.57 * s, y: 10.09 * s), control1: CGPoint(x: 7.5 * s, y: 10.12 * s), control2: CGPoint(x: 7.57 * s, y: 10.1 * s))
            p.addCurve(to: CGPoint(x: 7.74 * s, y: 9.52 * s), control1: CGPoint(x: 7.57 * s, y: 10.08 * s), control2: CGPoint(x: 7.65 * s, y: 9.82 * s))
            p.addCurve(to: CGPoint(x: 8.49 * s, y: 6.99 * s), control1: CGPoint(x: 8.04 * s, y: 8.54 * s), control2: CGPoint(x: 8.18 * s, y: 8.09 * s))
            p.addCurve(to: CGPoint(x: 8.99 * s, y: 5.24 * s), control1: CGPoint(x: 8.66 * s, y: 6.39 * s), control2: CGPoint(x: 8.89 * s, y: 5.6 * s))
            p.addCurve(to: CGPoint(x: 9.09 * s, y: 4.42 * s), control1: CGPoint(x: 9.18 * s, y: 4.61 * s), control2: CGPoint(x: 9.2 * s, y: 4.42 * s))
            p.addCurve(to: CGPoint(x: 8.5 * s, y: 6.26 * s), control1: CGPoint(x: 9.02 * s, y: 4.42 * s), control2: CGPoint(x: 8.94 * s, y: 4.66 * s))
            p.addCurve(to: CGPoint(x: 7.55 * s, y: 9.07 * s), control1: CGPoint(x: 7.73 * s, y: 9 * s), control2: CGPoint(x: 7.76 * s, y: 8.9 * s))
            p.addCurve(to: CGPoint(x: 6.27 * s, y: 9.7 * s), control1: CGPoint(x: 7.28 * s, y: 9.29 * s), control2: CGPoint(x: 6.66 * s, y: 9.6 * s))
            p.addCurve(to: CGPoint(x: 4.4 * s, y: 9.63 * s), control1: CGPoint(x: 5.67 * s, y: 9.86 * s), control2: CGPoint(x: 5.09 * s, y: 9.84 * s))
            p.addCurve(to: CGPoint(x: 3.21 * s, y: 9.56 * s), control1: CGPoint(x: 3.74 * s, y: 9.43 * s), control2: CGPoint(x: 3.58 * s, y: 9.42 * s))
            p.addCurve(to: CGPoint(x: 2.62 * s, y: 9.98 * s), control1: CGPoint(x: 3 * s, y: 9.64 * s), control2: CGPoint(x: 2.86 * s, y: 9.74 * s))
            p.addCurve(to: CGPoint(x: 2.3 * s, y: 10.38 * s), control1: CGPoint(x: 2.44 * s, y: 10.16 * s), control2: CGPoint(x: 2.3 * s, y: 10.34 * s))
            p.addCurve(to: CGPoint(x: 3.94 * s, y: 10.45 * s), control1: CGPoint(x: 2.3 * s, y: 10.44 * s), control2: CGPoint(x: 2.51 * s, y: 10.45 * s))
            p.addCurve(to: CGPoint(x: 6.04 * s, y: 10.4 * s), control1: CGPoint(x: 4.84 * s, y: 10.45 * s), control2: CGPoint(x: 5.79 * s, y: 10.43 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 10.99 * s, y: 5.62 * s))
            p.addCurve(to: CGPoint(x: 11.33 * s, y: 5.2 * s), control1: CGPoint(x: 11.42 * s, y: 5.5 * s), control2: CGPoint(x: 11.55 * s, y: 5.34 * s))
            p.addCurve(to: CGPoint(x: 9.88 * s, y: 5.47 * s), control1: CGPoint(x: 10.97 * s, y: 4.97 * s), control2: CGPoint(x: 10.05 * s, y: 5.14 * s))
            p.addCurve(to: CGPoint(x: 9.94 * s, y: 5.66 * s), control1: CGPoint(x: 9.83 * s, y: 5.55 * s), control2: CGPoint(x: 9.84 * s, y: 5.58 * s))
            p.addCurve(to: CGPoint(x: 10.38 * s, y: 5.73 * s), control1: CGPoint(x: 10.03 * s, y: 5.74 * s), control2: CGPoint(x: 10.1 * s, y: 5.75 * s))
            p.addCurve(to: CGPoint(x: 10.99 * s, y: 5.62 * s), control1: CGPoint(x: 10.56 * s, y: 5.71 * s), control2: CGPoint(x: 10.84 * s, y: 5.66 * s))
            p.closeSubpath()
        }
    }
}

/// Official Herdr ram + terminal prompt mark adapted from https://github.com/herdrdev/herdr (Apache-2.0).
private nonisolated struct HerdrRamShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 8.4 * s, y: 1.55 * s))
            p.addCurve(to: CGPoint(x: 6.99 * s, y: 2.39 * s), control1: CGPoint(x: 7.9 * s, y: 1.68 * s), control2: CGPoint(x: 7.23 * s, y: 2.08 * s))
            p.addCurve(to: CGPoint(x: 6.91 * s, y: 2.64 * s), control1: CGPoint(x: 6.91 * s, y: 2.5 * s), control2: CGPoint(x: 6.89 * s, y: 2.56 * s))
            p.addCurve(to: CGPoint(x: 7.69 * s, y: 3.39 * s), control1: CGPoint(x: 6.95 * s, y: 2.79 * s), control2: CGPoint(x: 7.52 * s, y: 3.34 * s))
            p.addCurve(to: CGPoint(x: 8.1 * s, y: 3.3 * s), control1: CGPoint(x: 7.82 * s, y: 3.44 * s), control2: CGPoint(x: 7.85 * s, y: 3.43 * s))
            p.addCurve(to: CGPoint(x: 9.97 * s, y: 3.47 * s), control1: CGPoint(x: 8.77 * s, y: 2.96 * s), control2: CGPoint(x: 9.49 * s, y: 3.03 * s))
            p.addCurve(to: CGPoint(x: 9.97 * s, y: 5.48 * s), control1: CGPoint(x: 10.56 * s, y: 4.01 * s), control2: CGPoint(x: 10.56 * s, y: 4.96 * s))
            p.addCurve(to: CGPoint(x: 8.45 * s, y: 5.47 * s), control1: CGPoint(x: 9.55 * s, y: 5.85 * s), control2: CGPoint(x: 8.88 * s, y: 5.85 * s))
            p.addLine(to: CGPoint(x: 8.27 * s, y: 5.31 * s))
            p.addLine(to: CGPoint(x: 8.23 * s, y: 5.43 * s))
            p.addCurve(to: CGPoint(x: 8.24 * s, y: 6.07 * s), control1: CGPoint(x: 8.17 * s, y: 5.58 * s), control2: CGPoint(x: 8.17 * s, y: 5.91 * s))
            p.addCurve(to: CGPoint(x: 10.02 * s, y: 6.76 * s), control1: CGPoint(x: 8.48 * s, y: 6.64 * s), control2: CGPoint(x: 9.28 * s, y: 6.94 * s))
            p.addCurve(to: CGPoint(x: 11.71 * s, y: 3.35 * s), control1: CGPoint(x: 11.43 * s, y: 6.39 * s), control2: CGPoint(x: 12.22 * s, y: 4.81 * s))
            p.addCurve(to: CGPoint(x: 11.02 * s, y: 2.3 * s), control1: CGPoint(x: 11.57 * s, y: 2.94 * s), control2: CGPoint(x: 11.39 * s, y: 2.67 * s))
            p.addCurve(to: CGPoint(x: 10.31 * s, y: 1.78 * s), control1: CGPoint(x: 10.74 * s, y: 2.01 * s), control2: CGPoint(x: 10.63 * s, y: 1.93 * s))
            p.addCurve(to: CGPoint(x: 9.66 * s, y: 1.53 * s), control1: CGPoint(x: 10.11 * s, y: 1.68 * s), control2: CGPoint(x: 9.82 * s, y: 1.57 * s))
            p.addCurve(to: CGPoint(x: 8.4 * s, y: 1.55 * s), control1: CGPoint(x: 9.28 * s, y: 1.45 * s), control2: CGPoint(x: 8.75 * s, y: 1.46 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 6 * s, y: 1.61 * s))
            p.addCurve(to: CGPoint(x: 4.93 * s, y: 2.39 * s), control1: CGPoint(x: 5.55 * s, y: 1.73 * s), control2: CGPoint(x: 5.14 * s, y: 2.03 * s))
            p.addCurve(to: CGPoint(x: 4.81 * s, y: 2.62 * s), control1: CGPoint(x: 4.87 * s, y: 2.5 * s), control2: CGPoint(x: 4.81 * s, y: 2.6 * s))
            p.addCurve(to: CGPoint(x: 4.99 * s, y: 2.57 * s), control1: CGPoint(x: 4.81 * s, y: 2.63 * s), control2: CGPoint(x: 4.89 * s, y: 2.61 * s))
            p.addCurve(to: CGPoint(x: 6.15 * s, y: 2.27 * s), control1: CGPoint(x: 5.25 * s, y: 2.46 * s), control2: CGPoint(x: 5.86 * s, y: 2.3 * s))
            p.addCurve(to: CGPoint(x: 6.68 * s, y: 1.95 * s), control1: CGPoint(x: 6.4 * s, y: 2.25 * s), control2: CGPoint(x: 6.4 * s, y: 2.25 * s))
            p.addCurve(to: CGPoint(x: 6.96 * s, y: 1.64 * s), control1: CGPoint(x: 6.84 * s, y: 1.79 * s), control2: CGPoint(x: 6.96 * s, y: 1.64 * s))
            p.addCurve(to: CGPoint(x: 6.79 * s, y: 1.59 * s), control1: CGPoint(x: 6.95 * s, y: 1.63 * s), control2: CGPoint(x: 6.87 * s, y: 1.6 * s))
            p.addCurve(to: CGPoint(x: 6 * s, y: 1.61 * s), control1: CGPoint(x: 6.57 * s, y: 1.54 * s), control2: CGPoint(x: 6.24 * s, y: 1.55 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 6.12 * s, y: 2.81 * s))
            p.addCurve(to: CGPoint(x: 3.92 * s, y: 3.76 * s), control1: CGPoint(x: 5.49 * s, y: 2.9 * s), control2: CGPoint(x: 4.59 * s, y: 3.29 * s))
            p.addCurve(to: CGPoint(x: 1.53 * s, y: 7.01 * s), control1: CGPoint(x: 2.75 * s, y: 4.59 * s), control2: CGPoint(x: 1.62 * s, y: 6.12 * s))
            p.addCurve(to: CGPoint(x: 2.02 * s, y: 8.26 * s), control1: CGPoint(x: 1.48 * s, y: 7.48 * s), control2: CGPoint(x: 1.69 * s, y: 8 * s))
            p.addCurve(to: CGPoint(x: 3.69 * s, y: 8.72 * s), control1: CGPoint(x: 2.4 * s, y: 8.56 * s), control2: CGPoint(x: 2.72 * s, y: 8.65 * s))
            p.addCurve(to: CGPoint(x: 4.69 * s, y: 8.83 * s), control1: CGPoint(x: 4.13 * s, y: 8.75 * s), control2: CGPoint(x: 4.57 * s, y: 8.8 * s))
            p.addCurve(to: CGPoint(x: 5.76 * s, y: 9.66 * s), control1: CGPoint(x: 5.18 * s, y: 8.97 * s), control2: CGPoint(x: 5.6 * s, y: 9.29 * s))
            p.addCurve(to: CGPoint(x: 5.88 * s, y: 10.16 * s), control1: CGPoint(x: 5.8 * s, y: 9.76 * s), control2: CGPoint(x: 5.86 * s, y: 9.98 * s))
            p.addCurve(to: CGPoint(x: 6.53 * s, y: 11.63 * s), control1: CGPoint(x: 5.96 * s, y: 10.83 * s), control2: CGPoint(x: 6.13 * s, y: 11.23 * s))
            p.addCurve(to: CGPoint(x: 6.78 * s, y: 11.89 * s), control1: CGPoint(x: 6.66 * s, y: 11.77 * s), control2: CGPoint(x: 6.78 * s, y: 11.89 * s))
            p.addCurve(to: CGPoint(x: 6.69 * s, y: 12.12 * s), control1: CGPoint(x: 6.78 * s, y: 11.9 * s), control2: CGPoint(x: 6.74 * s, y: 12 * s))
            p.addCurve(to: CGPoint(x: 6.64 * s, y: 13.49 * s), control1: CGPoint(x: 6.58 * s, y: 12.42 * s), control2: CGPoint(x: 6.55 * s, y: 13.14 * s))
            p.addCurve(to: CGPoint(x: 7.86 * s, y: 15.05 * s), control1: CGPoint(x: 6.8 * s, y: 14.16 * s), control2: CGPoint(x: 7.26 * s, y: 14.74 * s))
            p.addCurve(to: CGPoint(x: 8.33 * s, y: 15.26 * s), control1: CGPoint(x: 8.03 * s, y: 15.14 * s), control2: CGPoint(x: 8.24 * s, y: 15.23 * s))
            p.addCurve(to: CGPoint(x: 8.53 * s, y: 15.33 * s), control1: CGPoint(x: 8.42 * s, y: 15.28 * s), control2: CGPoint(x: 8.51 * s, y: 15.31 * s))
            p.addCurve(to: CGPoint(x: 8.62 * s, y: 15.7 * s), control1: CGPoint(x: 8.55 * s, y: 15.35 * s), control2: CGPoint(x: 8.59 * s, y: 15.52 * s))
            p.addCurve(to: CGPoint(x: 8.68 * s, y: 16.09 * s), control1: CGPoint(x: 8.64 * s, y: 15.89 * s), control2: CGPoint(x: 8.67 * s, y: 16.07 * s))
            p.addCurve(to: CGPoint(x: 13.13 * s, y: 16.12 * s), control1: CGPoint(x: 8.7 * s, y: 16.11 * s), control2: CGPoint(x: 10.31 * s, y: 16.12 * s))
            p.addLine(to: CGPoint(x: 17.54 * s, y: 16.12 * s))
            p.addLine(to: CGPoint(x: 17.54 * s, y: 9.9 * s))
            p.addLine(to: CGPoint(x: 17.54 * s, y: 3.68 * s))
            p.addLine(to: CGPoint(x: 17.33 * s, y: 3.75 * s))
            p.addCurve(to: CGPoint(x: 16.42 * s, y: 4.35 * s), control1: CGPoint(x: 17 * s, y: 3.86 * s), control2: CGPoint(x: 16.76 * s, y: 4.02 * s))
            p.addLine(to: CGPoint(x: 16.09 * s, y: 4.66 * s))
            p.addLine(to: CGPoint(x: 15.88 * s, y: 4.47 * s))
            p.addCurve(to: CGPoint(x: 14.34 * s, y: 3.84 * s), control1: CGPoint(x: 15.44 * s, y: 4.07 * s), control2: CGPoint(x: 14.96 * s, y: 3.88 * s))
            p.addCurve(to: CGPoint(x: 13.17 * s, y: 4.05 * s), control1: CGPoint(x: 13.9 * s, y: 3.82 * s), control2: CGPoint(x: 13.56 * s, y: 3.88 * s))
            p.addLine(to: CGPoint(x: 12.93 * s, y: 4.16 * s))
            p.addLine(to: CGPoint(x: 12.83 * s, y: 4.02 * s))
            p.addCurve(to: CGPoint(x: 12.33 * s, y: 3.52 * s), control1: CGPoint(x: 12.69 * s, y: 3.82 * s), control2: CGPoint(x: 12.36 * s, y: 3.5 * s))
            p.addCurve(to: CGPoint(x: 12.36 * s, y: 3.79 * s), control1: CGPoint(x: 12.32 * s, y: 3.54 * s), control2: CGPoint(x: 12.33 * s, y: 3.66 * s))
            p.addCurve(to: CGPoint(x: 12.28 * s, y: 5.18 * s), control1: CGPoint(x: 12.43 * s, y: 4.13 * s), control2: CGPoint(x: 12.39 * s, y: 4.84 * s))
            p.addCurve(to: CGPoint(x: 9.58 * s, y: 7.33 * s), control1: CGPoint(x: 11.87 * s, y: 6.47 * s), control2: CGPoint(x: 10.8 * s, y: 7.33 * s))
            p.addCurve(to: CGPoint(x: 8.11 * s, y: 6.79 * s), control1: CGPoint(x: 8.94 * s, y: 7.33 * s), control2: CGPoint(x: 8.5 * s, y: 7.16 * s))
            p.addCurve(to: CGPoint(x: 7.78 * s, y: 6.33 * s), control1: CGPoint(x: 7.96 * s, y: 6.65 * s), control2: CGPoint(x: 7.85 * s, y: 6.49 * s))
            p.addCurve(to: CGPoint(x: 8.26 * s, y: 4.73 * s), control1: CGPoint(x: 7.47 * s, y: 5.65 * s), control2: CGPoint(x: 7.75 * s, y: 4.73 * s))
            p.addCurve(to: CGPoint(x: 8.72 * s, y: 4.99 * s), control1: CGPoint(x: 8.44 * s, y: 4.73 * s), control2: CGPoint(x: 8.53 * s, y: 4.79 * s))
            p.addCurve(to: CGPoint(x: 9.66 * s, y: 5.03 * s), control1: CGPoint(x: 9.01 * s, y: 5.3 * s), control2: CGPoint(x: 9.38 * s, y: 5.31 * s))
            p.addCurve(to: CGPoint(x: 9.79 * s, y: 4.12 * s), control1: CGPoint(x: 9.89 * s, y: 4.78 * s), control2: CGPoint(x: 9.94 * s, y: 4.45 * s))
            p.addCurve(to: CGPoint(x: 8.85 * s, y: 3.64 * s), control1: CGPoint(x: 9.62 * s, y: 3.77 * s), control2: CGPoint(x: 9.32 * s, y: 3.61 * s))
            p.addCurve(to: CGPoint(x: 8.34 * s, y: 3.79 * s), control1: CGPoint(x: 8.66 * s, y: 3.66 * s), control2: CGPoint(x: 8.52 * s, y: 3.69 * s))
            p.addCurve(to: CGPoint(x: 7.65 * s, y: 3.94 * s), control1: CGPoint(x: 7.99 * s, y: 3.96 * s), control2: CGPoint(x: 7.86 * s, y: 3.99 * s))
            p.addCurve(to: CGPoint(x: 6.46 * s, y: 2.95 * s), control1: CGPoint(x: 7.29 * s, y: 3.86 * s), control2: CGPoint(x: 6.62 * s, y: 3.3 * s))
            p.addCurve(to: CGPoint(x: 6.37 * s, y: 2.77 * s), control1: CGPoint(x: 6.42 * s, y: 2.85 * s), control2: CGPoint(x: 6.38 * s, y: 2.77 * s))
            p.addCurve(to: CGPoint(x: 6.12 * s, y: 2.81 * s), control1: CGPoint(x: 6.37 * s, y: 2.78 * s), control2: CGPoint(x: 6.26 * s, y: 2.8 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 5.11 * s, y: 4.8 * s))
            p.addCurve(to: CGPoint(x: 5.63 * s, y: 5.31 * s), control1: CGPoint(x: 5.56 * s, y: 5.14 * s), control2: CGPoint(x: 5.62 * s, y: 5.2 * s))
            p.addCurve(to: CGPoint(x: 5.6 * s, y: 5.51 * s), control1: CGPoint(x: 5.64 * s, y: 5.38 * s), control2: CGPoint(x: 5.62 * s, y: 5.47 * s))
            p.addCurve(to: CGPoint(x: 5.05 * s, y: 5.92 * s), control1: CGPoint(x: 5.57 * s, y: 5.54 * s), control2: CGPoint(x: 5.33 * s, y: 5.72 * s))
            p.addCurve(to: CGPoint(x: 4.46 * s, y: 6.24 * s), control1: CGPoint(x: 4.65 * s, y: 6.21 * s), control2: CGPoint(x: 4.54 * s, y: 6.26 * s))
            p.addCurve(to: CGPoint(x: 4.27 * s, y: 5.95 * s), control1: CGPoint(x: 4.32 * s, y: 6.21 * s), control2: CGPoint(x: 4.26 * s, y: 6.11 * s))
            p.addCurve(to: CGPoint(x: 4.6 * s, y: 5.59 * s), control1: CGPoint(x: 4.28 * s, y: 5.83 * s), control2: CGPoint(x: 4.32 * s, y: 5.79 * s))
            p.addCurve(to: CGPoint(x: 4.92 * s, y: 5.33 * s), control1: CGPoint(x: 4.77 * s, y: 5.47 * s), control2: CGPoint(x: 4.91 * s, y: 5.35 * s))
            p.addCurve(to: CGPoint(x: 4.65 * s, y: 5.11 * s), control1: CGPoint(x: 4.92 * s, y: 5.32 * s), control2: CGPoint(x: 4.8 * s, y: 5.21 * s))
            p.addCurve(to: CGPoint(x: 4.32 * s, y: 4.86 * s), control1: CGPoint(x: 4.5 * s, y: 5 * s), control2: CGPoint(x: 4.35 * s, y: 4.89 * s))
            p.addCurve(to: CGPoint(x: 4.33 * s, y: 4.49 * s), control1: CGPoint(x: 4.24 * s, y: 4.78 * s), control2: CGPoint(x: 4.25 * s, y: 4.58 * s))
            p.addCurve(to: CGPoint(x: 5.11 * s, y: 4.8 * s), control1: CGPoint(x: 4.46 * s, y: 4.35 * s), control2: CGPoint(x: 4.58 * s, y: 4.4 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 7.19 * s, y: 5.14 * s))
            p.addCurve(to: CGPoint(x: 7.24 * s, y: 5.47 * s), control1: CGPoint(x: 7.28 * s, y: 5.24 * s), control2: CGPoint(x: 7.3 * s, y: 5.35 * s))
            p.addLine(to: CGPoint(x: 7.19 * s, y: 5.58 * s))
            p.addLine(to: CGPoint(x: 6.64 * s, y: 5.59 * s))
            p.addCurve(to: CGPoint(x: 6.02 * s, y: 5.52 * s), control1: CGPoint(x: 6.13 * s, y: 5.6 * s), control2: CGPoint(x: 6.08 * s, y: 5.59 * s))
            p.addCurve(to: CGPoint(x: 6.01 * s, y: 5.16 * s), control1: CGPoint(x: 5.93 * s, y: 5.42 * s), control2: CGPoint(x: 5.92 * s, y: 5.26 * s))
            p.addCurve(to: CGPoint(x: 6.61 * s, y: 5.09 * s), control1: CGPoint(x: 6.08 * s, y: 5.09 * s), control2: CGPoint(x: 6.14 * s, y: 5.09 * s))
            p.addCurve(to: CGPoint(x: 7.19 * s, y: 5.14 * s), control1: CGPoint(x: 7.02 * s, y: 5.09 * s), control2: CGPoint(x: 7.14 * s, y: 5.1 * s))
            p.closeSubpath()
        }
    }
}

/// Official Paseo mark adapted from https://github.com/getpaseo/paseo.
private nonisolated struct PaseoLogoShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 6.48 * s, y: 2.7 * s))
            p.addCurve(to: CGPoint(x: 9.01 * s, y: 4.36 * s), control1: CGPoint(x: 7.34 * s, y: 2.97 * s), control2: CGPoint(x: 8.26 * s, y: 3.59 * s))
            p.addCurve(to: CGPoint(x: 10.63 * s, y: 7.17 * s), control1: CGPoint(x: 9.77 * s, y: 5.14 * s), control2: CGPoint(x: 10.4 * s, y: 6.12 * s))
            p.addCurve(to: CGPoint(x: 10.71 * s, y: 7.69 * s), control1: CGPoint(x: 10.67 * s, y: 7.34 * s), control2: CGPoint(x: 10.69 * s, y: 7.51 * s))
            p.addCurve(to: CGPoint(x: 11.32 * s, y: 7.18 * s), control1: CGPoint(x: 10.92 * s, y: 7.48 * s), control2: CGPoint(x: 11.12 * s, y: 7.3 * s))
            p.addCurve(to: CGPoint(x: 12.11 * s, y: 6.94 * s), control1: CGPoint(x: 11.54 * s, y: 7.04 * s), control2: CGPoint(x: 11.81 * s, y: 6.93 * s))
            p.addCurve(to: CGPoint(x: 12.91 * s, y: 7.3 * s), control1: CGPoint(x: 12.43 * s, y: 6.95 * s), control2: CGPoint(x: 12.7 * s, y: 7.09 * s))
            p.addCurve(to: CGPoint(x: 13.15 * s, y: 8.93 * s), control1: CGPoint(x: 13.4 * s, y: 7.79 * s), control2: CGPoint(x: 13.35 * s, y: 8.42 * s))
            p.addCurve(to: CGPoint(x: 12.2 * s, y: 10.38 * s), control1: CGPoint(x: 12.96 * s, y: 9.44 * s), control2: CGPoint(x: 12.58 * s, y: 9.95 * s))
            p.addCurve(to: CGPoint(x: 11.06 * s, y: 11.5 * s), control1: CGPoint(x: 11.81 * s, y: 10.82 * s), control2: CGPoint(x: 11.38 * s, y: 11.22 * s))
            p.addCurve(to: CGPoint(x: 10.66 * s, y: 11.84 * s), control1: CGPoint(x: 10.9 * s, y: 11.64 * s), control2: CGPoint(x: 10.76 * s, y: 11.76 * s))
            p.addCurve(to: CGPoint(x: 10.54 * s, y: 11.94 * s), control1: CGPoint(x: 10.61 * s, y: 11.88 * s), control2: CGPoint(x: 10.57 * s, y: 11.91 * s))
            p.addCurve(to: CGPoint(x: 10.51 * s, y: 11.96 * s), control1: CGPoint(x: 10.53 * s, y: 11.95 * s), control2: CGPoint(x: 10.52 * s, y: 11.96 * s))
            p.addCurve(to: CGPoint(x: 10.5 * s, y: 11.97 * s), control1: CGPoint(x: 10.5 * s, y: 11.96 * s), control2: CGPoint(x: 10.5 * s, y: 11.97 * s))
            p.addCurve(to: CGPoint(x: 10.5 * s, y: 11.97 * s), control1: CGPoint(x: 10.5 * s, y: 11.97 * s), control2: CGPoint(x: 10.5 * s, y: 11.97 * s))
            p.addCurve(to: CGPoint(x: 10.5 * s, y: 11.97 * s), control1: CGPoint(x: 10.5 * s, y: 11.97 * s), control2: CGPoint(x: 10.5 * s, y: 11.97 * s))
            p.addCurve(to: CGPoint(x: 10.5 * s, y: 11.97 * s), control1: CGPoint(x: 10.5 * s, y: 11.97 * s), control2: CGPoint(x: 10.5 * s, y: 11.97 * s))
            p.addCurve(to: CGPoint(x: 10.17 * s, y: 11.59 * s), control1: CGPoint(x: 10.5 * s, y: 11.97 * s), control2: CGPoint(x: 10.49 * s, y: 11.96 * s))
            p.addLine(to: CGPoint(x: 10.5 * s, y: 11.97 * s))
            p.addCurve(to: CGPoint(x: 9.76 * s, y: 11.9 * s), control1: CGPoint(x: 10.27 * s, y: 12.14 * s), control2: CGPoint(x: 9.94 * s, y: 12.11 * s))
            p.addCurve(to: CGPoint(x: 9.84 * s, y: 11.2 * s), control1: CGPoint(x: 9.58 * s, y: 11.69 * s), control2: CGPoint(x: 9.62 * s, y: 11.38 * s))
            p.addCurve(to: CGPoint(x: 9.84 * s, y: 11.2 * s), control1: CGPoint(x: 9.84 * s, y: 11.2 * s), control2: CGPoint(x: 9.84 * s, y: 11.2 * s))
            p.addCurve(to: CGPoint(x: 9.84 * s, y: 11.2 * s), control1: CGPoint(x: 9.84 * s, y: 11.2 * s), control2: CGPoint(x: 9.84 * s, y: 11.2 * s))
            p.addCurve(to: CGPoint(x: 9.85 * s, y: 11.2 * s), control1: CGPoint(x: 9.84 * s, y: 11.2 * s), control2: CGPoint(x: 9.84 * s, y: 11.2 * s))
            p.addCurve(to: CGPoint(x: 9.87 * s, y: 11.18 * s), control1: CGPoint(x: 9.85 * s, y: 11.19 * s), control2: CGPoint(x: 9.86 * s, y: 11.18 * s))
            p.addCurve(to: CGPoint(x: 9.98 * s, y: 11.09 * s), control1: CGPoint(x: 9.9 * s, y: 11.16 * s), control2: CGPoint(x: 9.93 * s, y: 11.13 * s))
            p.addCurve(to: CGPoint(x: 10.35 * s, y: 10.77 * s), control1: CGPoint(x: 10.07 * s, y: 11.02 * s), control2: CGPoint(x: 10.2 * s, y: 10.91 * s))
            p.addCurve(to: CGPoint(x: 11.4 * s, y: 9.74 * s), control1: CGPoint(x: 10.66 * s, y: 10.5 * s), control2: CGPoint(x: 11.05 * s, y: 10.14 * s))
            p.addCurve(to: CGPoint(x: 12.18 * s, y: 8.59 * s), control1: CGPoint(x: 11.76 * s, y: 9.34 * s), control2: CGPoint(x: 12.04 * s, y: 8.93 * s))
            p.addCurve(to: CGPoint(x: 12.15 * s, y: 7.99 * s), control1: CGPoint(x: 12.31 * s, y: 8.25 * s), control2: CGPoint(x: 12.26 * s, y: 8.09 * s))
            p.addCurve(to: CGPoint(x: 12.08 * s, y: 7.93 * s), control1: CGPoint(x: 12.12 * s, y: 7.95 * s), control2: CGPoint(x: 12.09 * s, y: 7.94 * s))
            p.addCurve(to: CGPoint(x: 12.07 * s, y: 7.93 * s), control1: CGPoint(x: 12.08 * s, y: 7.93 * s), control2: CGPoint(x: 12.08 * s, y: 7.93 * s))
            p.addCurve(to: CGPoint(x: 11.9 * s, y: 8 * s), control1: CGPoint(x: 12.07 * s, y: 7.93 * s), control2: CGPoint(x: 12.02 * s, y: 7.93 * s))
            p.addCurve(to: CGPoint(x: 10.86 * s, y: 9.05 * s), control1: CGPoint(x: 11.63 * s, y: 8.17 * s), control2: CGPoint(x: 11.3 * s, y: 8.52 * s))
            p.addCurve(to: CGPoint(x: 10.06 * s, y: 10.03 * s), control1: CGPoint(x: 10.61 * s, y: 9.34 * s), control2: CGPoint(x: 10.35 * s, y: 9.67 * s))
            p.addCurve(to: CGPoint(x: 9.8 * s, y: 10.35 * s), control1: CGPoint(x: 9.98 * s, y: 10.14 * s), control2: CGPoint(x: 9.89 * s, y: 10.25 * s))
            p.addLine(to: CGPoint(x: 9.8 * s, y: 10.35 * s))
            p.addCurve(to: CGPoint(x: 7.31 * s, y: 12.92 * s), control1: CGPoint(x: 9.11 * s, y: 11.18 * s), control2: CGPoint(x: 8.28 * s, y: 12.1 * s))
            p.addCurve(to: CGPoint(x: 5.2 * s, y: 13.34 * s), control1: CGPoint(x: 6.69 * s, y: 13.43 * s), control2: CGPoint(x: 5.89 * s, y: 13.5 * s))
            p.addCurve(to: CGPoint(x: 3.44 * s, y: 12.26 * s), control1: CGPoint(x: 4.51 * s, y: 13.18 * s), control2: CGPoint(x: 3.86 * s, y: 12.79 * s))
            p.addCurve(to: CGPoint(x: 2.75 * s, y: 9.54 * s), control1: CGPoint(x: 2.75 * s, y: 11.39 * s), control2: CGPoint(x: 2.6 * s, y: 10.39 * s))
            p.addCurve(to: CGPoint(x: 3.94 * s, y: 7.58 * s), control1: CGPoint(x: 2.9 * s, y: 8.72 * s), control2: CGPoint(x: 3.34 * s, y: 7.98 * s))
            p.addCurve(to: CGPoint(x: 3.67 * s, y: 6.6 * s), control1: CGPoint(x: 3.83 * s, y: 7.26 * s), control2: CGPoint(x: 3.74 * s, y: 6.93 * s))
            p.addCurve(to: CGPoint(x: 4.09 * s, y: 3.27 * s), control1: CGPoint(x: 3.45 * s, y: 5.48 * s), control2: CGPoint(x: 3.46 * s, y: 4.24 * s))
            p.addCurve(to: CGPoint(x: 5.17 * s, y: 2.58 * s), control1: CGPoint(x: 4.35 * s, y: 2.88 * s), control2: CGPoint(x: 4.74 * s, y: 2.65 * s))
            p.addCurve(to: CGPoint(x: 6.48 * s, y: 2.7 * s), control1: CGPoint(x: 5.6 * s, y: 2.5 * s), control2: CGPoint(x: 6.05 * s, y: 2.56 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 8.25 * s, y: 5.04 * s))
            p.addCurve(to: CGPoint(x: 6.15 * s, y: 3.64 * s), control1: CGPoint(x: 7.58 * s, y: 4.35 * s), control2: CGPoint(x: 6.8 * s, y: 3.85 * s))
            p.addCurve(to: CGPoint(x: 5.37 * s, y: 3.55 * s), control1: CGPoint(x: 5.82 * s, y: 3.54 * s), control2: CGPoint(x: 5.56 * s, y: 3.52 * s))
            p.addCurve(to: CGPoint(x: 4.98 * s, y: 3.8 * s), control1: CGPoint(x: 5.19 * s, y: 3.58 * s), control2: CGPoint(x: 5.07 * s, y: 3.66 * s))
            p.addCurve(to: CGPoint(x: 4.7 * s, y: 6.41 * s), control1: CGPoint(x: 4.55 * s, y: 4.45 * s), control2: CGPoint(x: 4.49 * s, y: 5.4 * s))
            p.addCurve(to: CGPoint(x: 4.91 * s, y: 7.22 * s), control1: CGPoint(x: 4.75 * s, y: 6.68 * s), control2: CGPoint(x: 4.82 * s, y: 6.96 * s))
            p.addCurve(to: CGPoint(x: 6.27 * s, y: 7.29 * s), control1: CGPoint(x: 5.36 * s, y: 7.15 * s), control2: CGPoint(x: 5.84 * s, y: 7.17 * s))
            p.addCurve(to: CGPoint(x: 7.82 * s, y: 9.09 * s), control1: CGPoint(x: 7.05 * s, y: 7.5 * s), control2: CGPoint(x: 7.82 * s, y: 8.07 * s))
            p.addCurve(to: CGPoint(x: 6.8 * s, y: 10.48 * s), control1: CGPoint(x: 7.82 * s, y: 9.69 * s), control2: CGPoint(x: 7.45 * s, y: 10.3 * s))
            p.addCurve(to: CGPoint(x: 4.88 * s, y: 9.53 * s), control1: CGPoint(x: 6.11 * s, y: 10.66 * s), control2: CGPoint(x: 5.41 * s, y: 10.29 * s))
            p.addCurve(to: CGPoint(x: 4.33 * s, y: 8.57 * s), control1: CGPoint(x: 4.69 * s, y: 9.26 * s), control2: CGPoint(x: 4.5 * s, y: 8.93 * s))
            p.addCurve(to: CGPoint(x: 3.78 * s, y: 9.71 * s), control1: CGPoint(x: 4.09 * s, y: 8.82 * s), control2: CGPoint(x: 3.87 * s, y: 9.22 * s))
            p.addCurve(to: CGPoint(x: 4.27 * s, y: 11.66 * s), control1: CGPoint(x: 3.66 * s, y: 10.33 * s), control2: CGPoint(x: 3.77 * s, y: 11.03 * s))
            p.addCurve(to: CGPoint(x: 5.45 * s, y: 12.38 * s), control1: CGPoint(x: 4.54 * s, y: 11.99 * s), control2: CGPoint(x: 4.98 * s, y: 12.27 * s))
            p.addCurve(to: CGPoint(x: 6.62 * s, y: 12.17 * s), control1: CGPoint(x: 5.91 * s, y: 12.48 * s), control2: CGPoint(x: 6.33 * s, y: 12.42 * s))
            p.addCurve(to: CGPoint(x: 9.22 * s, y: 9.44 * s), control1: CGPoint(x: 7.65 * s, y: 11.31 * s), control2: CGPoint(x: 8.49 * s, y: 10.33 * s))
            p.addCurve(to: CGPoint(x: 9.61 * s, y: 7.37 * s), control1: CGPoint(x: 9.68 * s, y: 8.79 * s), control2: CGPoint(x: 9.77 * s, y: 8.08 * s))
            p.addCurve(to: CGPoint(x: 8.25 * s, y: 5.04 * s), control1: CGPoint(x: 9.43 * s, y: 6.55 * s), control2: CGPoint(x: 8.92 * s, y: 5.72 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 6.78 * s, y: 9.09 * s))
            p.addCurve(to: CGPoint(x: 5.99 * s, y: 8.24 * s), control1: CGPoint(x: 6.78 * s, y: 8.66 * s), control2: CGPoint(x: 6.49 * s, y: 8.38 * s))
            p.addCurve(to: CGPoint(x: 5.29 * s, y: 8.18 * s), control1: CGPoint(x: 5.76 * s, y: 8.18 * s), control2: CGPoint(x: 5.52 * s, y: 8.16 * s))
            p.addCurve(to: CGPoint(x: 5.75 * s, y: 8.99 * s), control1: CGPoint(x: 5.44 * s, y: 8.49 * s), control2: CGPoint(x: 5.6 * s, y: 8.76 * s))
            p.addCurve(to: CGPoint(x: 6.51 * s, y: 9.52 * s), control1: CGPoint(x: 6.16 * s, y: 9.57 * s), control2: CGPoint(x: 6.45 * s, y: 9.54 * s))
            p.addCurve(to: CGPoint(x: 6.78 * s, y: 9.09 * s), control1: CGPoint(x: 6.62 * s, y: 9.49 * s), control2: CGPoint(x: 6.78 * s, y: 9.34 * s))
            p.closeSubpath()
        }
    }
}

/// Official T3 Code monogram adapted from https://github.com/pingdotgg/t3code (MIT).
private nonisolated struct T3CodeLogoShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 4.53 * s, y: 11.27 * s))
            p.addLine(to: CGPoint(x: 4.53 * s, y: 5.87 * s))
            p.addLine(to: CGPoint(x: 2.4 * s, y: 5.87 * s))
            p.addLine(to: CGPoint(x: 2.4 * s, y: 4.62 * s))
            p.addLine(to: CGPoint(x: 8.19 * s, y: 4.62 * s))
            p.addLine(to: CGPoint(x: 8.19 * s, y: 5.87 * s))
            p.addLine(to: CGPoint(x: 6.06 * s, y: 5.87 * s))
            p.addLine(to: CGPoint(x: 6.06 * s, y: 11.27 * s))
            p.addLine(to: CGPoint(x: 4.53 * s, y: 11.27 * s))
            p.closeSubpath()
            p.move(to: CGPoint(x: 10.85 * s, y: 11.38 * s))
            p.addCurve(to: CGPoint(x: 9.47 * s, y: 11.2 * s), control1: CGPoint(x: 10.39 * s, y: 11.38 * s), control2: CGPoint(x: 9.93 * s, y: 11.32 * s))
            p.addCurve(to: CGPoint(x: 8.31 * s, y: 10.67 * s), control1: CGPoint(x: 9.02 * s, y: 11.07 * s), control2: CGPoint(x: 8.63 * s, y: 10.9 * s))
            p.addLine(to: CGPoint(x: 8.91 * s, y: 9.49 * s))
            p.addCurve(to: CGPoint(x: 9.79 * s, y: 9.93 * s), control1: CGPoint(x: 9.16 * s, y: 9.67 * s), control2: CGPoint(x: 9.46 * s, y: 9.82 * s))
            p.addCurve(to: CGPoint(x: 10.81 * s, y: 10.09 * s), control1: CGPoint(x: 10.13 * s, y: 10.03 * s), control2: CGPoint(x: 10.47 * s, y: 10.09 * s))
            p.addCurve(to: CGPoint(x: 11.72 * s, y: 9.86 * s), control1: CGPoint(x: 11.2 * s, y: 10.09 * s), control2: CGPoint(x: 11.5 * s, y: 10.01 * s))
            p.addCurve(to: CGPoint(x: 12.05 * s, y: 9.23 * s), control1: CGPoint(x: 11.94 * s, y: 9.71 * s), control2: CGPoint(x: 12.05 * s, y: 9.5 * s))
            p.addCurve(to: CGPoint(x: 11.76 * s, y: 8.64 * s), control1: CGPoint(x: 12.05 * s, y: 8.98 * s), control2: CGPoint(x: 11.95 * s, y: 8.78 * s))
            p.addCurve(to: CGPoint(x: 10.81 * s, y: 8.42 * s), control1: CGPoint(x: 11.56 * s, y: 8.49 * s), control2: CGPoint(x: 11.25 * s, y: 8.42 * s))
            p.addLine(to: CGPoint(x: 10.11 * s, y: 8.42 * s))
            p.addLine(to: CGPoint(x: 10.11 * s, y: 7.4 * s))
            p.addLine(to: CGPoint(x: 11.96 * s, y: 5.3 * s))
            p.addLine(to: CGPoint(x: 12.13 * s, y: 5.85 * s))
            p.addLine(to: CGPoint(x: 8.65 * s, y: 5.85 * s))
            p.addLine(to: CGPoint(x: 8.65 * s, y: 4.62 * s))
            p.addLine(to: CGPoint(x: 13.3 * s, y: 4.62 * s))
            p.addLine(to: CGPoint(x: 13.3 * s, y: 5.62 * s))
            p.addLine(to: CGPoint(x: 11.45 * s, y: 7.72 * s))
            p.addLine(to: CGPoint(x: 10.68 * s, y: 7.27 * s))
            p.addLine(to: CGPoint(x: 11.12 * s, y: 7.27 * s))
            p.addCurve(to: CGPoint(x: 12.97 * s, y: 7.82 * s), control1: CGPoint(x: 11.94 * s, y: 7.27 * s), control2: CGPoint(x: 12.56 * s, y: 7.45 * s))
            p.addCurve(to: CGPoint(x: 13.6 * s, y: 9.23 * s), control1: CGPoint(x: 13.39 * s, y: 8.19 * s), control2: CGPoint(x: 13.6 * s, y: 8.66 * s))
            p.addCurve(to: CGPoint(x: 13.31 * s, y: 10.29 * s), control1: CGPoint(x: 13.6 * s, y: 9.61 * s), control2: CGPoint(x: 13.5 * s, y: 9.96 * s))
            p.addCurve(to: CGPoint(x: 12.4 * s, y: 11.08 * s), control1: CGPoint(x: 13.11 * s, y: 10.61 * s), control2: CGPoint(x: 12.81 * s, y: 10.87 * s))
            p.addCurve(to: CGPoint(x: 10.85 * s, y: 11.38 * s), control1: CGPoint(x: 12 * s, y: 11.28 * s), control2: CGPoint(x: 11.48 * s, y: 11.38 * s))
            p.closeSubpath()
        }
    }
}

private struct CindyGlyph: View {
    var body: some View {
        ZStack {
            CindyArcShape().stroke(style: StrokeStyle(lineWidth: Theme.Size.lineMedium, lineCap: .round))
            CindyDotShape().fill()
        }
    }
}

private nonisolated struct CindyArcShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.addArc(center: CGPoint(x: 8 * s, y: 8 * s), radius: 4.4 * s,
                     startAngle: .degrees(45), endAngle: .degrees(315), clockwise: false)
        }
    }
}

private nonisolated struct CindyDotShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        let r = 1.4 * s
        return Path { p in
            p.addEllipse(in: CGRect(x: 11.9 * s - r, y: 8 * s - r, width: r * 2, height: r * 2))
        }
    }
}

private nonisolated struct TernGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 2.5 * s, y: 5.4 * s))
            p.addLine(to: CGPoint(x: 8.0 * s, y: 10.6 * s))
            p.addLine(to: CGPoint(x: 13.5 * s, y: 5.4 * s))
        }
    }
}

private nonisolated struct RexGlyph: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 2.8 * s, y: 11.4 * s))
            p.addLine(to: CGPoint(x: 4.2 * s, y: 5.2 * s))
            p.addLine(to: CGPoint(x: 8.0 * s, y: 8.2 * s))
            p.addLine(to: CGPoint(x: 11.8 * s, y: 5.2 * s))
            p.addLine(to: CGPoint(x: 13.2 * s, y: 11.4 * s))
            p.closeSubpath()
        }
    }
}

private struct BotmuxGlyph: View {
    var body: some View {
        ZStack {
            BotmuxLinksShape().stroke(style: StrokeStyle(lineWidth: Theme.Size.lineMedium, lineCap: .round, lineJoin: .round))
            BotmuxNodesShape().fill()
        }
    }
}

private nonisolated struct BotmuxLinksShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        return Path { p in
            p.move(to: CGPoint(x: 5.0 * s, y: 5.2 * s))
            p.addLine(to: CGPoint(x: 11.0 * s, y: 8.0 * s))
            p.addLine(to: CGPoint(x: 5.0 * s, y: 10.8 * s))
        }
    }
}

private nonisolated struct BotmuxNodesShape: Shape {
    func path(in rect: CGRect) -> Path {
        let s = min(rect.width, rect.height) / 16
        let rSmall = 1.5 * s
        let rLarge = 1.7 * s
        return Path { p in
            p.addEllipse(in: CGRect(x: 4.6 * s - rSmall, y: 5.2 * s - rSmall, width: rSmall * 2, height: rSmall * 2))
            p.addEllipse(in: CGRect(x: 4.6 * s - rSmall, y: 10.8 * s - rSmall, width: rSmall * 2, height: rSmall * 2))
            p.addEllipse(in: CGRect(x: 11.4 * s - rLarge, y: 8.0 * s - rLarge, width: rLarge * 2, height: rLarge * 2))
        }
    }
}
