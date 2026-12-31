import AppIntents
import Foundation
import PersonaClientInfo

// Siri / Shortcuts entry points. Every intent talks to the hubs directly (HubStore + APIClient), so the app does not
// have to be in the foreground; only OpenSessionIntent runs inside the app and moves its navigation. With several
// groups of hubs (docs/protocol/multi-hub.md「Watch, Siri, Mac, and demo mode」) they see every group: machines and sessions carry their group, the status
// adds the groups up, and whatever acts goes to the group of what it acts on.

/// Everything the intents say out loud. Pure functions, so the tests can pin the wording without a hub.
nonisolated enum IntentText {
    /// Keys the new-chat screen already writes (see NewChatView's AppStorage).
    static let machineKey = "newChat.machine"
    static func launcherKey(_ machine: String) -> String { "launcher.\(machine)" }
    static func cwdKey(_ machine: String) -> String { "cwd.\(machine)" }
    /// The hub group the app has selected (`AppModel.hubGroupKey`): where the todos page reads and writes.
    static let hubGroupKey = "hub.group"

    static func sent(to title: String) -> String {
        let name = title.trimmingCharacters(in: .whitespacesAndNewlines)
        // The untitled case is its own sentence, so 「会话」 is not translated as a bare noun.
        return name.isEmpty ? String(localized: "Sent to the session") : String(localized: "Sent to \(name)")
    }

    static func status(working: Int, waiting: Int, first: String?) -> String {
        let head = String(localized: "\(working) working, \(waiting) waiting for you")
        guard let first, !first.isEmpty else { return head }
        return String(localized: "\(head):\\n“\(excerpt(first, limit: 80))”")
    }

    /// One line describing what is waiting, for the status dialog.
    static func waitingPrompt(_ ix: Interaction) -> String {
        switch ix.kind {
        case .question:
            if let q = ix.questions?.first?.question, !q.isEmpty { return q }
            return ix.summary ?? String(localized: "A question is waiting for you")
        case .plan:
            // Plans are markdown documents; a dialog needs one line.
            if let plan = ix.plan ?? ix.summary, !plan.isEmpty { return String(localized: "Plan: \(excerpt(plan, limit: 120))") }
            return String(localized: "A plan is waiting for your approval")
        case .permission:
            if let s = ix.summary, !s.isEmpty { return s }
            if let tool = ix.toolDisplayName, !tool.isEmpty { return String(localized: "\(tool) is asking for permission") }
            return String(localized: "A permission request is waiting for you")
        case .screen:
            return String(localized: "The terminal is waiting for your input")
        case .elicitation:
            if let m = ix.askLine(includeToolName: false) { return m }
            return String(localized: "An MCP request is waiting for you")
        }
    }

    static func approvedPermission(_ tool: String?) -> String {
        guard let tool, !tool.isEmpty else { return String(localized: "Allowed [Intent Support 75d889]") }
        return String(localized: "Allowed \(tool)")
    }

    static let approvedPlan = String(localized: "Plan approved. Starting now.")

    /// Only permission and plan can be settled without looking at the screen.
    static func needsApp(_ kind: InteractionKind) -> String {
        switch kind {
        case .question: String(localized: "This is a question. Open Persona to answer it.")
        case .screen: String(localized: "The terminal is waiting for your input. Open Persona.")
        case .elicitation: String(localized: "This MCP request needs the app. Open Persona to answer it.")
        case .plan, .permission: String(localized: "Open Persona to handle this.")
        }
    }

    /// Collapses whitespace and clips, so a plan or a question fits in a Siri dialog.
    static func excerpt(_ text: String, limit: Int = 60) -> String {
        let flat = text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
        guard flat.count > limit else { return flat }
        return String(flat.prefix(limit)) + "…"
    }
}

/// Shortcut wording. The provider spells the same sentences out as `AppShortcutPhrase` interpolations (the system
/// needs the `\(.applicationName)` token there); these templates keep the readable version testable.
nonisolated enum IntentPhrases {
    static let askClaude = "用 %@ 问 Agent" // i18n-ignore
    static let status = "%@ 状态" // i18n-ignore
    static let approve = "用 %@ 批准第一个" // i18n-ignore
    static let addTodo = "用 %@ 新建待办" // i18n-ignore

    static func fill(_ template: String, appName: String) -> String {
        template.replacingOccurrences(of: "%@", with: appName)
    }
}

/// Failures an intent can explain in one Chinese sentence.
nonisolated enum IntentFailure: LocalizedError {
    case notPaired
    case noMachine
    case offline(String)
    case noSession(String)
    case noLauncher(String)
    case noPending

    var errorDescription: String? { sentence }

    var sentence: String {
        switch self {
        case .notPaired:
            String(localized: "Not paired yet. Open Persona and scan the QR code your hub shows.")
        case .noMachine:
            String(localized: "No computer is online right now. Check that your computer is on and Persona Link is running.")
        case .offline(let name):
            String(localized: "\(name) is offline: it may be asleep, or Persona Link isn't running on it.")
        case .noSession(let name):
            String(localized: "No sessions are running on \(name). Open Persona to start one, or say “new session”.")
        case .noLauncher(let name):
            String(localized: "You haven't started a new chat on \(name) yet. Start one in Persona once, and Siri will know which folder and launcher to use.")
        case .noPending:
            String(localized: "Nothing needs you right now.")
        }
    }

    /// Maps anything thrown while talking to the hub onto a sentence Siri can read out.
    static func sentence(for error: Error, host: String? = nil) -> String {
        if let failure = error as? IntentFailure { return failure.sentence }
        if let senderMessage = OutboundSenderError.localizedMessage(for: error) { return senderMessage }
        if BotBlocked.refused(error) { return BotBlocked.words } // a 403 that is no matter of the pairing's
        if let api = error as? APIError {
            switch api.status {
            case 401, 403: return String(localized: "The pairing has expired. Open Persona to pair again.")
            case 410: return String(localized: "This was already handled.")
            default: return api.userMessage ?? api.message
            }
        }
        let whereHub = host.map { String(localized: " (\($0))", comment: "Hub host appended to a connection error") } ?? ""
        if let url = error as? URLError {
            switch url.code {
            case .timedOut: return String(localized: "The hub isn't responding\(whereHub). Try again later.")
            case .notConnectedToInternet, .networkConnectionLost: return String(localized: "Your phone is offline\(whereHub).")
            default: return String(localized: "Can't reach the hub\(whereHub). Make sure your phone can reach it (same network or VPN).")
            }
        }
        if (error as NSError).domain == NSURLErrorDomain {
            return String(localized: "Can't reach the hub\(whereHub). Make sure your phone can reach it (same network or VPN).")
        }
        return error.localizedDescription
    }
}

nonisolated enum IntentSupport {
    /// Fresh clients every call, one per group (its first hub): the pairing can change while the app is running.
    static func clients() throws -> [APIClient] {
        let registry = HubStore.load()
        let out = registry.groups.compactMap { g in registry.primary(g).map {
            var client = APIClient(config: $0.config, group: g)
            client.clientMetadata = RequestClientMetadata(surface: .intent)
            TaskRouteCapabilities.applyRemembered(TaskRouteCapabilities.remembered(g), to: &client)
            return client
        } }
        guard !out.isEmpty else { throw IntentFailure.notPaired }
        return out
    }

    /// The client of one group (a machine's, a session's); the first group's when it is gone.
    static func client(group: String = "") throws -> APIClient {
        let all = try clients()
        return all.first { $0.group == group } ?? all[0]
    }

    /// The hub group the app has selected (`hub.group`), "" when none was picked yet.
    static func selectedGroup(_ defaults: UserDefaults = .standard) -> String {
        defaults.string(forKey: IntentText.hubGroupKey) ?? ""
    }

    /// The client of the group the app has selected: where the To-dos and Bots pages read, so what Siri
    /// says and sends matches them (and the Spotlight index). The first group's when it is gone.
    static func selectedClient() throws -> APIClient { try client(group: selectedGroup()) }

    /// Every group's machines; with several groups each named with its group ("MacBook · Work").
    static func machines() async throws -> [Machine] {
        let all = try clients()
        let registry = HubStore.load()
        var out: [Machine] = []
        for api in all {
            let list = try await api.machines()
            out += all.count > 1 ? list.map { var m = $0; m.groupLabel = registry.name(api.group); return m } : list
        }
        return out
    }

    /// Every group's sessions, or one group's, as the Agents list has them: a side session folded into its parent's
    /// chat (`folded`).
    static func sessions(group: String? = nil) async throws -> [Session] { folded(try await rows(group: group)) }

    /// Every row of theirs, the folded ones and those of folders the user hides too, each with its mark.
    private static func rows(group: String? = nil) async throws -> [Session] {
        var out: [Session] = []
        for api in try clients() where group == nil || api.group == group { out += try await api.sessions() }
        return out
    }

    /// What waits as the app itself shows it: without the cards of folders the user hides, and a blocked bot's without their words,
    /// also where an older hub still sends them (`BotBlocks`). The hub is asked by id for the first one's chat where no list has it.
    @MainActor static func waiting() async throws -> (sessions: [Session], cards: [Interaction], mutes: [String: Pins]) {
        let hubs = try clients()
        async let rowsRequest = rows()
        async let cardsRequest = interactions()
        async let mutesRequest = mutes()
        let all = try await rowsRequest, cards = try await cardsRequest, mutes = try await mutesRequest, app = AppModel.shared
        let sessions = folded(all), told = cards.map { app.withholdingBlocked($0, toldAt: .now) }
        let checked = await IntentPicker.checkingFirst(told, rows: all, sessions: sessions, mutes: mutes, hidden: app.hiddenChats.contains) {
            await chat($0, of: hubs, noting: app.hiddenChats, waiting: Set(told.map(\.sessionKey)))
        }
        return (sessions, checked, mutes)
    }

    /// What the hub that told of a card has of a chat, by its id: the one paired when Siri was asked, in the chat's own group. The same
    /// computer and id can be another chat for another hub or account, so neither says anything here.
    @MainActor static func chat(_ key: SessionKey, of hubs: [APIClient], noting hiddenChats: HiddenChats, waiting: Set<SessionKey>) async -> APIClient.CardSession {
        guard var api = hubs.first(where: { $0.group == key.group }) else { return .failed }
        api.sessionLookup = true // an older hub answers with a list, and the chat is in it or not
        let account = hiddenChats.account(key.group), answer = await api.cardSession(key, proof: false)
        guard hiddenChats.account(key.group) == account else { return .failed }
        if case .row(let row) = answer, row.hiddenByDirectory == true { hiddenChats.note(key, hidden: true, waiting: waiting) }
        return answer
    }

    /// A side session lives in its parent's chat (#7944, `SideFold`): Siri and Shortcuts list, count and send to the
    /// parent, in its folded state, never the side. By what each hub's last hello said (intents read no hello).
    static func folded(_ sessions: [Session]) -> [Session] {
        SideFold.fold(sessions, groups: SideFold.rememberedGroups(Set(sessions.map(\.group)))).listed
    }

    /// Every group's pending interactions.
    static func interactions() async throws -> [Interaction] {
        var out: [Interaction] = []
        for api in try clients() { out += try await api.interactions() }
        return out
    }

    /// Every group's muted spaces and agents (`GET /api/v1/mutes`), by group. A hub that does not answer mutes nothing
    /// here; its cards still carry the hub's own `muted` stamp (#4360).
    static func mutes() async throws -> [String: Pins] {
        var out: [String: Pins] = [:]
        for api in try clients() { out[api.group] = try? await api.mutes() }
        return out
    }

    static func host() -> String? { HubStore.load().hubs.first?.config.url.host() }

    /// A dialog built from runtime text; `IntentDialog`'s literal initializer only takes compile-time strings.
    static func dialog(_ text: String) -> IntentDialog { IntentDialog("\(text)") }
}

/// Selection rules shared by the intents. Pure, so the tests can drive them with decoded models.
nonisolated enum IntentPicker {
    /// The remembered machine if it still exists, otherwise the first online one. `preferred` is what the new-chat
    /// sheet remembers: a machine id, or "group|id" for another group (`MachineRef.path`).
    static func machine(_ machines: [Machine], preferred: String?) -> Machine? {
        if let preferred, let match = machines.first(where: { $0.ref.path == preferred }) { return match }
        return machines.first(where: \.online) ?? machines.first
    }

    /// The most recently updated session on a machine that is not offline.
    static func session(_ sessions: [Session], machine: String, group: String = "") -> Session? {
        sessions
            .filter { $0.machineID == machine && $0.group == group && $0.status != .offline }
            .max { ($0.updatedAt ?? .distantPast) < ($1.updatedAt ?? .distantPast) }
    }

    /// Oldest first: the one that has been waiting longest.
    static func pending(_ interactions: [Interaction]) -> Interaction? {
        interactions.min { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }
    }

    /// The cards the user sees waiting, by the tab badges' rule (`TabBadges.place`): the Agents tab's and Persona's
    /// own. A quiet task's agent (the hub's `quiet`, #1731) is the main conversation's to tell, and a muted agent (it
    /// or its space, `mutes` by group, or the hub's `muted` stamp on the card) is not shown anywhere. 「Persona 状态」
    /// reads from these and 「批准第一个待处理」 settles from these, so Siri never approves a card it did not read
    /// out (#5257). A card its task's supervisor holds (`Interaction.supervisorHeld`) is not the user's to answer: Siri
    /// neither reads it out nor settles it.
    static func visible(_ interactions: [Interaction], sessions: [Session], mutes: [String: Pins]) -> [Interaction] {
        let byKey = Dictionary(sessions.map { ($0.key, $0) }, uniquingKeysWith: { a, _ in a })
        return shown(interactions, rows: sessions).filter { ix in
            guard !ix.isDisplayMirror, ix.answerableHere else { return false }
            let s = byKey[ix.sessionKey]
            switch TabBadges.place(ix.sessionKey, session: s, quiet: s?.quiet == true, mutes: mutes[ix.group]) {
            case .assistant: return true
            case .agents: return !ix.muted
            case .quiet, .muted: return false
            }
        }
    }

    /// `interactions` without those of folders the user hides (`CardVisibility`): by the hub's `rows`, and where they lack the chat by
    /// `hidden`, what the app knows of it. The hub leaves a chat out while it cannot ask the chat's computer.
    static func shown(_ interactions: [Interaction], rows: [Session], hidden: (SessionKey) -> Bool = { _ in false }) -> [Interaction] {
        let marks = CardVisibility.rows(rows)
        return interactions.filter { ix in !CardVisibility.hides(ix) { marks[$0] ?? (hidden($0) ? true : nil) } }
    }

    /// `shown`, once the hub was asked by id (`ask`) about the first card where neither its chat nor the one it is folded under has a row:
    /// Siri neither reads out nor settles what may be of a folder the user hides. Where the hub has no row either, or does not answer, the
    /// card stays the first and is only said to wait (`Interaction.unchecked`). A hidden one leaves, and the next is read out, but not settled
    /// in the same breath: Siri may just have spoken of the other. Each chat is asked for once, and `limit` of them in all.
    @MainActor static func checkingFirst(_ interactions: [Interaction], rows: [Session], sessions: [Session], mutes: [String: Pins],
                                         hidden: (SessionKey) -> Bool, limit: Int = 3,
                                         ask: @MainActor (SessionKey) async -> APIClient.CardSession) async -> [Interaction] {
        var marks = CardVisibility.rows(rows), cards = shown(interactions, rows: rows, hidden: hidden), left = limit
        while let first = waiting(cards, sessions: sessions, mutes: mutes).first, !first.isSessionless {
            let places = first.requestHomeKey == first.sessionKey ? [first.sessionKey] : [first.sessionKey, first.requestHomeKey]
            guard places.allSatisfy({ marks[$0] == nil }), let at = cards.firstIndex(where: { $0.uid == first.uid }) else { return cards }
            for key in places where places.allSatisfy({ marks[$0] == nil }) {
                left -= 1
                let answer = left < 0 ? .failed : await ask(key)
                if case .row(let row) = answer { marks[key] = row.hiddenByDirectory == true }
                if case .failed = answer { break }
            }
            guard places.contains(where: { marks[$0] != nil }) else {
                cards[at] = first.unchecked()
                return cards
            }
            let count = cards.count
            cards.removeAll { card in CardVisibility.hides(card) { marks[$0] ?? (hidden($0) ? true : nil) } }
            guard cards.count < count, let next = waiting(cards, sessions: sessions, mutes: mutes).first else { return cards }
            for i in cards.indices where cards[i].uid == next.uid { cards[i].requiresReview = true }
        }
        return cards
    }

    /// How many agents 「Persona 状态」 says are working, as the island counts them (#180): the Agents tab's at work by
    /// the hub's `state` (not herdr's raw status). Persona's own conversations, quiet tasks' agents and muted ones are
    /// left out, by the same rule as the waiting cards (`TabBadges.place`).
    static func working(_ sessions: [Session], mutes: [String: Pins]) -> Int {
        sessions.filter { s in
            s.agentView.phase == .working && s.hiddenByDirectory != true && TabBadges.place(s.key, session: s, quiet: s.quiet, mutes: mutes[s.group]) == .agents
        }.count
    }

    /// What Siri reads out as waiting and the first of it: 「Persona 状态」 says how many and reads `first`;
    /// 「批准第一个待处理」 settles that same `first` (#5257). A blocked bot's card counts, and is neither read out nor settled: only
    /// Orca answers it.
    static func waiting(_ interactions: [Interaction], sessions: [Session], mutes: [String: Pins])
        -> (cards: [Interaction], first: Interaction?) {
        let cards = visible(interactions, sessions: sessions, mutes: mutes)
        return (cards, pending(cards.filter { !$0.isWithheld }))
    }
}
