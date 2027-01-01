import SwiftUI
import PersonaSettings
import PersonaWire
import PersonaExtensionWire

// UI version 6's date and time fields (docs/extensions/extensions.md "UI version 6", #827) use the system's
// picker, held to `earliest`…`latest`. Values as the wire writes them (`ExtensionFieldValues`).

/// Keep the page's native form control and choice label in the host. The editor supplies live draft access.
@MainActor
func extensionMultiChoiceRow(_ choice: ExtensionChoice, isPicked: @escaping @MainActor (String) -> Bool,
                             setPicked: @escaping @MainActor (String, Bool) -> Void) -> Toggle<Text> {
    Toggle(isOn: Binding(get: { @MainActor in isPicked(choice.value) },
                         set: { @MainActor on in setPicked(choice.value, on) })) { Text(choice.label) }
}

/// A date, a time, or a date and a time. Empty, it says so and a tap sets it (to now, held to the range) rather than
/// showing a date nobody chose; set, it can be cleared.
struct ExtensionDateField: View {
    var field: ExtensionFieldComponent
    var label: String
    @Binding var value: String

    private var kind: String { field.kind }
    private func range(zone: TimeZone, day: Date) -> (from: Date?, to: Date?) {
        ExtensionFieldValues.range(earliest: field.earliest, latest: field.latest, kind: kind, zone: zone, day: day)
    }
    private var components: DatePickerComponents {
        switch kind {
        case "date": .date
        case "time": .hourAndMinute
        default: [.date, .hourAndMinute]
        }
    }

    var body: some View {
        // Interpret the value and both time bounds on the same local day.
        let zone = TimeZone.current
        let day = Date.now
        if let d = ExtensionFieldValues.date(value, kind: kind, zone: zone, day: day) {
            HStack(spacing: Theme.Space.s) {
                picker(Binding(get: { d }, set: { value = ExtensionFieldValues.text($0, kind: kind, zone: zone) }),
                       in: range(zone: zone, day: day))
                Button { value = "" } label: {
                    ThemedIcon(Theme.Icon.clear).foregroundStyle(.secondary).scaledFrame(width: Theme.Size.wellS, height: Theme.Size.wellS)
                        .contentShape(.rect)
                }
                .buttonStyle(.borderless)
                .accessibilityLabel(String(localized: "Clear \(label)"))
            }
        } else {
            LabeledContent {
                Button {
                    let now = Date.now
                    let zone = TimeZone.current
                    let selected = ExtensionFieldValues.clamp(now, range(zone: zone, day: now))
                    value = ExtensionFieldValues.text(selected, kind: kind, zone: zone)
                } label: {
                    Text(field.placeholder?.isEmpty == false ? field.placeholder! : String(localized: "Not Set")).lineLimit(1)
                }
                .buttonStyle(.borderless)
            } label: {
                Text(label).lineLimit(2)
            }
        }
    }

    @ViewBuilder private func picker(_ selection: Binding<Date>, in r: (from: Date?, to: Date?)) -> some View {
        switch (r.from, r.to) {
        case let (from?, to?): DatePicker(selection: selection, in: from...to, displayedComponents: components) { Text(label).lineLimit(2) }
        case let (from?, nil): DatePicker(selection: selection, in: from..., displayedComponents: components) { Text(label).lineLimit(2) }
        case let (nil, to?): DatePicker(selection: selection, in: ...to, displayedComponents: components) { Text(label).lineLimit(2) }
        case (nil, nil): DatePicker(selection: selection, displayedComponents: components) { Text(label).lineLimit(2) }
        }
    }
}
