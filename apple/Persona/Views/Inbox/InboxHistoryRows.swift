#if os(iOS)
import Foundation
import PersonaWire

/// One line of the Inbox History list (#23228): a record, or a run of a scheduled task's successes in a row folded into
/// one line ("Done 2 times"). Built when the records change (`AssistantNotificationsStore.items`), never in `body`.
nonisolated enum InboxHistoryItem: Identifiable, Equatable, Sendable {
    case record(AssistantNotificationEntry)
    case runs(InboxHistoryRuns)
    /// A card answered (#23025).
    case answer(InboxHistoryAnswer)
    /// A to-do decision made (#23025).
    case decision(InboxHistoryDecision)

    var id: String {
        switch self {
        case .record(let entry): entry.id
        case .runs(let runs): runs.id
        case .answer(let answer): answer.id
        case .decision(let decision): decision.id
        }
    }

    var date: Date? {
        switch self {
        case .record(let entry): entry.date
        case .runs(let runs): runs.date
        case .answer(let answer): answer.date
        case .decision(let decision): decision.date
        }
    }
}

/// Two or more successes of one scheduled task with nothing between them, newest first.
nonisolated struct InboxHistoryRuns: Identifiable, Equatable, Sendable {
    var key: String
    var title: String
    var entries: [AssistantNotificationEntry]

    /// Named for its oldest record, so a new run that joins at the top keeps the line (and whether it is open).
    var id: String { "runs:\(key):\(entries.last?.id ?? "")" }
    var date: Date? { entries.first?.date }
}

/// What a History line looks like: its tile (the record's kind and outcome in one color: success green, failure red,
/// a reminder blue, a held push gray) and the outcome word its second line starts with.
nonisolated struct InboxHistoryLook: Equatable, Sendable {
    enum Tone: Equatable, Sendable { case positive, danger, info, quiet }
    enum Status: Equatable, Sendable { case done, didNotRun, skipped }

    var icon: String
    var tone: Tone
    var status: Status?
}

nonisolated enum InboxHistoryRows {
    /// The list's lines, newest first: the records (in their order, which the store already sorts), the cards answered
    /// and the decisions made, each its own line, except that two or more successes of one scheduled task in a row fold
    /// into one. A tie keeps the records first (the sort is stable).
    static func items(_ entries: [AssistantNotificationEntry], answers: [InboxHistoryAnswer] = [],
                      decisions: [InboxHistoryDecision] = []) -> [InboxHistoryItem] {
        let merged = (entries.map(InboxHistoryItem.record) + answers.map(InboxHistoryItem.answer)
            + decisions.map(InboxHistoryItem.decision)).sorted { ($0.date ?? .distantPast) > ($1.date ?? .distantPast) }
        var out: [InboxHistoryItem] = []
        var run: [AssistantNotificationEntry] = []
        var runKey: String?

        func flush() {
            if run.count >= 2, let runKey {
                // The task's name ("Evening review"), not the newest run's own title (its result's headline).
                let task = run[0].record?.taskTitle?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                out.append(.runs(InboxHistoryRuns(key: runKey, title: task.isEmpty ? run[0].title : task, entries: run)))
            } else {
                out.append(contentsOf: run.map(InboxHistoryItem.record))
            }
            run = []
            runKey = nil
        }

        for item in merged {
            guard case .record(let entry) = item, let key = foldKey(entry) else {
                flush()
                out.append(item)
                continue
            }
            if key != runKey { flush() }
            runKey = key
            run.append(entry)
        }
        flush()
        return out
    }

    /// The task a scheduled-task success belongs to (its id, else its name); nil for a record that never folds: a
    /// failed or skipped run, a reminder, a held push.
    static func foldKey(_ entry: AssistantNotificationEntry) -> String? {
        guard entry.isRoutine, entry.heldReason == nil, let record = entry.record, look(entry).status == .done else { return nil }
        for candidate in [record.taskID, record.taskTitle, entry.title] {
            if let key = candidate?.trimmingCharacters(in: .whitespacesAndNewlines), !key.isEmpty { return key }
        }
        return nil
    }

    /// What VoiceOver reads for a line: its title, its second line and the exact time (`WhenText.exact`), never the
    /// short "3 hr. ago" the row shows.
    static func spoken(title: String, detail: String?, date: Date?, calendar: Calendar = .autoupdatingCurrent,
                       locale: Locale? = nil) -> String {
        [title, detail, date.map { WhenText.exact($0, calendar: calendar, locale: locale) }]
            .compactMap { $0 }
            .joined(separator: separator)
    }

    private static let separator = String(localized: ", ")

    static func look(_ entry: AssistantNotificationEntry) -> InboxHistoryLook {
        if entry.intercept != nil {
            return InboxHistoryLook(icon: Theme.Icon.muted, tone: .quiet, status: nil)
        }
        guard entry.isRoutine else {
            return InboxHistoryLook(icon: Theme.Icon.notification, tone: .info, status: nil)
        }
        switch entry.record?.runStatus {
        case "failed": return InboxHistoryLook(icon: Theme.Icon.schedule, tone: .danger, status: .didNotRun)
        case "skipped": return InboxHistoryLook(icon: Theme.Icon.schedule, tone: .quiet, status: .skipped)
        default: return InboxHistoryLook(icon: Theme.Icon.schedule, tone: .positive, status: .done)
        }
    }
}
#endif
