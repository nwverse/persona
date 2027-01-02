import MarkdownUI
import PersonaKit
import SwiftUI
import PersonaWire

/// One personal agent session: its messages (oldest at the top, "Load Earlier" for older pages), the work between them as one
/// collapsed line, and a send box. A send carries a fresh clientId; a retry reuses it, so the hub never sends twice. The bridge
/// does not stream: replies arrive through the hub's `agents` events (it re-announces at 4s/15s/45s after a send).
/// A message's long press copies, forwards or shares it; the top right opens Conversation Settings
/// (`PersonalAgentConversation.swift`, #23197).
struct PersonalAgentSessionView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State var session: PersonalAgentSession
    /// Finished line projection built incrementally off the main actor; compared by integer revision, never whole history.
    @State private var transcript = PersonalAgentTranscript()
    /// Opened step runs and individual steps, kept by step id across lazy scrolling and incremental updates.
    @State private var openTools = OpenTools()
    @State private var cursor: String?
    @State private var hasMore = false
    @State private var loadingOlder = false
    @State private var error: String?
    @State private var draft = ""
    @State private var pending: [Pending] = []
    /// The newest message id when /read was last called: every reload while open marks read (the list's
    /// unreadCount may be stale), but not again for the same tail, so the read's own change event does not loop.
    @State private var readTail: String?
    @State private var showSettings = false
    @State private var removedFromList = false
    #if os(iOS)
    /// The pressed message on its way to Forward To, and what was picked there (acted on once the sheet has gone).
    @State private var forwarding: ForwardDraft?
    @State private var forwardPicked: ForwardOutcome?
    @State private var forwardNewAgent: ForwardNewAgent?
    #endif

    struct Pending: Identifiable, Hashable {
        var id: String // clientId
        var text: String
        var sentAt: Date
        var state: State
        /// A try ended without a word of what became of it: sending it again says nothing of that one.
        var unknown = false
        enum State: Hashable { case sending, sent, failed(String) }
    }

    var body: some View {
        if model.botBlocks.shuts(row: session.id, group: forwardGroup) {
            BotBlockedPage(name: session.title, words: unsent) // the page stays, with what was written on it (#50237)
        } else {
            conversation
        }
    }

    private var unsent: [BotUnsentWords] {
        let draft = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        return (draft.isEmpty ? [] : [BotUnsentWords(id: "draft", text: draft, state: .draft)]) + pending.compactMap {
            guard case .failed = $0.state else { return nil }
            return BotUnsentWords(id: $0.id, text: $0.text, state: $0.unknown ? .unknown : .unsent)
        }
    }

    private var conversation: some View {
        ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(alignment: .leading, spacing: Theme.Space.m) {
                    if hasMore {
                        Button(loadingOlder ? String(localized: "Loading… [Personal Agent Session View 4927a5]") : String(localized: "Load Earlier")) { Task { await loadOlder() } }
                            .lineLimit(1)
                            .disabled(loadingOlder).frame(maxWidth: .infinity)
                    }
                    if let error {
                        Label(error, systemImage: Theme.Icon.error).font(Theme.Font.caption).foregroundStyle(Theme.danger)
                    }
                    ForEach(transcript.lines) { line in
                        switch line {
                        case .words(let m):
                            PersonalAgentBubble(message: m)
                                .modifier(PersonalAgentMessagePress(text: m.plainText, forward: forwardAction(m)))
                        case .steps(id: _, let steps):
                            PersonalAgentStepsLine(steps: steps)
                        }
                    }
                    ForEach(pending) { p in pendingBubble(p) }
                    Color.clear.frame(height: Theme.Size.line).id("bottom")
                }
                .padding(Theme.Space.l)
            }
            .onChange(of: transcript.tailRevision + pending.count) { _, _ in
                withAnimation { proxy.scrollTo("bottom", anchor: .bottom) }
            }
        }
        .environment(\.openTools, openTools)
        .modifier(PersonalAgentReplyLinks())
        .safeAreaInset(edge: .bottom) { composer }
        .navigationTitle(session.title)
        .navigationBarTitleDisplayMode(.inline)
        .pageToolbar {
            ToolbarItem(placement: .principal) {
                HStack(spacing: Theme.Space.s) {
                    PersonalAgentAvatar(session: session, size: 24, surface: Theme.pageBackground, showsCharge: true)
                    Text(session.title).font(Theme.Font.heading).lineLimit(1)
                    if let charge = session.charge { PersonalAgentBattery(charge: charge) }
                }
            }
            ToolbarItem(placement: .topBarTrailing) {
                Button { showSettings = true } label: { ToolbarIcon(Theme.Icon.more) }
                    .tint(.primary)
                    .accessibilityLabel(String(localized: "personalAgent.settings.title", defaultValue: "Conversation Settings",
                                               comment: "Personal Agent conversation: the settings sheet's title"))
                    .accessibilityIdentifier("personalAgent.settings.open")
            }
        }
        // Removed from the list there: the page goes once the sheet has (a pop while it is still going is dropped).
        .sheet(isPresented: $showSettings, onDismiss: { if removedFromList { dismiss() } }) {
            PersonalAgentSettingsSheet(session: session) { removedFromList = true }
        }
        #if os(iOS)
        .sheet(item: $forwarding, onDismiss: forwardDone) { d in ForwardSheet(draft: d) { forwardPicked = $0 } }
        .sheet(item: $forwardNewAgent) { f in
            NewChatView(contextBlock: f.refs.map(\.xml).joined(separator: "\n"), forwarded: f.refs, forwardedImages: f.images,
                        onlyGroup: forwardGroup) { s in
                forwardNewAgent = nil
                model.open(s.key)
            }
        }
        #endif
        .task { await reload(markRead: true) }
        .task {
            for await _ in PersonalAgentSync.shared.changes(of: session.id) { await reload(markRead: false) }
        }
    }

    @ViewBuilder private var composer: some View {
        VStack(spacing: Theme.Space.xs) {
            if !session.canSend {
                // An Orca bot is on no page of the Lark gateway's.
                Text(session.bot == nil ? String(localized: "You can't send messages to this session from Persona. Reply on the Lark gateway's web page.")
                    : String(localized: "This chat can't be messaged from Persona"))
                    .font(Theme.Font.caption).foregroundStyle(.secondary)
            }
            HStack(alignment: .bottom, spacing: Theme.Space.s) {
                TextField(String(localized: "Message \(PersonalAgentArrange.providerLabel(session.provider)) [Personal Agent Session View 72a8a3]"), text: $draft, axis: .vertical)
                    .lineLimit(1...6)
                    .textFieldStyle(.roundedBorder)
                    .disabled(!session.canSend)
                Button {
                    let text = draft.trimmingCharacters(in: .whitespacesAndNewlines)
                    guard !text.isEmpty else { return }
                    draft = ""
                    let p = Pending(id: UUID().uuidString.lowercased(), text: text, sentAt: Date(), state: .sending)
                    pending.append(p)
                    Task { await send(p) }
                } label: {
                    ThemedIcon(Theme.Icon.submit).font(Theme.Font.title)
                }
                .disabled(!session.canSend || draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                // Match the main chat composer (ComposerRow): ⌘⏎ sends. SwiftUI does not fire the shortcut while
                // the button is disabled, and keyboardShortcut is cross-platform (iPad hardware keyboards get it too).
                .keyboardShortcut(.return, modifiers: .command)
            }
        }
        .padding(.horizontal, Theme.Space.l).padding(.vertical, Theme.Space.s)
        .background(.bar)
    }

    @ViewBuilder private func pendingBubble(_ p: Pending) -> some View {
        VStack(alignment: .trailing, spacing: Theme.Space.xxs) {
            PersonalAgentBubble(message: PersonalAgentMessage(externalId: "local:" + p.id, role: "user",
                                                              blocks: [PersonalAgentBlock(text: p.text)]))
            switch p.state {
            case .sending: Text("Sending… [Personal Agent Session View 364970]").font(Theme.Font.label).foregroundStyle(.secondary)
            case .sent: Text("Sent, waiting for a reply").font(Theme.Font.label).foregroundStyle(.secondary)
            case .failed(let why):
                HStack {
                    Text("Failed: \(why)").font(Theme.Font.label).foregroundStyle(Theme.danger).lineLimit(2)
                    // The reason gives way; the buttons keep their one-line width.
                    Button("Retry [Components b8784c]") { Task { await send(p) } }.font(Theme.Font.label).lineLimit(1).fixedSize()
                    Button("Discard") { pending.removeAll { $0.id == p.id } }.font(Theme.Font.label).lineLimit(1).fixedSize()
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
    }

    /// The hub group this page reads through (the hub-level pages' group).
    private var forwardGroup: String { model.hub?.group ?? "" }

    /// Forward… for `m`: nil where the app has no Forward To (not an iPhone or iPad).
    private func forwardAction(_ m: PersonalAgentMessage) -> (() -> Void)? {
        #if os(iOS)
        return {
            let source = PersonalAgentConversation.source(m, in: session, group: forwardGroup)
            forwarding = ForwardDraft(source: source, raw: m.plainText, share: nil)
        }
        #else
        return nil
        #endif
    }

    #if os(iOS)
    /// Forward To has gone: start a new Agent with the forward, or put it over the target's box (`AppModel.forward`).
    private func forwardDone() {
        guard let picked = forwardPicked else { return }
        forwardPicked = nil
        switch picked {
        case .newAgent(let refs, let images): forwardNewAgent = ForwardNewAgent(refs: refs, images: images)
        case .target(let refs, let images, let target): model.forward(refs, images: images, to: target, group: forwardGroup)
        case .share, .select: break // not offered here: no share card, no Select Messages
        }
    }
    #endif

    private func send(_ p: Pending) async {
        guard let api = model.api else { return }
        set(p.id, .sending)
        do {
            let r = try await api.sendPersonalAgent(session.id, clientId: p.id, text: p.text)
            if r.outbox.status == "failed" { set(p.id, .failed(r.outbox.error ?? String(localized: "Send failed"))) } else { set(p.id, .sent) }
            await reload(markRead: false)
        } catch {
            if !BotChatRequests.refused(error), let i = pending.firstIndex(where: { $0.id == p.id }) { pending[i].unknown = true }
            let blocked = BotBlocked.refused(error) && pending.first { $0.id == p.id }?.unknown == true
            set(p.id, .failed(blocked ? AppModel.mayHaveArrived : error.localizedDescription))
        }
    }

    private func set(_ id: String, _ state: Pending.State) {
        if let i = pending.firstIndex(where: { $0.id == id }) { pending[i].state = state }
    }

    private func reload(markRead: Bool) async {
        guard let api = model.api else { return }
        do {
            let page = try await api.personalAgentMessages(session.id)
            if let s = page.session { session = s }
            // Older pages already loaded stay; the newest page updates only the tail off the main actor.
            let keptEarlier = await transcript.applyLatest(page.messages)
            if cursor == nil || !keptEarlier { cursor = page.nextCursor; hasMore = page.hasMore }
            settlePending(against: page.messages)
            error = nil
            let tail = page.messages.last?.id ?? ""
            if markRead || tail != readTail {
                readTail = tail
                try? await api.markPersonalAgentRead(session.id)
            }
        } catch {
            self.error = error.localizedDescription
        }
    }

    /// The stored copy of a sent message has no `local` field (observed 2026-10-31): a sent bubble goes away once a
    /// user message with the same words (as the agent chat compares them, `PendingMessage.same`) shows up after it was
    /// sent. Checked against the newest page only (O(page.count), never the whole history).
    private func settlePending(against newest: [PersonalAgentMessage]) {
        guard !pending.isEmpty else { return }
        pending.removeAll { p in
            guard p.state == .sent else { return false }
            let since = Int64((p.sentAt.timeIntervalSince1970 - 60) * 1000)
            return newest.contains { $0.role == "user" && PendingMessage.same($0.plainText, p.text) && ($0.createTimeMs ?? 0) >= since }
                || newest.contains { $0.local?.clientId == p.id }
        }
    }

    private func loadOlder() async {
        guard let api = model.api, let c = cursor, !loadingOlder else { return }
        loadingOlder = true
        defer { loadingOlder = false }
        do {
            let page = try await api.personalAgentMessages(session.id, cursor: c)
            await transcript.prependOlder(page.messages)
            cursor = page.nextCursor
            hasMore = page.hasMore
        } catch {
            self.error = error.localizedDescription
        }
    }
}

/// A message's words: the user's own in a bubble as typed, an Agent's as its Markdown, with reactions and attachments.
struct PersonalAgentBubble: View, Equatable {
    nonisolated let message: PersonalAgentMessage
    private var mine: Bool { message.role == "user" }

    nonisolated static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.message == rhs.message
    }

    var body: some View {
        VStack(alignment: mine ? .trailing : .leading, spacing: Theme.Space.xs) {
            ForEach(Array(message.blocks.enumerated()), id: \.offset) { _, b in block(b) }
        }
        .frame(maxWidth: .infinity, alignment: mine ? .trailing : .leading)
    }

    @ViewBuilder private func block(_ b: PersonalAgentBlock) -> some View {
        switch b.type {
        case "reaction":
            HStack(spacing: Theme.Space.xs) {
                Text(b.emoji ?? "").font(Theme.Font.title)
                Text("Reacted").font(Theme.Font.label).foregroundStyle(.secondary)
            }
            .padding(.horizontal, Theme.Space.s).padding(.vertical, Theme.Space.xxs)
            .background(Capsule().fill(Theme.Fill.chip))
        case "attachment":
            PersonalAgentAttachmentView(attachment: PersonalAgentAttachment(b))
        default:
            if mine {
                Text(b.text ?? "")
                    .readingContent()
                    .padding(.horizontal, Theme.Space.m).padding(.vertical, Theme.Space.s)
                    .background(RoundedRectangle(cornerRadius: Theme.Radius.bubble).fill(Theme.accent.opacity(0.18)))
            } else {
                PersonalAgentReply(text: b.text ?? "")
            }
        }
    }
}

/// An Agent's words, drawn as every other chat draws a reply: the app's Markdown view and theme, parsed once per text.
struct PersonalAgentReply: View {
    let text: String

    var body: some View {
        Markdown(MarkdownMemo.lines(text))
            .markdownSoftBreakMode(.lineBreak)
            .markdownTheme(.persona)
            .readingContent()
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    /// Parses the replies of `messages` off the main actor, so drawing them only looks the result up
    /// (docs/apple/performance.md, P4).
    nonisolated static func warmSync(_ messages: [PersonalAgentMessage]) {
        for message in messages where message.role != "user" {
            for block in message.blocks where block.type == "text" { _ = MarkdownMemo.lines(block.text ?? "") }
        }
    }

    @concurrent static func warm(_ messages: [PersonalAgentMessage]) async {
        warmSync(messages)
    }
}

/// A link in a reply opens inside the app, as in the other chats: one of Persona's own pages as the app's root opens it, a web
/// page in the link sheet. A modifier of its own, so typing in the page's box does not hand every reply a new action.
private struct PersonalAgentReplyLinks: ViewModifier {
    @Environment(AppModel.self) private var model
    @State private var link: LinkTarget?

    func body(content: Content) -> some View {
        content
            .environment(\.openURL, OpenURLAction { url in follow(url) })
            .sheet(item: $link) { LinkSheet(target: $0, key: model.assistantMain ?? model.assistantCurrent) }
    }

    private func follow(_ url: URL) -> OpenURLAction.Result {
        if let opened = model.openOwnLink(url) {
            if case .sheet(let page) = opened { model.linkSheet = page }
            return .handled
        }
        guard ["http", "https"].contains(url.scheme?.lowercased() ?? "") else { return .systemAction }
        link = LinkTarget(url: url)
        return .handled
    }
}

/// An attachment block (#31778): a picture with a safe https:// address is a reply picture (`ReplyPictureRun`: loaded
/// through the hub's remote image route, its box its final size, a tap opens the viewer); anything else is a chip with
/// its file name only, and a safe address it has opens in the app's link sheet.
struct PersonalAgentAttachmentView: View {
    let attachment: PersonalAgentAttachment

    var body: some View {
        if attachment.isImage, let url = attachment.url {
            ReplyPictureRun(block: ReplyImageBlock(all: [ReplyImage(url: url, alt: label)], shown: 0 ..< 1))
        } else if let url = attachment.url, let link = URL(string: url) {
            Link(destination: link) { chip }
        } else {
            chip
        }
    }

    private var label: String {
        attachment.name.isEmpty ? String(localized: "Attachment") : attachment.name
    }

    private var chip: some View {
        Label {
            Text(label)
        } icon: {
            let kind = attachment.isImage ? FileGlyph.image : FileGlyph(label)
            ThemedIcon(kind.symbol).foregroundStyle(kind.tint.map(AnyShapeStyle.init) ?? AnyShapeStyle(.secondary)) // the words' own gray
        }
        .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
        .padding(.horizontal, Theme.Space.s).padding(.vertical, Theme.Space.xxs)
        .background(Capsule().fill(Theme.Fill.chip))
    }
}

/// A message's long press: Copy, Forward…, Share (`PersonalAgentMessageMenu`); nothing for a message without words
/// (a reaction, tool steps only).
private struct PersonalAgentMessagePress: ViewModifier {
    let text: String
    var forward: (() -> Void)?

    func body(content: Content) -> some View {
        if text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            content
        } else {
            content.contextMenu { PersonalAgentMessageMenu(text: text, forward: forward) }
        }
    }
}
