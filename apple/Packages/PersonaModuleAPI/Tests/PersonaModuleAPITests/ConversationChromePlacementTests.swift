import PersonaWire
import Testing
@testable import PersonaModuleAPI

struct ConversationChromePlacementTests {
    private func projection(
        scope: AppleUIPlacementScope,
        baselineHosts: [String] = ["web", "harmony", "ios", "macos"],
        baselineVisibility: UIPlacementVisibility = .hidden,
        includeBaseline: Bool = true,
        overrideScope: UIPlacementScope? = nil,
        overrideVisibility: UIPlacementVisibility? = nil
    ) -> UIPlacementProjection {
        let notice = ConversationChromePlacement.promptCacheNotice
        let region = ConversationChromePlacement.region
        let recommendation = UIPlacementBucket(
            scope: .init("global"),
            regionId: region.id,
            entries: [.init(id: notice.id, binding: .init(hosts: ["web", "harmony", "ios", "macos"]), visibility: .hidden)]
        )
        let accepted = includeBaseline ? [
            UIPlacementBucket(
                scope: .init("global"),
                regionId: region.id,
                entries: [.init(id: notice.id, binding: .init(hosts: baselineHosts), visibility: baselineVisibility)]
            ),
        ] : []
        let overrides = overrideVisibility.map { visibility in
            [UIPlacementBucket(
                scope: overrideScope ?? UIPlacementScope(scope.rawValue),
                regionId: region.id,
                entries: [.init(id: notice.id, visibility: visibility)]
            )]
        } ?? []
        return UIPlacementProjection(
            layout: .init(baseline: accepted, overrides: overrides),
            recommendation: .init(baseline: [recommendation]),
            scope: scope,
            region: region
        )
    }

    @Test func contractMatchesServerRegionAndEntryIDs() {
        #expect(ConversationChromePlacement.region.id == UIPlacementRegionID("core/conversation.chrome"))
        #expect(ConversationChromePlacement.promptCacheNotice.id == UIPlacementID("core/conversation.prompt-cache-notice"))
        #expect(ConversationChromePlacement.promptCacheNotice.defaultVisibility == .hidden)
        #expect(ConversationChromePlacement.region.entries == [ConversationChromePlacement.promptCacheNotice.id])
    }

    @Test(arguments: AppleUIPlacementScope.allCases)
    func promptCacheNoticeDefaultsHiddenAndOnlyShowsWhenPinned(_ scope: AppleUIPlacementScope) {
        let notice = ConversationChromePlacement.promptCacheNotice

        // Nil projection (cold start / legacy hub) and unadopted historical layout stay hidden.
        #expect(!notice.shows(in: nil))
        #expect(!notice.shows(in: projection(scope: scope, includeBaseline: false)))

        // Fresh catalog default is hidden.
        #expect(!notice.shows(in: projection(scope: scope)))

        // A web-only pinned entry does not bleed onto Apple hosts.
        #expect(!notice.shows(in: projection(scope: scope, baselineHosts: ["web"], baselineVisibility: .pinned)))

        // Explicit pinned shows; explicit hidden and more stay hidden.
        #expect(notice.shows(in: projection(scope: scope, overrideVisibility: .pinned)))
        #expect(!notice.shows(in: projection(scope: scope, overrideVisibility: .hidden)))
        #expect(!notice.shows(in: projection(scope: scope, overrideVisibility: .more)))

        // Pinning on a sibling scope stays isolated from this scope.
        for sibling in AppleUIPlacementScope.allCases where sibling != scope {
            let siblingPinned = projection(
                scope: scope,
                overrideScope: UIPlacementScope(sibling.rawValue),
                overrideVisibility: .pinned
            )
            #expect(!notice.shows(in: siblingPinned))
        }
    }
}
