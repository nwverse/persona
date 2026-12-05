import SwiftUI

/// Settings › Notifications › Extension alerts (#13402): the owner-wide category mute list at the end of the page,
/// after push grading. It draws only when the model has a non-empty list (the hub announces
/// `extension_notify_categories` and answered); every row is a design-system `SettingsSwitchRow` with the category
/// title and the extension name as secondary text. A failed toggle reverts in the model and its reason replaces the
/// footer, the same pattern as `ManagerPushSection`.
struct ExtensionAlertsSection: View {
    var model: ExtensionAlertsModel

    var body: some View {
        if model.showsSection {
            Section {
                ForEach(model.categories, id: \.self) { category in
                    SettingsSwitchRow(
                        title: category.title,
                        detail: category.extensionName,
                        symbol: Theme.Icon.notifications,
                        accessibilityID: "notify.extensionAlert.\(category.extension.rawValue).\(category.id.rawValue)",
                        isOn: Binding(
                            get: { model.isOn(category) },
                            set: { on in Task { await model.set(category, on: on) } }
                        )
                    )
                    .disabled(!model.canToggle(category))
                }
            } header: {
                SettingsHeading(String(localized: "Extension alerts [Extension Alerts Section f61662]"))
            } footer: {
                Text(model.error ?? String(localized: "Turning an alert off stops it on all your devices. [Extension Alerts Section 560e45]"))
            }
        }
    }
}
