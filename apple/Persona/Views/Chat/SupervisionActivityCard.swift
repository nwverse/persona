import MarkdownUI
import PersonaWire
import SwiftUI

/// The card as a message of the chat, with its actions. A digest the page cut is read whole before they take its words.
struct SupervisionActivityMessage: View {
    var activity: SupervisionActivity
    var parent: SessionKey
    var pinKey: String

    @Environment(\.loadFullText) private var loadFullText
    @Environment(\.rowMemoScope) private var memoScope
    /// All of its words, once an action or the opened card read them.
    @State private var loaded: (key: String, words: String)?

    private var item: Item { activity.item }
    private var renderKey: String { RowMemo.renderKey(memoScope, item) }
    private var words: String? { item.fullSize != nil && loaded?.key == renderKey ? loaded?.words : nil }

    var body: some View {
        let words = words
        SupervisionActivityCard(activity: activity, parent: parent, pinKey: pinKey, onFullText: keep)
            .messageActionBar(id: item.id, text: words ?? activity.rawText, isUser: false, date: item.ts,
                              from: MessageSource(kind: "supervision").displayLabel, starItem: item,
                              rest: item.fullSize != nil && words == nil ? rest : nil)
    }

    private var rest: MessageRest {
        MessageRest(read: {
            guard let text = try await loadFullText?(item.id), !text.isEmpty else { throw URLError(.resourceUnavailable) }
            keep(text)
            return text
        }, words: { [item] in SupervisionActivity.rawText(of: item, full: $0) })
    }

    private func keep(_ full: String) {
        guard !full.isEmpty else { return }
        loaded = (renderKey, SupervisionActivity.rawText(of: item, full: full))
    }
}

/// The same disclosure is used in the timeline and Background Activity. Replies and work disclosures remain separate rows.
struct SupervisionActivityCard: View {
    var activity: SupervisionActivity
    var parent: SessionKey
    var pinKey: String
    var expanded: Bool? = nil
    var toggleExpanded: (() -> Void)? = nil
    /// The whole text of a digest the page cut, when the opened card has read it.
    var onFullText: ((String) -> Void)? = nil

    @Environment(\.chatPin) private var pin
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var locallyExpanded = false

    private var open: Bool { expanded ?? locallyExpanded }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Button {
                Haptics.tap()
                if let toggleExpanded {
                    toggleExpanded()
                } else if reduceMotion && pin == nil {
                    locallyExpanded.toggle()
                } else {
                    toggleInPlace(pin, pinKey, animation: Theme.Motion.state, closing: open) {
                        locallyExpanded.toggle()
                    }
                }
            } label: {
                titleRow
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s)
                    .tapTargetHeight(alignment: .leading)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("supervision-role-activity")
            .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed"))
            .chatPinned(pinKey)

            if open {
                Divider()
                SupervisionActivityDetails(activity: activity, parent: parent, pinKey: pinKey, onFullText: onFullText)
                    .padding(Theme.Space.m)
            }
        }
        .background(Theme.card, in: .rect(cornerRadius: Theme.Radius.card))
        .clipShape(.rect(cornerRadius: Theme.Radius.card))
        .overlay {
            RoundedRectangle(cornerRadius: Theme.Radius.card)
                .strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline)
                .allowsHitTesting(false)
        }
    }

    private var titleRow: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(statusIcon).foregroundStyle(statusColor).accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(verbatim: activity.title)
                    .font(Theme.Font.secondaryStrong)
                    .lineLimit(1)
                Chip(text: roleLabel, shrinks: true, compact: true)
            }
            Spacer(minLength: Theme.Space.xs)
            Text(statusLabel)
                .font(Theme.Font.caption)
                .foregroundStyle(statusColor)
                .lineLimit(1)
            DisclosureChevron(open: open).accessibilityHidden(true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var roleLabel: String {
        let name = "@" + String(localized: "Supervision [Supervision Activity]")
        return activity.modelName.map { name + " · " + $0 } ?? name
    }

    private var statusLabel: LocalizedStringResource {
        switch activity.status {
        case .processing: "Processing [Supervision Activity]"
        case .handled: "Handled [Supervision Activity]"
        case .stopped: "Stopped [Supervision Activity]"
        }
    }

    private var statusIcon: String {
        switch activity.status {
        case .processing: Theme.Icon.working
        case .handled: Theme.Icon.success
        case .stopped: Theme.Icon.error
        }
    }

    private var statusColor: Color {
        switch activity.status {
        case .processing: Theme.accent
        case .handled: .secondary
        case .stopped: Theme.danger
        }
    }
}

private struct SupervisionActivityDetails: View {
    let activity: SupervisionActivity
    let parent: SessionKey
    let pinKey: String
    let onFullText: ((String) -> Void)?

    @Environment(\.loadFullText) private var loadFullText
    @State private var fullText: String?
    @State private var prompt: SupervisionActivity.Prompt?
    @State private var contexts: [ContextRef]?
    @State private var loadError: String?
    @State private var loading = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if let prompt = fullText == nil ? activity.prompt : prompt {
                ForEach(prompt.tasks.indices, id: \.self) { index in
                    SupervisionTaskDetails(task: prompt.tasks[index], parent: parent)
                }
                if prompt.stored { SupervisionStoredNote(prompt: prompt) }
            } else {
                SupervisionWordsView(words: SupervisionActivity.words(fullText ?? activity.rawText))
            }
            if let origin = activity.sourceConversation, origin != parent.sessionID,
               let url = SupervisionTaskDetails.conversationURL(origin) {
                Link("Source conversation [Supervision Activity]", destination: url)
                    .font(Theme.Font.labelStrong)
                    .lineLimit(1)
                    .tapTargetHeight(alignment: .leading)
            }
            let refs = contexts ?? activity.contexts
            if !refs.isEmpty { ContextGroup(refs: refs, key: pinKey, alignment: .leading) }
            if let loadError {
                LoadProblem(text: loadError)
                Button("Retry [Components b8784c]") { Task { await loadInput() } }.lineLimit(1)
            }
            if loading { ProgressView().controlSize(.small) }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityIdentifier("supervision-role-details")
        .task(id: activity.item.id) { await loadInput() }
    }

    private func loadInput() async {
        guard activity.item.fullSize != nil, fullText == nil, !loading, let loadFullText else { return }
        loading = true
        loadError = nil
        defer { loading = false }
        do {
            let raw = try await loadFullText(activity.item.id)
            let (context, parsed) = await Task.detached {
                (ContextRef.parse(raw), SupervisionActivity.read(raw))
            }.value
            guard !Task.isCancelled else { return }
            prompt = parsed
            contexts = context.refs
            fullText = context.rest
            onFullText?(raw)
        } catch {
            guard !Task.isCancelled else { return }
            loadError = error.shown ?? String(localized: "Can't reach the hub")
        }
    }
}

/// Only a stored digest's start reached the conversation; the whole of it is kept on the Persona server.
private struct SupervisionStoredNote: View {
    let prompt: SupervisionActivity.Prompt

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            if prompt.count > prompt.tasks.count {
                Text("\(prompt.count - prompt.tasks.count) more tasks aren't listed. [Supervision Activity]")
            }
            if prompt.tasks.contains(where: { $0.url != nil || $0.id != nil }) {
                Text("Only the start of this long supervision message is shown here. The full message is kept on the Persona server; tap a task's name to open it and see its latest progress. [Supervision Activity]")
            } else {
                Text("Only the start of this long supervision message is shown here. The full message is kept on the Persona server. [Supervision Activity]")
            }
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityIdentifier("supervision-stored-note")
    }
}

/// A supervision digest no reader understands, as words: its title once, its text with short links, and never a
/// context block, marker or stored summary's JSON (`SupervisionActivity.words`).
struct SupervisionWordsView: View {
    let words: SupervisionActivity.Words

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let title = words.title {
                Text(verbatim: title).font(Theme.Font.secondaryStrong).fixedSize(horizontal: false, vertical: true)
            }
            if !words.text.isEmpty { SupervisionDetailMarkdown(text: SupervisionActivity.shortLinks(words.text)) }
            if words.stored {
                Text("Only the start of this long supervision message is shown here. The full message is kept on the Persona server. [Supervision Activity]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityIdentifier("supervision-words")
    }
}

private struct SupervisionTaskDetails: View {
    let task: SupervisionActivity.Task
    let parent: SessionKey

    @Environment(AppModel.self) private var model

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let url = task.url ?? task.id.map(HomeLink.todo) {
                Link(destination: url) {
                    Text(verbatim: task.title)
                        .font(Theme.Font.secondaryStrong)
                        .lineLimit(1)
                        .tapTargetHeight(alignment: .leading)
                }
                .accessibilityIdentifier("supervision-task-link")
            } else {
                Text(verbatim: task.title).font(Theme.Font.secondaryStrong)
            }
            Text(verbatim: task.trigger).font(Theme.Font.caption).foregroundStyle(.secondary)
            if let session {
                Button {
                    model.openLinkedAgent(session, item: nil)
                } label: {
                    Text("Open session [Supervision Activity]").lineLimit(1).tapTargetHeight(alignment: .leading)
                }
                .buttonStyle(.plain)
                .foregroundStyle(Theme.accent)
                .accessibilityIdentifier("supervision-session-link")
            }
            if let origin = task.originID, origin != parent.sessionID, let url = task.originURL ?? Self.conversationURL(origin) {
                Link(destination: url) {
                    if let title = task.originTitle, title != origin {
                        Text("From conversation “\(title)” [Message Source]").lineLimit(1).tapTargetHeight(alignment: .leading)
                    } else {
                        Text("Source conversation [Supervision Activity]").lineLimit(1).tapTargetHeight(alignment: .leading)
                    }
                }
                .font(Theme.Font.labelStrong)
                .accessibilityIdentifier("supervision-source-link")
            }
            ForEach(task.sections.indices, id: \.self) { index in
                let section = task.sections[index]
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    if index > 0 || section.kind != .report {
                        Text(section.kind.title).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
                    }
                    SupervisionDetailMarkdown(text: section.text)
                }
            }
        }
    }

    private var session: SessionKey? {
        guard let id = task.session else { return nil }
        let manager = model.session(parent)?.manager ?? model.assistantManagerID
        let machines = model.machines.filter { machine in
            machine.group == parent.group && model.sameManager(machine.manager, manager)
                && (machine.id == task.machine || machine.name == task.machine)
        }
        if model.hub?.group == parent.group, let todo = task.id.flatMap({ TasksStore.shared.todos[$0] }),
           model.sameManager(todo.manager, manager) {
            let matches = todo.agents.filter { agent in
                (agent.sessionID == id || (id.count >= 8 && agent.sessionID.hasPrefix(id)))
                    && (machines.isEmpty || machines.contains { $0.id == agent.machineID })
            }
            if matches.count == 1, let agent = matches.first {
                return SessionKey(group: parent.group, machineID: agent.machineID, sessionID: agent.sessionID)
            }
        }
        guard machines.count == 1, let machine = machines.first else { return nil }
        return model.linkedSession(parent.group, machine: machine.id, session: id)
    }

    static func conversationURL(_ id: String) -> URL? {
        let allowed = CharacterSet.alphanumerics.union(CharacterSet(charactersIn: "-_.:"))
        guard !id.isEmpty, let segment = id.addingPercentEncoding(withAllowedCharacters: allowed) else { return nil }
        return URL(string: "persona://open/persona/" + segment)
    }
}


/// Warm the shared chat Markdown cache after expansion so scrolling never starts parsing hidden reports.
private struct SupervisionDetailMarkdown: View {
    let text: String
    @State private var ready: String?

    var body: some View {
        Group {
            if ready == text {
                Markdown(MarkdownMemo.lines(text))
                    .markdownSoftBreakMode(.lineBreak)
                    .markdownTheme(.persona)
                    .readingContent()
                    .frame(maxWidth: .infinity, alignment: .leading)
            } else {
                ProgressView().controlSize(.small)
            }
        }
        .task(id: text) {
            await Self.warm(text)
            if !Task.isCancelled { ready = text }
        }
    }

    @concurrent private static func warm(_ text: String) async {
        _ = MarkdownMemo.lines(text)
    }
}
