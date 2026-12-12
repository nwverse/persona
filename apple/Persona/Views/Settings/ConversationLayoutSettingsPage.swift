#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

struct ConversationLayoutSettingsPage: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let scope = HubLink.placementScope
        SettingsForm {
            if let hub = model.hub, model.isMultiHub {
                Section {
                    LabeledContent("Hub", value: model.groupName(hub.group))
                }
            }
            Section("Conversation [Interface Layout]") {
                group(.header)
                group(.messages)
                NavigationLink {
                    MessageProcessLayoutSettings()
                } label: {
                    Text("Message Blocks & Order")
                }
                .accessibilityIdentifier("conversation-layout-message-blocks")
                group(.composer)
                if scope == .iPhone { group(.phoneTabs) }
                NavigationLink {
                    SavedPromptLayoutSettings()
                } label: {
                    Text("Saved Prompts")
                }
                .accessibilityIdentifier("conversation-layout-saved-prompts")
            }
            Section {
                ForEach(SecondaryLayoutPage.allCases) { page in
                    NavigationLink {
                        SecondaryLayoutPageView(page: page)
                    } label: {
                        Text(page.title)
                    }
                    .accessibilityIdentifier("interface-layout-\(page.rawValue)")
                }
            } footer: {
                Text(scope == .iPad ? "Changes apply to iPads on this hub." : "Changes apply to iPhones on this hub.")
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Interface Layout"))
        .navigationBarTitleDisplayMode(.inline)
    }

    private func group(_ region: PublicLayoutGroup) -> some View {
        NavigationLink {
            PublicLayoutSettings(group: region)
        } label: {
            Text(region.title)
        }
        .accessibilityIdentifier("conversation-layout-\(region.rawValue)")
    }
}

private enum PublicLayoutGroup: String {
    case header, messages, composer, phoneTabs

    var title: LocalizedStringResource {
        switch self {
        case .header: "Conversation Header"
        case .messages: "Message Actions"
        case .composer: "Composer Tools"
        case .phoneTabs: "iPhone Tab Bar"
        }
    }

    var region: UIPlacementRegionID {
        switch self {
        case .header: ConversationHeaderPlacement.region.id
        case .messages: MessageFooterPlacement.region.id
        case .composer: ComposerActionPlacement.region.id
        case .phoneTabs: PhoneTabPlacement.region.id
        }
    }

    struct Action: Identifiable {
        let id: UIPlacementID
        let title: LocalizedStringResource
        let defaultVisibility: UIPlacementVisibility
    }

    func actions(on scope: AppleUIPlacementScope) -> [Action] {
        switch self {
        case .header:
            ConversationHeaderPlacement.actions(on: scope).map {
                Action(id: $0.id, title: $0.title, defaultVisibility: $0.defaultVisibility(on: scope))
            }
        case .messages:
            MessageFooterPlacement.allCases.map { Action(id: $0.id, title: $0.title, defaultVisibility: .more) }
        case .composer:
            ComposerActionPlacement.allCases.map { Action(id: $0.id, title: $0.title, defaultVisibility: $0.defaultVisibility) }
        case .phoneTabs:
            [Action(id: PhoneTabPlacement.messages, title: "Messages [Quote Views 4da199]", defaultVisibility: MessagesPreference.shared.shows ? .pinned : .hidden)]
        }
    }
}

private struct PublicLayoutSettings: View {
    @Environment(AppModel.self) private var model
    let group: PublicLayoutGroup

    var body: some View {
        let reader = model.hub?.uiPlacementEditor
        let editor = reader?.editor(in: group.region)
        SettingsForm {
            Section {
                LayoutPlacementStatus(editor: editor, id: "conversation-layout-status")
                ForEach(group.actions(on: HubLink.placementScope)) { action in
                    LayoutPlacementRow(title: String(localized: action.title), id: action.id, reader: reader,
                                       defaultVisibility: action.defaultVisibility, region: group.region,
                                       showsDeviceChoice: group != .header)
                }
            }
            if let reader {
                if group == .composer {
                    ComposerModelSettings(reader: reader)
                }
                Section {
                    if editor?.canRetry == true {
                        Button("Try Again") { reader.retry() }
                    }
                    Button("Restore Defaults") {
                        Task { await reader.restoreDefaults(in: group.region) }
                    }
                    .disabled(editor?.status != .ready || editor?.hasOverride != true)
                    .accessibilityIdentifier("restore-layout-region")
                }
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: group.title))
        .navigationBarTitleDisplayMode(.inline)
    }
}

private struct ComposerModelSettings: View {
    let reader: UIPlacementReader
    private let region = ComposerActionPlacement.region.id
    private let model = ComposerActionPlacement.model.id

    var body: some View {
        let editor = reader.editor(for: model, in: region)
        if !editor.variants.isEmpty {
            let current = ComposerModelVariant(in: reader.projection(in: region))
            Section("Model Button") {
                ForEach(ComposerModelVariant.allCases, id: \.self) { variant in
                    if editor.variants.contains(variant.id) {
                        Button {
                            Task { await reader.edit(.setEntryVariant(variant.id), entry: model, in: region) }
                        } label: {
                            choice(variant, selected: current == variant)
                        }
                        .buttonStyle(.plain)
                        .accessibilityAddTraits(current == variant ? .isSelected : [])
                        .accessibilityIdentifier("composer-model-" + variant.rawValue)
                    }
                }
                if editor.hasVariantOverride {
                    Button("Restore Default") {
                        Task { await reader.edit(.restoreEntryVariant, entry: model, in: region) }
                    }
                    .accessibilityIdentifier("composer-model-restore")
                }
            }
            .disabled(editor.status != .ready)
        }
    }

    private func choice(_ variant: ComposerModelVariant, selected: Bool) -> some View {
        let name = Text(variant == .full ? "Name and Effort" : "Icon Only").lineLimit(1)
        let preview = ComposerModelLabel(title: .init(model: String(localized: "Model [Assistant View c98e11]"),
                                                     effort: String(localized: "High [Session Modes b1c278]")),
                                        disclosure: true, compact: variant == .compact)
            .accessibilityHidden(true)
        return HStack(spacing: Theme.Space.s) {
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Theme.Space.s) { name; Spacer(minLength: Theme.Space.s); preview }
                VStack(alignment: .leading, spacing: Theme.Space.xs) { name; preview }
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent)
                .opacity(selected ? 1 : 0).accessibilityHidden(true)
        }
        .contentShape(.rect)
    }
}

private struct SavedPromptLayoutSettings: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let store = SavedPromptStore.shared
        let epoch = store.epoch
        let reader = store.placements
        let current = model.promptPlacementManager
        let editor = reader.editor()
        SettingsForm {
            Section {
                LayoutPlacementStatus(editor: editor, id: "saved-prompt-layout-status")
                if store.loaded, store.prompts.isEmpty {
                    Text("No Saved Prompts").foregroundStyle(.secondary)
                }
                ForEach(store.prompts) { prompt in
                    LayoutPlacementRow(title: prompt.name, id: SavedPromptPlacement.entry(prompt.id), reader: reader,
                                       defaultVisibility: .more) {
                        epoch == store.epoch && current != nil && current == model.promptPlacementManager
                            && current == store.placementManager && store.prompts.contains { $0.id == prompt.id }
                    }
                }
            } footer: {
                if let name = model.currentAssistant?.name {
                    Text("These shortcuts apply only to \(name) on this type of device.")
                } else {
                    Text("These shortcuts apply only to the current assistant on this type of device.")
                }
            }
            Section {
                if editor.canRetry {
                    Button("Try Again") { reader.retry(); store.reload() }
                }
                Button("Restore Defaults") {
                    Task {
                        guard epoch == store.epoch, current != nil, current == model.promptPlacementManager,
                              current == store.placementManager else { return }
                        await reader.restoreDefaults(in: SavedPromptPlacement.region.id)
                    }
                }
                .disabled(editor.status != .ready || !editor.hasOverride)
                .accessibilityIdentifier("restore-layout-region")
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Saved Prompts"))
        .navigationBarTitleDisplayMode(.inline)
    }
}

struct LayoutPlacementRow: View {
    let title: String
    let id: UIPlacementID
    let reader: UIPlacementReader?
    let defaultVisibility: UIPlacementVisibility
    var region: UIPlacementRegionID? = nil
    var showsDeviceChoice = false
    var showsNativeDefault = false
    var isCurrent: () -> Bool = { true }

    private enum Choice: Hashable {
        case visibility(UIPlacementVisibility)
        case restore
    }

    var body: some View {
        let editor = reader?.editor(for: id, in: region)
        let selected = showsDeviceChoice && editor?.hasOverride != true ? defaultVisibility : editor?.visibility ?? defaultVisibility
        let selection = Binding<Choice>(get: {
            showsNativeDefault && editor?.hasOverride != true ? .restore : .visibility(selected)
        }, set: { choice in
            guard let reader else { return }
            Task {
                guard isCurrent() else { return }
                switch choice {
                case .visibility(let value): await reader.edit(.setVisibility(value), entry: id, in: region)
                case .restore: await reader.edit(.restoreDefault, entry: id, in: region)
                }
            }
        })

        Picker(selection: selection) {
            Text("Show").tag(Choice.visibility(.pinned))
            Text("Move to More").tag(Choice.visibility(.more))
            Text("Hide").tag(Choice.visibility(.hidden))
            if editor?.hasOverride == true {
                Text("Restore Default").tag(Choice.restore)
            } else if showsNativeDefault {
                Text("Default").tag(Choice.restore)
            }
        } label: {
            Text(title)
        }
        .pickerStyle(.menu)
        .disabled(editor?.status != .ready)
        .accessibilityIdentifier("layout-placement-\(id.rawValue)")
    }
}

struct LayoutPlacementStatus: View {
    let editor: UIPlacementReader.Editor?
    let id: String

    var body: some View {
        Group {
            if let text {
                Text(text).font(Theme.Font.label).foregroundStyle(.secondary).accessibilityIdentifier(id)
            }
        }
        .onChange(of: text) { _, message in
            if let message { AccessibilityNotification.Announcement(message).post() }
        }
    }

    private var text: String? {
        switch editor?.status {
        case .loading: String(localized: "Loading layout…")
        case .saving: String(localized: "Saving layout…")
        case .legacyHub: String(localized: "Update your hub to edit this layout.")
        case .unavailable, nil: String(localized: "Layout settings are temporarily unavailable.")
        case .readOnly: String(localized: "This layout is read-only.")
        case .ready:
            switch editor?.feedback {
            case .conflict: String(localized: "The layout changed. Review the latest setting and try again.")
            case .saveFailed: String(localized: "Your change could not be confirmed. Try again.")
            case nil: nil
            }
        }
    }
}

private extension ConversationHeaderPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .overview: "Session overview [Session Overview]"
        case .files: "Files"
        case .newChat: "New Chat [Quick Actions ea4b29]"
        case .share: "Share"
        case .knowledge: "Knowledge"
        case .rename: "Rename Agent"
        case .terminal: "Terminal Shortcut"
        }
    }
}
private extension MessageFooterPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .copy: "Copy [Message Menu 63d90d]"
        case .fork: "Branch to New Chat"
        case .quote: "Quote"
        case .translate: "Translate [Reply]"
        case .turnUsage: "Usage"
        case .forward: "Forward [Message Menu]"
        case .shareImage: "Share as Image…"
        case .star: "Star"
        case .edit: "Edit [Message Menu 051836]"
        case .selectText: "Select Text [Message Menu 4d8efc]"
        case .rewindConversation: "Rewind Chat Only"
        case .rewindCode: "Rewind Code and Chat"
        case .delete: "Delete"
        }
    }
}

private extension ComposerActionPlacement {
    var title: LocalizedStringResource {
        switch self {
        case .openAttachments: "Add photo or file"
        case .model: "Model and thinking effort"
        case .dictation: "Dictate"
        case .expand: "Expand the message box"
        case .attachLocal: "Browse Files"
        case .referenceFile: "Mention a File"
        case .referenceSession: "Mention a Session"
        }
    }
}
#endif
