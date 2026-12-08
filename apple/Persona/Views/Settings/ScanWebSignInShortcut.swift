import SwiftUI

/// The Settings-root shortcut to the browser sign-in QR scanner (#26595): it presents the same `BrowserLoginSheet`
/// the Devices page presents under Settings › Advanced › Devices & Pairing › Devices (#10293), lifted to the top of
/// Settings so the owner no longer walks five levels. The row uses the root's standard `SettingsRow` style and the
/// same scan icon as the Devices entry; the Devices entry itself stays where it was.
struct ScanWebSignInRow: View {
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            SettingsRow(title: String(localized: "Scan to sign in on the web"),
                        symbol: Theme.Icon.scanCode, tint: Theme.accent)
        }
        .modifier(SettingsButtonLook())
        .accessibilityIdentifier("settings.scanWebSignIn")
    }
}

/// Visibility of the browser sign-in scanner entry (the root shortcut and the Devices row share it): the hub matches
/// the two-digit number (`browser_qr_match`, #10293), so only a hub that supports browser QR approval offers it.
/// DEBUG UI runs and screenshots force it with `-showBrowserLoginSample`, keeping simulator evidence reachable
/// without a current hub feature — the same override the Devices row used before the shortcut existed.
enum BrowserLoginEntry {
    @MainActor static func isAvailable(_ model: AppModel) -> Bool {
        #if DEBUG
        if UserDefaults.standard.string(forKey: "showBrowserLoginSample") != nil { return true }
        #endif
        return model.hubFeatures.contains(APIClient.browserQRMatchFeature)
    }
}
