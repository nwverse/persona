import Foundation
import PersonaWire

// An Orca bot's chats (#50237; the server's side is #50238): the questions that wait in them, the list a chat's page
// switches between, and starting one. The hub decides what is listed and allowed; the app checks that an answer is about
// the bot it asked for, and never opens a chat on one that is not.

/// The personal Agent row, the Orca bot and the Orca chat have ids of their own. Only a Persona `SessionID` names a
/// transcript or its composer, so none of these can be passed for one.
nonisolated struct BotRowID: RawRepresentable, Codable, Hashable, Sendable { let rawValue: String }
nonisolated struct BotID: RawRepresentable, Codable, Hashable, Sendable { let rawValue: String }
nonisolated struct BotChatID: RawRepresentable, Codable, Hashable, Sendable { let rawValue: String }

/// An element that reads as nil instead of failing its list.
private nonisolated struct Lenient<Value: Decodable>: Decodable {
    let value: Value?
    init(from decoder: Decoder) throws { value = try? Value(from: decoder) }
}

nonisolated extension KeyedDecodingContainer {
    /// The elements this version can read, in order, the first of two with one id; empty for a missing or odd list.
    func decodeReadable<Value: Decodable & Identifiable>(_ type: Value.Type, forKey key: Key) -> [Value] {
        var seen = Set<Value.ID>()
        return ((try? decode([Lenient<Value>].self, forKey: key)) ?? []).compactMap(\.value).filter { seen.insert($0.id).inserted }
    }

    fileprivate func text(_ key: Key) -> String? {
        guard let line = (try? decode(String.self, forKey: key))?.split(whereSeparator: \.isWhitespace).joined(separator: " "),
              !line.isEmpty else { return nil }
        return line
    }

    fileprivate func flag(_ key: Key) -> Bool { (try? decode(Bool.self, forKey: key)) ?? false }
}

/// One question of a bot's that waits for the user, with the chat that asks it (`bot.waiting[]`, newest first).
nonisolated struct BotWaiting: Codable, Identifiable, Hashable, Sendable {
    let id: InteractionID
    /// The Persona session that asks. Nil: Persona cannot open that chat, and no other one is opened in its place.
    fileprivate(set) var sessionId: SessionID?
    fileprivate(set) var chatTitle: String?
    fileprivate(set) var ask: String?
    let closed: Bool
    /// Only the Orca app takes the answer.
    fileprivate(set) var terminalOnly: Bool

    private enum CodingKeys: String, CodingKey { case id, sessionId, chatTitle, ask, closed, terminalOnly }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(InteractionID.self, forKey: .id)
        sessionId = c.text(.sessionId).map(SessionID.init(rawValue:))
        chatTitle = c.text(.chatTitle)
        ask = c.text(.ask)
        closed = c.flag(.closed)
        terminalOnly = c.flag(.terminalOnly)
    }

    /// Only that it waits is said of a blocked bot's question.
    mutating func withhold() { (sessionId, chatTitle, ask, terminalOnly) = (nil, nil, nil, true) }
}

nonisolated extension PersonalAgentSession {
    /// This row without what `newer`, the same bot's row in a newer answer, no longer says. The hub can leave out the bot's
    /// latest words, its question and its Home Chat, and of each question that waits all but its place (#50636, #50741); a
    /// question can come under another id then, and one `newer` does not list is gone. Nothing is taken over from `newer`,
    /// and an answer without a readable bot says nothing of one.
    func withoutWhatIsGone(from newer: PersonalAgentSession) -> PersonalAgentSession {
        guard let held = bot, let said = newer.bot else { return self }
        var row = self
        if (newer.previewText ?? "").isEmpty { (row.previewText, row.previewIsMine) = (nil, nil) }
        if said.blocked {
            row.bot?.blocked = true
            row.bot?.chatsAvailable = false
        }
        if (said.ask ?? "").isEmpty { row.bot?.ask = nil }
        if (said.sessionId ?? "").isEmpty { row.bot?.sessionId = nil }
        row.bot?.waiting = held.waiting.compactMap { question in
            guard let now = said.waiting.first(where: { $0.id == question.id }) else { return nil }
            var question = question
            if now.sessionId == nil { question.sessionId = nil }
            if now.chatTitle == nil { question.chatTitle = nil }
            if now.ask == nil { question.ask = nil }
            return question
        }
        return row
    }
}

/// A bot on one computer of one hub, by the ids its chats carry (`Session.bot.id`, #42034). Orca numbers bots on each
/// computer by itself, so the id alone names none.
nonisolated struct BotAddress: Codable, Hashable, Sendable {
    let group: String
    let machine: MachineID
    let bot: BotID

    init?(group: String, machine: String, bot: String) {
        guard !machine.isEmpty, !bot.isEmpty else { return nil }
        self.group = group
        self.machine = MachineID(machine)
        self.bot = BotID(rawValue: bot)
    }

    /// The bot whose chat `session` is; nil for an ordinary session.
    init?(_ session: Session?) {
        guard let session, let bot = session.bot else { return nil }
        self.init(group: session.key.group, machine: session.key.machineID, bot: bot.id)
    }

    func key(_ session: SessionID?) -> SessionKey? {
        guard let session, !session.rawValue.isEmpty else { return nil }
        return SessionKey(group: group, machineID: machine.rawValue, sessionID: session.rawValue)
    }
}

/// What a request about a bot's chats is for: its personal Agent row, and the bot the answer must be about.
nonisolated struct BotChatTarget: Codable, Hashable, Sendable {
    let row: BotRowID
    let address: BotAddress
}

nonisolated struct BotChat: Decodable, Identifiable, Hashable, Sendable {
    let chatId: BotChatID
    let sessionId: SessionID?
    let title: String?
    let lastActiveMs: Int64
    let home: Bool
    let automatic: Bool
    let closed: Bool
    let canOpen: Bool

    var id: BotChatID { chatId }

    private enum CodingKeys: String, CodingKey { case chatId, sessionId, title, lastActiveMs, home, automatic, closed, canOpen }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        guard let id = c.text(.chatId) else {
            throw DecodingError.dataCorruptedError(forKey: .chatId, in: c, debugDescription: "empty chat id")
        }
        chatId = BotChatID(rawValue: id)
        sessionId = c.text(.sessionId).map(SessionID.init(rawValue:))
        title = c.text(.title)
        lastActiveMs = (try? c.decode(Int64.self, forKey: .lastActiveMs)) ?? 0
        home = c.flag(.home)
        automatic = c.flag(.automatic)
        closed = c.flag(.closed)
        canOpen = c.flag(.canOpen)
    }

    /// How a tap gets there: its session as it is, the hub opening it first, not yet (an open chat no list has so far), or
    /// not from Persona.
    enum Way: Hashable, Sendable {
        case session(SessionID), open, unlisted, unavailable
        var works: Bool { self != .unlisted && self != .unavailable }
    }

    var way: Way {
        if let sessionId { return .session(sessionId) }
        return canOpen ? .open : closed ? .unavailable : .unlisted
    }
}

nonisolated enum BotChatError: Error, LocalizedError {
    /// The answer is about another bot, computer or chat.
    case mismatch
    /// This bot's last request is still on its way.
    case busy
    /// The request could not be kept on this device, so it was not sent.
    case storage
    /// The hub cannot tell which chat the earlier request became, or whether it became one: only the user can.
    case unresolved

    var errorDescription: String? {
        switch self {
        case .unresolved: String(localized: "The last new chat may already be in the list. Open it there, or start another.")
        case .mismatch: String(localized: "The answer was for another chat, so nothing was opened. Refresh and try again.")
        case .busy: String(localized: "The last request for this bot is still on its way")
        case .storage: String(localized: "This device couldn't save the request, so no chat was started")
        }
    }
}

nonisolated extension BotChatError {
    /// What a failed call says to the user. The hub's own words for these refusals name rows and request ids and are for a
    /// log, so only what it wrote for the user, or a code the app has words for, is said as it is.
    static func words(_ error: Error) -> String {
        guard let refusal = error as? APIError else {
            return error.isTimeout ? String(localized: "The bot's computer didn't answer. Try again in a moment.") : error.localizedDescription
        }
        if refusal.userMessage != nil || refusal.businessMessage != nil { return refusal.localizedDescription }
        return switch refusal.status {
        case 401, 403: String(localized: "This device isn't allowed to make changes")
        case 404: String(localized: "The bot's computer can't do this right now") // also a bot whose computer is away
        case 400 ..< 500: String(localized: "This list is out of date. Refresh and try again.")
        default: String(localized: "The bot's computer didn't answer. Try again in a moment.")
        }
    }
}

nonisolated struct BotChatList: Decodable, Hashable, Sendable {
    let machineId: MachineID
    let botId: BotID
    let canCreate: Bool
    let chats: [BotChat]

    private enum CodingKeys: String, CodingKey { case machineId, botId, canCreate, chats }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        machineId = try c.decode(MachineID.self, forKey: .machineId)
        botId = try c.decode(BotID.self, forKey: .botId)
        canCreate = c.flag(.canCreate)
        chats = c.decodeReadable(BotChat.self, forKey: .chats)
    }

    func checked(for target: BotChatTarget) throws -> Self {
        guard machineId == target.address.machine, botId == target.address.bot else { throw BotChatError.mismatch }
        return self
    }

    /// As the page shows them, each in the hub's order: a closed chat stands with the closed ones whatever else it is.
    struct Sections: Hashable, Sendable {
        var home: [BotChat] = []
        var other: [BotChat] = []
        var automatic: [BotChat] = []
        var closed: [BotChat] = []
    }

    var sections: Sections {
        var out = Sections()
        for chat in chats {
            if chat.closed { out.closed.append(chat) }
            else if chat.home { out.home.append(chat) }
            else if chat.automatic { out.automatic.append(chat) }
            else { out.other.append(chat) }
        }
        return out
    }
}

/// Which chat the hub opened or started. It opens only once it is about the bot asked for, and the chat asked for.
nonisolated struct BotChatReceipt: Decodable, Hashable, Sendable {
    let machineId: MachineID
    let botId: BotID
    let chatId: BotChatID
    let sessionId: SessionID

    func destination(for target: BotChatTarget, opening: BotChatID? = nil) throws -> SessionKey {
        guard machineId == target.address.machine, botId == target.address.bot, !chatId.rawValue.isEmpty,
              opening == nil || opening == chatId, let key = target.address.key(sessionId) else { throw BotChatError.mismatch }
        return key
    }
}

/// The new chats asked for and not known to have started: one per account and bot, kept on this device until the hub says
/// which chat it became. The same request goes out again after a lost answer, a reconnect or a restart of the app, so the
/// hub can tell it from a second one: Orca itself starts another chat for an id it was sent before, once that chat has a
/// message.
actor BotChatRequests {
    static let shared = BotChatRequests()

    /// What a bot's last request came to.
    enum Outcome: String, Codable, Sendable {
        /// No answer yet: the same request finishes it.
        case unconfirmed
        /// The hub could not tell what came of it. Asking again tells no more, so it stands until the user starts another.
        case unresolved
    }

    /// Whose request it is, and for which bot. Only the pairing that made a request may send it again: to another hub, or
    /// under another identity, the same id would start a second chat.
    struct Key: Codable, Hashable, Sendable {
        /// `AppModel.phoneAccount(in:)`.
        let account: String
        let target: BotChatTarget
    }

    private struct Kept: Codable { var id: UUID; var outcome: Outcome }

    private let folder: URL?
    private var running = Set<Key>()
    private var kept: [Key: Kept]?

    init(folder: URL? = nil) { self.folder = folder }

    /// Nil: nothing is left of an earlier request, or it is still on its way.
    func outcome(_ key: Key) -> Outcome? { running.contains(key) ? nil : load()[key]?.outcome }

    /// Starts a chat, or finishes the one asked for before. `send` gets the request's id; a second call while one is on
    /// its way sends nothing. An unresolved request is never sent again, and only `another`, the user's own choice made
    /// with the chats in sight, gives it up for a new one.
    func start(_ key: Key, another: Bool = false, send: @Sendable (UUID) async throws -> BotChatReceipt) async throws -> SessionKey {
        guard running.insert(key).inserted else { throw BotChatError.busy }
        defer { running.remove(key) }
        var earlier = load()[key]
        if earlier?.outcome == .unresolved {
            guard another else { throw BotChatError.unresolved }
            earlier = nil
        }
        let id = earlier?.id ?? UUID()
        if earlier == nil { // on disk before it is sent: an answer that never comes must not lose it
            let before = kept?[key]
            kept?[key] = Kept(id: id, outcome: .unconfirmed)
            guard save() else { kept?[key] = before; throw BotChatError.storage }
        }
        do {
            let chat = try await send(id).destination(for: key.target)
            settle(key, nil)
            return chat
        } catch {
            switch (error as? APIError)?.code {
            case "bot_chat_unresolved":
                settle(key, Kept(id: id, outcome: .unresolved))
                throw BotChatError.unresolved
            case "bot_chat_conflict": settle(key, nil) // another bot's request: never this one's chat
            default:
                // Only a refusal of its very first try says for certain that no chat came of it.
                if earlier == nil, Self.refused(error) { settle(key, nil) }
            }
            throw error
        }
    }

    /// The hub turned the request down before it reached the computer. Anything else (no answer, 409, 502) may have
    /// started a chat.
    static func refused(_ error: Error) -> Bool {
        guard let status = (error as? APIError)?.status else { return false }
        return [400, 401, 403, 404, 405].contains(status)
    }

    private func settle(_ key: Key, _ left: Kept?) {
        kept?[key] = left
        _ = save() // left on disk by a failed write, the request only finishes the same chat again after a restart
    }

    private func load() -> [Key: Kept] {
        if let kept { return kept }
        let saved = LocalStateStore.fileURL("bot-chat-requests", in: folder)
            .flatMap { try? Data(contentsOf: $0) }
            .flatMap { try? JSONDecoder().decode([Key: Kept].self, from: $0) } ?? [:]
        kept = saved
        return saved
    }

    private func save() -> Bool {
        guard let kept, let data = try? JSONEncoder().encode(kept) else { return false }
        return StateCache.saveEncodedNow("bot-chat-requests", data: data, in: folder ?? LocalStateStore.defaultDirectory())
    }
}

extension APIClient {
    /// Longer than the hub waits for the computer (85 s at most for a start), so its own answer comes first.
    private static let botChatTimeout: TimeInterval = 100
    private struct BotChatOpen: Encodable { var machineId: MachineID; var botId: BotID; var chatId: BotChatID }
    private struct BotChatStart: Encodable { var machineId: MachineID; var botId: BotID; var clientId: String }

    /// Only for a row whose `chatsAvailable` is true.
    func botChats(_ target: BotChatTarget) async throws -> BotChatList {
        let blocks = (bots ?? Self.bots) as? BotBlocks
        let asked = blocks?.ask()
        let list = try await get(Self.agentPath(target.row.rawValue) + "/chats", as: BotChatList.self).checked(for: target)
        if let blocks, let asked { blocks.hear(chats: list.chats.compactMap { target.address.key($0.sessionId) }, of: target.address, asked: asked) }
        return list
    }

    /// Opens a chat Persona has no session of (`BotChat.Way.open`).
    func openBotChat(_ chat: BotChatID, of target: BotChatTarget) async throws -> SessionKey {
        let body = BotChatOpen(machineId: target.address.machine, botId: target.address.bot, chatId: chat)
        return try await post(Self.agentPath(target.row.rawValue) + "/chats/open", body: body, timeout: Self.botChatTimeout, as: BotChatReceipt.self)
            .destination(for: target, opening: chat)
    }

    /// A new chat of the bot's own: no folder, model or first message goes with it. `clientId` stays the same through
    /// every retry (`BotChatRequests`).
    func startBotChat(_ target: BotChatTarget, clientId: UUID) async throws -> BotChatReceipt {
        let body = BotChatStart(machineId: target.address.machine, botId: target.address.bot, clientId: clientId.uuidString.lowercased())
        return try await post(Self.agentPath(target.row.rawValue) + "/chats", body: body, timeout: Self.botChatTimeout, as: BotChatReceipt.self)
    }
}
