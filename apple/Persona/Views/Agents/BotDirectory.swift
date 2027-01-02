import Foundation
import Observation
import PersonaWire

/// The Bots rows of the bots whose chats are open (#50237), by the ids those chats carry: a chat's page reads its bot's
/// avatar, Home Chat and list of chats here. Only a page in front follows its bot.
@MainActor @Observable final class BotDirectory {
    static let shared = BotDirectory()

    private var rows: [BotAddress: PersonalAgentSession] = [:]
    /// Apart from the rows, which change with every message: a page that only asks whether the chats can be listed is not
    /// drawn again for one (docs/apple/performance.md, P5).
    private var targets: [BotAddress: BotChatTarget] = [:]
    @ObservationIgnored private let sync: PersonalAgentSync?

    init(sync: PersonalAgentSync? = nil) { self.sync = sync }

    func row(_ bot: BotAddress?) -> PersonalAgentSession? { bot.flatMap { rows[$0] } }

    /// Nil until the hub says it lists this bot's chats, so on an older hub always.
    func target(_ bot: BotAddress?) -> BotChatTarget? { bot.flatMap { targets[$0] } }

    /// Keeps `bot`'s row as the hub has it until cancelled. The events are followed before the first read, so a change
    /// during it is not missed.
    func follow(_ bot: BotAddress, api: APIClient) async {
        let changes = (sync ?? .shared).changes()
        await read(bot, api: api)
        for await change in changes {
            guard !Task.isCancelled else { return }
            if change.everything || rows[bot].map({ change.sessionIDs.contains($0.id) }) == true {
                await read(bot, api: api)
            }
        }
    }

    /// Whether the list was read whole.
    @discardableResult func read(_ bot: BotAddress, api: APIClient) async -> Bool {
        guard api.group == bot.group else { return false }
        let pages = try? await CursorPager.collectAll(maxPages: 5) { cursor -> ([PersonalAgentSession], String?) in
            let page = try await api.personalAgentListPage(SessionListQuery(provider: "bot"), cursor: cursor)
            return (page.sessions, page.hasMore == true ? page.nextCursor : nil)
        }
        guard let pages, !Task.isCancelled else { return false } // out of reach: what was known stays
        let read = Dictionary(pages.joined().compactMap { row in row.botAddress(group: bot.group).map { ($0, row) } },
                              uniquingKeysWith: { _, latest in latest })
        let next = rows.filter { $0.key.group != bot.group }.merging(read) { _, latest in latest }
        var nextTargets: [BotAddress: BotChatTarget] = [:]
        for (address, row) in next { nextTargets[address] = row.botChatTarget(group: address.group) }
        if rows != next { rows = next }
        if targets != nextTargets { targets = nextTargets }
        return true
    }
}

/// Which chat was each bot's Home Chat when it was last open here. That chat being Home no longer is how its page knows
/// that Home moved on, after a restart of the app too: a chat that never was Home here says nothing.
@MainActor @Observable final class BotHomes {
    static let shared = BotHomes()

    private var seen: [BotAddress: SessionID] = [:]
    @ObservationIgnored private var loaded = false
    @ObservationIgnored private let folder: URL?

    init(folder: URL? = nil) { self.folder = folder }

    func load() async {
        guard !loaded else { return }
        let folder = folder
        let saved = await Task.detached(priority: .utility) {
            StateCache.load("bot-homes", as: [BotAddress: SessionID].self, in: folder) ?? [:]
        }.value
        guard !loaded else { return }
        loaded = true
        let known = saved.merging(seen) { _, here in here }
        if seen != known { seen = known }
    }

    /// `key`'s page shows it as `bot`'s Home Chat.
    func opened(_ key: SessionKey, of bot: BotAddress) {
        let chat = SessionID(key.sessionID)
        guard seen[bot] != chat else { return }
        seen[bot] = chat
        save()
    }

    /// `key` was `bot`'s Home Chat here, and by its session now is not.
    func moved(_ key: SessionKey, of bot: BotAddress, home: Bool) -> Bool { !home && seen[bot]?.rawValue == key.sessionID }

    /// The user goes on in the old chat: from now on it is one of the bot's other chats.
    func stay(_ bot: BotAddress) {
        guard seen.removeValue(forKey: bot) != nil else { return }
        save()
    }

    private func save() { StateCache.save("bot-homes", seen, in: folder) }
}

/// Where the open question of a closed chat is answered: in the bot's Home Chat, for as long as the chat stays closed.
/// Writing in it opens it again, and its answers stay in it from then on, while the chat's row says so a second or more
/// later. So the row only tells when it is worth asking. What the page says was asked of the bot's computer after the last
/// message from here, and is gone the moment another one leaves.
@MainActor @Observable final class BotAnswerPlace {
    nonisolated struct Question: Hashable, Sendable {
        let chat: SessionKey
        let home: SessionKey
        let target: BotChatTarget
        /// The last message sent from here: what was heard before it does not count after it.
        let after: UUID?

        /// Nil where there is nothing to ask: an open chat takes its own answers, and one that a message from here is on its
        /// way to, or may have reached, may be open by now. `held`: the hub keeps a message for it and sends that by itself.
        init?(_ chat: SessionKey, status: SessionStatus, row: PersonalAgentSession?, group: String, pending: [PendingMessage], held: Bool, after: UUID?) {
            guard !held, !pending.contains(where: \.mayReachChat),
                  let home = row?.answers(askedIn: chat, status: status, group: group), let target = row?.botChatTarget(group: group) else { return nil }
            self.chat = chat
            self.home = home
            self.target = target
            self.after = after
        }
    }

    private var confirmed: Question?

    /// The Home Chat the answer goes to; nil until the computer has said so for `question` as it is now.
    func home(_ question: Question?) -> SessionKey? { question == confirmed ? question?.home : nil }

    /// Asks for `question`, until cancelled by the next one. A list that cannot be read, or does not say, is tried a few times.
    func ask(_ question: Question?, api: APIClient?, pause: Duration = .seconds(3)) async {
        confirmed = nil
        guard let question, let api else { return }
        for attempt in 0 ..< 3 {
            if attempt > 0 { try? await Task.sleep(for: pause) }
            guard !Task.isCancelled else { return }
            let list = try? await api.botChats(question.target)
            guard !Task.isCancelled else { return }
            guard let closed = list?.answers(askedIn: question.chat, home: question.home, of: question.target.address) else { continue }
            if closed { confirmed = question }
            return // open again, or Home moved on: the rows bring what there is to ask next
        }
    }
}

nonisolated extension BotChatList {
    /// Whether `chat` is closed and `home` the bot's Home Chat now; nil when the list does not say.
    func answers(askedIn chat: SessionKey, home: SessionKey, of bot: BotAddress) -> Bool? {
        guard let asked = chats.first(where: { bot.key($0.sessionId) == chat }) else { return nil }
        guard asked.closed else { return false }
        return chats.first { $0.home && !$0.closed }.flatMap { bot.key($0.sessionId) }.map { $0 == home }
    }
}

nonisolated extension PendingMessage {
    /// It went in, may have, or may still go by itself: all but one that failed and certainly never reached the chat.
    var mayReachChat: Bool { state != .failed || !(refused == true || dispatched == false) }
}

/// The list of one bot's chats as its sheet shows it. Every answer is checked against the bot it was asked for, and one
/// that comes after the sheet moved on to another bot, or after a newer read, is dropped.
@MainActor @Observable final class BotChatsModel {
    enum Work: Hashable { case starting, opening(BotChatID) }

    /// The bot whose chats are listed, and the account a new one is asked for with.
    private(set) var key: BotChatRequests.Key?
    var target: BotChatTarget? { key?.target }
    private(set) var sections: BotChatList.Sections?
    private(set) var loading = false
    /// Why the list is not the hub's latest; the chats read before stay listed.
    private(set) var failure: String?
    private(set) var work: Work?
    /// Why the last chat did not open or start.
    private(set) var workFailure: String?
    /// What is left of a new chat asked for earlier (`BotChatRequests.Outcome`).
    private(set) var earlier: BotChatRequests.Outcome?
    /// By the latest read only: a list that could not be read again allows no new request.
    private var allowed = false
    /// Whether New Chat, or Try Again, is offered. A request that was not confirmed can be finished whatever the list says
    /// now, also while the bot's computer is away: the hub may know by now which chat it became, and else it says so.
    var canStart: Bool { allowed || earlier == .unconfirmed }
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private let requests: BotChatRequests

    init(requests: BotChatRequests = .shared) { self.requests = requests }

    var isEmpty: Bool { sections == BotChatList.Sections() }
    /// An open chat no list has yet: worth another read in a moment.
    var hasUnlisted: Bool { sections.map { ($0.home + $0.other + $0.automatic).contains { $0.way == .unlisted } } == true }

    func load(_ target: BotChatTarget, account: String, api: APIClient) async {
        await load(BotChatRequests.Key(account: account, target: target), api: api)
    }

    private func load(_ key: BotChatRequests.Key, api: APIClient) async {
        generation += 1
        let mine = generation
        if self.key != key {
            self.key = key
            sections = nil
            failure = nil
            workFailure = nil
            work = nil
            earlier = nil
            allowed = false
        }
        loading = true
        let result: Result<BotChatList, Error>
        do { result = .success(try await api.botChats(key.target)) } catch { result = .failure(error) }
        let left = await requests.outcome(key)
        guard mine == generation else { return }
        loading = false
        earlier = left
        switch result {
        case .success(let list):
            let next = list.sections
            if sections != next { sections = next }
            allowed = list.canCreate
            failure = nil
        case .failure(let error):
            allowed = false
            if !error.isCancellation { failure = BotChatError.words(error) }
        }
    }

    /// Where a tap on `chat` goes; nil when it goes nowhere, `workFailure` then saying why.
    func open(_ chat: BotChat, api: APIClient) async -> SessionKey? {
        guard let key else { return nil }
        switch chat.way {
        case .session(let id): return key.target.address.key(id)
        case .unlisted, .unavailable: return nil
        case .open: return await run(.opening(chat.id), for: key) { try await api.openBotChat(chat.id, of: key.target) }
        }
    }

    /// A new chat of the bot's, or the one asked for before that was never confirmed. Where the hub could not tell what
    /// came of that one, a tap with the button saying so (`earlier`) starts another; the first answer that says it only
    /// reads the list again.
    func start(api: APIClient) async -> SessionKey? {
        guard let key, canStart, work == nil else { return nil }
        let requests = requests, another = earlier == .unresolved
        let chat = await run(.starting, for: key) {
            try await requests.start(key, another: another) { id in try await api.startBotChat(key.target, clientId: id) }
        }
        let left = await requests.outcome(key)
        guard self.key == key else { return chat }
        earlier = left
        if chat == nil, left == .unresolved {
            let why = workFailure
            await load(key, api: api)
            if self.key == key { workFailure = why }
        }
        return chat
    }

    private func run(_ next: Work, for key: BotChatRequests.Key, _ body: () async throws -> SessionKey) async -> SessionKey? {
        guard work == nil else { return nil } // a second tap while one is on its way
        work = next
        workFailure = nil
        let result: Result<SessionKey, Error>
        do { result = .success(try await body()) } catch { result = .failure(error) }
        guard self.key == key, work == next else { return nil } // the sheet shows another bot now
        work = nil
        switch result {
        case .success(let chat): return chat
        case .failure(let error):
            workFailure = BotChatError.words(error)
            return nil
        }
    }
}
