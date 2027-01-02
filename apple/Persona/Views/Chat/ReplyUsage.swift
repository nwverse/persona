import SwiftUI
#if os(iOS)
import PersonaModuleAPI
import PersonaWire
#endif

extension EnvironmentValues {
    /// What each finished reply says under itself, keyed by that reply's item id. Empty until the page has heard from
    /// the catalog, and on every screen that is not this chat.
    @Entry var replyUsage = ReplyUsageMap()
    /// Finished reply item ids whose usage is waiting on model prices (#28697): quiet reply model labels hold off
    /// while pending so a priced reply never flashes a model label and then removes it.
    @Entry var replyUsagePending: Set<String> = []
}

/// The label under one finished reply, and the card a tap opens (#5470, the web's reply bar; one card for an Agent's turn
/// and a Persona reply, #22903): what it draws and its lines, which VoiceOver reads.
nonisolated struct ReplyUsageView: Equatable, Sendable {
    var label: String
    var detail: ReplyUsageDetail
    var lines: [String]
    var actionLabel: String
}

/// The chat's `ReplyUsageView`s by reply item id, as the environment carries them. Two maps are equal when they carry
/// the same revision: every footer, model label and action bar that reads `\.replyUsage` compares the map on each
/// environment update while the chat scrolls, and comparing every view's lines there cost about 300 ms of the main
/// thread in a scroll on an iPhone. `publish` compares the views once, when the loader has new ones, and takes a new
/// revision only when they differ. Revisions come from one counter, so maps from two chats never pass for each other.
struct ReplyUsageMap: Equatable {
    private(set) var views: [String: ReplyUsageView] = [:]
    /// 0 for the empty map the environment starts with; otherwise unique to one set of views.
    private(set) var revision = 0
    private static var lastRevision = 0

    init() {}

    init(_ views: [String: ReplyUsageView]) {
        guard !views.isEmpty else { return }
        self.views = views
        revision = Self.takeRevision()
    }

    subscript(id: String) -> ReplyUsageView? { views[id] }

    var isEmpty: Bool { views.isEmpty }

    /// Keeps `next` and takes a new revision when it differs from the views held; returns whether it did.
    @discardableResult
    mutating func publish(_ next: [String: ReplyUsageView]) -> Bool {
        guard next != views else { return false }
        views = next
        revision = next.isEmpty ? 0 : Self.takeRevision()
        return true
    }

    /// Takes one reply's label off at once: that reply is being written again.
    mutating func remove(_ id: String) {
        guard views.removeValue(forKey: id) != nil else { return }
        revision = views.isEmpty ? 0 : Self.takeRevision()
    }

    static func == (lhs: Self, rhs: Self) -> Bool { lhs.revision == rhs.revision }

    private static func takeRevision() -> Int {
        lastRevision &+= 1
        return lastRevision
    }
}

/// Under a finished exchange's last reply: Translate (#20662) with the menu beside it while a translation shows, then
/// the clock and the cost or the token count. A tap on the cost opens the web's card (`ReplyUsageCardView`). A reply the
/// hub says is already in the interface language has Translate in its long-press menu instead, and the button only
/// while a translation of it runs or shows (#21695).
struct ReplyUsageFooter: View {
    var item: Item
    /// When true, renders only the inline metadata controls (`[Translate?]  16:15  ~$0.17`) without top spacing or
    /// `ReplyTranslationStatus`, for merging on the same row to the right of `MessagePinnedActions` (#53284).
    var inline = false
    #if os(iOS)
    /// Optional pre-resolved message footer placement projection; falls back to `\.messagePlacementHub` when nil.
    var placement: UIPlacementProjection? = nil
    #endif
    #if DEBUG && os(iOS)
    var probeSpace: String? = nil
    #endif
    @Environment(\.replyUsage) private var usage
    @Environment(\.chatLayout) private var layout
    @Environment(\.replyAnswers) private var answers
    @Environment(\.replyTranslationGroup) private var group
    @Environment(\.rowMemoScope) private var memoScope
    @State private var open = false
    #if os(iOS)
    @Environment(\.messagePlacementHub) private var hub
    #endif

    /// Resolved footer state shared with `MessagePinnedActions` so inline merging and standalone rendering agree on
    /// whether a reply has visible timestamp/usage or translation metadata.
    struct Resolved {
        let translation: (row: ReplyTranslationRow, text: String, group: String)?
        let showsTranslate: Bool
        let showsUsage: Bool
        let usageView: ReplyUsageView?
        let hasTimestamp: Bool

        var hasUsageLine: Bool { usageView != nil && (hasTimestamp || showsUsage) }
        var hasTranslateControl: Bool { translation != nil && showsTranslate }
        var hasInlineRow: Bool { hasTranslateControl || hasUsageLine }
        var hasAnyContent: Bool { translation != nil || hasUsageLine }
    }

    static func resolve(
        item: Item,
        usage: ReplyUsageMap,
        layout: ChatLayout,
        answers: Set<String>,
        group: String?,
        memoScope: String,
        showsTranslate: Bool,
        showsUsage: Bool
    ) -> Resolved {
        let translation: (row: ReplyTranslationRow, text: String, group: String)?
        if let group, answers.contains(item.id), let text = item.text,
           !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            let row = ReplyTranslations.shared.row(RowMemo.renderKey(memoScope, item))
            let offers = (showsTranslate && !layout.reading && !TranslationSwitch.shared.isOff(group)
                          && ReplyLanguage.offersTranslation(item.textLang, target: ReplyTranslations.target))
                || row.translating(text)
            translation = offers ? (row, text, group) : nil
        } else {
            translation = nil
        }
        return Resolved(
            translation: translation,
            showsTranslate: showsTranslate,
            showsUsage: showsUsage,
            usageView: usage[item.id],
            hasTimestamp: item.ts?.isMeaningful == true
        )
    }

    var body: some View {
        #if os(iOS)
        let resolvedPlacement = placement ?? hub?.uiPlacementProjection(in: MessageFooterPlacement.region.id)
        let showsTranslate = resolvedPlacement?.deviceVisibility(of: MessageFooterPlacement.translate.id) == nil
        let showsUsage = resolvedPlacement?.deviceVisibility(of: MessageFooterPlacement.turnUsage.id) == nil
        #else
        let showsTranslate = true
        let showsUsage = true
        #endif
        let resolved = Self.resolve(
            item: item,
            usage: usage,
            layout: layout,
            answers: answers,
            group: group,
            memoScope: memoScope,
            showsTranslate: showsTranslate,
            showsUsage: showsUsage
        )
        if let translation = resolved.translation, !inline || resolved.hasInlineRow {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                if !inline {
                    ReplyTranslationStatus(row: translation.row, text: translation.text)
                }
                HStack(alignment: .center, spacing: Theme.Space.sm) {
                    if showsTranslate {
                        ReplyTranslationControl(row: translation.row, text: translation.text, group: translation.group)
                    }
                    if let view = resolved.usageView, !inline || resolved.hasUsageLine {
                        usageLine(view, showsUsage: showsUsage)
                    }
                }
                // Translate's 44 pt reach past the row, which is as tall as its icon.
                .padding(.vertical, inline ? -Theme.Space.s : -Theme.Space.sm)
            }
            .font(Theme.Font.caption)
            .foregroundStyle(Theme.Reply.secondaryInk)
            // 12 pt under the reply: at 4 pt a press on its last line went to Translate below it (#24011).
            .padding(.top, inline ? Theme.Space.flush : Theme.Space.m)
        } else if let view = resolved.usageView, !inline || resolved.hasUsageLine {
            usageLine(view, showsUsage: showsUsage)
                .font(Theme.Font.caption)
                .foregroundStyle(Theme.Reply.secondaryInk)
                .padding(.top, inline ? Theme.Space.flush : Theme.Space.m)
        }
    }

    private func usageLine(_ view: ReplyUsageView, showsUsage: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
            if let ts = item.ts, ts.isMeaningful {
                Text(ts.formatted(date: .omitted, time: .shortened))
                    .lineLimit(1)
            }
            if showsUsage {
                Button {
                    open = true
                } label: {
                    Text(view.label).buttonLabelLine()
                }
                .buttonStyle(.plain)
                .accessibilityHint(view.actionLabel)
            }
        }
        .accessibilityIdentifier("chat.reply-usage")
        #if DEBUG && os(iOS)
        .messageFooterFrameProbe(id: "chat.reply-usage", space: probeSpace)
        #endif
        .onAppear {
            #if DEBUG
            if ProcessInfo.processInfo.arguments.contains("-showReplyUsage") { open = true }
            #endif
        }
        .sheet(isPresented: $open) {
            ReplyUsageDetails(detail: view.detail, lines: view.lines)
        }
    }
}

/// Whether a reply gets Translate under it (#21695): unless the hub said it is already in the interface language
/// (`Item.textLang`, spec/fixtures/reply-language; zh-Hans and zh-Hant are one family, as the hub's translation treats
/// them). An older hub, or a reply the hub could not tell, keeps it: one that needs translating is never hidden.
nonisolated enum ReplyLanguage {
    static func offersTranslation(_ textLang: String?, target: String) -> Bool {
        guard let textLang, !textLang.isEmpty else { return true }
        return TranslationPrefs.family(textLang.lowercased()) != TranslationPrefs.family(target.lowercased())
    }
}

extension ReplyTranslationRow {
    /// A translation of `text` into the interface language is on this row, running or shown (Translate pressed).
    func translating(_ text: String) -> Bool {
        guard let entry, entry.target == ReplyTranslations.target, entry.text == text else { return false }
        return entry.shown
    }
}

extension ReplyTranslations {
    /// Translate in a reply's long-press menu (#21695): for a reply that has the footer but no button in it because the
    /// hub said it is already in the interface language, read from the reply row's environment as the bar opens
    /// (`MessageLongPress`). Nil for anything else, and while its translation already runs or shows.
    func menuAction(for bar: MessageBarInfo, in env: EnvironmentValues?, includesFooter: Bool = false) -> (() -> Void)? {
        guard let env else { return nil }
        return menuAction(for: bar, group: env.replyTranslationGroup, memoScope: env.rowMemoScope,
                          finished: env.replyAnswers.contains(bar.id), includesFooter: includesFooter || env.chatLayout.reading)
    }

    func menuAction(for bar: MessageBarInfo, group: String?, memoScope: String, finished: Bool,
                    includesFooter: Bool) -> (() -> Void)? {
        guard !bar.isUser, !bar.pending, let item = bar.starItem, let group, finished,
              let text = item.text, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        let key = RowMemo.renderKey(memoScope, item)
        guard !TranslationSwitch.shared.isOff(group) || row(key).translating(text) else { return nil }
        if !includesFooter {
            guard !ReplyLanguage.offersTranslation(item.textLang, target: Self.target), !row(key).translating(text) else { return nil }
        }
        return { [weak self] in self?.toggle(row: key, text: text, group: group) }
    }
}

/// The card in a sheet a tap on the cost opens, as tall as the card (the owner, 2026-12-06: no empty half sheet under it).
/// Measured inside the scroll view, as `KBRemoveLinkSheet` does: a card taller than the screen (the largest text
/// sizes) gets the tallest sheet the system gives and scrolls; `.medium` only until it is measured.
struct ReplyUsageDetails: View {
    var detail: ReplyUsageDetail
    var lines: [String]
    @State private var height: CGFloat = 0

    var body: some View {
        ScrollView {
            ReplyUsageCardView(detail: detail, lines: lines)
                .padding(Theme.Space.page)
                .onGeometryChange(for: CGFloat.self, of: { $0.size.height.rounded(.up) }) { height = $0 }
        }
        .scrollBounceBehavior(.basedOnSize)
        .themedGroupedPage()
        .presentationDetents(height > 0 ? [.height(height)] : [.medium])
        .presentationDragIndicator(.visible)
    }
}

/// Asks the catalog once per model id and publishes the labels. The book is created once. Each task and each line
/// change stores the latest lines and the current group's client on `box` (a `View` body cannot assign them).
///
/// Summing the transcript (`ReplyUsageDigest`) and writing the labels (`ReplyUsageText.render`) run off the main actor:
/// on it they took about 8% of the main thread as a chat opened (#53195).
struct ReplyUsageLoader: ViewModifier {
    /// The chat shown. Its items are read when they are summed, with the revision they are kept by.
    var store: ChatStore
    var items: [Item]
    var lines: [ChatLine]
    var persona: Bool
    var hideAnswerID: String?
    var canAsk: Bool
    /// The chat's hub group: its finished replies are translated there (#20662).
    var group: String
    var catalog: @MainActor ([String]) async throws -> [String: ModelPrice?]
    @State private var map = ReplyUsageMap()
    @State private var pending: Set<String> = []
    /// Each finished exchange's last reply: where Translate goes (the web's reply bar).
    @State private var answers: Set<String> = []
    @State private var box = ReplyUsageBox()
    /// The model ids the catalog task asks for. Empty until the transcript's cheap signature changes.
    @State private var idsKey = ""

    /// Item count and the last seq. Streaming an existing item does not sum the transcript again.
    private var itemKey: String { "\(items.count)#\(items.last?.seq ?? 0)#\(canAsk)" }

    func body(content: Content) -> some View {
        content
            .environment(\.replyUsage, map)
            .environment(\.replyUsagePending, pending)
            .environment(\.replyAnswers, answers)
            .environment(\.replyTranslationGroup, canAsk ? group : nil)
            .task(id: itemKey) {
                guard canAsk else { return }
                prepare()
                let kept = await ReplyUsageDigests.shared.digest(of: store)
                guard !Task.isCancelled else { return }
                box.kept = kept
                // A chat shown a moment ago: its labels as they were, until they are written again below.
                if map.isEmpty, let shown = kept.shown, shown.persona == box.persona, shown.hide == box.hide {
                    map.publish(shown.views)
                    pending = shown.waiting
                }
                publishAnswers()
                let key = kept.digest.catalogIDs.joined(separator: "\n")
                if key != idsKey { idsKey = key }
                await publishViews()
            }
            .task(id: canAsk ? idsKey : "") {
                guard canAsk, !idsKey.isEmpty else { return }
                prepare()
                box.book.onUpdate = { Task { await publishViews() } }
                box.book.request(idsKey.split(separator: "\n").map(String.init))
                try? await box.book.drain()
                await publishViews()
            }
            .onChange(of: hideAnswerID) { _, hidden in
                // The reply being written loses its label with the change; the rest follow once they are written.
                if let hidden {
                    map.remove(hidden)
                    pending.remove(hidden)
                }
                publish()
            }
            .onChange(of: persona) { _, _ in publish() }
    }

    /// The latest inputs, read when a price is asked and when the lines change. Not called from `body`.
    private func prepare() {
        box.group = group
        ReplyPriceBooks.use(group, ask: catalog)
        box.timings = ReplyUsageText.timings(lines)
        box.persona = persona
        box.hide = hideAnswerID
    }

    private func publish() {
        prepare()
        publishAnswers()
        Task { await publishViews() }
    }

    /// Writes the labels from the latest inputs off the main actor, then shows them unless newer inputs came meanwhile.
    private func publishViews() async {
        guard let kept = box.kept else { return }
        box.pass &+= 1
        let pass = box.pass
        let input = ReplyUsageInput(digest: kept.digest, timings: box.timings, persona: box.persona, hide: box.hide,
                                    prices: box.book.known)
        let next = await Task.detached(priority: .userInitiated) { ReplyUsageText.render(input) }.value
        guard box.pass == pass else { return }
        map.publish(next.views)
        if pending != next.waiting { pending = next.waiting }
        kept.shown = next
    }

    /// The exchanges' last replies, but not the one still being written: `box`'s, as this may run after a wait during which
    /// the turn ended or the next began (`hideAnswerID` is the one from before it).
    private func publishAnswers() {
        guard let digest = box.kept?.digest else { return }
        var next = Set(digest.replies.compactMap(\.answerID))
        if let hidden = box.hide { next.remove(hidden) }
        if next != answers { answers = next }
    }
}

/// The latest inputs the one price book reads. A trailing closure on `PriceBook` would bind to the clock.
private final class ReplyUsageBox {
    /// The chat's hub group, whose prices `book` holds.
    var group = ""
    var timings: [ReplyTiming] = []
    var persona = false
    var hide: String?
    var kept: ReplyUsageDigests.Kept?
    /// The last writing of the labels asked for: an earlier one that ends later is dropped.
    var pass = 0
    var book: PriceBook { ReplyPriceBooks.book(group) }
}

/// What each exchange of a transcript used, before prices: everything the labels need from the items.
nonisolated struct ReplyUsageDigest: Sendable {
    struct Reply: Equatable, Sendable {
        var answerID: String?
        var summary: UsageSummary?
        /// The model ids its price is asked by; empty when it cannot have one (`catalogIds`).
        var catalogIDs: [String] = []
    }

    var replies: [Reply]
    /// Every reply's `catalogIDs`, once each, in order.
    var catalogIDs: [String]

    init(_ items: [Item]) {
        replies = chatUsage(items).map { exchange in
            let summary = summarize(exchange.usage)
            return Reply(answerID: exchange.answerID, summary: summary, catalogIDs: summary.map(catalogIds) ?? [])
        }
        var seen: Set<String> = []
        catalogIDs = replies.flatMap(\.catalogIDs).filter { seen.insert($0).inserted }
    }
}

/// Each chat's `ReplyUsageDigest`, kept as long as its `ChatStore`: a page made again for a chat whose items have not
/// changed (every switch back to it) takes it from here instead of reading the whole transcript again.
@MainActor final class ReplyUsageDigests {
    static let shared = ReplyUsageDigests()

    final class Kept {
        let revision: Int
        let digest: ReplyUsageDigest
        /// The labels last written from it.
        var shown: ReplyUsageShown?

        init(revision: Int, digest: ReplyUsageDigest) {
            self.revision = revision
            self.digest = digest
        }
    }

    private let kept = NSMapTable<ChatStore, Kept>.weakToStrongObjects()
    #if DEBUG
    /// How many transcripts were summed (tests).
    private(set) var sumsForTests = 0
    /// Waited for before a new sum is handed over (tests).
    var gateForTests: (@MainActor () async -> Void)?
    #endif

    func digest(of store: ChatStore) async -> Kept {
        let revision = store.itemsRevision, items = store.items
        if let known = kept.object(forKey: store), known.revision == revision { return known }
        #if DEBUG
        sumsForTests += 1
        #endif
        let digest = await Task.detached(priority: .userInitiated) { ReplyUsageDigest(items) }.value
        #if DEBUG
        await gateForTests?()
        #endif
        let next = Kept(revision: revision, digest: digest)
        // A page that asked later may have kept a newer one while this was summed.
        if (kept.object(forKey: store)?.revision ?? .min) < revision { kept.setObject(next, forKey: store) }
        return next
    }
}

/// What the labels are written from (`ReplyUsageText.render`), and what came of it.
nonisolated struct ReplyUsageInput: Sendable {
    var digest: ReplyUsageDigest
    var timings: [ReplyTiming] = []
    var persona = false
    var hide: String?
    var prices = KnownPrices()
}

nonisolated struct ReplyUsageShown: Equatable, Sendable {
    var persona: Bool
    var hide: String?
    var views: [String: ReplyUsageView] = [:]
    /// The replies whose label waits for a price.
    var waiting: Set<String> = []
}

/// Each hub group's catalog prices, shared by every chat that shows its replies' usage. A chat page's loader is made
/// again once or twice as its transcript arrives, its state with it; with a book of its own it cancelled the prices it
/// had just asked for and asked again (`POST /api/v1/launchers/catalog`, 18 cancelled in a quarter of an hour on a
/// phone, #36584). Shared, the page made again finds them answered or in flight, and the request runs in a task of its
/// own, which a page going away does not cancel.
enum ReplyPriceBooks {
    private static var books: [String: PriceBook] = [:]
    private static var asks: [String: @MainActor ([String]) async throws -> [String: ModelPrice?]] = [:]

    /// The group's book, made on first use.
    static func book(_ group: String) -> PriceBook {
        if let book = books[group] { return book }
        let book = PriceBook(ask: { ids in
            guard let ask = asks[group] else { throw CancellationError() }
            return try await Task { try await ask(ids) }.value
        })
        books[group] = book
        return book
    }

    /// How the group's prices are asked for now (the latest chat's `catalog`).
    static func use(_ group: String, ask: @escaping @MainActor ([String]) async throws -> [String: ModelPrice?]) {
        asks[group] = ask
    }
}

/// The label and the card, from the same strings the web uses.
enum ReplyUsageText {
    /// Hour-and-above words from the catalog. Under an hour the digits are the same in every language.
    nonisolated static var durationText: UsageDurationText {
        UsageDurationText(
            hoursMinutes: { hours, minutes in String(localized: "\(hours)h \(minutes)m") },
            daysHoursMinutes: { days, hours, minutes in String(localized: "\(days)d \(hours)h \(minutes)m") }
        )
    }

    static func timings(_ lines: [ChatLine]) -> [ReplyTiming] {
        lines.map { line in
            switch line.content {
            case .row(.user): ReplyTiming(isUser: true)
            case .row(let row) where row.isAnswer: ReplyTiming(replyID: row.id)
            case .answerPart(let item, _, let index, let count) where index == count - 1: ReplyTiming(replyID: item.id)
            case .work(_, _, let live, let start, let end): ReplyTiming(live: live, workStart: start, workEnd: end)
            default: ReplyTiming()
            }
        }
    }

    /// The labels and cards of `input`'s replies, and which still wait for a price. Any thread.
    nonisolated static func render(_ input: ReplyUsageInput) -> ReplyUsageShown {
        let durations = replyUsageMillis(input.timings), text = durationText
        var out = ReplyUsageShown(persona: input.persona, hide: input.hide)
        for reply in input.digest.replies {
            guard let summary = reply.summary, let answer = reply.answerID, answer != input.hide else { continue }
            let ids = reply.catalogIDs
            if !ids.isEmpty, !input.prices.ready(ids) {
                out.waiting.insert(answer)
                continue
            }
            let cost = ids.isEmpty ? nil : turnCost(summary.models) { input.prices.priceOf($0) }
            guard let label = replyLabel(persona: input.persona, usage: summary, cost: cost) else { continue }
            // One card in both chats (#22903): a Persona reply's value is an estimate at list prices, and says so.
            let card = usageCard(summary, cost: cost, ms: durations[answer], text: text)
            let detail = ReplyUsageDetail.make(summary, card: card, cost: cost, estimate: input.persona)
            out.views[answer] = ReplyUsageView(label: labelText(label), detail: detail,
                                               lines: lines(card, estimate: input.persona, tokens: detail.tokens != nil),
                                               actionLabel: String(localized: "Request details"))
        }
        return out
    }

    nonisolated private static func labelText(_ label: ReplyLabel) -> String {
        switch label.kind {
        case .worth: String(localized: "Worth \(label.amount)")
        case .tokens: String(localized: "\(label.amount) tokens")
        case .approx: String(localized: "≈ \(label.amount)")
        }
    }

    /// The card's lines, in the web's order (`usageLines`): what VoiceOver reads. A Persona reply's value is an estimate
    /// (`estimate`); without `tokens` (the exchange reported none) there is no token or cache line.
    nonisolated static func lines(_ card: ReplyUsageCard, estimate: Bool, tokens: Bool) -> [String] {
        var lines: [String] = []
        if let cost = card.cost {
            lines.append(String(localized: "Request details"))
            lines.append(estimate ? String(localized: "About \(cost) for this reply, estimated at list prices")
                                  : String(localized: "Token value this turn: \(cost)"))
        }
        if !card.modelCosts.isEmpty {
            lines.append(String(localized: "By model:"))
            for (name, share) in card.modelCosts { lines.append(String(localized: "· \(name) \(share)")) }
        }
        if tokens {
            lines.append(String(localized: "Tokens: \(card.total) total · input \(card.input) · output \(card.output)"))
            if let rate = card.rate {
                lines.append(String(localized: "Cache breakdown: read \(card.cacheRead) · write \(card.cacheWrite) · hit rate \(rate)"))
            } else {
                lines.append(String(localized: "Cache breakdown: read \(card.cacheRead) · write \(card.cacheWrite)"))
            }
        }
        if let duration = card.duration { lines.append(String(localized: "Time \(duration)")) }
        if let name = card.singleModel { lines.append(String(localized: "Model: \(name)")) }
        else if card.modelCount > 1 { lines.append(String(localized: "Model: \(card.modelCount) models")) }
        if card.lowCache {
            lines.append(String(localized: "Suggestion: \(String(localized: "Cache hit rate is low; more context was billed again this turn"))"))
        }
        if card.cost == nil { lines.append(String(localized: "Cost unavailable for this turn; showing usage only")) }
        return lines
    }
}
