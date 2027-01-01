import MarkdownUI
import PersonaKit
import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

// MARK: - Inline person pill renderer (`people_lookup`, #51808)

// A matched person candidate in chat Markdown is rewritten by `PersonMarkdown.linked` into a `persona-person:` link
// whose label starts with `PersonRefs.pillMark` followed by the person's display `name`.
// `InlineFileIconRenderer` (shared with inline formulas and inline file icons so each paragraph uses a single
// `TextRenderer`) paints:
//   1. A subtle rounded light-gray capsule behind the entire person-pill link run (avatar + name),
//   2. A 16–18 pt circular avatar inside the `pillMark` leading slot — using the cached `/api/v1/avatars/...` image
//      loaded via `LarkMedia` when available, or a deterministic tinted monogram disc with the person's first initial.
// Because the link text itself occupies the inline characters, tapping anywhere on the pill triggers SwiftUI's native
// `openURL` with `persona-person:<query>`, long-press/selection/word-lookup glyph offsets stay exact, and no lines jump.

/// Per-pill visual data resolved before `TextRenderer.draw` runs on a paragraph block.
nonisolated struct InlinePersonPill: Equatable, Sendable {
    var query: String
    var name: String
    var initial: String
    var avatarImage: UIImage?
    var avatarFill: Color
    var avatarInk: Color?
    var pillFill: Color
    var pillStroke: Color
    var pillTextColor: Color

    @MainActor init(person: ResolvedPerson, avatarImage: UIImage?) {
        self.query = person.query
        self.name = person.name
        let trimmed = person.name.trimmingCharacters(in: .whitespacesAndNewlines)
        self.initial = trimmed.first.map { String($0).uppercased() } ?? "?"
        self.avatarImage = avatarImage
        let disc = Theme.monogram(person.name)
        self.avatarFill = disc.fill
        self.avatarInk = disc.ink
        self.pillFill = Theme.PeopleLookup.pillFill
        self.pillStroke = Theme.PeopleLookup.pillStroke
        self.pillTextColor = .primary
    }
}

/// Entry keyed by the link's UTF-16 character range in `DrawnWords`.
nonisolated struct InlinePersonPillRun: Equatable, Sendable {
    var range: NSRange
    var pill: InlinePersonPill
}

/// In-memory avatar loader for inline person pills so `TextRenderer` has decoded circular `UIImage`s synchronously
/// without blocking the main thread (P1, P8). Reuses `LarkMedia.shared` for authenticated `/api/v1/avatars/...`
/// fetching, disk caching, and off-main-thread downsampling.
@MainActor @Observable
final class PersonPillAvatarCache {
    static let shared = PersonPillAvatarCache()

    /// Bumped whenever an avatar image finishes loading so visible pills redraw with the photo over the monogram.
    private(set) var version = 0

    @ObservationIgnored private var inflight: Set<String> = []

    /// Synchronously returns a cached avatar image for `url` at inline pill size, or starts a background fetch.
    func image(for url: String?, displayScale: CGFloat, origin: APIClient? = nil) -> UIImage? {
        guard let url, !url.isEmpty else { return nil }
        let pixels = Theme.PeopleLookup.pillAvatarSize * max(displayScale, 2)
        let edge = ChatAvatar.edge(pixels: pixels, path: url)
        if let hit = LarkMedia.shared.cached(url, size: edge, maxPixel: CGFloat(edge), using: origin) {
            return hit
        }
        let key = "\(origin?.config.url.absoluteString ?? "")|\(url)|\(edge)"
        guard !inflight.contains(key) else { return nil }
        inflight.insert(key)
        Task { [weak self] in
            let fetched = await LarkMedia.shared.image(url, size: edge, maxPixel: CGFloat(edge), using: origin)
            guard let self else { return }
            self.inflight.remove(key)
            if fetched != nil {
                self.version &+= 1
            }
        }
        return nil
    }
}

/// Environment payload carried from `LinkedMarkdown` into `FormulaBaselines` / `InlineFileIconRenderer` only for
/// messages that actually contain matched person pills (zero overhead for all other messages, P5).
struct InlinePersonPillsContext: Equatable {
    var people: [String: ResolvedPerson]
    var avatarVersion: Int
}

extension EnvironmentValues {
    /// Matched people in the surrounding `LinkedMarkdown` block, keyed by candidate `query`.
    @Entry var inlinePersonPills: InlinePersonPillsContext? = nil
    /// Handler invoked when the user taps an inline person pill (`persona-person:<query>`).
    @Entry var openPersonPill: ((ResolvedPerson) -> Void)? = nil
}

@MainActor enum InlinePersonPills {
    /// Extracts person-pill runs from `words` where links point to `persona-person:` and start with `PersonRefs.pillMark`.
    static func runs(
        in words: DrawnWords,
        people: [String: ResolvedPerson],
        displayScale: CGFloat,
        origin: APIClient? = nil
    ) -> [InlinePersonPillRun] {
        guard !people.isEmpty, words.text.contains(PersonRefs.pillMark) else { return [] }
        let text = words.text as NSString
        let markLen = PersonRefs.pillMark.utf16.count
        var out: [InlinePersonPillRun] = []
        for link in words.personLinks {
            guard link.range.length > markLen,
                  NSMaxRange(link.range) <= text.length,
                  text.substring(with: NSRange(location: link.range.location, length: markLen)) == PersonRefs.pillMark,
                  let query = PersonPillURL.parse(link.url),
                  let person = people[query] else { continue }
            let avatar = PersonPillAvatarCache.shared.image(for: person.avatarURL, displayScale: displayScale, origin: origin)
            out.append(InlinePersonPillRun(range: link.range, pill: InlinePersonPill(person: person, avatarImage: avatar)))
        }
        return out
    }
}

/// TextStyle applied inside `MarkdownUI.Theme.persona` `.link` so person-pill links draw in primary body ink instead
/// of link-accent blue, keeping the light-gray rounded capsule understated and readable in both light and dark modes.
struct PersonPillLinkInk: TextStyle {
    func _collectAttributes(in attributes: inout AttributeContainer) {
        if let url = attributes.link, PersonPillURL.parse(url) != nil {
            attributes.swiftUI.foregroundColor = .primary
        } else {
            attributes.swiftUI.foregroundColor = Theme.accent
        }
    }
}

/// ViewModifier that asks `AppModel.peopleLookup` to resolve `candidates` asynchronously once a message is stable
/// (never while `replyStreaming` is true) and re-asks when the cache invalidates (`people_lookup_changed`, reconnect).
struct LookUpPeople: ViewModifier {
    @Environment(AppModel.self) private var model: AppModel?
    @Environment(\.replyStreaming) private var streaming
    var candidates: [String]

    func body(content: Content) -> some View {
        let key = PeopleLookupTaskKey(
            streaming: streaming,
            candidates: candidates,
            invalidation: model?.peopleLookup.invalidationRevision ?? 0
        )
        content.task(id: key) {
            guard !streaming, !candidates.isEmpty, let model else { return }
            model.peopleLookup.ask(candidates)
        }
    }

    private struct PeopleLookupTaskKey: Equatable {
        var streaming: Bool
        var candidates: [String]
        var invalidation: Int
    }
}

extension View {
    /// Schedules debounced non-streaming batch person resolution for `candidates`.
    func lookUpPeople(_ candidates: [String]) -> some View {
        modifier(LookUpPeople(candidates: candidates))
    }
}

// MARK: - Profile card (Popover on iPad / Sheet on iPhone)

/// Native profile card presented when tapping an inline person pill (`people_lookup`, #51808).
/// Shows the resolved summary immediately, fetches `/api/v1/people-lookup/card` on demand when `hasCard` is true,
/// and supports `copy_id`, `open_url` (HTTPS only), and `open_chat` (`POST /api/v1/messaging/{source}/users/{id}/chat`).
struct PersonCardView: View {
    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openURL) private var openURL
    let person: ResolvedPerson
    /// Optional callback to open an in-app HTTPS link (e.g. the chat's `LinkSheet`). Falls back to system `openURL`.
    var onOpenExternalURL: ((URL) -> Void)? = nil
    /// Optional callback to push/present a resolved direct messaging conversation (`LarkConversation`).
    var onOpenConversation: ((LarkConversation) -> Void)? = nil

    @State private var card: PeopleLookupCard?
    @State private var loading: Bool
    @State private var busyChat = false
    @State private var chatError: String?

    init(
        person: ResolvedPerson,
        onOpenExternalURL: ((URL) -> Void)? = nil,
        onOpenConversation: ((LarkConversation) -> Void)? = nil
    ) {
        self.person = person
        self.onOpenExternalURL = onOpenExternalURL
        self.onOpenConversation = onOpenConversation
        _loading = State(initialValue: person.hasCard)
    }

    /// Merged display values (full card wins over resolve summary when loaded).
    var presentation: PersonCardPresentation {
        let registered = app.api.map { Set(MessagingSources.sources(for: $0.config.url).map { $0.id.lowercased() }) } ?? []
        return PersonCardPresentation.resolve(person: person, card: card, registeredMessagingSources: registered)
    }

    var body: some View {
        let info = presentation
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            header(info)

            if loading && info.fields.isEmpty {
                HStack(spacing: Theme.Space.s) {
                    ProgressView().controlSize(.small)
                    Text("Loading profile…")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                .accessibilityElement(children: .combine)
                .accessibilityIdentifier("peopleLookup.loading")
            }

            if !info.fields.isEmpty {
                Divider()
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    ForEach(Array(info.fields.prefix(Theme.PeopleLookup.maxFields).enumerated()), id: \.offset) { _, field in
                        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                            Text(verbatim: field.label)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .scaledFrame(width: Theme.PeopleLookup.fieldLabelWidth, alignment: .leading)
                                .lineLimit(1)
                                .minimumScaleFactor(Theme.PeopleLookup.minimumScale)
                            Text(verbatim: field.value)
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.primary)
                                .fixedSize(horizontal: false, vertical: true)
                                .textSelection(.enabled)
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                        .accessibilityElement(children: .combine)
                    }
                }
                .accessibilityIdentifier("peopleLookup.fields")
            }

            if let chatError {
                Label {
                    Text(verbatim: chatError)
                        .font(Theme.Font.caption)
                        .fixedSize(horizontal: false, vertical: true)
                } icon: {
                    ThemedIcon(Theme.Icon.error)
                }
                .foregroundStyle(Theme.danger)
                .accessibilityIdentifier("peopleLookup.chatError")
            }

            Divider()
            actionsRow(info)
        }
        .padding(Theme.Space.l)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("peopleLookup.card")
        .task(id: person) {
            await loadCardIfNeeded()
        }
    }

    private func header(_ info: PersonCardPresentation) -> some View {
        HStack(alignment: .top, spacing: Theme.Space.m) {
            ChatAvatar(
                url: info.avatarURL,
                name: info.displayName,
                size: Theme.PeopleLookup.cardAvatarSize,
                origin: app.api
            )
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(alignment: .center, spacing: Theme.Space.xs) {
                    Text(verbatim: info.displayName)
                        .font(Theme.Font.heading)
                        .lineLimit(2)
                        .minimumScaleFactor(Theme.PeopleLookup.minimumScale)
                        .accessibilityAddTraits(.isHeader)
                        .accessibilityIdentifier("peopleLookup.name")
                    if !info.sourceLabel.isEmpty {
                        Chip(text: info.sourceLabel, look: .neutral, compact: true)
                            .accessibilityIdentifier("peopleLookup.source")
                    }
                }
                if let secondaryID = info.secondaryIdentifier {
                    Text(verbatim: secondaryID)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .accessibilityIdentifier("peopleLookup.handle")
                }
                if let subtitle = info.subtitle, !subtitle.isEmpty {
                    Text(verbatim: subtitle)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .lineLimit(3)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(.top, Theme.Space.xxs)
                        .accessibilityIdentifier("peopleLookup.subtitle")
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)

            Button { dismiss() } label: {
                ThemedIcon(Theme.Icon.close)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                    .background(Theme.Fill.chip, in: .circle)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Close [People Lookup]"))
            .accessibilityIdentifier("peopleLookup.close")
        }
    }

    private func actionsRow(_ info: PersonCardPresentation) -> some View {
        FlowLayoutRow(spacing: Theme.Space.s, lineSpacing: Theme.Space.s) {
            if let chat = info.chatAction {
                Button {
                    Task { await triggerOpenChat(chat, info: info) }
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        if busyChat {
                            ProgressView().controlSize(.mini)
                        } else {
                            ThemedIcon(Theme.Icon.message)
                        }
                        Text(verbatim: chat.label)
                            .lineLimit(1)
                            .minimumScaleFactor(Theme.PeopleLookup.minimumScale)
                    }
                    .font(Theme.Font.captionStrong)
                }
                .themedButton(prominent: true)
                .disabled(busyChat)
                .accessibilityIdentifier("peopleLookup.openChat")
            }

            if let external = info.externalAction {
                Button {
                    openExternal(external.url)
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.openExternal)
                        Text(verbatim: external.label)
                            .lineLimit(1)
                            .minimumScaleFactor(Theme.PeopleLookup.minimumScale)
                    }
                    .font(Theme.Font.captionStrong)
                }
                .themedButton()
                .accessibilityIdentifier("peopleLookup.openURL")
            }

            if let copy = info.copyAction {
                Button {
                    copyIdentifier(copy.value)
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.copy)
                        Text(verbatim: copy.label)
                            .lineLimit(1)
                            .minimumScaleFactor(Theme.PeopleLookup.minimumScale)
                    }
                    .font(Theme.Font.captionStrong)
                }
                .themedButton()
                .accessibilityIdentifier("peopleLookup.copyID")
            }
        }
    }

    private func loadCardIfNeeded() async {
        guard person.hasCard else {
            loading = false
            return
        }
        loading = true
        defer { loading = false }
        if let fetched = try? await app.peopleLookup.fetchCard(for: person), !Task.isCancelled, fetched.found {
            card = fetched
        }
    }

    private func copyIdentifier(_ value: String) {
        #if canImport(UIKit)
        UIPasteboard.general.string = value
        #endif
        Haptics.success()
        app.toast = Toast(String(localized: "Copied [People Lookup]"), style: .success)
    }

    private func openExternal(_ url: URL) {
        dismiss()
        if let onOpenExternalURL {
            onOpenExternalURL(url)
        } else {
            openURL(url)
        }
    }

    private func triggerOpenChat(_ chat: PersonCardPresentation.ChatAction, info: PersonCardPresentation) async {
        busyChat = true
        chatError = nil
        defer { busyChat = false }
        do {
            if let conversationID = try await app.peopleLookup.openDirectChat(source: chat.messagingSource, userID: chat.userID) {
                var conversation = LarkConversation(
                    id: conversationID,
                    name: info.displayName,
                    avatar: info.avatarURL,
                    isGroup: false,
                    sourceID: chat.messagingSource,
                    sourceName: info.sourceLabel.isEmpty ? nil : info.sourceLabel
                )
                conversation.avatarURL = info.avatarURL
                if let onOpenConversation {
                    onOpenConversation(conversation)
                } else {
                    dismiss()
                    app.selectedTab = .messages
                }
            } else {
                dismiss()
                app.selectedTab = .messages
            }
        } catch {
            Haptics.error()
            let fallback = String(localized: "Couldn't open chat.")
            chatError = fallback
            app.toast = Toast(fallback, style: .error)
        }
    }
}

/// Pure, testable presentation resolver for `PersonCardView` (merges summary + full card and validates actions).
nonisolated struct PersonCardPresentation: Equatable, Sendable {
    struct CopyAction: Equatable, Sendable {
        var label: String
        var value: String
    }

    struct ExternalAction: Equatable, Sendable {
        var label: String
        var url: URL
    }

    struct ChatAction: Equatable, Sendable {
        var label: String
        var messagingSource: String
        var userID: String
    }

    var displayName: String
    var secondaryIdentifier: String?
    var subtitle: String?
    var avatarURL: String?
    var sourceLabel: String
    var fields: [PeopleLookupField]
    var copyAction: CopyAction?
    var externalAction: ExternalAction?
    var chatAction: ChatAction?

    /// Messaging source ids natively supported by iOS `LarkChatView` even before `GET /api/v1/messaging` is cached.
    static let builtInChatSources: Set<String> = ["lark", "feishu", "larkx"]

    /// Whether `source` can be safely opened in iOS's native `LarkChatView`: either one of the built-in Lark/Feishu
    /// sources or a `contributes.messaging` source id registered on the active hub (ignoring unknown/unregistered sources).
    static func supportsOpenChat(source: String, registeredMessagingSources: Set<String> = []) -> Bool {
        let normalized = source.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return false }
        return builtInChatSources.contains(normalized) || registeredMessagingSources.contains(normalized)
    }

    static func resolve(
        person: ResolvedPerson,
        card: PeopleLookupCard?,
        registeredMessagingSources: Set<String> = [],
        copyIDLabel: String = String(localized: "Copy ID [People Lookup]"),
        copyHandleLabel: String = String(localized: "Copy handle [People Lookup]"),
        openProfileLabel: String = String(localized: "Open profile [People Lookup]")
    ) -> PersonCardPresentation {
        let displayName = nonEmpty(card?.name) ?? person.name
        let handle = nonEmpty(card?.handle) ?? nonEmpty(person.handle)
        let subtitle = nonEmpty(card?.subtitle) ?? nonEmpty(person.subtitle)
        let avatarURL = nonEmpty(card?.avatarURL) ?? nonEmpty(person.avatarURL)
        let sourceLabel = nonEmpty(card?.sourceLabel) ?? person.sourceLabel
        let profileURL = nonEmpty(card?.url) ?? nonEmpty(person.url)
        let fields = (card?.cardFields.isEmpty == false ? card?.cardFields : nil) ?? person.cardFields
        let rawActions = (card?.actions.isEmpty == false ? card?.actions : nil) ?? person.actions

        let secondaryIdentifier: String? = if let handle, handle != displayName {
            handle
        } else if handle == nil, person.id != displayName, !person.id.isEmpty {
            person.id
        } else {
            nil
        }

        let explicitCopy = rawActions.first { $0.kind == .copyID && nonEmpty($0.value) != nil }
        let copyTarget = nonEmpty(explicitCopy?.value) ?? handle ?? nonEmpty(person.id)
        let copyAction: CopyAction? = copyTarget.map { target in
            let label = nonEmpty(explicitCopy?.label) ?? (handle != nil ? copyHandleLabel : copyIDLabel)
            return CopyAction(label: label, value: target)
        }

        let explicitExternal = rawActions.first { $0.kind == .openURL && safeHTTPSURL($0.url) != nil }
        let externalURL = safeHTTPSURL(explicitExternal?.url) ?? safeHTTPSURL(profileURL)
        let externalAction: ExternalAction? = externalURL.map { url in
            CopyOrExternal.external(label: nonEmpty(explicitExternal?.label) ?? openProfileLabel, url: url)
        }

        let explicitChat = rawActions.first {
            $0.kind == .openChat
                && nonEmpty($0.messagingSource).map { supportsOpenChat(source: $0, registeredMessagingSources: registeredMessagingSources) } == true
                && nonEmpty($0.userID) != nil
        }
        let chatAction: ChatAction? = explicitChat.flatMap { act in
            guard let source = nonEmpty(act.messagingSource),
                  supportsOpenChat(source: source, registeredMessagingSources: registeredMessagingSources),
                  let uid = nonEmpty(act.userID),
                  let label = nonEmpty(act.label) else { return nil }
            return ChatAction(label: label, messagingSource: source, userID: uid)
        }

        return PersonCardPresentation(
            displayName: displayName,
            secondaryIdentifier: secondaryIdentifier,
            subtitle: subtitle,
            avatarURL: avatarURL,
            sourceLabel: sourceLabel,
            fields: fields,
            copyAction: copyAction,
            externalAction: externalAction,
            chatAction: chatAction
        )
    }

    /// Strict HTTPS-only URL sanitizer matching the server and Web safety rules (no userinfo, non-empty host).
    static func safeHTTPSURL(_ raw: String?) -> URL? {
        guard let trimmed = nonEmpty(raw), trimmed.count <= 2048,
              let comps = URLComponents(string: trimmed),
              comps.scheme?.lowercased() == "https",
              let host = comps.host, !host.isEmpty,
              comps.user == nil, comps.password == nil,
              let url = comps.url else {
            return nil
        }
        return url
    }

    private static func nonEmpty(_ s: String?) -> String? {
        guard let trimmed = s?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }

    private enum CopyOrExternal {
        static func external(label: String, url: URL) -> ExternalAction {
            ExternalAction(label: label, url: url)
        }
    }
}

/// Adaptive container for `PersonCardView`: uses a fitted sheet on iPhone compact width and a popover/medium sheet
/// on iPad regular width, keeping the chat responsive in light and dark modes.
struct PersonCardSheetHost: View {
    let person: ResolvedPerson
    var onOpenExternalURL: ((URL) -> Void)? = nil
    var onOpenConversation: ((LarkConversation) -> Void)? = nil
    @State private var measuredHeight: CGFloat = Theme.Size.box200

    var body: some View {
        ScrollView {
            PersonCardView(
                person: person,
                onOpenExternalURL: onOpenExternalURL,
                onOpenConversation: onOpenConversation
            )
            .onGeometryChange(for: CGFloat.self, of: { $0.size.height }) { h in
                if h > 0 { measuredHeight = h }
            }
        }
        .scrollBounceBehavior(.basedOnSize)
        .presentationDetents([.height(max(measuredHeight, Theme.Size.box180)), .medium, .large])
        .presentationDragIndicator(.visible)
    }
}

/// Shared presenter for tapping inline person pills in chat views: keeps `ChatView`'s value size tiny (`MainPagesStackTests`)
/// by storing both the active person card and any queued/opened direct messaging conversation on one reference object.
@Observable final class PersonCardPresenter {
    var activePerson: ResolvedPerson?
    var openedConversation: LarkConversation?
    @ObservationIgnored private var pendingConversation: LarkConversation?

    func open(_ person: ResolvedPerson) {
        activePerson = person
    }

    /// Dismisses the person card sheet first and promotes `conversation` once dismissal finishes (`promotePendingConversation`),
    /// avoiding SwiftUI dropping a second sheet presented in the same transaction as the first sheet's dismissal.
    func openConversation(_ conversation: LarkConversation) {
        if activePerson != nil {
            pendingConversation = conversation
            activePerson = nil
        } else {
            openedConversation = conversation
        }
    }

    func promotePendingConversation() {
        guard let next = pendingConversation else { return }
        pendingConversation = nil
        openedConversation = next
    }
}

/// ViewModifier attaching the native person card sheet and direct messaging chat sheet to a chat surface.
struct PersonCardSheetModifier: ViewModifier {
    @Bindable var presenter: PersonCardPresenter
    var onOpenExternalURL: ((URL) -> Void)? = nil

    func body(content: Content) -> some View {
        content
            .sheet(item: $presenter.activePerson, onDismiss: {
                presenter.promotePendingConversation()
            }) { person in
                PersonCardSheetHost(
                    person: person,
                    onOpenExternalURL: onOpenExternalURL,
                    onOpenConversation: { conversation in
                        presenter.openConversation(conversation)
                    }
                )
            }
            .sheet(item: $presenter.openedConversation) { conversation in
                NavigationStack {
                    LarkChatView(conversation: conversation, messageComposer: true)
                        .pageToolbar { SheetClose { presenter.openedConversation = nil } }
                        .feishuRoutes()
                }
            }
    }
}

extension View {
    func personCardPresentation(_ presenter: PersonCardPresenter, onOpenExternalURL: ((URL) -> Void)? = nil) -> some View {
        modifier(PersonCardSheetModifier(presenter: presenter, onOpenExternalURL: onOpenExternalURL))
    }
}
