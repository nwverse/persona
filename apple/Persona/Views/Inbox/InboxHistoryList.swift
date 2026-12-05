#if os(iOS)
import BeautifulUI
import SwiftUI

/// The Inbox's History tab (#22964; the Notifications page before): what Persona told you, from
/// `GET /api/v1/assistant/notifications`, newest first, one compact two-line row each (#23228): a tile whose color says
/// the kind and outcome, the title, the outcome and summary under it, and the time (`WhenText`). Silent and held
/// notifications are listed even when push grading is off, with the plain-words reason each did not ring. Tapping a row
/// opens its conversation; its long-press shows the whole record and the exact time, opens it, and marks it handled or
/// reopens it. Successes of one scheduled task in a row fold into one line that opens in place. History is a record:
/// it shows no handled state, has no filter and counts nothing (what needs you is in Needs you; a count of it comes
/// from the hub). `focus`: a record a link named, scrolled to and picked out once it is listed.
struct InboxHistoryList: View {
    @Environment(AppModel.self) private var model
    var focus: String?
    /// The record landed on (a link's `focus`), picked out; once per record named.
    @State private var landed: String?
    /// The folded lines opened in place.
    @State private var opened: Set<String> = []
    private var store: AssistantNotificationsStore { .shared }

    var body: some View {
        let items = store.items
        ScrollViewReader { reader in
            List {
                if let error = store.errorMessage, !items.isEmpty {
                    Section {
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.error)
                                .font(Theme.Font.caption)
                                .foregroundStyle(Theme.danger)
                                .accessibilityHidden(true)
                            Text(error)
                                .font(Theme.Font.caption)
                                .foregroundStyle(Theme.danger)
                                .fixedSize(horizontal: false, vertical: true)
                            Spacer(minLength: Theme.Space.xs)
                            Button(String(localized: "Retry")) {
                                Task { await store.load() }
                            }
                            .font(Theme.Font.labelStrong)
                            .lineLimit(1)
                            .buttonStyle(.borderless)
                        }
                    }
                }

                if !items.isEmpty {
                    Section {
                        ForEach(items) { item in
                            switch item {
                            case .record(let entry):
                                row(entry)
                            case .answer(let answer):
                                InboxHistoryAnswerRow(answer: answer).id(answer.id)
                            case .decision(let decision):
                                InboxHistoryDecisionRow(decision: decision).id(decision.id)
                            case .runs(let runs):
                                InboxHistoryRunsRow(runs: runs, opened: opened.contains(runs.id)) {
                                    withAnimation(Theme.Motion.standard) {
                                        if opened.contains(runs.id) { opened.remove(runs.id) } else { opened.insert(runs.id) }
                                    }
                                }
                                .id(runs.id)
                                if opened.contains(runs.id) {
                                    ForEach(runs.entries) { row($0) }
                                }
                            }
                        }
                    }
                }
            }
            .listStyle(.insetGrouped)
            .themedPage()
            .overlay { if items.isEmpty { emptyState } }
            // A link's record: once it is listed, its folded line opens, the list scrolls to it and it is picked out.
            .task(id: LandingKey(focus: focus, ids: focus == nil ? [] : store.entries.map(\.id))) {
                guard let target = Self.focused(store.entries, focus), landed != target else { return }
                if let runs = Self.runs(holding: target, in: store.items) { opened.insert(runs) }
                landed = target
                try? await Task.sleep(for: .milliseconds(50))
                withAnimation(Theme.Motion.standard) { reader.scrollTo(target, anchor: .center) }
            }
        }
        .refreshable { await store.load() }
        .task { await store.load() }
        // Held pushes are read again while push grading holds them back and this list is in sight.
        .tabActiveTask(id: store.lowDistractionEnabled) {
            await store.pollWhileLowDistraction()
        }
        .onChange(of: TasksStore.shared.todos.count) { _, _ in
            store.refreshDestinations()
        }
        // A card still waiting is Needs you's (one home per request, #23025); one that stopped waiting is read again.
        .onChange(of: model.interactions.count, initial: true) { _, _ in
            store.setPending(Set(model.aggregatePendingInteractions.map(\.id)))
        }
        .accessibilityIdentifier("inbox.history")
    }

    private func row(_ entry: AssistantNotificationEntry) -> some View {
        InboxHistoryRow(entry: entry, busy: store.busyIDs.contains(entry.id), focused: entry.id == landed) {
            Task { await store.setAck(id: entry.id, handled: !entry.isHandled) }
        }
        .id(entry.id)
    }

    /// What the landing waits on: the record named and the records listed.
    private struct LandingKey: Equatable {
        var focus: String?
        var ids: [String]
    }

    /// The entry `focus` names: its own id, or its record's id (a link from the hub, `/notifications/<id>`).
    static func focused(_ entries: [AssistantNotificationEntry], _ focus: String?) -> String? {
        guard let focus, !focus.isEmpty else { return nil }
        return entries.first(where: { $0.id == focus || $0.record?.id == focus })?.id
    }

    /// The folded line a record is in, if any.
    static func runs(holding id: String, in items: [InboxHistoryItem]) -> String? {
        for case .runs(let runs) in items where runs.entries.contains(where: { $0.id == id }) { return runs.id }
        return nil
    }

    @ViewBuilder private var emptyState: some View {
        switch store.state {
        case .idle, .loading:
            ProgressView()
                .accessibilityIdentifier("notifications-loading")
        case .unsupported:
            ContentUnavailableView(
                String(localized: "Notifications Unavailable [Notifications]"),
                systemImage: Theme.Icon.notification,
                description: Text("Update the hub to view your in-app notifications list. [Notifications]")
            )
            .accessibilityIdentifier("notifications-unsupported")
        case .failed:
            ContentUnavailableView {
                Label(String(localized: "Couldn't Load Notifications [Notifications]"), systemImage: Theme.Icon.error)
            } description: {
                Text("Check the connection and try again. [Notifications]")
            } actions: {
                Button(String(localized: "Try Again")) {
                    Task { await store.load() }
                }
                .lineLimit(1)
                .themedButton()
            }
            .accessibilityIdentifier("notifications-error")
        case .ready:
            ContentUnavailableView(
                String(localized: "No Notifications Yet [Notifications]"),
                systemImage: Theme.Icon.notification,
                description: Text("Alerts and silent notifications from Persona will appear here. [Notifications]")
            )
        }
    }
}

/// A History line's tile color.
private extension InboxHistoryLook.Tone {
    var color: Color {
        switch self {
        case .positive: Theme.positive
        case .danger: Theme.danger
        case .info: Theme.Hue.blue
        case .quiet: Theme.Hue.gray
        }
    }
}

private extension InboxHistoryLook.Status {
    var text: String {
        switch self {
        case .done: String(localized: "Done [History]")
        case .didNotRun: String(localized: "Didn't run [History]")
        case .skipped: String(localized: "Skipped [History]")
        }
    }
}

/// One record: tile · title over the outcome and summary · time. Tapping opens its conversation (or to-do, or link);
/// the long-press shows the whole record with the exact time and holds the actions the card used to show.
private struct InboxHistoryRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openLink) private var openLink
    @Environment(\.pushInboxChat) private var pushChat
    let entry: AssistantNotificationEntry
    let busy: Bool
    /// The record a link named: picked out.
    var focused = false
    let onToggleAck: () -> Void

    private var look: InboxHistoryLook { InboxHistoryRows.look(entry) }

    private var title: String {
        entry.title.isEmpty ? String(localized: "Notification [Notifications]") : entry.title
    }

    /// The second line: the outcome word, or why a held push did not ring, then the summary (or where it came from).
    private var detail: String? {
        let lead = look.status?.text ?? entry.heldReason.map { String(localized: $0.localizedResource) }
        let rest = entry.summary ?? (lead == nil ? entry.sourceLabel : nil)
        let parts = [lead, rest].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    var body: some View {
        Group {
            if let destination = entry.destination {
                Button {
                    Haptics.tap()
                    open(destination)
                } label: {
                    line
                }
                .buttonStyle(.plain)
            } else {
                line
            }
        }
        .contextMenu {
            if let date = entry.date {
                Text(WhenText.exact(date))
            }
            if let destination = entry.destination {
                Button {
                    open(destination)
                } label: {
                    Label(openLabel(for: destination), systemImage: Theme.Icon.open)
                }
                .accessibilityIdentifier("notifications.row.source.\(entry.id)")
            }
            if entry.canAck {
                Button {
                    onToggleAck()
                } label: {
                    if entry.isHandled {
                        Label(String(localized: "Reopen [Notifications]"), systemImage: Theme.Icon.undo)
                    } else {
                        Label(String(localized: "Mark Handled [Notifications]"), systemImage: Theme.Icon.success)
                    }
                }
                .disabled(busy)
                .accessibilityIdentifier("notifications.row.ack.\(entry.id)")
            }
        } preview: {
            InboxHistoryRecordPreview(entry: entry, title: title, look: look)
        }
        .listRowBackground(focused ? Theme.accentTint : nil)
        .accessibilityIdentifier("notifications.row.\(entry.id)")
    }

    private var line: some View {
        InboxHistoryLine(icon: look.icon, tint: look.tone.color, title: title, detail: detail,
                         detailTint: look.tone == .danger ? Theme.danger : nil, date: entry.date) {
            EmptyView()
        }
    }

    private func openLabel(for destination: AssistantNotificationDestination) -> String {
        InboxHistoryOpen.label(for: destination)
    }

    private func open(_ destination: AssistantNotificationDestination) {
        InboxHistoryOpen(model: model, openLink: openLink, pushChat: pushChat).open(destination)
    }
}

/// Opening what a History line names: a Persona conversation as Persona's, an Agent's chat on its page, a to-do's
/// page, a link.
private struct InboxHistoryOpen {
    let model: AppModel
    let openLink: ((URL) -> Void)?
    let pushChat: ((InboxChatRoute) -> Void)?

    static func label(for destination: AssistantNotificationDestination) -> String {
        switch destination {
        case .conversation, .session: String(localized: "Open Chat [Notifications]")
        case .todo: String(localized: "Open To-do [Notifications]")
        case .url: String(localized: "Open Link [Notifications]")
        }
    }

    func open(_ destination: AssistantNotificationDestination) {
        let defaultGroup = model.hub?.group ?? ""
        switch destination {
        case .conversation(let machineID, let sessionID):
            let key = SessionKey(group: defaultGroup, machineID: machineID, sessionID: sessionID)
            if model.session(key)?.assistant == false {
                model.openInPage(key, push: conversationAgentPush(pushChat))
            } else {
                model.openAssistantConversation(key)
            }
        case .session(let group, let machineID, let sessionID):
            let key = SessionKey(group: group.isEmpty ? defaultGroup : group, machineID: machineID, sessionID: sessionID)
            model.openInPage(key, push: conversationAgentPush(pushChat))
        case .todo(let todoID):
            TasksStore.shared.detailTask = todoID
        case .url(let url):
            openLink?(url)
        }
    }
}

private extension InboxHistoryAnswer {
    var statusText: String {
        switch outcome {
        case .answered: String(localized: "Answered [History]")
        case .answeredByAssistant: String(localized: "Assistant answered [History]")
        case .allowed: String(localized: "Allowed [History]")
        case .declined: String(localized: "Declined [History]")
        case .resolved: String(localized: "Resolved [History]")
        case .expired: String(localized: "Expired [History]")
        case .cancelled: String(localized: "Cancelled [History]")
        case .dismissed: String(localized: "Dismissed [History]")
        }
    }

    var viaText: String? {
        switch via {
        case .device(let name): String(localized: "On \(name) [History]")
        case .extensionNamed(let name): String(localized: "By the extension \(name) [History]")
        case .channel(let channel): String(localized: "In \(channel) [History]")
        case .lark: String(localized: "In \(String(localized: "Lark")) [History]")
        case nil: nil
        }
    }

    /// A card answered or allowed is a success; one declined, put away or that ran out is quiet, not a failure.
    var tone: InboxHistoryLook.Tone {
        switch outcome {
        case .answered, .answeredByAssistant, .allowed: .positive
        case .declined, .resolved, .expired, .cancelled, .dismissed: .quiet
        }
    }

    /// The second line: how it ended, the answer, where it was answered. What it asked is the title (the question's
    /// own text, under its header, is in the long-press).
    var detail: String {
        [statusText, answer, viaText].compactMap { $0 }.joined(separator: " · ")
    }
}

private extension InboxHistoryDecision {
    var statusText: String {
        switch outcome {
        case .accepted: String(localized: "Accepted [History]")
        case .rework: String(localized: "Sent for rework [History]")
        case .done: String(localized: "Done [History]")
        case .cancelled: String(localized: "Cancelled [History]")
        case .dismissed: String(localized: "Dismissed [History]")
        case .ongoing: String(localized: "In progress [History]")
        case .resolved: String(localized: "Resolved [History]")
        }
    }

    var tone: InboxHistoryLook.Tone {
        switch outcome {
        case .accepted, .done: .positive
        case .ongoing, .rework: .info
        case .cancelled, .dismissed, .resolved: .quiet
        }
    }

    var detail: String { [statusText, summary].compactMap { $0 }.joined(separator: " · ") }
}

/// A card answered (#23025): tile · what it asked over how it ended, the answer and where · time. Tapping opens its
/// conversation; the long-press shows the exact time, the whole answer and Open Chat.
private struct InboxHistoryAnswerRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openLink) private var openLink
    @Environment(\.pushInboxChat) private var pushChat
    let answer: InboxHistoryAnswer

    var body: some View {
        let icon = answer.isQuestion ? Theme.Icon.question : Theme.Icon.permissions
        let line = InboxHistoryLine(icon: icon, tint: answer.tone.color, title: answer.title, detail: answer.detail,
                                    detailTint: nil, date: answer.date) { EmptyView() }
        InboxHistoryOpenable(destination: answer.destination, open: opener.open) { line }
            .contextMenu {
                if let date = answer.date { Text(WhenText.exact(date)) }
                if let destination = answer.destination {
                    Button { opener.open(destination) } label: {
                        Label(InboxHistoryOpen.label(for: destination), systemImage: Theme.Icon.open)
                    }
                }
            } preview: {
                InboxHistoryPreview(icon: icon, tint: answer.tone.color, date: answer.date, title: answer.title,
                                    lines: [answer.summary, [answer.statusText, answer.answer].compactMap { $0 }
                                        .joined(separator: " · "), answer.viaText].compactMap { $0 })
            }
            .accessibilityIdentifier("notifications.answer.\(answer.interactionID)")
    }

    private var opener: InboxHistoryOpen { InboxHistoryOpen(model: model, openLink: openLink, pushChat: pushChat) }
}

/// A decision made (#23025): tile · the to-do over how it went and why it was asked · time. Tapping opens the to-do.
private struct InboxHistoryDecisionRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openLink) private var openLink
    @Environment(\.pushInboxChat) private var pushChat
    let decision: InboxHistoryDecision

    var body: some View {
        let destination = AssistantNotificationDestination.todo(decision.todoID)
        let line = InboxHistoryLine(icon: Theme.Icon.decision, tint: decision.tone.color, title: decision.title,
                                    detail: decision.detail, detailTint: nil, date: decision.date) { EmptyView() }
        InboxHistoryOpenable(destination: destination, open: opener.open) { line }
            .contextMenu {
                if let date = decision.date { Text(WhenText.exact(date)) }
                Button { opener.open(destination) } label: {
                    Label(InboxHistoryOpen.label(for: destination), systemImage: Theme.Icon.open)
                }
            } preview: {
                InboxHistoryPreview(icon: Theme.Icon.decision, tint: decision.tone.color, date: decision.date,
                                    title: decision.title, lines: [decision.statusText, decision.summary].compactMap { $0 })
            }
            .accessibilityIdentifier("notifications.decision.\(decision.todoID)")
    }

    private var opener: InboxHistoryOpen { InboxHistoryOpen(model: model, openLink: openLink, pushChat: pushChat) }
}

/// A line that opens what it names on a tap, or just the line when it names nothing.
private struct InboxHistoryOpenable<Content: View>: View {
    let destination: AssistantNotificationDestination?
    let open: (AssistantNotificationDestination) -> Void
    @ViewBuilder let content: Content

    var body: some View {
        if let destination {
            Button {
                Haptics.tap()
                open(destination)
            } label: {
                content
            }
            .buttonStyle(.plain)
        } else {
            content
        }
    }
}

/// A long-press preview: the tile and exact time, the title, then the lines the row cuts, each whole.
private struct InboxHistoryPreview: View {
    let icon: String
    let tint: Color
    let date: Date?
    let title: String
    let lines: [String]

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.s) {
                IconTile(icon, tint: tint)
                if let date {
                    Text(WhenText.exact(date))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
            Text(title)
                .font(Theme.Font.bodyStrong)
                .fixedSize(horizontal: false, vertical: true)
            ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                Text(line)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(Theme.Space.l)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// The folded line: the task's successes in a row ("Done 2 times"), at the newest one's time; tapping opens or closes
/// it in place, its runs listed under it as rows of their own.
private struct InboxHistoryRunsRow: View {
    let runs: InboxHistoryRuns
    let opened: Bool
    let toggle: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            toggle()
        } label: {
            InboxHistoryLine(icon: Theme.Icon.schedule, tint: Theme.positive, title: runs.title,
                             detail: String(localized: "Done \(runs.entries.count) times [History]"),
                             detailTint: nil, date: runs.date) {
                ThemedIcon(opened ? Theme.Icon.collapse : Theme.Icon.expand)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
            }
        }
        .buttonStyle(.plain)
        .accessibilityValue(opened ? String(localized: "Expanded") : String(localized: "Collapsed"))
        .accessibilityIdentifier("notifications.runs.\(runs.key)")
    }
}

/// A History line's layout: tile · title over one line of detail · time and an optional trailing mark. VoiceOver reads
/// it as one element: the title, the detail and the exact time (`InboxHistoryRows.spoken`). The time is `WhenText`'s
/// only: a row never formats one itself.
private struct InboxHistoryLine<Trailing: View>: View {
    let icon: String
    let tint: Color
    let title: String
    let detail: String?
    let detailTint: Color?
    let date: Date?
    @ViewBuilder let trailing: Trailing

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            IconTile(icon, tint: tint)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(title)
                    .font(Theme.Font.secondaryMedium)
                    .foregroundStyle(.primary)
                    .lineLimit(1)
                if let detail {
                    Text(detail)
                        .font(Theme.Font.caption)
                        .foregroundStyle(detailTint.map(AnyShapeStyle.init) ?? AnyShapeStyle(.secondary))
                        .lineLimit(1)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if let date {
                Text(WhenText.text(date))
                    .font(Theme.Font.label)
                    .foregroundStyle(.tertiary)
                    .monospacedDigit()
                    .lineLimit(1)
            }
            trailing
        }
        .padding(.vertical, Theme.Space.xs)
        .contentShape(.rect)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(InboxHistoryRows.spoken(title: title, detail: detail, date: date))
    }
}

/// The long-press preview: the whole record (title, summary, the lines a held push folded, why it did not ring) and
/// the exact time, which the one-line row cuts.
private struct InboxHistoryRecordPreview: View {
    let entry: AssistantNotificationEntry
    let title: String
    let look: InboxHistoryLook

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.s) {
                IconTile(look.icon, tint: look.tone.color)
                if let date = entry.date {
                    Text(WhenText.exact(date))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
            Text(title)
                .font(Theme.Font.bodyStrong)
                .fixedSize(horizontal: false, vertical: true)
            if let status = look.status {
                Text(status.text)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(look.tone == .danger ? Theme.danger : Color.secondary)
            }
            if let summary = entry.summary {
                Text(summary)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            ForEach(Array(entry.extraLines.enumerated()), id: \.offset) { _, line in
                Text(line)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let reason = entry.heldReason {
                Label {
                    Text(reason.localizedResource)
                } icon: {
                    ThemedIcon(Theme.Icon.muted)
                }
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
            }
        }
        .padding(Theme.Space.l)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

#endif
