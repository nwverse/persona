import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementPlanTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let header = UIPlacementRegionID("core/conversation.header")
    private let process = UIPlacementRegionID("core/message.process-blocks")
    private let files = UIPlacementID("core/conversation.files")
    private let newChat = UIPlacementID("core/conversation.new-chat")
    private let background = UIPlacementID("core/message.background-activity")

    private var planHello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature, UIPlacementHello.planFeature],
                         owner: owner)
    }

    private var legacyHello: UIPlacementHello {
        UIPlacementHello(features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature], owner: owner)
    }

    private func makeReader(scope: AppleUIPlacementScope = .iPhone) -> UIPlacementReader {
        UIPlacementReader(scope: scope, region: UIPlacementRegion(id: header, entries: [files, newChat]),
                          additionalRegions: [UIPlacementRegion(id: process, entries: [background])])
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

    @Test func sharedPlanFixtureDecodesAllLeavesStatesAndBatchExclusiveApplyPlan() throws {
        struct Fixture: Decodable {
            let name: String
            let input: Input
            let expected: Expected
            struct Input: Decodable { let patch: UIPlacementPatch }
            struct Expected: Decodable { let plan: UIPlacementPlan }
        }
        let cases = try placementFixtures("plan", as: Fixture.self)
        #expect(cases.count >= 2)
        let recCase = try #require(cases.first { $0.expected.plan.source.kind == .recommendation })
        let plan = recCase.expected.plan
        #expect(!plan.planDigest.isEmpty)
        #expect(plan.changes.contains { $0.state == .new && $0.defaultSelected })
        #expect(plan.changes.contains { $0.state == .update && $0.defaultSelected })
        #expect(plan.changes.contains { $0.state == .overrides && !$0.defaultSelected })
        #expect(plan.changes.contains { $0.state == .dormant && !$0.defaultSelected })
        let entryVariantChange = try #require(plan.changes.first { $0.leaf == .entryVariant })
        #expect(entryVariantChange.current?.entryVariant == UIPlacementEntryVariantID("compact"))
        #expect(entryVariantChange.target.entryVariant == UIPlacementEntryVariantID("full"))
        let regionVariantChange = try #require(plan.changes.first { $0.leaf == .variant })
        #expect(regionVariantChange.current?.variant == UIPlacementVariantID("standard"))
        #expect(regionVariantChange.target.variant == UIPlacementVariantID("dense"))
        #expect(recCase.input.patch.operations.count == 1)
        #expect(recCase.input.patch.operations.first?.op == "apply_plan")

        // Preset fixture verifies split `timeline_changes` array and combined `apply_plan.selected` keys.
        let presetCase = try #require(cases.first { $0.expected.plan.source.kind == .preset })
        let presetPlan = presetCase.expected.plan
        #expect(presetPlan.timelineChangesList.count == 2)
        #expect(presetPlan.timelineChangesList[0].classId == .modeChange)
        #expect(presetPlan.timelineChangesList[0].current == .outside)
        #expect(presetPlan.timelineChangesList[0].target == .inside)
        #expect(presetPlan.timelineChangesList[1].classId == .patrolFollowup)
        #expect(presetPlan.timelineChangesList[1].current == nil)
        #expect(presetPlan.timelineChangesList[1].target == .inside)
        #expect(presetPlan.defaultSelection == Set([
            "core/agents.history-actions::limit",
            "timeline:mode_change:position",
            "timeline:patrol_followup:position",
        ]))
        #expect(presetPlan.selectedKeys(from: presetPlan.defaultSelection) == [
            "core/agents.history-actions::limit",
            "timeline:mode_change:position",
            "timeline:patrol_followup:position",
        ])
        if case .applyPlan(let op) = presetCase.input.patch.operations.first {
            #expect(op.selected == [
                "core/agents.history-actions::limit",
                "timeline:mode_change:position",
                "timeline:patrol_followup:position",
            ])
        } else {
            Issue.record("expected apply_plan in preset fixture")
        }
    }

    @Test func recommendationAndPresetPlansUseServerEndpointsOpaqueKeysAndProtectedUndo() async throws {
        let scope = AppleUIPlacementScope.iPhone
        let clientScope = UIPlacementScope(scope.rawValue)
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header,
                                         entries: [UIPlacementEntry(id: files, binding: binding, visibility: .pinned)])]
        )
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1",
            baseline: initial.baseline,
            presets: [UIPlacementPreset(id: .compactFocus, overrides: [])]
        )
        var applied = initial
        applied.revision = UIPlacementRevision("rev-2")
        applied.overrides = [UIPlacementBucket(scope: clientScope, regionId: header,
                                               entries: [UIPlacementEntry(id: files, visibility: .more)])]
        var restored = initial
        restored.revision = UIPlacementRevision("rev-3")
        let undo = UIPlacementProtectedUndo(revision: applied.revision, scopes: [clientScope], presetId: .compactFocus)

        let recPlan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "plan-rec-1",
            changes: [
                UIPlacementPlanChange(key: "opaque/new/key", regionId: header, id: newChat, leaf: .binding,
                                      writeScope: clientScope, target: .init(visibility: .more), state: .new),
                UIPlacementPlanChange(key: "opaque/override/key", regionId: header, id: files, leaf: .visibility,
                                      writeScope: clientScope, current: .init(visibility: .pinned),
                                      target: .init(visibility: .more), state: .overrides),
                UIPlacementPlanChange(key: "opaque/dormant/key", regionId: process, id: background, leaf: .visibility,
                                      writeScope: UIPlacementScope("global"), target: .init(visibility: .hidden), state: .dormant),
            ],
            timelineChanges: [
                UIPlacementTimelinePlanChange(key: "opaque/timeline/patrol", classId: .patrolFollowup,
                                              writeScope: UIPlacementScope("global"), current: .outside,
                                              target: .inside, state: .update),
            ]
        )
        let presetPlan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .preset, presetId: .compactFocus), planDigest: "plan-preset-1",
            changes: [
                UIPlacementPlanChange(key: "opaque/preset/1", regionId: header, id: files, leaf: .visibility,
                                      writeScope: clientScope, current: .init(visibility: .pinned),
                                      target: .init(visibility: .more), state: .update),
            ],
            timelineChanges: [
                UIPlacementTimelinePlanChange(key: "opaque/preset/timeline", classId: .modeChange,
                                              writeScope: UIPlacementScope("global"), current: .outside,
                                              target: .inside, state: .update),
            ]
        )

        var currentLayout = initial
        var currentUndo: UIPlacementProtectedUndo?
        var patches: [UIPlacementPatch] = []
        var planRequests: [UIPlacementPlanSource] = []
        let reader = makeReader(scope: scope)
        await reader.hello(planHello, write: { patch in
            patches.append(patch)
            if patch.operations.first?.op == "undo_grouped_adoption" {
                currentLayout = restored
                currentUndo = nil
                return try JSON.encoder.encode(UIPlacementReceipt(layout: restored))
            }
            currentLayout = applied
            currentUndo = undo
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }, readPlan: { _, source in
            planRequests.append(source)
            if currentLayout.revision == applied.revision {
                let empty = UIPlacementPlan(owner: owner, revision: applied.revision, scope: clientScope,
                                            source: source, planDigest: "empty-digest", changes: [])
                return try JSON.encoder.encode(empty)
            }
            return try JSON.encoder.encode(source.kind == .preset ? presetPlan : recPlan)
        }) {
            try JSON.encoder.encode(State(layout: currentLayout, recommendation: recommendation, protectedUndo: currentUndo))
        }?.value

        #expect(reader.planSupported)
        #expect(reader.presets.map(\.id) == [.compactFocus])
        let loadedPlan = try #require(await reader.refreshRecommendationPlan())
        #expect(loadedPlan.defaultSelection == Set(["opaque/new/key", "opaque/timeline/patrol"]))
        #expect(loadedPlan.safeCount == 2 && loadedPlan.overrideCount == 1 && loadedPlan.dormantCount == 1)
        #expect(loadedPlan.globalChangeCount == 2)
        #expect(loadedPlan.totalChangeCount == 4)
        #expect(loadedPlan.containsKey("opaque/timeline/patrol"))

        // Apply recommendation with explicit opaque keys combining placement and timeline changes.
        let recOutcome = await reader.applyRecommendationUpdate(selecting: ["opaque/override/key", "opaque/new/key", "opaque/timeline/patrol"])
        #expect(recOutcome == .applied)
        let firstPatch = try #require(patches.first)
        #expect(firstPatch.presetId == nil)
        #expect(firstPatch.operations == [.applyPlan(UIPlacementApplyPlan(
            revision: initial.revision, planDigest: "plan-rec-1", scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation),
            selected: ["opaque/new/key", "opaque/override/key", "opaque/timeline/patrol"]
        ))])
        #expect(reader.protectedUndo == undo)

        // Undo restores pre-image and clears protected undo.
        #expect(await reader.undoProtectedChange() == .restored)
        #expect(reader.protectedUndo == nil)

        // Apply preset using server plan endpoint.
        currentLayout = initial
        await reader.hello(planHello, write: { patch in
            patches.append(patch)
            currentLayout = applied
            currentUndo = undo
            return try JSON.encoder.encode(UIPlacementReceipt(layout: applied, protectedUndo: undo))
        }, readPlan: { _, source in
            planRequests.append(source)
            return try JSON.encoder.encode(source.kind == .preset ? presetPlan : recPlan)
        }) {
            try JSON.encoder.encode(State(layout: currentLayout, recommendation: recommendation, protectedUndo: currentUndo))
        }?.value

        let fetchedPreset = try #require(await reader.fetchPresetPlan(.compactFocus))
        #expect(fetchedPreset == presetPlan)
        #expect(await reader.applyPreset(.compactFocus, plan: fetchedPreset) == .applied)
        #expect(patches.last?.operations == [.applyPlan(UIPlacementApplyPlan(
            revision: initial.revision, planDigest: "plan-preset-1", scope: clientScope,
            source: UIPlacementPlanSource(kind: .preset, presetId: .compactFocus),
            selected: ["opaque/preset/1", "opaque/preset/timeline"]
        ))])
        #expect(planRequests.contains(UIPlacementPlanSource(kind: .preset, presetId: .compactFocus)))
    }

    @Test func planConflictRereadsOnceWithoutReplaying() async throws {
        let clientScope = UIPlacementScope("ios:compact")
        let initial = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1"))
        let latest = UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-2"))
        let recommendation = UIPlacementRecommendation(digest: "digest-1")
        let plan = UIPlacementPlan(
            owner: owner, revision: initial.revision, scope: clientScope,
            source: UIPlacementPlanSource(kind: .recommendation), planDigest: "stale-digest",
            changes: [UIPlacementPlanChange(key: "k1", regionId: header, id: files, leaf: .visibility,
                                            writeScope: clientScope, target: .init(visibility: .more), state: .new)]
        )
        var reads = 0
        var writes = 0
        let reader = makeReader()
        await reader.hello(planHello, write: { _ in
            writes += 1
            throw UIPlacementReader.HTTPFailure(status: 409, code: UIPlacementRejectCode.planConflict.rawValue)
        }, readPlan: { _, _ in
            try JSON.encoder.encode(plan)
        }) {
            reads += 1
            return try JSON.encoder.encode(State(layout: reads == 1 ? initial : latest, recommendation: recommendation))
        }?.value
        _ = await reader.refreshRecommendationPlan()
        #expect(await reader.applyRecommendationUpdate(selecting: ["k1"]) == .conflict)
        #expect(writes == 1)
        #expect(reads == 2)
        #expect(reader.editor(for: files).feedback == .conflict)
    }

    @Test func olderHubWithoutPlanCapabilityHidesRecommendationsAndPresetsWhileKeepingSingleItemEdits() async throws {
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let initial = UIPlacementLayout(
            owner: owner, revision: UIPlacementRevision("rev-1"),
            baseline: [UIPlacementBucket(scope: UIPlacementScope("global"), regionId: header,
                                         entries: [UIPlacementEntry(id: files, binding: binding, visibility: .pinned)])]
        )
        var edited = initial
        edited.revision = UIPlacementRevision("rev-2")
        edited.overrides = [UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: header,
                                              entries: [UIPlacementEntry(id: files, visibility: .hidden)])]
        let recommendation = UIPlacementRecommendation(
            digest: "digest-1", baseline: initial.baseline,
            presets: [UIPlacementPreset(id: .compactFocus, overrides: [])]
        )
        var current = initial
        var patches: [UIPlacementPatch] = []
        let reader = makeReader()
        await reader.hello(legacyHello, write: { patch in
            patches.append(patch)
            current = edited
            return try JSON.encoder.encode(UIPlacementReceipt(layout: edited))
        }, readPlan: { _, _ in
            Issue.record("Older Hub without ui_placements_plan_v1 must never be queried for plans")
            return Data()
        }) {
            try JSON.encoder.encode(State(layout: current, recommendation: recommendation))
        }?.value

        // One-click recommendation adoption and presets are hidden/unavailable on older Hubs.
        #expect(!reader.planSupported)
        #expect(reader.presets.isEmpty)
        #expect(reader.recommendationPlan == nil)
        #expect(await reader.fetchPresetPlan(.compactFocus) == nil)
        #expect(await reader.applyPreset(.compactFocus) == .unavailable)
        #expect(await reader.applyRecommendationUpdate(selecting: ["any"]) == .unavailable)
        #expect(patches.isEmpty)

        // Single-item editing stays completely available!
        await reader.edit(.setVisibility(.hidden), entry: files, in: header)
        #expect(patches.count == 1)
        #expect(reader.projection(in: header)?.visibility(of: files) == .hidden)
    }

    @Test func planQueryFormatsScopeSourcePresetAndView() throws {
        let recQuery = UIPlacementHello.planQuery(
            scope: .iPhone, source: UIPlacementPlanSource(kind: .recommendation), hello: planHello
        )
        #expect(recQuery == [
            "scope": "ios:compact",
            "source": "recommendation",
            "view": UIPlacementHello.entryPresentationFeature,
        ])
        let presetQuery = UIPlacementHello.planQuery(
            scope: .mac, source: UIPlacementPlanSource(kind: .preset, presetId: .compactFocus), hello: planHello
        )
        #expect(presetQuery == [
            "scope": "macos:regular",
            "source": "preset",
            "preset": "compact_focus",
            "view": UIPlacementHello.entryPresentationFeature,
        ])
    }
}
