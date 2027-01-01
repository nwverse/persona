import Foundation
import PersonaDesign
import PersonaExtensionWire
import PersonaSettings

/// A snapshot of the draft, not a second source of truth while the menu is open.
public nonisolated struct ExtensionMultiChoiceSelection: Sendable {
    private let field: ExtensionFieldComponent
    let picked: Set<String>

    public init(field: ExtensionFieldComponent, value: String) {
        self.field = field
        picked = Set(ExtensionFieldValues.chosen(value))
    }

    static func label(_ choice: ExtensionChoice) -> String {
        guard let title = choice.title, !title.isEmpty else { return choice.value }
        return title
    }

    public func summary(emptySummary: String) -> String {
        let names = (field.choices ?? []).filter { picked.contains($0.value) }.map(Self.label)
        if !names.isEmpty { return names.formatted(.list(type: .and, width: .narrow)) }
        if let placeholder = field.placeholder, !placeholder.isEmpty { return placeholder }
        return emptySummary
    }

    public func toggled(_ key: String, isOn: Bool) -> String {
        var next = picked
        if isOn { next.insert(key) } else { next.remove(key) }
        return ExtensionFieldValues.multichoice(next, order: (field.choices ?? []).map(\.value))
    }
}

#if canImport(SwiftUI)
import SwiftUI

/// A menu of toggles that stays open while picking. The host owns the draft and localized fallback.
@MainActor
public struct ExtensionMultiChoiceField: View {
    /// The host supplies its existing native form control, not a second copy of the draft.
    public typealias ChoiceRow = @MainActor (ExtensionChoice, @escaping @MainActor (String) -> Bool,
                                             @escaping @MainActor (String, Bool) -> Void) -> Toggle<Text>

    private let field: ExtensionFieldComponent
    private let label: String
    @Binding private var value: String
    private let emptySummary: String
    private let row: ChoiceRow

    public init(field: ExtensionFieldComponent, label: String, value: Binding<String>, emptySummary: String,
                row: @escaping ChoiceRow) {
        self.field = field
        self.label = label
        self._value = value
        self.emptySummary = emptySummary
        self.row = row
    }

    private var selection: ExtensionMultiChoiceSelection {
        ExtensionMultiChoiceSelection(field: field, value: value)
    }

    // Re-read the live draft on each tap, including edits since the menu opened.
    private func isPicked(_ key: String) -> Bool {
        selection.picked.contains(key)
    }

    private func setPicked(_ key: String, _ on: Bool) {
        value = selection.toggled(key, isOn: on)
    }

    public var body: some View {
        let summary = selection.summary(emptySummary: emptySummary)
        LabeledContent {
            Menu {
                ForEach(field.choices ?? [], id: \.value) { choice in
                    row(choice, isPicked, setPicked)
                }
            } label: {
                Text(summary).lineLimit(1).truncationMode(.tail)
            }
            .menuActionDismissBehavior(.disabled)
        } label: {
            Text(label).lineLimit(2)
        }
        .accessibilityValue(summary)
    }
}
#endif
