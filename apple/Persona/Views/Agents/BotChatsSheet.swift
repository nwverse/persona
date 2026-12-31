import PersonaWire
import SwiftUI

// What a bot's chat shows of the bot (#50237): the sheet that switches between its chats and starts one, the notice that
// its Home Chat moved on, and its avatar in the header; and, on the Bots page, the questions under a bot's row.

/// The page's own state for its bot, one reference on `ChatView` (`MainPagesStackTests`).
@MainActor @Observable final class BotChatsUI {
    var showsChats = false
}

/// Behind a chat's page: follows its bot while the page is in front, remembers its Home Chat, comes back to the chat the
/// page was opened with when that one is asked for by name, and presents the sheet. Nothing here draws, so a push about
/// the session draws this view again and not the page.
struct BotChatWatcher: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    /// The chat the page was opened with (`ChatView.opened`).
    let opened: SessionKey
    let ui: BotChatsUI
    let open: (SessionKey) -> Void

    private struct Shown: Hashable { var key: SessionKey; var bot: BotAddress?; var home: Bool }
    #if DEBUG
    private static var debugShown = false
    #endif

    var body: some View {
        let session = model.session(key)
        let bot = model.botBlocks.bot(of: key, session)
        Color.clear
            .accessibilityHidden(true)
            .tabActiveTask(id: bot) {
                guard let bot, let api = model.api(bot.group) else { return }
                await BotDirectory.shared.follow(bot, api: api)
            }
            .task { await BotHomes.shared.load() }
            .onChange(of: Shown(key: key, bot: bot, home: session?.isBotHome == true), initial: true) { _, now in
                if now.home, let bot = now.bot { BotHomes.shared.opened(now.key, of: bot) }
            }
            .onChange(of: model.chatSwitched[opened]) { _, asked in
                if asked == opened, key != opened { open(opened) }
            }
            #if DEBUG
            // `-showBotChats YES`: the sheet up once the hub lists the bot's chats, for shots and UI tests.
            .onChange(of: BotDirectory.shared.target(bot) != nil, initial: true) { _, listed in
                if listed, !Self.debugShown, UserDefaults.standard.bool(forKey: "showBotChats") {
                    Self.debugShown = true
                    ui.showsChats = true
                }
            }
            #endif
            .sheet(isPresented: Binding(get: { ui.showsChats && bot != nil }, set: { ui.showsChats = $0 })) {
                if let bot {
                    BotChatsSheet(bot: bot, name: session?.botName ?? "", current: key, ui: ui, open: open)
                }
            }
    }
}

/// The avatar in a chat's header: the bot's own, as its row has it, else the coding Agent's.
struct ChatHeaderAvatar: View {
    let session: Session
    let side: CGFloat

    var body: some View {
        if let row = BotDirectory.shared.row(BotAddress(session)) {
            PersonalAgentAvatar(session: row, size: side, surface: Theme.pageBackground)
        } else {
            CodingAgentAvatar(session: session, side: side, ringColor: Theme.pageBackground, decorative: true)
        }
    }
}

/// Over the composer of a chat that was its bot's Home Chat until the bot got a new one. The page stays where it is, with
/// its draft, until the user goes to the new one. While a question of this chat's still waits, it says where the answer
/// goes, on a page that never was Home here too: the bot takes it in its Home Chat then (`BotAnswerPlace`).
struct BotHomeNotice: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    /// A card of this chat's own waits on the page.
    let asks: Bool
    let place: BotAnswerPlace
    let open: (SessionKey) -> Void

    var body: some View {
        if let session = model.session(key), let bot = BotAddress(session) {
            let answered = asks ? place.home(BotAnswerPlace.Question(session, of: bot, in: model)) : nil
            if answered != nil || BotHomes.shared.moved(key, of: bot, home: session.isBotHome) {
                notice(session.botName ?? String(localized: "Bot"), bot: bot, answered: answered)
            }
        }
    }

    private func notice(_ name: String, bot: BotAddress, answered: SessionKey?) -> some View {
        NoticeBanner(text: words(name, answered: answered != nil), tone: .neutral, symbol: Theme.Icon.personalAgents, lineLimit: nil,
                     dismiss: answered == nil ? { BotHomes.shared.stay(bot) } : nil) {
            if let home = answered ?? home(of: bot) {
                let recover = {
                    Haptics.tap()
                    open(home)
                }
                Button("Go to Home Chat", action: recover).accessibilityIdentifier("bot-home-moved.open")
            }
        }
        .accessibilityIdentifier("bot-home-moved")
    }

    /// Nothing is promised of an answer the hub has not placed yet.
    private func words(_ name: String, answered: Bool) -> String {
        if answered {
            return String(localized: "\(name) has a new Home Chat. Your answer to this question goes there. Messages you write here stay in this chat.")
        }
        return asks ? String(localized: "\(name) has a new Home Chat.")
            : String(localized: "\(name) has a new Home Chat. What you write here stays in this chat.")
    }

    /// The new one, by the sessions, else by the bot's row; nil until either has it.
    private func home(of bot: BotAddress) -> SessionKey? {
        let listed = (model.sessionsByMachine[key.machineRef] ?? []).first { $0.isBotHome && $0.bot?.id == bot.bot.rawValue }?.key
        let found = listed ?? BotDirectory.shared.row(bot)?.botChat(group: bot.group)
        return found == key ? nil : found
    }
}

extension EnvironmentValues {
    /// Set by `BotAnswers` on the footer of a chat's own page, for the notice among its cards.
    @Entry var botFooter: BotAnswers.Footer? = nil
}

/// On the footer of a chat's own page: where the open question of a bot's closed chat is answered. Asked for while a card of
/// the chat's own waits, and said by `BotFooterNotice`.
struct BotAnswers: ViewModifier {
    struct Footer {
        let asks: Bool
        let place: BotAnswerPlace
        let open: (SessionKey) -> Void
    }

    let key: SessionKey
    /// A coding Agent's chat, and none of its subagents'.
    let shown: Bool
    let cards: [PendingCards.Card]
    let open: (SessionKey) -> Void
    @State private var place = BotAnswerPlace()

    func body(content: Content) -> some View {
        // Not a card of a chat folded under this one, nor one only Orca takes the answer to.
        let asks = shown && cards.contains { $0.interaction.sessionKey == key && $0.interaction.terminalOnly != true }
        content
            .environment(\.botFooter, shown ? Footer(asks: asks, place: place, open: open) : nil)
            .background { if asks { BotAnswerWatcher(key: key, place: place) } }
    }
}

/// `BotHomeNotice` where the footer has its cards. Nothing on every other page, and no room taken.
struct BotFooterNotice: View {
    @Environment(\.botFooter) private var footer
    let key: SessionKey

    var body: some View {
        if let footer { BotHomeNotice(key: key, asks: footer.asks, place: footer.place, open: footer.open) }
    }
}

/// Behind the composer while a card of the chat's own waits: asks where its answer goes, again whenever that may have changed.
/// Draws nothing.
struct BotAnswerWatcher: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let place: BotAnswerPlace

    var body: some View {
        let session = model.session(key)
        let bot = BotAddress(session)
        let question = bot.flatMap { bot in session.flatMap { BotAnswerPlace.Question($0, of: bot, in: model) } }
        Color.clear
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            .task(id: question) {
                await place.ask(question, api: bot.flatMap { model.api($0.group) })
            }
    }
}

extension BotAnswerPlace.Question {
    /// For the page of `session`, as the app has it now.
    @MainActor init?(_ session: Session, of bot: BotAddress, in model: AppModel) {
        guard let row = BotDirectory.shared.row(bot) else { return nil }
        let store = model.chat(session.key)
        self.init(session.key, status: session.status, row: row, group: bot.group, pending: store.pending,
                  held: session.undelivered?.isEmpty == false, after: store.sendFeedback?.id)
    }
}

/// One bot's chats, to pick one: its Home Chat with a new one under it, the others, and folded its automatic runs and
/// closed chats.
struct BotChatsSheet: View {
    @Environment(AppModel.self) private var model
    let bot: BotAddress
    let name: String
    let current: SessionKey
    let ui: BotChatsUI
    let open: (SessionKey) -> Void
    @State private var chats = BotChatsModel()
    @State private var pick: Pick?
    @State private var showsAutomatic = false
    @State private var showsClosed = false

    private enum Pick: Hashable { case chat(BotChat), new }
    /// What makes the list worth reading again while it is open: another Home Chat, or a question come or gone.
    private struct Trigger: Hashable { var target: BotChatTarget?; var home: String?; var waiting: [BotWaiting] }

    var body: some View {
        let row = BotDirectory.shared.row(bot)
        let target = BotDirectory.shared.target(bot)
        let retry = {
            Haptics.tap()
            Task { await load(target) }
        }
        NavigationStack {
            List(selection: $pick) {
                if let failure = chats.failure {
                    Section {
                        NoticeBanner(text: String(localized: "Couldn't refresh the chats: \(failure)"), tone: .danger) {
                            Button("Try Again", action: retry).accessibilityIdentifier("bot-chats.reload")
                        }
                        .listRowInsets(EdgeInsets())
                        .listRowBackground(Color.clear)
                    }
                }
                if let sections = chats.sections { list(sections, waiting: row?.bot?.waiting ?? []) }
            }
            .themedPage()
            .overlay { if chats.sections == nil, chats.loading { ProgressView() } }
            .refreshable { await load(target) }
            .navigationTitle(String(localized: "\(name)'s Chats"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose { ui.showsChats = false } }
        }
        .onChange(of: pick) { _, now in if let now { take(now) } }
        .task(id: Trigger(target: target, home: row?.bot?.sessionId, waiting: row?.bot?.waiting ?? [])) {
            await load(target)
            // A chat that has just opened on the computer is not in Persona's lists yet: look again a few times.
            for _ in 0 ..< 5 where chats.hasUnlisted {
                try? await Task.sleep(for: .seconds(3))
                guard !Task.isCancelled else { return }
                await load(target)
            }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
    }

    @ViewBuilder private func list(_ sections: BotChatList.Sections, waiting: [BotWaiting]) -> some View {
        Section {
            ForEach(sections.home) { row($0, waiting: waiting) }
            if chats.canStart { newChat } else if chats.isEmpty { Text("No chats yet [Bot Chats]").foregroundStyle(.secondary) }
        } footer: {
            if chats.work == nil, chats.workFailure != nil || chats.earlier != nil {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    if let failure = chats.workFailure {
                        // Of a request that may have made its chat, why nothing is known yet: not that it failed.
                        Text(failure).foregroundStyle(chats.earlier == nil ? Theme.danger : Color.secondary)
                            .accessibilityIdentifier("bot-chats.failure")
                    }
                    if chats.earlier == .unconfirmed {
                        Text("The last new chat wasn't confirmed. Trying again won't start a second one.")
                    } else if chats.earlier == .unresolved, chats.workFailure == nil {
                        Text("The last new chat may already be in the list. Open it there, or start another.")
                    }
                }
            }
        }
        if !sections.other.isEmpty {
            Section("Other Chats [Bot Chats]") { ForEach(sections.other) { row($0, waiting: waiting) } }
        }
        folded(sections.automatic, title: String(localized: "Automatic Runs (\(sections.automatic.count)) [Bot Chats]"), waiting: waiting,
               id: "bot-chats.automatic", open: $showsAutomatic)
        folded(sections.closed, title: String(localized: "Closed (\(sections.closed.count)) [Bot Chats]"), waiting: waiting,
               id: "bot-chats.closed", open: $showsClosed)
    }

    @ViewBuilder private func folded(_ rows: [BotChat], title: String, waiting: [BotWaiting], id: String, open: Binding<Bool>) -> some View {
        if !rows.isEmpty {
            Section {
                DisclosureSection(isExpanded: open) {
                    ForEach(rows) { row($0, waiting: waiting) }
                } label: {
                    Text(title).lineLimit(1).accessibilityIdentifier(id)
                }
            }
        }
    }

    private func row(_ chat: BotChat, waiting: [BotWaiting]) -> some View {
        let isCurrent = bot.key(chat.sessionId) == current
        return BotChatRow(chat: chat, name: BotChatName.text(title: chat.title, home: chat.home, closed: chat.closed) ?? "",
                          asks: waiting.filter { $0.sessionId != nil && $0.sessionId == chat.sessionId },
                          current: isCurrent, opening: chats.work == .opening(chat.id))
            .tag(Pick.chat(chat))
            .selectionDisabled(!chat.way.works || chats.work != nil)
            .accessibilityAddTraits(isCurrent ? [.isButton, .isSelected] : .isButton)
            .accessibilityIdentifier("bot-chat")
    }

    /// Under the Home Chat, as a list of folders has its New Folder.
    private var newChat: some View {
        HStack(spacing: Theme.Space.s) {
            if chats.work == .starting { ProgressView().controlSize(.small) } else { ThemedIcon(Theme.Icon.add) }
            Text(startTitle).lineLimit(1)
        }
        .foregroundStyle(Theme.accent)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(.rect)
        .tag(Pick.new)
        .selectionDisabled(chats.work != nil)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isButton)
        .accessibilityIdentifier("bot-chats.new")
    }

    private var startTitle: String {
        switch chats.earlier {
        case .unconfirmed: String(localized: "Try Again")
        case .unresolved: String(localized: "Start Another Chat")
        case nil: String(localized: "New Chat [Bot Chats]")
        }
    }

    private func load(_ target: BotChatTarget?) async {
        guard let target, let api = model.api(bot.group), let account = model.phoneAccount(in: bot.group) else { return }
        await chats.load(target, account: account, api: api)
    }

    private func take(_ picked: Pick) {
        guard let api = model.api(bot.group) else { pick = nil; return }
        Haptics.tap()
        Task {
            let next = switch picked {
            case .chat(let chat): await chats.open(chat, api: api)
            case .new: await chats.start(api: api)
            }
            pick = nil // the same row can be picked again
            // Only while the sheet still stands: closed meanwhile, the chat is there to open later and takes nobody away.
            guard let next, ui.showsChats else { return }
            ui.showsChats = false
            if next != current { open(next) }
        }
    }
}

/// A chat in the sheet: its name, the questions that wait in it, and when it was last active.
private struct BotChatRow: View {
    let chat: BotChat
    let name: String
    let asks: [BotWaiting]
    let current: Bool
    let opening: Bool

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(name).font(Theme.Font.body).foregroundStyle(chat.way.works ? Color.primary : Color.secondary).lineLimit(1)
                ForEach(asks) { ask in
                    HStack(spacing: Theme.Space.xs) {
                        StatusDot(state: .needsYou, size: Theme.Size.dotXS).accessibilityHidden(true)
                        Text(ask.ask ?? StateName.needsYou.text).lineLimit(1)
                    }
                    .font(Theme.Font.label).foregroundStyle(.secondary)
                }
                if !chat.way.works {
                    Text(chat.way == .unlisted ? String(localized: "Not in Persona yet") : String(localized: "Open it in Orca"))
                        .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                }
            }
            Spacer(minLength: Theme.Space.s)
            if opening {
                ProgressView().controlSize(.small)
            } else if chat.lastActiveMs > 0 {
                Text(Date(timeIntervalSince1970: Double(chat.lastActiveMs) / 1000), format: .relative(presentation: .named))
                    .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            if current { ThemedIcon(Theme.Icon.done).font(Theme.Font.labelStrong).foregroundStyle(Theme.accent).accessibilityHidden(true) }
        }
        .contentShape(.rect)
        .accessibilityElement(children: .combine)
    }
}

/// A question under its bot's row on the Bots page: what it asks and in which chat. A tap opens that chat, where the
/// question's card is; one Persona cannot open says where it is answered instead.
struct BotQuestionRow: View {
    let question: BotWaiting
    /// `PersonalAgentSession.place(of:row:)`.
    let place: String

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.question).font(Theme.Font.label).foregroundStyle(StatusPalette.needsYou.text)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(question.ask ?? StateName.needsYou.text).font(Theme.Font.secondary).foregroundStyle(Color.primary).lineLimit(2)
                Text(place).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
            }
        }
        .padding(.leading, Theme.Size.well + Theme.Space.m) // under the bot's name
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(.rect)
        .accessibilityElement(children: .combine)
    }
}
