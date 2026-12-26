import Foundation
import PersonaWire
import Testing

@MainActor struct UIPlacementResolvedTests {
    private let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example-hub",
                                           managerId: UIPlacementManagerID("layout"))
    private let regionID = UIPlacementRegionID("core/conversation.header")
    private let overview = UIPlacementID("core/conversation.session-overview")
    private let files = UIPlacementID("core/conversation.files")
    private let newChat = UIPlacementID("core/conversation.new-chat")
    private let share = UIPlacementID("core/conversation.share")

    @Test func resolvedCapabilityRequiresEntryPresentationView() throws {
        let base = UIPlacementHello.feature
        let view = UIPlacementHello.entryPresentationFeature
        let resolved = UIPlacementHello.resolvedFeature

        #expect(!UIPlacementHello(features: [base, resolved], owner: owner).advertisesResolved)
        #expect(!UIPlacementHello(features: [view, resolved], owner: owner).advertisesResolved)
        #expect(!UIPlacementHello(features: [base, view], owner: owner).advertisesResolved)
        #expect(UIPlacementHello(features: [base, view, resolved], owner: owner).advertisesResolved)
        #expect(AppleUIPlacementScope.iPhone.wireHost == .ios)
        #expect(AppleUIPlacementScope.iPad.wireHost == .ios)
        #expect(AppleUIPlacementScope.mac.wireHost == .macos)
    }

    @Test func sharedResolveFixtureDecodesAllCountRulesSourcesAndMounts() throws {
        struct Fixture: Decodable {
            let name: String
            let input: Input
            let expected: Expected
            struct Input: Decodable { let host: UIPlacementHost }
            struct Expected: Decodable { let resolved: [UIPlacementResolvedBucket] }
        }
        let cases = try placementFixtures("resolve", as: Fixture.self)
        #expect(!cases.isEmpty)
        let iosCase = try #require(cases.first { $0.input.host == .ios })
        let phoneTabs = try #require(iosCase.expected.resolved.first { $0.regionId == UIPlacementRegionID("core/navigation.phone-tabs") })
        #expect(phoneTabs.countRule == .protectedTotal)
        #expect(phoneTabs.limit == 5)
        #expect(phoneTabs.entries.map(\.source) == [.released, .adopted, .override])
        let textSelection = try #require(iosCase.expected.resolved.first { $0.regionId == UIPlacementRegionID("core/message.text-selection") })
        #expect(textSelection.countRule == .truncate)
        #expect(textSelection.limit == 4)
    }

    @Test func readerUsesServerResolvedBucketDirectlyIncludingSourceCountRuleLimitAndOrder() async throws {
        let region = UIPlacementRegion(
            id: regionID,
            entries: [overview, files, newChat, share],
            variants: [UIPlacementVariantID("standard"), UIPlacementVariantID("compact")]
        )
        let reader = UIPlacementReader(scope: .iPhone, region: region)
        let resolved = UIPlacementResolvedBucket(
            scope: UIPlacementScope("ios:compact"),
            regionId: regionID,
            mount: nil,
            countRule: .overflow,
            limit: 2,
            variant: UIPlacementVariantID("compact"),
            indent: UIPlacementIndent(headingUnits: 1, rowUnits: 2, anchor: .disclosure),
            entries: [
                UIPlacementResolvedEntry(id: share, visibility: .pinned, source: .override),
                UIPlacementResolvedEntry(id: overview, visibility: .pinned, source: .released),
                UIPlacementResolvedEntry(id: files, visibility: .more, source: .adopted),
                UIPlacementResolvedEntry(id: newChat, visibility: .hidden, source: .released),
                UIPlacementResolvedEntry(id: UIPlacementID("core/unknown.entry"), visibility: .pinned, source: .released),
            ]
        )
        struct State: Encodable {
            let layout: UIPlacementLayout
            let recommendation: UIPlacementRecommendation
            let resolved: [UIPlacementResolvedBucket]
        }
        let state = State(
            layout: UIPlacementLayout(owner: owner, revision: UIPlacementRevision("rev-1")),
            recommendation: UIPlacementRecommendation(digest: "digest-1"),
            resolved: [resolved]
        )
        let hello = UIPlacementHello(
            features: [UIPlacementHello.feature, UIPlacementHello.entryPresentationFeature, UIPlacementHello.resolvedFeature],
            owner: owner
        )
        await reader.hello(hello) { try JSON.encoder.encode(state) }?.value

        let projection = try #require(reader.projection(in: regionID))
        #expect(projection.entries.map(\.id) == [share, overview, files, newChat])
        #expect(projection.entries.map(\.source) == [.override, .released, .adopted, .released])
        #expect(projection.countRule == .overflow)
        #expect(projection.limit == 2)
        #expect(projection.variant == UIPlacementVariantID("compact"))
        #expect(projection.indent == UIPlacementIndent(headingUnits: 1, rowUnits: 2, anchor: .disclosure))
        #expect(reader.resolvedBucket(in: regionID) == resolved)
    }

    @Test func offlineMergeKeepsUnadoptedReleasedEntriesInPlaceAndIgnoresDormantUnboundChoices() throws {
        let released: [UIPlacementResolvedEntry] = [
            .init(id: overview, visibility: .pinned, source: .released),
            .init(id: files, visibility: .more, source: .released),
            .init(id: newChat, visibility: .pinned, source: .released),
            .init(id: share, visibility: .more, source: .released),
        ]
        let region = UIPlacementRegion(
            id: regionID,
            entries: [overview, files, newChat, share],
            released: released,
            defaultCountRule: .overflow
        )
        // Only `overview` and `share` are adopted (with ios binding) and reordered [share, overview].
        // `files` has an unbound dormant choice (no binding) and must NOT activate.
        // `newChat` is unadopted and stays in its released position (index 2).
        let effective = UIPlacementBucket(
            scope: UIPlacementScope("ios:compact"),
            regionId: regionID,
            entries: [
                UIPlacementEntry(id: overview, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .more),
                UIPlacementEntry(id: files, binding: nil, visibility: .hidden),
                UIPlacementEntry(id: share, binding: UIPlacementBinding(hosts: ["ios"]), visibility: .pinned),
            ],
            order: [share, overview],
            limit: 3
        )
        let overrides = [
            UIPlacementBucket(scope: UIPlacementScope("ios:compact"), regionId: regionID,
                              entries: [UIPlacementEntry(id: share, visibility: .pinned)])
        ]
        let merged = UIPlacementProjection.mergeReleasedWithEffective(
            released: released, effective: effective, overrides: overrides,
            scope: .iPhone, region: region
        )

        // Released [overview, files, newChat, share] with adopted [share, overview] permuting slots {0, 3}:
        // -> [share, files, newChat, overview]
        #expect(merged.entries.map(\.id) == [share, files, newChat, overview])
        #expect(merged.entries.map(\.visibility) == [.pinned, .more, .pinned, .more])
        #expect(merged.entries.map(\.source) == [.override, .released, .released, .adopted])
        #expect(merged.countRule == .overflow)
        #expect(merged.limit == 3)
    }

    @Test func applyCountRuleEnforcesAllFiveRules() throws {
        let items = [overview, files, newChat, share]
        let overflow = UIPlacementProjection.applyCountRule(items, id: { $0 }, limit: 2, rule: .overflow)
        #expect(overflow.visible == [overview, files] && overflow.overflow == [newChat, share])

        let truncate = UIPlacementProjection.applyCountRule(items, id: { $0 }, limit: 2, rule: .truncate)
        #expect(truncate.visible == [overview, files] && truncate.overflow.isEmpty)

        let content = UIPlacementProjection.applyCountRule(items, id: { $0 }, limit: 2, rule: .content)
        #expect(content.visible == items && content.overflow.isEmpty)

        let none = UIPlacementProjection.applyCountRule(items, id: { $0 }, limit: 2, rule: .none)
        #expect(none.visible == items && none.overflow.isEmpty)

        let protected = UIPlacementProjection.applyCountRule(
            items, id: { $0 }, limit: 3, rule: .protectedTotal,
            protected: [overview, newChat], current: share
        )
        #expect(protected.visible == [overview, newChat, share] && protected.overflow.isEmpty)
    }
}
