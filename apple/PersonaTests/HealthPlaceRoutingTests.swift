import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing
@testable import Persona

/// Health as a place of its own (#24916, docs/apple/ios.md「Tab Bar layout」): its card opens it inside More, which
/// means the route is handed to More's stack and taken once, the place is left as its first message goes, and the
/// picks the two composers write are one set.
@MainActor
struct HealthPlaceRoutingTests {
    @Test func aRouteForMoreBringsMoreUpAndIsTakenOnce() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        #expect(shell.moreShown, "More did not come up for the page routed into it")
        #expect(shell.takeMoreRoute() == .health)
        #expect(shell.takeMoreRoute() == nil, "the next More built would have opened the page again")
    }

    @Test func aRouteAskedForTwiceOpensTwice() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.openInMore(.health)
        #expect(shell.takeMoreRoute() == .health, "asking again left the stack where it was")
    }

    @Test func handingTheFirstMessageOverLeavesMoreAtItsCards() {
        let shell = ShellState()
        shell.tabBar = true
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.moreDepth = 1 // Health is on More's stack
        let backs = shell.moreBackToRoot
        shell.leaveMoreToRoot()
        #expect(!shell.moreShown, "the conversation comes up on the Assistant page, not under More")
        #expect(shell.moreBackToRoot == backs + 1, "More, chosen again, would have been back on the page that was left")
    }

    @Test func leavingMoreFromItsCardsPopsNothing() {
        let shell = ShellState()
        shell.moreShown = true
        shell.moreDepth = 0
        let backs = shell.moreBackToRoot
        shell.leaveMoreToRoot()
        #expect(!shell.moreShown)
        #expect(shell.moreBackToRoot == backs, "nothing was pushed, so nothing had to be popped")
    }

    @Test func theAskCarriesTheMessageAndCountsTwice() {
        let shell = ShellState()
        shell.startInSpace(SpaceStartAsk(text: "how did I sleep", images: [], space: Session.healthSpace))
        #expect(shell.spaceStart?.ask.text == "how did I sleep")
        #expect(shell.spaceStart?.ask.space == Session.healthSpace)
        #expect(shell.spaceStart?.serial == 1)
        shell.startInSpace(SpaceStartAsk(text: "how did I sleep", images: [], space: Session.healthSpace))
        #expect(shell.spaceStart?.serial == 2, "the same message sent again has to count as a second ask")
    }

    /// One manager: Health starts on Persona's own pick, so a launcher picked on either page is the one it starts on.
    @Test func oneManagerGivesHealthPersonasOwnPick() {
        let picks = AssistantStarterPicks()
        picks.healthLauncherBinding(multi: false).wrappedValue = "codex"
        #expect(picks.launcher == "codex")
        #expect(picks.healthLauncher == nil)
        #expect(picks.healthLauncherBinding(multi: false).wrappedValue == "codex")
    }

    /// Several managers: Health keeps a pick of its own, and Persona's page is left as it was.
    @Test func severalManagersGiveHealthItsOwnPick() {
        let picks = AssistantStarterPicks()
        picks.launcher = "claude"
        picks.healthLauncherBinding(multi: true).wrappedValue = "codex"
        #expect(picks.healthLauncher == "codex")
        #expect(picks.launcher == "claude")
        picks.healthModelBinding(multi: true).wrappedValue = "opus"
        #expect(picks.healthModel == "opus")
        #expect(picks.model == nil)
    }

    /// The effort is one slot: it belongs to the page it was picked on, and every other page's composer reads "".
    @Test func theEffortBelongsToThePageItWasPickedOn() {
        let picks = AssistantStarterPicks()
        picks.effortBinding(in: Session.healthSpace).wrappedValue = "high"
        #expect(picks.effortBinding(in: Session.healthSpace).wrappedValue == "high")
        #expect(picks.effortBinding(in: nil).wrappedValue == "", "Persona's own composer took Health's pick")
        picks.effortBinding(in: nil).wrappedValue = "low"
        #expect(picks.effortBinding(in: Session.healthSpace).wrappedValue == "", "the pick moved to the page that made it")
        picks.effortBinding(in: nil).wrappedValue = ""
        #expect(picks.effort == nil, "cleared on its own page, the slot is free")
    }

    @Test func clearingAnotherPagesEffortLeavesItAlone() {
        let picks = AssistantStarterPicks()
        picks.effortBinding(in: Session.healthSpace).wrappedValue = "high"
        picks.effortBinding(in: nil).wrappedValue = ""
        #expect(picks.effort?.value == "high", "another page's empty composer cleared Health's pick")
    }

    /// Tapping a past Health conversation from More while `selectedTab` is already `.assistant` must still leave More
    /// and switch the Tab Bar selection back to Assistant (#39284).
    @Test func openingAPastHealthConversationFromMoreLeavesMoreAndShowsAssistant() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.openInMore(.health)
        _ = shell.takeMoreRoute()
        shell.moreDepth = 1
        #expect(shell.moreShown && ShellTabChoice(shell) == .more)
        #expect(model.selectedTab == .assistant)

        let key = SessionKey(machineID: "box", sessionID: "health-history-1")
        model.openAssistantConversation(key)
        #expect(!shell.moreShown, "tapping a past Health conversation stayed stuck on More")
        #expect(shell.pinShown == nil)
        #expect(shell.page == 0 && ShellTabChoice(shell) == .page(0))
        #expect(model.selectedTab == .assistant)
        #expect(model.assistantCurrent == key)
    }

    /// Tapping a past Health conversation from a pinned Health tab while `selectedTab` is already `.assistant` must
    /// leave the pin and show Assistant (#39284).
    @Test func openingAPastHealthConversationFromPinnedHealthLeavesThePin() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = true
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.setPins(["health"])
        shell.showPin("health")
        #expect(shell.pinShown == "health" && ShellTabChoice(shell) == .pin("health"))
        #expect(model.selectedTab == .assistant)

        let key = SessionKey(machineID: "box", sessionID: "health-history-2")
        model.openAssistantConversation(key)
        #expect(shell.pinShown == nil, "tapping a past Health conversation stayed stuck on the pinned Health tab")
        #expect(!shell.moreShown)
        #expect(shell.page == 0 && ShellTabChoice(shell) == .page(0))
        #expect(model.assistantCurrent == key)
    }

    /// In the Separate layout, More can still cover Assistant as an overlay; opening a past Health conversation leaves it (#39284).
    @Test func openingAPastHealthConversationFromSeparateMoreOverlayLeavesMore() {
        let model = AppModel()
        model.selectedTab = .assistant
        let shell = ShellState()
        shell.tabBar = false
        shell.attach(to: model)
        defer { shell.detach(from: model) }
        shell.showMore()
        #expect(shell.moreShown)

        let key = SessionKey(machineID: "box", sessionID: "health-history-3")
        model.openAssistantConversation(key)
        #expect(!shell.moreShown, "opening a past Health conversation left More covering Assistant")
        #expect(shell.page == 0)
        #expect(model.assistantCurrent == key)
    }

    // MARK: Health entry extension-home takeover, legacy Manager fallback & slot relocation (#41753)

    @Test func routeResolverTakesOverForExtensionHomeAndFallsBackForLegacyManagers() {
        // 1. Modern Manager with health/home nav_page slot active -> extensionHome takeover (both iOS v18 and visionOS v8).
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .extensionHome)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "extension_ui_slots"],
            hasLegacyModulePage: false,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 8
        )) == .extensionHome)

        // 2. Older / unmigrated Manager without extension_ui_slots or without health/home -> legacy fallback.
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: false,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .legacy)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: false,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .legacy)

        // 3. Demo mode or low protocol version (< 8) or runtime unsupported -> legacy fallback.
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: true,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .legacy)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            extensionHomeUnsupported: true,
            pageVersion: 18
        )) == .legacy)

        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "module.health", "extension_ui_slots"],
            hasLegacyModulePage: true,
            hasExtensionHomeSlot: true,
            extensionSlotsReady: true,
            pageVersion: 3
        )) == .legacy)

        // 4. Modular Hub with Health disabled / uninstalled with data retained -> permanent readOnlyHistory.
        #expect(HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: false,
            connected: true,
            features: ["modules", "extension_ui_slots"],
            hasLegacyModulePage: false,
            hasExtensionHomeSlot: false,
            extensionSlotsReady: true,
            pageVersion: 18
        )) == .readOnlyHistory)
    }

    @Test func extensionHomeProbeUsesDefaultManagerWhenSecondaryManagerIsSelected() async {
        let hub = FakeHub()
        var fetchedWithManagerHeader: String? = "unset"
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client.showing("mgr-secondary") },
            slotsScope: { ExtensionSlots.Scope(hub: hub.url.absoluteString, group: "home", manager: "mgr-secondary") },
            slotsPages: { [] },
            fetchDefaultNavPages: { api in
                let defaultAPI = api.manager(nil)
                fetchedWithManagerHeader = defaultAPI.routing("/api/v1/extensions/-/ui", [:])[APIClient.managerHeader]
                let json = #"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#
                let place = try JSON.decoder.decode(ExtensionUIPlace.self, from: Data(json.utf8))
                return [place]
            }
        ))

        let scope = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString,
            hubGroup: "home",
            hubHellos: 1,
            isDemo: false,
            connected: true,
            slotsSupported: true,
            defaultManagerID: "mgr-default"
        )
        await probe.probe(scope: scope)
        #expect(probe.ready == true)
        #expect(probe.hasExtensionHome == true)
        #expect(fetchedWithManagerHeader == nil)
    }

    @Test func extensionHomeProbeRevalidatesAndResetsUnsupportedWhenDefaultManagerChanges() async throws {
        let hub = FakeHub()
        let homePlace = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        var currentDefaultPages: [ExtensionUIPlace] = [homePlace]
        var fetchCount = 0
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client },
            slotsScope: { ExtensionSlots.Scope(hub: hub.url.absoluteString, group: "home", manager: nil) },
            // Stale shared slots still report the old default's `health/home` page.
            slotsPages: { [homePlace] },
            fetchDefaultNavPages: { _ in
                fetchCount += 1
                return currentDefaultPages
            }
        ))

        let scopeA = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString,
            hubGroup: "home",
            hubHellos: 1,
            isDemo: false,
            connected: true,
            slotsSupported: true,
            defaultManagerID: "mgr-a"
        )
        await probe.probe(scope: scopeA)
        #expect(probe.ready == true)
        #expect(probe.hasExtensionHome == true)

        probe.markExtensionHomeUnsupported()
        #expect(probe.extensionHomeUnsupported == true)

        // A `managers` push replaces the default manager with mgr-b (which does not offer health/home).
        currentDefaultPages = []
        let scopeB = HealthExtensionHomeProbe.ScopeKey(
            hubURL: hub.url.absoluteString,
            hubGroup: "home",
            hubHellos: 1,
            isDemo: false,
            connected: true,
            slotsSupported: true,
            defaultManagerID: "mgr-b"
        )
        await probe.probe(scope: scopeB)
        #expect(fetchCount == 1, "default manager switch must fetch fresh catalog instead of reusing stale shared slots")
        #expect(probe.extensionHomeUnsupported == false)
        #expect(probe.hasExtensionHome == false)
        #expect(probe.matches(scopeB) == true)
    }

    @Test func showsHealthDestinationRemainsVisibleUnderSecondaryManagerViaDefaultProbe() async throws {
        let hub = FakeHub()
        let homePlace = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(ServerConfig(url: hub.url, token: "synthetic"))
        model.handle(.hello(HubHello(features: ["modules", "extension_ui_slots"])), group: "")
        let rosterJSON = #"{"default":"mgr-default","managers":[{"id":"mgr-default","name":"Main"},{"id":"mgr-secondary","name":"Work"}]}"#
        let roster = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(rosterJSON.utf8)))
        model.managerRosters[""] = roster
        model.assistantPicks[""] = "mgr-secondary"
        #expect(model.assistantManagerID == "mgr-secondary")

        // Secondary manager's ExtensionSlots has no health/home contribution.
        let secondarySlots = ExtensionSlots(
            deps: ExtensionViewModel.Deps(api: { hub.client.showing("mgr-secondary").manager("mgr-secondary") }),
            features: { ["modules", "extension_ui_slots"] }
        )
        let probe = HealthExtensionHomeProbe(deps: .init(
            api: { hub.client.showing("mgr-secondary") },
            slotsScope: { secondarySlots.scope },
            slotsPages: { secondarySlots.pages },
            fetchDefaultNavPages: { _ in [homePlace] }
        ))
        let scope = HealthExtensionHomeProbe.scope(for: model)
        await probe.probe(scope: scope)

        #expect(model.hasDefaultHealthExtensionHome(probe: probe, slots: secondarySlots) == true)
        #expect(model.showsHealthDestination(probe: probe, slots: secondarySlots) == true)
    }

    #if os(iOS) && canImport(PersonaNavigationSchedules)
    @Test func sidebarCatalogSuppressesDuplicateHealthExtensionHomeWhenFixedHealthIsShown() throws {
        let healthHome = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"home","title":"Health","placement":"nav_page","extension":"health"}"#.utf8)
        )
        let other = try JSON.decoder.decode(
            ExtensionUIPlace.self,
            from: Data(#"{"id":"board","title":"Board","placement":"nav_page","extension":"custom"}"#.utf8)
        )

        let withFixedHealth = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: false,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: true,
            extensionPages: [healthHome, other]
        )
        #expect(withFixedHealth.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(!withFixedHealth.contains { $0.id == SidebarNavigationCatalog.healthExtensionHome })
        #expect(withFixedHealth.contains { $0.id == SidebarNavigationCatalog.extensionID(for: other) })
        #expect(SidebarNavigationCatalog.resolve(SidebarNavigationCatalog.healthExtensionHome, in: withFixedHealth)?.id == SidebarNavigationCatalog.health)

        let withoutFixedHealth = SidebarNavigationCatalog.availablePages(
            hasMessages: false,
            hasStarred: false,
            hasTodos: false,
            todosSplit: false,
            hasPersonalTodos: false,
            hasHealth: false,
            extensionPages: [healthHome, other]
        )
        #expect(!withoutFixedHealth.contains { $0.id == SidebarNavigationCatalog.health })
        #expect(withoutFixedHealth.contains { $0.id == SidebarNavigationCatalog.healthExtensionHome })
    }
    #endif

    @Test func healthModuleNoLongerRegistersHealthSettingsSlot() {
        #if PERSONA_MODULE_HEALTH
        let module = HealthModule()
        #expect(module.descriptor.slots == [.shellPlaces])
        let registry = ModuleRegistry<PersonaHostApp>(
            modules: [module],
            isEnabled: { _ in true },
            hub: HubModules(hello: ["modules", "module.health"])
        )
        #expect(registry.shellPage(id: SidebarRoute.healthPage) != nil)
        #expect(registry.views(at: .healthSettings).isEmpty)
        #endif
    }
}
