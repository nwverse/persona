#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

struct MessageProcessLayoutSettings: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    private let region = MessageProcessBlock.regionID

    var body: some View {
        let reader = model.hub?.uiPlacementEditor
        let editor = reader?.editor(in: region)
        let layout = MessageProcessLayout(reader?.projection(in: region), on: HubLink.placementScope)
        SettingsForm {
            Section {
                LayoutPlacementStatus(editor: editor, id: "message-blocks-status")
                ForEach(Array(layout.order.enumerated()), id: \.element) { index, block in
                    row(block, at: index, in: layout, reader: reader)
                }
            }
            if let reader {
                Section {
                    if editor?.canRetry == true {
                        Button("Try Again") { reader.retry() }
                    }
                    Button("Restore Defaults") {
                        Task {
                            guard model.hub?.uiPlacementEditor === reader else { return }
                            await reader.restoreDefaults(in: region)
                        }
                    }
                    .disabled(editor?.status != .ready || editor?.hasOverride != true)
                    .accessibilityIdentifier("restore-layout-region")
                }
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Message Blocks & Order"))
        .navigationBarTitleDisplayMode(.inline)
    }

    private func row(_ block: MessageProcessBlock, at position: Int, in layout: MessageProcessLayout, reader: UIPlacementReader?) -> some View {
        let enabled = reader?.editor(for: block.id, in: region).status == .ready
        let rowLayout = typeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: Theme.Space.s))
            : AnyLayout(HStackLayout(spacing: Theme.Space.s))
        return rowLayout {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(block.title)
                if !block.canHide {
                    Text("Always Shown").font(Theme.Font.caption).foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            HStack(spacing: Theme.Space.s) {
                if block.canHide {
                    visibility(block, shown: layout.shows(block), reader: reader)
                        .disabled(!enabled)
                }
                move("Move Up", icon: Theme.Icon.up, block: block, neighbor: layout.order.prefix(position).last,
                     before: true, reader: reader)
                    .disabled(!enabled || position == layout.order.startIndex)
                    .accessibilityIdentifier("message-block-up-\(block.rawValue)")
                move("Move Down", icon: Theme.Icon.down, block: block, neighbor: layout.order.dropFirst(position + 1).first,
                     before: false, reader: reader)
                    .disabled(!enabled || position == layout.order.count - 1)
                    .accessibilityIdentifier("message-block-down-\(block.rawValue)")
            }
        }
        .accessibilityElement(children: .contain)
    }

    private func visibility(_ block: MessageProcessBlock, shown: Bool, reader: UIPlacementReader?) -> some View {
        Picker(selection: Binding(get: { shown }, set: { shown in
            Task {
                guard let reader, model.hub?.uiPlacementEditor === reader else { return }
                await reader.edit(.setVisibility(shown ? .pinned : .hidden), entry: block.id, in: region)
            }
        })) {
            Text("Show").lineLimit(1).tag(true)
            Text("Hide").lineLimit(1).tag(false)
        } label: {
            Text(block.title)
        }
        .labelsHidden()
        .pickerStyle(.menu)
        .fixedSize(horizontal: true, vertical: false)
        .accessibilityIdentifier("message-block-visibility-\(block.rawValue)")
    }

    private func move(_ title: LocalizedStringKey, icon: String, block: MessageProcessBlock,
                      neighbor: MessageProcessBlock?, before: Bool, reader: UIPlacementReader?) -> some View {
        Button {
            Task {
                guard let reader, let neighbor, model.hub?.uiPlacementEditor === reader else { return }
                await reader.moveBefore(before ? block.id : neighbor.id, before: before ? neighbor.id : block.id, in: region)
            }
        } label: {
            Label(title, systemImage: icon)
                .labelStyle(.iconOnly)
                .tapTargetFrame()
                .contentShape(.rect)
        }
        .buttonStyle(.borderless)
        .disabled(neighbor.map { reader?.editor(for: $0.id, in: region).status != .ready } ?? true)
    }
}

private extension MessageProcessBlock {
    var title: LocalizedStringResource {
        switch self {
        case .thinking: "Thinking Process"
        case .workSteps: "Work Steps"
        case .answer: "Assistant Reply"
        case .turnChanges: "Changed Files"
        }
    }
}
#endif
