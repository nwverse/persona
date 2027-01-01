import PersonaWire
import SwiftUI

// What stands where a bot's chat was while its folder is blocked on its computer (#50237): that Orca is the place for it, and
// the words the user had written here, to copy. Nothing of the chat, and no way into it.

struct BotBlockedPage: View {
    /// The bot's own; nil where nothing has said it.
    let name: String?
    let words: [BotUnsentWords]

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.l) {
                EmptyStateView(symbol: Theme.Icon.machine, title: BotBlocked.words,
                               message: String(localized: "The folder this bot works in is blocked in Persona. Read its chats, answer it and write to it in Orca."),
                               tint: .secondary)
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, Theme.Space.xl)
                    .accessibilityIdentifier("bot-blocked")
                ForEach(words) { BotUnsentRow(words: $0) }
            }
            .padding(Theme.Space.l)
        }
        .themedPage()
        .navigationTitle(name ?? String(localized: "Bot"))
        .navigationBarTitleDisplayMode(.inline)
        .toolbarVisibility(.visible, for: .navigationBar)
    }
}

/// Words that never left this device, or may have arrived.
private struct BotUnsentRow: View {
    let words: BotUnsentWords

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                Text(state).font(Theme.Font.label).foregroundStyle(.secondary)
                Spacer(minLength: Theme.Space.s)
                Button(action: copy) {
                    Label("Copy [Readiness Views d37380]", systemImage: Theme.Icon.copy).lineLimit(1)
                }
                .font(Theme.Font.label)
                .accessibilityIdentifier("bot-blocked.copy")
            }
            Text(words.text).font(Theme.Font.body).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
        }
        .card()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("bot-blocked.words")
    }

    /// A plain copy of the words shown, and nothing else: no entry of its own (docs/architecture/core-ui-governance.md).
    private func copy() {
        UIPasteboard.general.string = words.text
        Haptics.success()
    }

    private var state: String {
        switch words.state {
        case .draft: String(localized: "Draft")
        case .unsent: String(localized: "Not sent [Blocked Bot]")
        case .unknown: AppModel.mayHaveArrived
        }
    }
}

/// In place of a chat's page (`ChatView`), which stays where it is and comes back once the hub has the chat again.
struct BotBlockedChat: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    /// Closes what the page had open over the chat.
    let close: () -> Void

    var body: some View {
        let bot = model.botBlocks.owner(of: key)
        // Its bot is open again, and the chat waits for a list to have it.
        let waits = bot.map(model.botBlocks.bots.contains) != true
        BotBlockedPage(name: BotDirectory.shared.row(bot)?.title ?? model.session(key)?.botName, words: model.unsentWords(key))
            .refreshable { await look() }
            .onAppear(perform: close)
            .tabActiveTask(id: waits) {
                guard waits, !model.botBlocks.refusedLately(key) else { return }
                for pause in [1, 3, 6, 15, 30] {
                    try? await Task.sleep(for: .seconds(pause))
                    guard !Task.isCancelled else { return }
                    await model.refreshSessionDetail(key, force: true)
                    // A closed chat is in no list of sessions: its bot's own has it.
                    if model.botBlocks.shuts(chat: key), let target = BotDirectory.shared.target(bot) { _ = try? await model.api(key.group)?.botChats(target) }
                }
            }
    }

    /// Asks for the bot's row and the chat's own, and for nothing of the chat.
    private func look() async {
        model.botBlocks.rowsChanged([], group: key.group)
        await model.refreshSessionDetail(key, force: true)
    }
}
