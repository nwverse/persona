import Foundation
import PersonaWire

// The app's side of the front lane (#52083, docs/assistant/assistant.md "Front lane"; the web's lib/front-lane.ts):
// which sends declare it, what happens to a message it took, and sending one back to the main conversation.

extension AppModel {
    /// The settings of the manager that `row` belongs to. Never another hub's or manager's (`followUpPreference`).
    private func frontLaneSettings(for row: Session) -> APIClient.AssistantState? {
        let settings = row.group == (hub?.group ?? "") ? assistantConfig : heldAssistant(row.group)
        guard let settings, row.manager == nil || row.manager == settings.manager else { return nil }
        return settings
    }

    /// Whether a message the owner types into this conversation may be answered beside it: the main conversation of a
    /// manager that decided the front lane is on. An older manager lists no such feature, so nothing changes there.
    func frontLaneOffered(_ key: SessionKey) -> Bool {
        guard let row = latest(key), row.assistant, let settings = frontLaneSettings(for: row), settings.frontLaneOn,
              let main = settings.main, !main.isEmpty else { return false }
        return main == key.sessionID
    }

    /// Marks a message the owner just typed in the composer: its send declares the front lane, and says which message it
    /// was written right after. Not across accounts, hubs or conversations (`FrontLaneGrouping`).
    func offerToFrontLane(_ msg: inout PendingMessage, in key: SessionKey) {
        guard frontLaneOffered(key), msg.editGroupID == nil, msg.switchIntent == nil, msg.inboxHandOff == nil else { return }
        msg.frontLane = true
        msg.frontLaneFollows = frontLaneGrouping.sentAfter(msg.id, in: key, owner: frontLaneOwner(key))?.uuidString
    }

    /// Who is writing: the manager and this device's credential at the hub.
    private func frontLaneOwner(_ key: SessionKey) -> String {
        let manager = latest(key).flatMap { frontLaneSettings(for: $0) }?.manager ?? ""
        guard let config = api(key.group)?.config else { return manager }
        return manager + "|" + config.url.absoluteString + "|" + DeviceCredentialTrade.fingerprint(config.token)
    }

    /// The assistant conversation `id` on `group`'s hub, while the app lists it.
    func assistantConversationKey(_ id: String, group: String) -> SessionKey? {
        sessionsNow.first { $0.assistant && $0.group == group && $0.sessionID == id }?.key
    }

    /// Whether this send says that the app shows the receipt (`X-Persona-Features`). Only a message marked when it was
    /// typed, or one taking a message back from a lead, and only to an assistant conversation, whose page draws the feed.
    /// Siri, the share sheet, the watch, notification replies, calls and cards send through other paths or unmarked.
    nonisolated static func declaresFrontLane(_ msg: PendingMessage, to session: Session) -> Bool {
        session.assistant && msg.via == nil && (msg.frontLane == true || msg.frontLaneBack != nil)
    }

    /// The hub answered that the front lane has the message: no transcript line comes for it, so its bubble goes with no
    /// error and no retry. A message that was to take one back from a lead says that the lead keeps it.
    func frontLaneTook(_ key: SessionKey, _ msg: PendingMessage) {
        dropFrontLaneTaken(key, msg.id)
        if msg.frontLaneBack != nil {
            toast = Toast(String(localized: "The lead may have it already, so it stays there"))
        }
    }

    /// The feed of `conversation` shows these messages as taken by the front lane: their bubbles go, whether or not
    /// the app heard how their sends ended.
    func frontLaneShown(_ ids: [String], in conversation: String) {
        func shown(_ message: PendingMessage) -> Bool {
            ids.contains { $0.caseInsensitiveCompare(message.id.uuidString) == .orderedSame }
        }
        let waiting = chats.compactMap { key, store in
            key.sessionID == conversation && store.pending.contains(where: shown) ? key : nil
        }
        let taken = echoed.compactMap { key, messages in
            key.sessionID == conversation && messages.contains(where: shown) ? key : nil
        }
        for key in Set(waiting + taken) {
            let gone = chat(key).pending.filter(shown).map(\.id) + (echoed[key] ?? []).filter(shown).map(\.id)
            for id in gone { dropFrontLaneTaken(key, id) }
        }
    }

    /// Whether the feed of `conversation` already shows message `id` as taken by the front lane.
    func frontLaneShows(_ id: UUID, in conversation: String) -> Bool {
        TasksStore.shared.feed(conversation).contains { item in
            guard let receipt = item.frontLane, receipt.part == nil else { return false }
            return receipt.clientMsgID.caseInsensitiveCompare(id.uuidString) == .orderedSame
        }
    }

    @discardableResult
    private func dropFrontLaneTaken(_ key: SessionKey, _ id: UUID) -> Bool {
        let store = chat(key)
        store.settleSendFeedback(id, state: SendOutcome.taken.state) // no Processing left hanging
        let before = store.pending.count
        store.pending.removeAll { $0.id == id }
        let echo = forgetEchoed(key, id)
        guard store.pending.count != before || echo != nil else { return false }
        saveOutbox()
        return true
    }

    /// Whether a message that takes this one back from its lead is already on its way, or failed and waits for Retry.
    func isTakingBack(_ receipt: FrontLaneReceipt, in key: SessionKey) -> Bool {
        func asks(_ message: PendingMessage) -> Bool {
            message.frontLaneBack == receipt.clientMsgID && message.frontLaneBackPart == receipt.part
        }
        return existingChat(key)?.pending.contains(where: asks) == true || echoed[key]?.contains(where: asks) == true
    }

    /// Send to Persona instead: the same words go to the main conversation as a message of its own, which asks the
    /// manager to take the first one out of the lead's queue. It is an ordinary outbox message from here, so a failure
    /// keeps its words, with Retry, and a relaunch asks the same. Two taps send once. It never resumes or starts a
    /// conversation. Returns whether a message was queued.
    @discardableResult
    func takeBackFromLead(_ receipt: FrontLaneReceipt, in key: SessionKey) -> Bool {
        guard receipt.canTakeBack, !isTakingBack(receipt, in: key), allowSend(key) else { return false }
        var msg = PendingMessage(text: receipt.said, images: [])
        msg.dispatched = false
        msg.frontLaneBack = receipt.clientMsgID
        msg.frontLaneBackPart = receipt.part
        if session(key)?.status.isActive == true { msg.queuedMode = true }
        chat(key).pending.append(msg)
        saveSent()
        Haptics.tap()
        deliver(key, msg)
        return true
    }
}
