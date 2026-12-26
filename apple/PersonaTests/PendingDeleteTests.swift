import Foundation
import PersonaWire
import Testing
import UIKit
@testable import Persona

/// A message only on this phone (failed, or waiting for the network) is deleted from its long press as from its mark's
/// menu (#4626): the bubble and its outbox entry go and nothing is sent, Undo puts it back, and a relaunch does not
/// bring it back. One the hub may have offers no Delete.
@MainActor
@Suite(.serialized)
struct PendingDeleteTests {
    private let key = SessionKey(machineID: "box", sessionID: "pending-delete")
    /// The app's disk: a folder of the test's own (as OutboxRestoreTests).
    private let folder = FileManager.default.temporaryDirectory.appending(path: "pending-delete-\(UUID().uuidString)")

    private func message(_ state: PendingMessage.State, _ text: String = "Is the museum open on Sunday?") -> PendingMessage {
        var p = PendingMessage(text: text, images: [])
        p.state = state
        return p
    }

    /// What `model` still has to write of its outbox (300 ms after a change) is on disk. Nothing is written that was not due.
    private func written(_ model: AppModel) async {
        model.outboxWriter.flush()
        await CacheWrites.drain()
    }

    /// What the next launch finds in the outbox, once `model`'s last write is done.
    private func relaunched(after model: AppModel) async -> [PendingMessage] {
        await written(model)
        return await onDisk()
    }

    /// What a launch finds in the outbox now.
    private func onDisk() async -> [PendingMessage] {
        let after = AppModel(stateFolder: folder)
        after.restoreOutbox()
        let back = after.chat(key).pending
        await written(after) // what the restore writes back
        return back
    }

    @Test func onlyAMessageTheHubNeverTookHasDelete() {
        #expect(message(.failed).onlyHere)
        #expect(message(.waiting).onlyHere)
        #expect(!message(.sending).onlyHere) // it may be arriving
        #expect(!message(.sent).onlyHere) // the hub has it
        #expect(MessageBarDelete.of(message(.failed), run: {})?.title == String(localized: "Delete"))
        #expect(MessageBarDelete.of(message(.waiting), run: {})?.title == String(localized: "Don't Send")) // as its clock's menu says
        #expect(MessageBarDelete.of(message(.sending), run: {})?.title == nil)
        #expect(MessageBarDelete.of(message(.sent), run: {})?.title == nil)
    }

    /// The bar makes room for it: Copy, Select Text, Share and Delete.
    @Test func theBarCountsDelete() {
        let menu = MessageMenu()
        #expect(MessageActionBar.count(id: "x", isUser: true, menu: menu, pending: true) == 3)
        #expect(MessageActionBar.count(id: "x", isUser: true, menu: menu, pending: true, deletes: true) == 4)
    }

    @Test func aDeletedMessageStaysGoneAfterARelaunch() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let failed = message(.failed), waiting = message(.waiting, "And on Monday?"), kept = message(.failed, "Book two tickets")
        let model = AppModel(stateFolder: folder)
        model.chat(key).pending = [failed, waiting, kept]
        model.discard(key, failed)
        model.discard(key, waiting)
        #expect(model.chat(key).pending.map(\.id) == [kept.id])
        #expect(model.toast?.action?.title == String(localized: "Undo"))
        #expect(await relaunched(after: model).map(\.id) == [kept.id])
    }

    @Test func undoPutsItBackWhereItWas() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let first = message(.failed), second = message(.failed, "And on Monday?")
        let model = AppModel(stateFolder: folder)
        model.chat(key).pending = [first, second]
        model.discard(key, first)
        try #require(model.toast?.action).run()
        #expect(model.chat(key).pending.map(\.id) == [first.id, second.id])
        #expect(model.chat(key).pending.first?.state == .failed) // still the user's to resend or delete
        #expect(await relaunched(after: model).map(\.id) == [first.id, second.id])
    }

    /// Deleted, and the app left at once: the system may end it in the background, before the write a deletion waits for.
    @Test func leavingTheAppRightAfterADeleteKeepsItDeleted() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let gone = message(.waiting), kept = message(.failed, "Book two tickets")
        let model = AppModel(stateFolder: folder)
        model.chat(key).pending = [gone, kept]
        model.saveOutbox()
        await written(model)
        #expect(await onDisk().map(\.id) == [gone.id, kept.id])
        model.discard(key, gone)
        NotificationCenter.default.post(name: UIApplication.didEnterBackgroundNotification, object: nil)
        await CacheWrites.drain() // as the app does before it gives up its background time
        #expect(await onDisk().map(\.id) == [kept.id])
        withExtendedLifetime(model) {}
    }

    /// Don't Send acts on the message as it is when the tap lands, not as the menu saw it (#8171): one the outbox started
    /// sending since stays, sending, with no Undo, so it neither goes out with its bubble gone nor comes back stuck sending.
    @Test func dontSendOnAMessageThatStartedSendingMeanwhileLeavesIt() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let seen = message(.waiting), kept = message(.waiting, "And on Monday?")
        let model = AppModel(stateFolder: folder)
        model.chat(key).pending = [seen, kept]
        for state in [PendingMessage.State.sending, .sent] {
            model.chat(key).pending[0].state = state // flushOutbox took it after the menu opened
            model.toast = nil
            model.discard(key, seen)
            #expect(model.chat(key).pending.map(\.id) == [seen.id, kept.id], "\(state)")
            #expect(model.chat(key).pending.first?.state == state)
            #expect(model.toast?.message == String(localized: "It's already being sent, so it can't be stopped."))
            #expect(model.toast?.action == nil) // nothing was deleted, so nothing to undo
        }
        // the one still waiting goes as before, and so would the first had it failed meanwhile
        model.discard(key, kept)
        try #require(model.chat(key).pending.map(\.id) == [seen.id])
        model.chat(key).pending[0].state = .failed
        model.discard(key, seen)
        #expect(model.chat(key).pending.isEmpty)
        #expect(await relaunched(after: model).isEmpty)
    }

    /// Deleted, then its transcript copy came in after all (a send whose outcome was unknown): Undo adds no second one.
    @Test func undoAfterItsCopyArrivedAddsNothing() throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let failed = message(.failed)
        let model = AppModel(stateFolder: folder)
        model.chat(key).pending = [failed]
        model.discard(key, failed)
        var copy = Item(id: "l4#0", seq: 4, ts: Date(), role: "user", kind: .text, text: failed.text, toolUseID: nil, toolName: nil,
                        toolInput: nil, isError: nil, image: nil)
        copy.clientMsgID = failed.id.uuidString
        _ = model.chat(key).apply([copy], span: ItemSpan(history: "h", from: nil, to: 4), backlog: true)
        try #require(model.toast?.action).run()
        #expect(model.chat(key).pending.isEmpty)
    }
}
