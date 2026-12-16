import SwiftUI

/// Visibility used by Persona Link's native menu placement contract. New optional menu entries start hidden.
enum PersonaLinkMenuVisibility: Sendable {
    case hidden
    case shown
}

/// Stable native placements for optional Persona Link menu entries. Their visibility comes from the existing
/// `link.json` preference exposed in the pairing window, not from a second preference store.
enum PersonaLinkMenuPlacement: String, CaseIterable, Sendable {
    case openBrowser = "persona-link.menu.open-browser"

    static let defaultVisibility: PersonaLinkMenuVisibility = .hidden
}

extension LinkModel {
    func showsMenuPlacement(_ placement: PersonaLinkMenuPlacement) -> Bool {
        switch placement {
        case .openBrowser: showBrowserInMenu
        }
    }

    func setMenuPlacement(_ placement: PersonaLinkMenuPlacement, _ on: Bool) {
        switch placement {
        case .openBrowser: setShowBrowserInMenu(on)
        }
    }
}

/// The explicit enablement for optional Persona Link menu entries. It is shown in the pairing window in both modes
/// and uses the same placement authority as the menu rows themselves.
struct PersonaLinkMenuSetting: View {
    let model: LinkModel
    let placement: PersonaLinkMenuPlacement

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Toggle(isOn: Binding(
                get: { model.showsMenuPlacement(placement) },
                set: { on in model.setMenuPlacement(placement, on) }
            )) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(linkText("Show “Open Persona in Browser”"))
                    Text(linkText("Off by default. When on, the menu opens the Persona server in your default browser when its address is known. It never reconnects or changes connection settings."))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .toggleStyle(.switch)
            .disabled(!model.paired || model.menuSettingsBusy)
            .accessibilityIdentifier(placement.rawValue)
            if !model.paired {
                Text(linkText("Pair with the Persona server first."))
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            if let note = model.menuSettingsNote {
                Text(note)
                    .font(.caption)
                    .foregroundStyle(.red)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
        }
    }
}
