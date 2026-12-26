import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing

@MainActor struct RecommendationUpdateHostTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let global = UIPlacementScope("global")

    @Test(arguments: AppleUIPlacementScope.allCases)
    func recommendationUpdateUsesServerPlanAndHidesOnLegacyHub(scope: AppleUIPlacementScope) async throws {
        let clientScope = UIPlacementScope(scope.rawValue)
        let header = ConversationHeaderPlacement.region.id
        let terminal = ConversationHeaderPlacement.terminal.id
        let layout = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: global, regionId: header, entries: [
                UIPlacementEntry(id: terminal, binding: UIPlacementBinding(hosts: ["web", "ios", "macos"]), visibility: .more),
            ])]
        )
        var applied = layout
        applied.revision = UIPlacementRevision("rev-2")
        applied.baseline = [UIPlacementBucket(scope: global, regionId: header, entries: [
            UIPlacementEntry(id: terminal, binding: UIPlacementBinding(hosts: ["web", "ios", "macos"]), visibility: .pinned),
        ])]
        let undo = UIPlacementProtectedUndo(revision: applied.revision, scopes: [clientScope])
        let recommendation = UIPlacementRecommendation(digest: "digest-host", baseline: applied.baseline)
        let serverPlan = UIPlacementPlan(
            owner: owner, revision: layout.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "server-plan-1",
            changes: [
                UIPlacementPlanChange(key: "srv:terminal", regionId: header, id: terminal, leaf: .visibility,
                                      writeScope: clientScope, current: .init(visibility: .more),
                                      target: .init(visibility: .pinned), state: .update),
            ]
        )
        var currentLayout = layout
        var currentUndo: UIPlacementProtectedUndo?
        var patches: [UIPlacementPatch] = []
        let reader = AppleShellPlacements.makeReader(for: scope)
        let hello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature, UIPlacementHello.planFeature],
                                     owner: owner)
        await reader.hello(hello, write: { patch in
            patches.append(patch)
            currentLayout = applied
            currentUndo = undo
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }, readPlan: { _, _ in
            try JSON.encoder.encode(serverPlan)
        }) {
            try JSON.encoder.encode(State(layout: currentLayout, recommendation: recommendation, protectedUndo: currentUndo))
        }?.value

        let plan = try #require(await reader.refreshRecommendationPlan())
        #expect(plan == serverPlan)
        #expect(await reader.applyRecommendationUpdate(selecting: plan.defaultSelection) == .applied)
        #expect(patches.count == 1)
        #expect(patches.first?.operations == [.applyPlan(UIPlacementApplyPlan(
            revision: layout.revision, planDigest: "server-plan-1", scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), selected: ["srv:terminal"]
        ))])
        #expect(reader.protectedUndo == undo)

        // Legacy Hub without ui_placements_plan_v1 hides recommendation plan cleanly.
        let legacyHello = UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)
        await reader.hello(legacyHello) {
            try JSON.encoder.encode(State(layout: layout, recommendation: recommendation))
        }?.value
        #expect(!reader.planSupported)
        #expect(reader.recommendationPlan == nil)
    }

    private struct State: Encodable {
        let layout: UIPlacementLayout
        let recommendation: UIPlacementRecommendation
        var protectedUndo: UIPlacementProtectedUndo? = nil

        enum CodingKeys: String, CodingKey {
            case layout, recommendation
            case protectedUndo = "protected_undo"
        }
    }
}
