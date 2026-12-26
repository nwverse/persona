import Foundation
import Observation
import PersonaWire

/// Everything the action bar's lists and counts are worked out from (`AssistantActionBar.inputs`), as values, so the work
/// can run off the main thread (#40471).
nonisolated struct ActionBarInputs: Equatable, Sendable {
    var conversation: String
    var main: String?
    var group: String
    var isMain: Bool
    var todos: [String: TodoItem]
    /// The agents of each to-do not done (or failed to start), as the store finds them.
    var sessions: [String: [Session]]
    var interactions: [Interaction]
    var plans: [String: TaskPlan]
    var feed: [FeedItem]
    var now: Date
    var restored: [String: Date]
    /// The agents going on (`AppModel.goingAgents`).
    var going: [DockAgent]
    var views: [String: TodoSummary]
    var superseded: Set<String>?
    /// The feed's messages still waiting for an answer (`TasksStore.messageState`, not put off till later).
    var waitingMessages: Set<String>
    /// The to-dos whose decision the person put off or dismissed.
    var hiddenDecisions: Set<String>
    var asks: [ActionTrayContent.Ask]
    var groupsNeedsYou: Bool
    /// Supervising conversations' headers, while Needs You is grouped.
    var titles: [String: String]
    var summary: ExtensionAssistantView?

    /// The same data, the clock apart: worked out again only on the minute's tick.
    func sameData(as other: ActionBarInputs) -> Bool {
        var mine = self
        mine.now = other.now
        return mine == other
    }
}

/// The action bar's lists and counts for one conversation, worked out off the main thread (#40471). Its `body` used to
/// sort every to-do and split them on each draw, for the data changing and for the bar's own state alike.
///
/// - Only when the data changed: the inputs are read on the main thread under observation (`gather`); a change of any of
///   them schedules one more read, the ones in the same turn merged. Unchanged data (the clock apart) is not worked out
///   again; the minute's tick works it out for the clock.
/// - Worked out in the background, one at a time: a change while it runs asks for one more afterwards. Each result
///   replaces the whole content, so a count never disagrees with its own list, and an equal result does not redraw.
/// - The first draw, and the first draw after the data changed while the bar was away, work it out at once, as before.
///   An open tray works it out at each draw (`AssistantActionBar.content`), so what the person opens is the latest.
/// - One model per conversation, hub group and key's computer (`model(_:key:)`): a result is for the conversation it was
///   asked for, read with the key it is shown with.
@MainActor @Observable final class ActionBarModel {
    /// A conversation as the bar is shown for it: with its key's computer too, since the main conversation's key moves
    /// with its main route and the model reads the conversation's own asks by that key.
    nonisolated struct Scope: Hashable, Sendable {
        var conversation: String
        var group: String
        var machine: String?
    }

    /// Bumped when a result differs from the last: the closed bar redraws for it, and for nothing else here.
    private(set) var revision = 0
    @ObservationIgnored private(set) var content: ActionTrayContent?
    @ObservationIgnored private let gather: @MainActor () -> ActionBarInputs
    @ObservationIgnored private let work: @Sendable (ActionBarInputs) async -> ActionTrayContent
    @ObservationIgnored private var state = State.idle
    /// The data changed while a result was being worked out: one more afterwards.
    @ObservationIgnored private var again = false
    @ObservationIgnored private var lastInputs: ActionBarInputs?
    /// The minute's tick: worked out even when the data is the same.
    @ObservationIgnored private var clockMoved = false
    /// How many bars show it; none: a change only marks it, the next draw works it out at once.
    @ObservationIgnored private var shown = 0
    @ObservationIgnored private var changedWhileAway = false
    /// An observation of the inputs is waiting for their next change: a read for the clock or a return does not add one.
    @ObservationIgnored private var watching = false
    /// Bumped whenever the content is set from inputs: a background result applies only if nothing newer was set since
    /// its inputs were read (the first draw after a return, worked out at once, is newer than a late result).
    @ObservationIgnored private var stamp = 0
    /// The clock of the inputs the content was last worked out from: a tick within a second of it (the first draw, then
    /// its appearance and its loop starting) has nothing to work out for the clock.
    @ObservationIgnored private var contentClock: Date?
    #if DEBUG
    /// Each result taken, with the inputs it was worked out from (tests).
    @ObservationIgnored var taken: ((ActionBarInputs, ActionTrayContent) -> Void)?
    /// How many times the work ran in the background (tests).
    @ObservationIgnored private(set) var worked = 0
    /// How many times the inputs were read again (tests).
    @ObservationIgnored private(set) var refreshed = 0
    /// How many background results came after a newer draw and were dropped (tests).
    @ObservationIgnored private(set) var dropped = 0
    /// Nothing queued or under way (tests).
    var idle: Bool { state == .idle }
    #endif

    private enum State { case idle, queued, working }

    init(gather: @escaping @MainActor () -> ActionBarInputs,
         work: @escaping @Sendable (ActionBarInputs) async -> ActionTrayContent = { AssistantActionBar.work($0) }) {
        self.gather = gather
        self.work = work
    }

    /// What the closed bar draws: the last result, newer ones following. Nothing worked out yet, or the data changed while
    /// no bar showed it: worked out here at once.
    func current() -> ActionTrayContent {
        _ = revision
        if let content, !changedWhileAway { return content }
        let inputs = gather()
        let made = AssistantActionBar.work(inputs)
        content = made
        contentClock = inputs.now
        lastInputs = inputs
        stamp &+= 1
        changedWhileAway = false
        // Watched from the next turn, not from inside a draw: the bar's body would follow every input itself.
        Task { @MainActor [weak self] in self?.schedule() }
        return made
    }

    func appeared() {
        shown += 1
        guard shown == 1, content != nil else { return }
        // Changed while away: the next draw works it out at once, so ask for that draw. Otherwise only the clock may have
        // moved meanwhile (a review turned overdue): worked out again in the background, as at the minute's tick.
        if changedWhileAway { revision &+= 1 } else { tick() }
    }

    func disappeared() { shown = max(0, shown - 1) }

    /// The minute's tick: states that turn with the clock (a review overdue at the hour).
    func tick() {
        clockMoved = true
        schedule()
    }

    private func changed() {
        guard shown > 0 else { changedWhileAway = true; return }
        schedule()
    }

    private func schedule() {
        switch state {
        case .queued: return
        case .working: again = true
        case .idle:
            state = .queued
            Task { @MainActor [weak self] in await self?.refresh() }
        }
    }

    private func refresh() async {
        state = .working
        let inputs: ActionBarInputs
        if watching {
            inputs = gather()
        } else {
            watching = true
            inputs = withObservationTracking { gather() } onChange: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    self.watching = false
                    self.changed()
                }
            }
        }
        #if DEBUG
        refreshed += 1
        #endif
        let previous = lastInputs, clock = clockMoved
        clockMoved = false
        lastInputs = inputs
        stamp &+= 1
        let mine = stamp
        let clockWork = clock && !(contentClock.map { abs(inputs.now.timeIntervalSince($0)) < 1 } ?? false)
        if clockWork || !(previous.map { inputs.sameData(as: $0) } ?? false) {
            let work = work
            let result = await Task.detached(priority: .userInitiated) { await work(inputs) }.value
            #if DEBUG
            worked += 1
            #endif
            if mine == stamp {
                contentClock = inputs.now
                if result != content {
                    content = result
                    revision &+= 1
                }
            }
            #if DEBUG
            if mine != stamp { dropped += 1 }
            taken?(inputs, result)
            #endif
        }
        state = .idle
        if again {
            again = false
            schedule()
        }
    }

    // MARK: One per scope

    /// Whose bar it is: the conversation, its hub group and its key's computer. Any of them changing in place (a switch
    /// to the same conversation on another computer) is another bar.
    static func scope(_ conversation: String, key: SessionKey?) -> Scope { ActionBarModels.shared.scope(conversation, key: key) }

    static func model(_ conversation: String, key: SessionKey?) -> ActionBarModel { ActionBarModels.shared.model(conversation, key: key) }

    /// The bar moved in place from `old` to another scope (`ActionBarModels.moved`).
    static func moved(from old: Scope, to conversation: String, key: SessionKey?) {
        ActionBarModels.shared.moved(from: old, to: conversation, key: key)
    }
}

/// The bars' models, one per scope, the most recent `kept` of them.
@MainActor final class ActionBarModels {
    static let shared = ActionBarModels()

    private let kept: Int
    private let currentGroup: @MainActor () -> String
    private let make: @MainActor (String, SessionKey?) -> ActionBarModel
    private var models: [ActionBarModel.Scope: ActionBarModel] = [:]
    private var order: [ActionBarModel.Scope] = []

    init(kept: Int = 16, currentGroup: @escaping @MainActor () -> String = { AppModel.shared.hub?.group ?? "" },
         make: @escaping @MainActor (String, SessionKey?) -> ActionBarModel = { conversation, key in
             ActionBarModel { AssistantActionBar.inputs(conversation, key: key) }
         }) {
        self.kept = kept
        self.currentGroup = currentGroup
        self.make = make
    }

    func scope(_ conversation: String, key: SessionKey?) -> ActionBarModel.Scope {
        ActionBarModel.Scope(conversation: conversation, group: key?.group ?? currentGroup(), machine: key?.machineID)
    }

    /// The model kept for `scope`, if any, without making one.
    func existing(_ scope: ActionBarModel.Scope) -> ActionBarModel? { models[scope] }

    func model(_ conversation: String, key: SessionKey?) -> ActionBarModel {
        let scope = self.scope(conversation, key: key)
        if let model = models[scope] {
            if order.last != scope { order.removeAll { $0 == scope }; order.append(scope) }
            return model
        }
        let model = make(conversation, key)
        models[scope] = model
        order.append(scope)
        if order.count > kept { models[order.removeFirst()] = nil }
        return model
    }

    /// The bar moved in place from `old` to the scope of `conversation` and `key` (another conversation, or the same
    /// one on another computer or hub group; #41247 review): the model it left stops counting it shown, the one it shows
    /// now starts. Nothing changes when the scope is the same.
    func moved(from old: ActionBarModel.Scope, to conversation: String, key: SessionKey?) {
        guard scope(conversation, key: key) != old else { return }
        existing(old)?.disappeared()
        model(conversation, key: key).appeared()
    }
}

