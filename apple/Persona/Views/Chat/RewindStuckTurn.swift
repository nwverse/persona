import PersonaKit
import PersonaWire
import SwiftUI

/// "Rewind to before this turn" under a last turn that was refused, failed or was interrupted. What was refused stays in the
/// context, so every later turn is refused as well until the conversation goes back to before it.
struct RewindStuckTurn: View {
    @Environment(AppModel.self) private var app
    let key: SessionKey
    let menu: MessageMenu

    var body: some View {
        if let id = target {
            Button { recover(id) } label: {
                Label("Rewind to before this turn", systemImage: Theme.Icon.rewindChat).font(Theme.Font.label)
            }
            .themedButton()
            .accessibilityIdentifier("rewind-stuck-turn")
            .frame(maxWidth: .infinity, alignment: .leading)
            .flippedBack()
        }
    }

    private func recover(_ id: String) { menu.askRewind(to: id) }

    private var target: String? {
        guard menu.offersRewind, let s = app.session(key), s.capabilities?.rewindAnyPoint == true, s.state != .working, s.starting != true,
              s.unlisted != true, !app.rewinding.contains(key) else { return nil }
        let failed = [s.turnError, s.turnErrorKind, s.turnErrorCode].contains { $0?.isEmpty == false }
        let entry = RewindTurn.stuck(app.chat(key).items, failed: failed) { APIErrorInfo.parse($0) != nil }
        return entry.flatMap { RewindPoint.evaluate(session: s, item: $0, entry: [$0]).canRewind ? $0.id : nil }
    }
}
