#if os(iOS)
import SwiftUI
import PersonaWire
import PersonaModuleAPI

extension AppModel {
    /// Use the authenticated live role and the manager that owns the selected
    /// conversation. An inferred default from a disconnected hub is insufficient.
    func handoffScope(for key: SessionKey) -> DirectionHandoffScope? {
        guard let api, api.group == key.group, !isDemo,
              let state = assistantConfig, inboxViewerRole == "full",
              assistantManagerOffline == nil else { return nil }
        let scope = DirectionHandoffScope(source: key, manager: assistantManagerID,
                                          owner: currentAssistant?.id ?? state.manager, config: api.config)
        guard scope.owns(state.manager), scope.matches(api) else { return nil }
        return scope
    }

    func canPresentHandoff(_ key: SessionKey?) -> Bool {
        guard let key, key == assistantCurrent, let scope = handoffScope(for: key),
              let row = session(key), row.assistant, scope.owns(row.manager),
              row.guest != true, !row.unlisted, row.isSubagent != true,
              row.archived != true, row.deleted != true, row.assistantSpace?.isEmpty != false,
              row.readOnlyReason?.isEmpty != false,
              key.sessionID != assistantConfig?.main, !isBackgroundSupervisor(key.sessionID),
              assistantConfig?.leaders?.contains(key.sessionID) == true else { return false }
        return true
    }

    func prepareHandoff(for key: SessionKey, title: String) -> DirectionHandoffFlow? {
        guard canPresentHandoff(key), let scope = handoffScope(for: key),
              let store = existingChat(key) else { return nil }
        if let previous = store.directionHandoff, previous.scope == scope {
            return previous
        }
        let flow = DirectionHandoffFlow(scope: scope, title: title)
        store.directionHandoff = flow
        return flow
    }
}

/// The editor, confirmation and receipt occupy the same sheet. A refresh
/// after a successful write can only verify the destination and open it.
struct DirectionHandoffSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @Bindable var flow: DirectionHandoffFlow

    private var current: Bool {
        model.handoffScope(for: flow.scope.source) == flow.scope
    }

    private var sourceAvailable: Bool {
        current && model.canPresentHandoff(flow.scope.source)
    }

    var body: some View {
        NavigationStack {
            List {
                if !current {
                    unavailable
                } else {
                    Section {
                        Label {
                            Text(verbatim: flow.title)
                                .font(Theme.Font.bodyStrong)
                        } icon: {
                            ThemedIcon(Theme.Icon.directions)
                        }
                        .themedRow()
                    } header: { Text("Current direction") }
                    content
                }
            }
            .themedGroupedPage()
            .navigationTitle("Hand Off Direction")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                if !flow.isBusy { SheetClose { dismissSheet() } }
            }
            .interactiveDismissDisabled(flow.isBusy)
            .accessibilityIdentifier("direction-handoff-sheet")
        }
    }

    @ViewBuilder private var content: some View {
        switch flow.phase {
        case .editing:
            if sourceAvailable {
                editor
            } else {
                unavailable
            }
        case .confirming(let selected):
            if sourceAvailable { review(selected) } else { unavailable }
        case .submitting:
            Section { ProgressView("Handing off the direction…").themedRow() }
        case .checking:
            Section { ProgressView("Checking the destination…").themedRow() }
        case .received:
            if let receipt = flow.receipt { result(receipt) }
        case .uncertain:
            Section {
                Text("The server may have moved the direction. Check its status before trying anything else.")
                    .themedRow()
                checkButton
            } header: { Text("Handoff unconfirmed") }
            failure
        case .movedElsewhere:
            Section {
                Text("This chat no longer leads the direction. Open Directions to see where the work continued.")
                    .themedRow()
                Button("Done") { dismissSheet() }.themedRow()
            }
        case .unavailable:
            unavailable
        }
    }

    @ViewBuilder private var editor: some View {
        Section {
            Picker("Continue in", selection: $flow.draft.destination) {
                Text("New chat [Direction Handoff]").tag(DirectionHandoffFlow.Draft.Destination.fresh)
                Text("Existing chat [Direction Handoff]").tag(DirectionHandoffFlow.Draft.Destination.existing)
            }
            .pickerStyle(.segmented)
            .themedRow()
            .accessibilityIdentifier("direction-handoff-destination")
            if flow.draft.destination == .fresh {
                TextField("First message (optional)", text: $flow.draft.prompt, axis: .vertical)
                    .lineLimit(2...6)
                    .themedRow()
                    .accessibilityIdentifier("direction-handoff-message")
                if !flow.draft.canConfirm {
                    Text("Shorten the first message to continue.").foregroundStyle(.secondary).themedRow()
                }
            } else {
                NavigationLink {
                    DirectionHandoffPicker(flow: flow)
                } label: {
                    if let selected = flow.draft.target {
                        Label { choiceName(selected) } icon: { ThemedIcon(Theme.Icon.conversation) }
                    } else {
                        Label("Choose a conversation", systemImage: Theme.Icon.conversation)
                    }
                }
                .themedRow()
                .accessibilityIdentifier("direction-handoff-choose")
            }
        } header: { Text("Continue in") } footer: {
            if flow.draft.destination == .fresh {
                Text("The new chat uses your usual settings. A first message starts work immediately.")
            } else {
                Text("The selected chat will take over this direction and its open tasks.")
            }
        }

        Section {
            Toggle("Carry over recent context", isOn: $flow.draft.carryContext)
                .themedRow()
                .accessibilityIdentifier("direction-handoff-carry")
            Toggle("Archive the original chat", isOn: $flow.draft.archiveSource)
                .themedRow()
                .accessibilityIdentifier("direction-handoff-archive")
        } header: { Text("What moves") } footer: {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                if flow.draft.carryContext {
                    Text("The next message includes a summary and recent turns when available.")
                } else {
                    Text("The new lead receives no summary or recent messages.")
                }
                if flow.draft.archiveSource {
                    Text("The original chat stays available in the archive.")
                } else {
                    Text("The original chat stays in your conversation list.")
                }
            }
        }

        failure
        Section {
            Button("Review handoff") { flow.review() }
                .disabled(!flow.canReview)
                .themedRow()
                .accessibilityIdentifier("direction-handoff-review")
        }
    }

    @ViewBuilder private func review(_ selected: DirectionHandoffFlow.Draft) -> some View {
        Section {
            if selected.destination == .existing, let target = selected.target {
                choiceName(target).themedRow()
            } else {
                Text("New chat [Direction Handoff]").themedRow()
            }
            if selected.carryContext {
                Text("Include a summary and recent messages when available.").themedRow()
            } else {
                Text("Leave the conversation history behind.").themedRow()
            }
            if selected.archiveSource {
                Text("Archive the original chat").themedRow()
            } else {
                Text("Keep the original chat in the list.").themedRow()
            }
        } header: { Text("New lead conversation") } footer: {
            Text("Open tasks and ongoing work move to the new lead. This change has no automatic undo.")
        }
        if let message = selected.firstMessage {
            Section {
                Text(verbatim: message).textSelection(.enabled).themedRow()
            } header: { Text("First message") }
        }
        Section {
            Button("Hand off now") { submit() }
                .themedRow()
                .accessibilityIdentifier("direction-handoff-confirm")
            Button("Back to choices") { flow.edit() }
                .themedRow()
                .accessibilityIdentifier("direction-handoff-edit")
        }
    }

    @ViewBuilder private func result(_ receipt: DirectionHandoffResponse) -> some View {
        Section {
            Label("Direction handed off", systemImage: Theme.Icon.success)
                .themedRow()
            LabeledContent("Tasks transferred") { Text(receipt.transferredTodos, format: .number) }
                .themedRow()
            if receipt.carried {
                Text("Recent context was carried over.").themedRow()
            } else {
                Text("No conversation history was carried over.").themedRow()
            }
            if receipt.archived {
                Text("The original chat was archived.").themedRow()
            } else {
                Text("The original chat was kept.").themedRow()
            }
        }
        failure
        Section {
            if let target = flow.confirmedTarget {
                Button("Open the new lead chat") {
                    guard current, flow.confirmedTarget == target else { return }
                    dismiss()
                    model.openAssistantConversation(target, manager: flow.scope.owner)
                }
                .themedRow()
                .accessibilityIdentifier("direction-handoff-open")
            } else {
                checkButton
            }
        } footer: {
            if flow.confirmedTarget == nil {
                Text("The handoff is saved. Refreshing only looks for the new conversation.")
            }
        }
    }

    private var checkButton: some View {
        Button("Check handoff status") {
            guard current, let api = model.api else { return }
            Task {
                await flow.check(api: api) { current }
                if current { await model.refreshAssistant() }
            }
        }
        .themedRow()
        .accessibilityIdentifier("direction-handoff-check")
    }

    @ViewBuilder private var failure: some View {
        if let error = flow.failure, error != .unknown {
            Section { Text(error.message).foregroundStyle(.secondary).themedRow() }
        }
    }

    private var unavailable: some View {
        Section {
            Text((current ? flow.failure ?? .unavailable : .changedAssistant).message)
                .themedRow()
            Button("Close") { dismissSheet() }.themedRow()
        }
    }

    private func submit() {
        guard sourceAvailable, let api = model.api else { return }
        Task {
            await flow.submit(api: api) { sourceAvailable }
            if current, flow.phase == .received {
                await flow.check(api: api) { current }
                if current { await model.refreshAssistant() }
            }
        }
    }

    private func dismissSheet() {
        if flow.phase == .unavailable, let store = model.existingChat(flow.scope.source),
           store.directionHandoff === flow {
            store.directionHandoff = nil
        }
        dismiss()
    }
}

private struct DirectionHandoffPicker: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @Bindable var flow: DirectionHandoffFlow

    private var current: Bool {
        model.handoffScope(for: flow.scope.source) == flow.scope && model.canPresentHandoff(flow.scope.source)
    }

    var body: some View {
        List {
            if current {
                destinations
            } else {
                Text("The active assistant changed. Reopen the direction to continue.").themedRow()
            }
        }
        .themedGroupedPage()
        .navigationTitle("Choose a conversation")
        .navigationBarTitleDisplayMode(.inline)
        .searchable(text: $flow.query, prompt: "Search conversations")
        .task { await reload() }
    }

    @ViewBuilder private var destinations: some View {
        switch flow.destinations {
        case .idle, .loading:
            ProgressView("Loading conversations…").themedRow()
        case .failed:
            Section {
                Text("Conversations couldn’t be loaded.").themedRow()
                Button("Try Again") { Task { await reload() } }.themedRow()
            }
        case .loaded:
            let rows = flow.visibleDestinations
            if rows.isEmpty {
                Text("No matching conversations").foregroundStyle(.secondary).themedRow()
            } else {
                ForEach(rows) { choice in
                    Button {
                        guard current else { return }
                        flow.draft.target = choice
                        dismiss()
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            choiceName(choice).foregroundStyle(.primary)
                            Spacer()
                            if choice == flow.draft.target {
                                ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent)
                            }
                        }
                    }
                    .themedRow()
                    .accessibilityAddTraits(choice == flow.draft.target ? .isSelected : [])
                }
            }
        }
    }

    private func reload() async {
        guard current, let api = model.api else { return }
        await flow.loadDestinations(api: api) { current }
    }
}

@ViewBuilder @MainActor
private func choiceName(_ choice: DirectionHandoffChoice) -> some View {
    if choice.title.isEmpty {
        Text("Untitled conversation")
    } else {
        Text(verbatim: choice.title)
    }
}

private extension DirectionHandoffFailure {
    var message: LocalizedStringResource {
        switch self {
        case .busy: "This direction is busy. Wait for the current reply or summary to finish."
        case .conflict: "The destination is no longer available. Choose a different conversation."
        case .forbidden: "You don’t have permission to hand off this direction."
        case .invalid: "Check the selected conversation and first message."
        case .loading: "The latest conversation list is unavailable. Check again."
        case .changedAssistant: "The active assistant changed. Reopen the direction to continue."
        case .unavailable: "This direction is no longer active or this server doesn’t support handoff."
        case .unknown: "Handoff unconfirmed"
        }
    }
}
#endif
