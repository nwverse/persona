import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Settings › Notifications › Extension alerts (#13402): the model is hidden without the hub feature, loads the
/// generated category list, toggles the existing notification-categories contribution PUT optimistically and puts the
/// switch back with a message when the hub refuses. Tests run in zh-Hans like the rest of PersonaTests.
@MainActor
struct ExtensionAlertsModelTests {
    private static let categoriesPath = "/api/v1/extensions/-/notification-categories"
    private static let putPath = "/api/v1/extensions/health-reminders/-/contributions/notification_categories/hydration"

    private static let categoriesJSON = #"""
    {"categories":[
      {"extension":"health-reminders","extension_name":"Health reminders","id":"medication","title":"Medication reminders","priority":"P0","enabled":true,"can_disable":false},
      {"extension":"health-reminders","extension_name":"Health reminders","id":"hydration","title":"Water reminders","priority":"P1","enabled":true,"can_disable":true}
    ]}
    """#

    /// A minimal but valid GET detail answer for the contribution PUT's decoded `HubExtensionDetail`.
    private static let detailJSON = #"{"id":"health-reminders","name":"Health reminders","kind":"extension","status":"running","enabled":true}"#

    private func client(_ hub: FakeHub) -> APIClient {
        var api = hub.client
        api.extensionsAPI = true
        return api
    }

    private func makeModel(api: APIClient, features: Set<String> = ["extension_notify_categories"],
                           fullCredentials: @escaping () -> Bool = { true }) -> ExtensionAlertsModel {
        ExtensionAlertsModel(deps: .init(api: { api }, features: { features }, fullCredentials: fullCredentials))
    }

    private func jsonBody(_ request: LocalRequest?) throws -> [String: Any] {
        let data = try #require(request?.body)
        return try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    @Test func hiddenWithoutTheFeatureAndFetchesNothing() async {
        let hub = FakeHub()
        hub.on("GET", Self.categoriesPath, json: Self.categoriesJSON)
        let api = client(hub)
        let model = makeModel(api: api, features: [])

        await model.load()

        #expect(!model.featureAvailable)
        #expect(!model.showsSection)
        #expect(model.categories.isEmpty)
        #expect(hub.sent("GET", Self.categoriesPath).isEmpty, "no list request behind the feature gate")
    }

    @Test func loadsCategoriesAndRespectsCanDisableAndCredentials() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.categoriesPath, json: Self.categoriesJSON)
        let api = client(hub)
        let model = makeModel(api: api)

        await model.load()

        #expect(model.showsSection)
        #expect(model.categories.count == 2)
        let required = try #require(model.categories.first { $0.id.rawValue == "medication" })
        let optional = try #require(model.categories.first { $0.id.rawValue == "hydration" })
        #expect(required.canDisable == false)
        #expect(model.canToggle(required) == false, "a category the product requires has no switch")
        #expect(model.canToggle(optional) == true)

        let limited = makeModel(api: api, fullCredentials: { false })
        await limited.load()
        let limitedOptional = try #require(limited.categories.first { $0.id.rawValue == "hydration" })
        #expect(limited.canToggle(limitedOptional) == false, "devices without full credentials see the switch disabled")
    }

    @Test func theListRoute404DecodesAsNilAndHidesTheSection() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.categoriesPath) { _ in throw APIError(status: 404, message: "no route") }
        let api = client(hub)

        let answer = try await api.extensionAlertCategories()
        #expect(answer == nil)

        let model = makeModel(api: api)
        await model.load()
        #expect(!model.showsSection && model.categories.isEmpty)
    }

    @Test func togglesOptimisticallyThroughTheContributionPut() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.categoriesPath, json: Self.categoriesJSON)
        hub.on("PUT", Self.putPath) { _ in Data(Self.detailJSON.utf8) }
        let api = client(hub)
        let model = makeModel(api: api)
        await model.load()
        let hydration = try #require(model.categories.first { $0.id.rawValue == "hydration" })
        #expect(model.isOn(hydration) == true)

        await model.set(hydration, on: false)

        #expect(model.isOn(hydration) == false, "the row shows the new state at once")
        #expect(model.error == nil)
        let sent = try #require(hub.sent("PUT", Self.putPath).first)
        let body = try jsonBody(sent)
        #expect(body["enabled"] as? Bool == false)
        #expect(hub.sent("PUT", Self.putPath).count == 1)
    }

    @Test func aRefusedToggleIsPutBackWithTheReason() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.categoriesPath, json: Self.categoriesJSON)
        hub.on("PUT", Self.putPath) { _ in throw APIError(status: 500, message: "down") }
        let api = client(hub)
        let model = makeModel(api: api)
        await model.load()
        let category = try #require(model.categories.first { $0.id.rawValue == "hydration" })

        await model.set(category, on: false)

        #expect(model.isOn(category) == true, "the optimistic switch reverts")
        #expect(model.error?.contains("down") == true)
        // The failure sentence ships in zh-Hans (the test scheme language) with the design's exact prefix.
        #expect(model.error?.contains("无法更改这类提醒") == true)
        #expect(model.changing.isEmpty, "the in-flight guard clears")
    }

    @Test func aToggleForADisabledCategoryDoesNotSend() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.categoriesPath, json: Self.categoriesJSON)
        hub.on("PUT", Self.putPath) { _ in Data(Self.detailJSON.utf8) }
        let api = client(hub)
        let model = makeModel(api: api)
        await model.load()
        let required = try #require(model.categories.first { $0.id.rawValue == "medication" })

        await model.set(required, on: false)

        #expect(hub.sent("PUT", Self.putPath).isEmpty)
        #expect(model.isOn(required) == true)
    }
}
