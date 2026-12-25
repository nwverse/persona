import SwiftUI
import PersonaWire

// The Orca bots among the personal Agents (#41199): what a bot's row says and the chat it opens. The hub decides the
// state, the words and the counts (docs/protocol/protocol.md, `bot`), the same for every client; the app only draws them.

/// The `bot` object of a row whose source is an Orca bot, as much of it as the app draws. No other row has one, nor any
/// row of an older hub: those stay as they were.
nonisolated struct PersonalAgentBot: Codable, Hashable, Sendable {
    /// What the bot is doing. One this version does not know reads as `idle`.
    enum Status: String, Codable, Hashable, Sendable {
        case needsYou = "needs_you", working, paused, idle, unavailable
    }

    /// The computer it runs on, and the Agent session of its open Home Chat there: nil while no list has that chat.
    var machineId: String
    var sessionId: String?
    /// What it is for, one line.
    var purpose: String?
    var status: Status
    /// How many of its items wait for the user, and one line of the newest question among them.
    var needsYou: Int
    var ask: String?

    private enum CodingKeys: String, CodingKey { case machineId, sessionId, purpose, status, needsYou, ask }

    /// Field by field: one in another shape is left out, and never takes the row down with it.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        machineId = (try? c.decode(String.self, forKey: .machineId)) ?? ""
        sessionId = try? c.decode(String.self, forKey: .sessionId)
        purpose = try? c.decode(String.self, forKey: .purpose)
        status = (try? c.decode(Status.self, forKey: .status)) ?? .idle
        needsYou = (try? c.decode(Int.self, forKey: .needsYou)) ?? 0
        ask = try? c.decode(String.self, forKey: .ask)
    }

    /// The second line of its row, what matters now; `preview` is the row's latest words. Nil when there is nothing to say.
    func line(preview: String?) -> String? {
        switch status {
        case .needsYou: Self.oneLine(ask) ?? StateName.needsYou.text
        case .working: StateName.working.text
        case .paused: String(localized: "Paused")
        case .unavailable: String(localized: "Offline [Machine Entity be1b4f]")
        case .idle: Self.oneLine(preview) ?? Self.oneLine(purpose)
        }
    }

    private static func oneLine(_ text: String?) -> String? {
        let line = (text ?? "").split(whereSeparator: \.isWhitespace).joined(separator: " ")
        return line.isEmpty ? nil : line
    }
}

nonisolated extension PersonalAgentSession {
    /// Where a tap goes: the bot's own chat, the computer's ordinary Agent chat, in the hub group the row was read from.
    /// Nil for every other row and while no list has a bot's chat: the conversation page opens, as before.
    func botChat(group: String) -> SessionKey? {
        guard let bot, let session = bot.sessionId, !session.isEmpty, !bot.machineId.isEmpty else { return nil }
        return SessionKey(group: group, machineID: bot.machineId, sessionID: session)
    }
}

extension AppModel {
    /// A personal Agent asked for from outside its list (a Spotlight result, the Open Personal Agent intent, #4519): a
    /// bot's own chat as a notification opens one, any other its conversation over the Bots page, as a tap there opens it.
    func showPersonalAgent(_ session: PersonalAgentSession) {
        if let chat = session.botChat(group: hub?.group ?? "") {
            open(chat)
            return
        }
        // Off the shell's settings sheet, which would cover it, and no chat the last launch kept is pushed first.
        shellSettings = false
        openChat = nil
        selectedTab = .chats
        openPersonalAgent = session
    }
}

/// A personal Agent's row that opens it: a bot's own chat as the Agents list opens one (in a split's list column through
/// the split's path, `SettingsListLink`: a value link there could open nothing further), else its conversation page.
struct PersonalAgentLink<Label: View>: View {
    let session: PersonalAgentSession
    /// The hub group the row was read from.
    let group: String
    @ViewBuilder var label: () -> Label

    var body: some View {
        if let chat = session.botChat(group: group) {
            SettingsListLink(value: chat, label: label)
        } else {
            NavigationLink(value: session, label: label)
        }
    }
}
