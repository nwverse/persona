import Foundation

/// Messages whose bubble a line of the chat with their words, and no `client_msg_id`, took while their request was still out
/// (`ChatStore.echoed`). It may be their copy, or the same words from a little earlier that the app had not read yet: how the
/// send ends says which (`AppModel.settleEchoed`).
extension ChatStore {
    /// Changes a message on its way, also one whose bubble went meanwhile: why its send failed is still said.
    func change(_ id: UUID, _ edit: (inout PendingMessage) -> Void) {
        if let i = pending.firstIndex(where: { $0.id == id }) {
            edit(&pending[i])
        } else if let i = echoed.firstIndex(where: { $0.id == id }) {
            edit(&echoed[i])
        }
    }

    /// Its send went through, or was checked: nothing more to say.
    @discardableResult func forgetEchoed(_ id: UUID) -> PendingMessage? {
        echoed.firstIndex { $0.id == id }.map { echoed.remove(at: $0) }
    }

    /// The line was not its copy: the bubble comes back where it was written.
    func bringBackEchoed(_ id: UUID, _ edit: (inout PendingMessage) -> Void) {
        guard var message = forgetEchoed(id) else { return }
        edit(&message)
        forgetWritten(id)
        pending.insert(message, at: Self.place(of: message, in: pending))
    }

    /// Before what was written after it, or in the same second: what waits behind a message was written later.
    private static func place(of message: PendingMessage, in list: [PendingMessage]) -> Int {
        message.createdAt.flatMap { written in list.firstIndex { $0.createdAt.map { $0 >= written } == true } } ?? list.endIndex
    }

    /// What the outbox keeps: the echoed ones too, where they were written. Killed before such a send ends, the next launch
    /// finds a waiting message that the hub is asked about first.
    var pendingWithEchoed: [PendingMessage] {
        echoed.reduce(into: pending) { list, message in
            var message = message
            message.wordsSeen = true
            list.insert(message, at: Self.place(of: message, in: list))
        }
    }
}
