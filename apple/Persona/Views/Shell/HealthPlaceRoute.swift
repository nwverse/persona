import Foundation
import Observation
import PersonaWire

/// Official Health extension home slot coordinates (`extensions/health/persona-extension.json`).
nonisolated enum HealthExtensionRoute {
    static let extensionID = "health"
    static let homeUIID = "home"
    static let navPlacement = "nav_page"
    /// Minimum declarative extension page UI version required for `health/home` takeover.
    /// iOS advertises v18 and visionOS advertises v8 (`ExtensionUIContext.pageVersion`);
    /// lower surfaces (watch/widgets at v3) fall back to legacy views.
    static let minPageVersion = 8
}

/// Resolved presentation mode for `HealthPlacePage` (#41753, part of #38391).
nonisolated enum HealthPlaceRouteMode: String, Equatable, Sendable {
    /// Default Manager advertises the official `health/home` `nav_page` extension slot.
    case extensionHome
    /// Demo mode, offline, older/unmigrated Manager, or runtime unsupported fallback -> legacy `HealthView`.
    case legacy
    /// Modular Hub with Health disabled or uninstalled with data retained -> permanent read-only history & export.
    case readOnlyHistory
}

/// Companion switcher tabs offered on iOS while `extensionHome` is active.
nonisolated enum HealthPlaceRouteTab: String, CaseIterable, Identifiable, Equatable, Sendable {
    case extensionHome
    case workspace
    case history

    var id: String { rawValue }
}

nonisolated struct HealthPlaceRouteInput: Equatable, Sendable {
    var isDemo: Bool
    var connected: Bool
    var features: Set<String>
    var hasLegacyModulePage: Bool
    var hasExtensionHomeSlot: Bool
    var extensionSlotsReady: Bool
    var extensionHomeUnsupported: Bool = false
    var pageVersion: Int = ExtensionUIContext.pageVersion
}

/// Pure route resolution for Health entry takeover, legacy Manager auto-fallback, and read-only history mode.
nonisolated enum HealthPlaceRouteResolver {
    static func supportsExtensionUISlots(_ features: Set<String>) -> Bool {
        features.hasExtensionFeature("ui_slots")
    }

    static func hasHealthExtensionHomeSlot(in places: [ExtensionUIPlace]) -> Bool {
        places.contains { place in
            place.owner == HealthExtensionRoute.extensionID
                && place.id == HealthExtensionRoute.homeUIID
                && (place.placement.isEmpty || place.placement == HealthExtensionRoute.navPlacement)
        }
    }

    static func supportsExtensionHomePageVersion(_ version: Int) -> Bool {
        version >= HealthExtensionRoute.minPageVersion
    }

    static func resolve(_ input: HealthPlaceRouteInput) -> HealthPlaceRouteMode {
        if input.isDemo {
            return input.hasLegacyModulePage ? .legacy : .readOnlyHistory
        }
        if !input.connected {
            return input.hasLegacyModulePage ? .legacy : .readOnlyHistory
        }
        if supportsExtensionUISlots(input.features),
           supportsExtensionHomePageVersion(input.pageVersion),
           input.extensionSlotsReady,
           input.hasExtensionHomeSlot,
           !input.extensionHomeUnsupported {
            return .extensionHome
        }
        if input.hasLegacyModulePage {
            return .legacy
        }
        return .readOnlyHistory
    }

    static func defaultTab(for mode: HealthPlaceRouteMode) -> HealthPlaceRouteTab {
        switch mode {
        case .extensionHome: .extensionHome
        case .legacy: .workspace
        case .readOnlyHistory: .history
        }
    }

    static func availableTabs(for mode: HealthPlaceRouteMode, hasLegacyModulePage: Bool) -> [HealthPlaceRouteTab] {
        switch mode {
        case .extensionHome:
            hasLegacyModulePage ? [.extensionHome, .workspace, .history] : [.extensionHome, .history]
        case .legacy:
            [.workspace]
        case .readOnlyHistory:
            [.history]
        }
    }

    static func isTabAvailable(_ tab: HealthPlaceRouteTab, in mode: HealthPlaceRouteMode, hasLegacyModulePage: Bool) -> Bool {
        availableTabs(for: mode, hasLegacyModulePage: hasLegacyModulePage).contains(tab)
    }
}

/// Probes the Health space's default Manager for the `health/home` `nav_page` extension contribution.
///
/// Reuses `ExtensionSlots.shared` when the active scope already targets the default Manager, and otherwise
/// queries `api.manager(nil).extensionCatalog(placement: "nav_page")` so selecting a secondary Manager in the
/// sidebar never breaks default-Manager Health takeover or leaks secondary-Manager slots.
@MainActor @Observable final class HealthExtensionHomeProbe {
    struct Deps {
        var api: () -> APIClient?
        var slotsScope: () -> ExtensionSlots.Scope?
        var slotsPages: () -> [ExtensionUIPlace]
        var fetchDefaultNavPages: (APIClient) async throws -> [ExtensionUIPlace]

        static func live(app: AppModel = .shared, slots: ExtensionSlots = .shared) -> Deps {
            Deps(
                api: { app.api },
                slotsScope: { slots.scope },
                slotsPages: { slots.pages },
                fetchDefaultNavPages: { api in
                    let catalog = try await api.manager(nil).extensionCatalog(placement: HealthExtensionRoute.navPlacement)
                    return catalog.map(\.place)
                }
            )
        }
    }

    nonisolated struct ScopeKey: Hashable, Sendable {
        var hubGroup: String
        var hubHellos: Int
        var isDemo: Bool
        var connected: Bool
        var slotsSupported: Bool
        var assistantManagerID: String?
    }

    private(set) var ready = false
    private(set) var hasExtensionHome = false
    private(set) var extensionHomeUnsupported = false
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var probedScope: ScopeKey?
    @ObservationIgnored private let deps: Deps

    init(deps: Deps = .live()) {
        self.deps = deps
    }

    func markExtensionHomeUnsupported() {
        extensionHomeUnsupported = true
    }

    func syncFromSharedSlots(scope: ScopeKey) {
        guard !scope.isDemo, scope.connected, scope.slotsSupported, scope.assistantManagerID == nil else { return }
        guard let loaded = deps.slotsScope(),
              loaded.group == scope.hubGroup,
              loaded.manager == nil else { return }
        let hasHome = HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: deps.slotsPages())
        if !ready || hasExtensionHome != hasHome || probedScope != scope {
            probedScope = scope
            ready = true
            hasExtensionHome = hasHome
            if !hasHome { extensionHomeUnsupported = false }
        }
    }

    func probe(scope: ScopeKey, force: Bool = false) async {
        if !force, probedScope == scope, ready { return }
        generation += 1
        let current = generation
        if probedScope?.hubGroup != scope.hubGroup || probedScope?.hubHellos != scope.hubHellos {
            extensionHomeUnsupported = false
        }
        probedScope = scope

        guard !scope.isDemo, scope.connected, scope.slotsSupported else {
            ready = true
            hasExtensionHome = false
            return
        }

        if scope.assistantManagerID == nil,
           let loaded = deps.slotsScope(),
           loaded.group == scope.hubGroup,
           loaded.manager == nil {
            ready = true
            hasExtensionHome = HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: deps.slotsPages())
            return
        }

        guard let api = deps.api() else {
            ready = true
            hasExtensionHome = false
            return
        }

        ready = false
        do {
            let places = try await deps.fetchDefaultNavPages(api)
            guard !Task.isCancelled, generation == current, probedScope == scope else { return }
            hasExtensionHome = HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: places)
            ready = true
        } catch {
            guard !Task.isCancelled, generation == current, probedScope == scope else { return }
            hasExtensionHome = false
            ready = true
        }
    }
}
