import Foundation
import Observation
import PersonaWire
import SwiftUI

/// Remembers dismissed Main-chat cross-engine notices on this device per chat and launcher pair (#4662).
/// Loaded once at init (P2) and written only when the user taps Close.
@MainActor @Observable
final class MainAgentNoticeDismissals {
    static let shared = MainAgentNoticeDismissals()

    private(set) var dismissed: [String: String]
    @ObservationIgnored private let defaults: UserDefaults

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        dismissed = defaults.pref(.mainAgentNoticeDismissed)
    }

    static func chatKey(_ key: SessionKey) -> String {
        "\(key.group)|\(key.machineID)/\(key.sessionID)"
    }

    func isDismissed(_ key: SessionKey, signature: String) -> Bool {
        dismissed[Self.chatKey(key)] == signature
    }

    func dismiss(_ key: SessionKey, signature: String) {
        let id = Self.chatKey(key)
        guard dismissed[id] != signature else { return }
        dismissed[id] = signature
        defaults.setPref(dismissed, for: .mainAgentNoticeDismissed)
    }
}

/// Above the Main chat composer when Model Configuration › Main Chat names a launcher of another agent kind than the
/// running main conversation (#4662, docs/design/DESIGN_SYSTEM.md): explains what runs now and offers the existing
/// New Main Chat… sheet. Stays silent for same-kind defaults, unloaded catalogs, unknown defaults, and saved picks.
struct MainChatAgentNotice: View {
    struct Resolved: Equatable, Sendable {
        let actualName: String
        let configuredName: String
        let signature: String
    }

    @Environment(AppModel.self) private var model
    let key: SessionKey
    let resolved: Resolved
    var dismissals: MainAgentNoticeDismissals = .shared

    nonisolated static func message(actual: String, configured: String) -> String {
        String(localized: "This main chat runs on \(actual). New main chats are set to use \(configured); start one to switch.")
    }

    /// Single-slot arbitration guard for the Main chat composer: yields to critical prompts, active runtime advisories
    /// (model fallback, ultracode lost, compaction), and push-health warnings, while taking priority over passive notices.
    nonisolated static func shouldShow(
        hasMismatch: Bool,
        hasCritical: Bool,
        hasModelFallback: Bool,
        hasUltracodeLost: Bool,
        hasCompaction: Bool,
        hasPushHealth: Bool
    ) -> Bool {
        hasMismatch && !hasCritical && !hasModelFallback && !hasUltracodeLost && !hasCompaction && !hasPushHealth
    }

    /// Resolves the notice for the active Main chat from the cached launcher catalog, returning `nil` when there is no
    /// confirmed mismatch or when the user already dismissed this exact launcher pair.
    @MainActor static func resolve(
        key: SessionKey,
        session: Session?,
        model: AppModel,
        dismissals: MainAgentNoticeDismissals = .shared
    ) -> Resolved? {
        guard let session else { return nil }
        // The cached launcher map is unobserved; this revision is the narrow redraw signal after settings or catalog changes.
        _ = model.assistantLauncherRevision
        let machine = session.executionMachineRef
        let response = model.cachedAssistantLaunchers(machine, main: true)
        guard let mismatch = AssistantModelChoice.mainChatAgentMismatch(
            session: session,
            isMain: true,
            response: response,
            configLauncher: model.assistantConfig?.launcher
        ) else { return nil }
        guard !dismissals.isDismissed(key, signature: mismatch.signature) else { return nil }
        return Resolved(
            actualName: AssistantModelChoice.launcherTitle(mismatch.actualLauncher, in: response),
            configuredName: AssistantModelChoice.launcherTitle(mismatch.configuredLauncher, in: response),
            signature: mismatch.signature
        )
    }

    /// Opens the existing New Main Chat… sheet to recover from a cross-engine default mismatch (matches Web's `recover`).
    private func recover() {
        Haptics.tap()
        model.newMainAsked = true
    }

    var body: some View {
        NoticeBanner(
            text: Self.message(actual: resolved.actualName, configured: resolved.configuredName),
            tone: .neutral,
            symbol: Theme.Icon.info,
            lineLimit: nil,
            dismiss: {
                withAnimation(Theme.Motion.standard) {
                    dismissals.dismiss(key, signature: resolved.signature)
                }
            }
        ) {
            if model.canStartNewMain(key) {
                Button(action: recover) {
                    Text("New Main Chat…")
                        .buttonLabelLine()
                        .tapTargetHeight()
                        .contentShape(.rect)
                }
                .accessibilityIdentifier("mainAgentNotice.newMain")
            }
        }
        .accessibilityIdentifier("mainAgentNotice.banner")
    }
}
