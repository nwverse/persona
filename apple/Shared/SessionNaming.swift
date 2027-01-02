import Foundation

extension Session {
    /// The live herdr tab label for an Agent in herdr or Herdr App (matches server `Session.HerdrTabName`,
    /// web `herdrTabName`, and Android `Session.herdrTabName`): nil for assistant chats, sessions without a
    /// tab/slot association, non-herdr hosts, or blank labels.
    nonisolated var herdrTabName: String? {
        guard !assistant else { return nil }
        let hasSlot = !(slotID?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
        let hasTab = !(tabID?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
        guard hasSlot || hasTab else { return nil }
        let rawSpaceKind = spaceKind?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let rawHost = host?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let kind: String? = !rawSpaceKind.isEmpty ? rawSpaceKind : (!rawHost.isEmpty ? rawHost : hostKind)
        if let kind, kind != "herdr" && kind != "herdr-core" { return nil }
        let label = slotName?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return label.isEmpty ? nil : label
    }

    /// The primary herdr tab name when `preferTab` is enabled.
    /// When `preferTab` is false, returns nil so default-off rendering remains unchanged (#13899).
    nonisolated func displayTabName(preferTab: Bool) -> String? {
        preferTab ? herdrTabName : nil
    }

    /// Main session name: uses the herdr tab name when `preferTab` is enabled and available, else `displayTitle`.
    nonisolated func displayTitle(preferTab: Bool) -> String {
        displayTabName(preferTab: preferTab) ?? displayTitle
    }

    /// Secondary CLI session title when `preferTab` promotes the herdr tab name to the main title and the CLI title
    /// differs (web `sessionTitleDetail`). Nil when `preferTab` is false, no herdr tab name applies, or titles match.
    nonisolated func displayTitleDetail(preferTab: Bool) -> String? {
        guard let tab = displayTabName(preferTab: preferTab) else { return nil }
        let cli = title.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !cli.isEmpty, cli != tab else { return nil }
        return cli
    }

    /// Whether the Rename dialog merges into a single "Name" field (web `RenameDialog` with `use_herdr_tab_name` on).
    nonisolated func usesUnifiedHerdrRename(preferTab: Bool) -> Bool {
        preferTab && herdrTabName != nil
    }

    /// Place components for `ChatView.devSubtitle` (full line and narrow fallback), moving the CLI session title to the
    /// detail line and suppressing duplicate tab labels when `preferTab` promotes the herdr tab name (#13899).
    nonisolated func chatSubtitleParts(machine: String, tabShown: Bool, preferTab: Bool) -> (full: [String], short: [String]) {
        // A bot's chat (#50237): the title is the bot's name, so the line says which of its chats this is. Its folder is the
        // bot's own and tells nobody anything.
        if let chat = botChatName {
            let computer = machine.isEmpty ? [] : [machine]
            return ([chat] + computer, [chat])
        }
        let primaryTab = displayTabName(preferTab: preferTab)
        let detail = displayTitleDetail(preferTab: preferTab)
        let hideTab = tabShown || primaryTab != nil
        let place = [spaceName, hideTab ? nil : slotLabel].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " › ")
        let full = [detail, machine, place].compactMap { $0 }.filter { !$0.isEmpty }
        let short = [detail, place.isEmpty ? machine : place].compactMap { $0 }.filter { !$0.isEmpty }
        return (full, short)
    }

    /// Main row title in full-window Agent search (`AssistantFullSearch`).
    nonisolated func fullSearchTitle(preferTab: Bool) -> String {
        displayTabName(preferTab: preferTab) ?? untitledBotChat ?? (title.isEmpty ? URL(fileURLWithPath: cwd).lastPathComponent : title)
    }

    /// Secondary row detail in full-window Agent search (`AssistantFullSearch`), prepending a differing CLI title when
    /// `preferTab` promotes the herdr tab name.
    nonisolated func fullSearchSubtitle(stateLabel: String, machine: String?, preferTab: Bool) -> String {
        [displayTitleDetail(preferTab: preferTab), stateLabel, machine]
            .compactMap { $0 }
            .filter { !$0.isEmpty }
            .joined(separator: " · ")
    }
}

/// Which of a bot's chats one is, said beside the bot's name wherever a chat or a question of its is shown (#50237).
nonisolated enum BotChatName {
    /// "Home Chat" for the bot's open Home Chat, else the chat's own title. `title` is nil for a chat nobody has named, which
    /// goes by whether it is closed; nil without that. A title is never compared: a chat may well be called "Home".
    static func text(title: String?, home: Bool, closed: Bool?) -> String? {
        if home { return String(localized: "Home Chat") }
        let own = (title ?? "").split(whereSeparator: \.isWhitespace).joined(separator: " ")
        guard own.isEmpty else { return own }
        return closed.map { $0 ? String(localized: "Earlier Chat [Bot Chat Name]") : String(localized: "New Chat [Bot Chat Name]") }
    }

    /// Which of the bot's chats a card is from. `title` is the card's own: the server can keep a title from a card that the
    /// chat's `row` has, and take it back while the card waits (#50596). So it is never filled in from the row, which says
    /// only whether the chat is Home now, has a name at all, and is closed.
    static func asking(title: String?, bot: SessionBot, row: Session?) -> String {
        let now = row?.bot ?? bot, unnamed = bot.untitled || now.untitled
        // Told while its chat was Home, a card is titled for that.
        let own = unnamed || namesNothing(title) || (bot.home && !now.home) ? nil : title
        // An open chat is a New Chat only when nobody has named it. One whose title is withheld is just another.
        let closed = row.flatMap { $0.status == .offline ? true : unnamed ? false : nil }
        return text(title: own, home: now.home, closed: closed) ?? String(localized: "Another Chat [Bot Chat Name]")
    }

    /// No title, or a stand-in for one: the server's `isGenericInteractionTitle`.
    private static func namesNothing(_ title: String?) -> Bool {
        let title = (title ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return ["", ".", "persona", "claude code", "assistant"].contains(title)
    }
}

extension Session {
    /// The name of the bot whose chat this is; nil for every other session.
    nonisolated var botName: String? { bot.flatMap { $0.name.isEmpty ? nil : $0.name } }

    /// Which of its bot's chats this is; nil for every other session.
    nonisolated var botChatName: String? {
        guard let bot, botName != nil else { return nil }
        return BotChatName.text(title: bot.untitled ? nil : title, home: bot.home, closed: status == .offline)
    }

    /// What a chat nobody has named goes by in a list, in place of Orca's word for it; nil for every other session.
    nonisolated var untitledBotChat: String? {
        guard let bot, bot.untitled else { return nil }
        return BotChatName.text(title: nil, home: bot.home, closed: status == .offline)
    }
}

extension Interaction {
    /// The bot that asks; nil on every other card and from an older hub.
    nonisolated var botName: String? { bot.flatMap { $0.name.isEmpty ? nil : $0.name } }

    /// Which of the bot's chats asks (`BotChatName.asking`); nil on every other card. `session` is the asking session's own
    /// row, nil while no list has it.
    nonisolated func botChatName(_ session: Session?) -> String? {
        guard let bot, botName != nil else { return nil }
        return BotChatName.asking(title: sessionTitle, bot: bot, row: session)
    }

    /// The chat of a card shown away from it, by the chat's own `row`, whose title is the newer one; a card of a bot's chat
    /// goes by its own title alone.
    nonisolated func chatTitle(_ row: Session?) -> String {
        if let bot = bot ?? row?.bot { return BotChatName.asking(title: sessionTitle, bot: bot, row: row) }
        return row?.displayTitle ?? sessionTitle ?? ""
    }

    /// Without the title of a bot's chat: kept on disk, it would come back after the server has taken it from the card (#50596).
    nonisolated func strippingBotTitle() -> Interaction {
        guard bot != nil else { return self }
        var copy = self
        copy.sessionTitle = nil
        return copy
    }

    /// The bot and which of its chats asks, where nothing else beside the card names the bot.
    nonisolated func botLine(_ session: Session?) -> String? {
        botChatName(session).flatMap { chat in botName.map { $0 + " · " + chat } }
    }

    /// "Question in Paint", under a bot's question or approval in a list.
    nonisolated func botPlace(_ session: Session?) -> String? { botChatName(session).map(botPlace(in:)) }

    nonisolated func botPlace(in chat: String) -> String {
        kind == .permission || kind == .plan ? String(localized: "Approval in \(chat)") : String(localized: "Question in \(chat)")
    }
}
