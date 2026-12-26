#if os(iOS)
import SwiftUI
import PersonaNavigationSchedules

/// A projection of the existing navigation list, not a write to it. In particular, temporarily unavailable
/// extension pages and a fifth pin from a wider device never disappear when editing the four visible places.
nonisolated struct PhoneBarOrder: Equatable {
    static let capacity = 4
    private(set) var all: [String]
    let available: Set<String>
    let messages: Bool

    init(_ ordered: [String], available: Set<String>, messages: Bool) {
        self.available = available
        self.messages = messages
        var seen = Set<String>()
        all = ordered.filter { $0 != "assistant" && $0 != "more" && seen.insert($0).inserted }
        if messages, !visible.contains("messages") {
            all.removeAll { $0 == "messages" }
            all.insert("messages", at: 0)
        }
    }

    var visible: [String] {
        Array(all.lazy.filter { available.contains($0) }.prefix(Self.capacity))
    }

    func canMove(_ id: String) -> Bool {
        id != "assistant" && id != "more" && id != "messages" && available.contains(id)
    }

    /// Replace just the visible subsequence. Leave absent ids and the unshown tail in their original order.
    @discardableResult mutating func place(_ id: String, at index: Int?) -> Bool {
        guard canMove(id) else { return false }
        let before = visible
        var next = before.filter { $0 != id }
        if let index {
            guard next.count < Self.capacity else { return false }
            next.insert(id, at: min(next.count, max(0, index)))
        }
        guard before != next else { return false }
        var result: [String] = []
        var queue = next.makeIterator()
        for key in all {
            if before.contains(key) {
                if let replacement = queue.next() { result.append(replacement) }
            } else if key != id { result.append(key) }
        }
        result.append(contentsOf: queue)
        all = result
        return true
    }

    static func slot(at point: CGPoint, strip: CGRect, others: Int, rtl: Bool) -> Int? {
        guard strip.width > 0, point.y >= strip.minY - Theme.PhoneChats.snapDistance,
              point.y <= strip.maxY + Theme.PhoneChats.snapDistance else { return nil }
        let count = others + 3 // two fixed ends and the carried item
        let width = min(Theme.PhoneChats.tabWidth, strip.width / CGFloat(count))
        let distance = (point.x - strip.midX) * (rtl ? -1 : 1)
        let center = CGFloat(others) / 2
        return min(others, max(0, Int((distance / width + center).rounded())))
    }
}

/// The same cards supply More and the bar. A change to a badge is not a change of edit scope.
struct PhoneBarCatalog: Equatable {
    typealias Card = MorePage.Card
    let scope: PhoneChatResume.Scope?
    let main: [Card]
    let away: [Card]
    let initial: PhoneBarOrder
    let assistant: Card
    let more: Card

    init(model: AppModel, showsMessages: Bool) {
        let nav = SidebarNavigationController.shared
        let source = MorePage.cards(model: model)
        let cards = MorePage.visibleCards(main: source.main, away: source.away, omitting: nav.snapshot.sidebarOmitted)
        var pages = [Card(id: "agents", title: String(localized: "Agent"), symbol: Theme.Icon.terminal,
                          color: Theme.Hue.indigo, count: model.agentsWaiting ?? 0, needs: true, target: .shell(.agents))]
        pages += cards.main
        if SpaceStore.shared.showsSidebar {
            for track in SpaceStore.shared.sidebar {
                pages.append(Card(id: "space:" + track.slug, title: track.name, symbol: SpaceIcon.symbol(of: track),
                                  color: Theme.Hue.purple, target: .space(track.slug)))
            }
            pages.append(Card(id: "new-space", title: String(localized: "New space"), symbol: Theme.Icon.add,
                              color: Theme.Hue.purple, target: .space(nil)))
        }
        if showsMessages || ShellTabBar.messagesPlacement(on: model) == .more { pages.append(MorePage.messagesCard) }
        main = pages
        away = cards.away
        scope = model.phoneChats.scope
        let saved = model.phoneChats.bar ?? nav.tabs.pages.map(\.rawValue)
        var available = Set((pages + cards.away).map(\.id))
        available.remove("new-space")
        if !showsMessages { available.remove("messages") }
        initial = PhoneBarOrder(saved, available: available, messages: showsMessages)
        assistant = Card(id: "assistant", title: String(localized: "Chats"), symbol: Theme.Icon.conversation,
                         color: .primary, count: model.badges.assistant ?? 0, needs: true, target: .shell(.assistant))
        more = Card(id: "more", title: ShellTabBar.title(.more), symbol: Theme.Icon.topicGeneral,
                    color: .primary, target: .shell(.more))
    }
}

extension EnvironmentValues {
    @Entry var phoneBar: PhoneBarEditor?
}

@MainActor @Observable final class PhoneBarEditor {
    typealias Card = MorePage.Card
    struct Lift {
        var card: Card
        var fromBar: Bool
        var size: CGSize
    }
    nonisolated static let space = "phone-chat-places"
    @ObservationIgnored private var catalog: PhoneBarCatalog?
    @ObservationIgnored private var byID: [String: Card] = [:]
    @ObservationIgnored private var draft: PhoneBarOrder?
    @ObservationIgnored private lazy var anchors = NSMapTable<NSString, UIView>.strongToWeakObjects()
    @ObservationIgnored private weak var grid: UIView?
    @ObservationIgnored var strip = CGRect.zero
    @ObservationIgnored var rtl = false
    private(set) var main: [Card] = []
    private(set) var away: [Card] = []
    private(set) var tabs: [Card] = []
    private(set) var pins: [Card] = []
    private(set) var editing = false
    private(set) var full = false
    private(set) var waiting = false
    private(set) var hasAgents = false
    private(set) var lift: Lift?
    private(set) var slot: Int?
    private(set) var point = CGPoint.zero
    var query = "" { didSet { if query != oldValue { project() } } }
    var adjusting: Card?

    @ObservationIgnored private var watch = 0

    /// Reproject on changes to the catalog or an existing placement, not on every frame of the drag.
    func follow(_ model: AppModel) {
        watch &+= 1
        let current = watch
        let next = withObservationTracking {
            PhoneBarCatalog(model: model, showsMessages: ShellTabBar.showsMessages(on: model))
        } onChange: { [weak self, weak model] in
            Task { @MainActor in
                guard let self, let model, self.watch == current else { return }
                self.follow(model)
            }
        }
        if next != catalog { update(next) }
    }

    func stop() {
        watch &+= 1
        cancel()
    }

    func update(_ next: PhoneBarCatalog) {
        let switched = catalog?.scope != next.scope
        if switched || catalog?.initial != next.initial { reset() }
        catalog = next
        byID = Dictionary((next.main + next.away).map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        if switched { query = "" }
        project()
    }

    private func project() {
        guard let catalog else { return }
        let order = draft ?? catalog.initial
        var visible = order.visible
        full = visible.count == PhoneBarOrder.capacity
        if let lift {
            visible.removeAll { $0 == lift.card.id }
            if let slot { visible.insert(lift.card.id, at: min(slot, visible.count)) }
        }
        let middle = visible.compactMap { byID[$0] }
        var places = middle
        places.insert(catalog.assistant, at: 0)
        places.append(catalog.more)
        if tabs != places { tabs = places }
        hasAgents = visible.contains("agents")
        // Keep real stacks intact throughout a drag, even when a tab leaves its visual slot.
        let committed = catalog.initial.visible.compactMap { byID[$0] }.filter { $0.pinStack }
        if pins != committed { pins = committed }
        func remainder(_ cards: [Card]) -> [Card] {
            cards.filter { !visible.contains($0.id) && $0.id != lift?.card.id }
        }
        let first = remainder(catalog.main), last = remainder(catalog.away)
        waiting = (first + last).contains { $0.needs && $0.count > 0 }
        main = MorePage.matching(first, query)
        away = MorePage.matching(last, query)
    }

    func edit() {
        guard !editing, let catalog else { return }
        Keyboard.dismiss()
        draft = catalog.initial
        editing = true
        query = ""
    }

    private func reset() {
        editing = false
        draft = nil
        adjusting = nil
        lift = nil
        slot = nil
    }

    func cancel() { reset(); project() }

    func confirm(in model: AppModel) {
        guard let catalog, let draft, let scope = catalog.scope, scope == model.phoneChatScope,
              lift == nil, catalog.initial == PhoneBarCatalog(model: model, showsMessages: ShellTabBar.showsMessages(on: model)).initial
        else { cancel(); return }
        if draft != catalog.initial { model.phoneChats.saveBar(draft.all, for: scope) }
        reset()
        update(PhoneBarCatalog(model: model, showsMessages: ShellTabBar.showsMessages(on: model)))
    }

    func canMove(_ card: Card) -> Bool { catalog?.initial.canMove(card.id) == true }

    /// A tab can still be under the finger on release after a reorder. Ignore that press's trailing
    /// Button action, but never consume a subsequent touch or an accessibility activation.
    @ObservationIgnored private var suppressActivation: String?
    func choose(_ card: Card) {
        guard let draft, canMove(card), lift == nil, suppressActivation != card.id else { return }
        if draft.visible.contains(card.id) { adjusting = card }
        else { place(card, at: draft.visible.count) }
    }

    func canStep(_ card: Card, _ delta: Int) -> Bool {
        guard let order = draft?.visible, let index = order.firstIndex(of: card.id) else { return false }
        return order.indices.contains(index + delta)
    }

    func step(_ card: Card, _ delta: Int) {
        guard canStep(card, delta), let index = draft?.visible.firstIndex(of: card.id) else { return }
        place(card, at: index + delta)
    }

    func place(_ card: Card, at index: Int?) {
        guard draft?.place(card.id, at: index) == true else { return }
        Haptics.selection()
        project()
    }

    @ObservationIgnored private var source: Lift?

    func register(_ view: UIView, id: String, inBar: Bool) {
        if id.isEmpty { grid = view }
        else { anchors.setObject(view, forKey: ((inBar ? "bar:" : "grid:") + id) as NSString) }
    }

    func prepare(at point: CGPoint, in host: UIView) -> Bool {
        suppressActivation = nil
        source = nil
        let fromBar = strip.contains(point)
        guard lift == nil, fromBar ? editing : !full else { return false }
        if !fromBar {
            guard let grid, grid.window === host.window, grid.convert(grid.bounds, to: host).contains(point) else { return false }
        }
        for card in fromBar ? tabs : main + away where canMove(card) {
            let name = (fromBar ? "bar:" : "grid:") + card.id
            guard let view = anchors.object(forKey: name as NSString), view.window === host.window,
                  view.convert(view.bounds, to: host).contains(point) else { continue }
            let size = fromBar ? CGSize(width: (strip.width - Theme.Space.l) / 2 - Theme.PhoneChats.inset,
                                        height: Theme.PhoneChats.cardHeight) : view.bounds.size
            source = Lift(card: card, fromBar: fromBar, size: size)
            return true
        }
        return false
    }

    func begin(at point: CGPoint) {
        guard let source, canMove(source.card) else { return }
        self.source = nil
        edit()
        lift = source
        self.point = point
        slot = draft?.visible.firstIndex(of: source.card.id)
        project()
        Haptics.tap()
    }

    func move(to point: CGPoint) {
        guard let lift, let draft else { return }
        self.point = point
        let next = PhoneBarOrder.slot(at: point, strip: strip, others: draft.visible.count - (lift.fromBar ? 1 : 0), rtl: rtl)
        guard slot != next else { return }
        slot = next
        Haptics.selection()
        project()
    }

    func end(cancelled: Bool) {
        guard let lift else { return }
        if !cancelled, let index = slot { draft?.place(lift.card.id, at: index) }
        else if !cancelled && lift.fromBar && point.y < strip.minY - Theme.PhoneChats.snapDistance {
            draft?.place(lift.card.id, at: nil)
        }
        suppressActivation = lift.card.id
        DispatchQueue.main.async { [weak self] in self?.suppressActivation = nil }
        self.lift = nil
        slot = nil
        project()
    }
}

extension MorePage.Card {
    var pinStack: Bool {
        switch target {
        case .shell, .messages, .space: false
        case .todos, .route: true
        }
    }

    var choice: ShellTabChoice {
        switch target {
        case .shell(let place): place.choice
        case .messages: .page(2)
        default: .pin(id)
        }
    }
}
#endif
