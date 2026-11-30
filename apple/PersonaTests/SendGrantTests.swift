import Foundation
import Testing
@testable import Persona
import PersonaWire
import BeautifulUI

/// A scheduled task's own send grant (#18642): a task's `send_grant` is read into sends (chat, its name, the service) and
/// never sent back; Remove sends DELETE …/send-grant with that send's key.
@MainActor
struct SendGrantTests {
    private func object(_ data: Data?) throws -> [String: Any] {
        let bytes = try #require(data)
        return try #require(try JSONSerialization.jsonObject(with: bytes) as? [String: Any])
    }

    @Test func aTaskReadsItsSendGrantAndNeverSendsIt() throws {
        let json = #"{"id":"t1","title":"Weekly reminder","prompt":"p","repeat":"daily","time":"09:00","enabled":true,"send_grant":{"basis":"x","granted_at":"2026-11-10T09:00:00Z","sends":[{"key":"ex||POST /conversations/oc_a/messages","gate":"ex","chat":"oc_a","route":"POST /conversations/oc_a/messages","chat_name":"Team","title":"Lark","account":"2","machine":"m1"},{"key":"ex||POST /conversations/oc_b/messages","gate":"ex","chat":"oc_b","route":"POST /conversations/oc_b/messages"},{"key":"","chat":"oc_c"}]}}"#
        let task = try JSON.decoder.decode(APIClient.ScheduledTask.self, from: Data(json.utf8))
        let sends = try #require(task.sendGrant?.sends)
        #expect(sends.map(\.key) == ["ex||POST /conversations/oc_a/messages", "ex||POST /conversations/oc_b/messages"])
        #expect(sends[0].place == "Team" && sends[0].service == "Lark")
        #expect(sends[0].account == "2" && sends[0].machine == "m1")
        #expect(sends[1].account == nil && sends[1].machine == nil)
        #expect(sends[1].place == "oc_b" && sends[1].service == "ex")
        #expect(task.sendGrant?.grantedAt != nil)

        let none = try JSON.decoder.decode(APIClient.ScheduledTask.self, from: Data(#"{"id":"t2","prompt":"p"}"#.utf8))
        #expect(none.sendGrant == nil)

        let body = try object(JSON.encoder.encode(task))
        #expect(body["send_grant"] == nil)
    }

    @Test func removeSendsTheKeyAndReadsTheTaskBack() async throws {
        let hub = FakeHub()
        hub.on("DELETE", "/api/v1/assistant/tasks/t1/send-grant",
               json: #"{"task":{"id":"t1","prompt":"p","repeat":"daily","send_grant":{"sends":[{"key":"ex||POST /conversations/oc_b/messages","gate":"ex","chat":"oc_b","route":"POST /conversations/oc_b/messages"}]}}}"#)
        let task = try await hub.client.revokeSendGrant(task: "t1", key: "ex||POST /conversations/oc_a/messages")
        #expect(task.sendGrant?.sends.map(\.chat) == ["oc_b"])
        let sent = hub.sent("DELETE", "/api/v1/assistant/tasks/t1/send-grant")
        #expect(sent.count == 1)
        #expect(try object(sent[0].body)["key"] as? String == "ex||POST /conversations/oc_a/messages")
    }

    /// #18642 review 2: on the BeautifulUI card, each choice answers as what it says, whatever its words: "Always Allow"
    /// on a card whose Always names its own scope (a routine's send grant) is an Always, not a Deny.
    @Test func everyPermissionChoiceAnswersAsItSays() throws {
        let raw = #"{"id":"ix_r","machine_id":"computer","session_id":"chat","kind":"permission","tool_name":"Lark","always_honored":true,"always_label":"from now on, “Weekly reminder” sends messages to Team in its own runs on this computer without asking"}"#
        let routine = try JSONDecoder().decode(Interaction.self, from: Data(raw.utf8))
        let session = try JSONDecoder().decode(Interaction.self, from: Data(#"{"id":"ix_s","machine_id":"computer","session_id":"chat","kind":"permission","tool_name":"Bash"}"#.utf8))
        for ix in [routine, session] {
            let options = BUIPermissionForm.options(ix)
            #expect(options.contains { $0.action == .always })
            for (i, option) in options.enumerated() {
                let r = BUIPermissionForm.resolution(ApprovalAnswers(picks: [0: [i]], custom: [:]), interaction: ix)
                switch option.action {
                case .allow: #expect(r.allow == true && r.always != true)
                case .always: #expect(r.allow == true && r.always == true)
                case .deny: #expect(r.allow == false)
                case .ownerReply: #expect(r.allow == true)
                }
            }
        }
        #expect(BUIPermissionForm.choices(routine).contains { $0.label == String(localized: "Always Allow") })
        #expect(BUIPermissionForm.choices(session).contains { $0.label == String(localized: "Always Allow in Session") })
    }

    /// #18642 review 5: the hub's effective answer for a routine's Always whose standing permission was not saved is an
    /// allow once; its receipt says so, and the app never sends the field.
    @Test func aStandingPermissionNotSavedReadsAsAllowedOnce() throws {
        let r = try JSONDecoder().decode(Resolution.self, from: Data(#"{"allow":true,"standing_permission":"not_saved"}"#.utf8))
        #expect(r.standingPermissionNotSaved && r.always == nil)
        let ix = Interaction(id: "ix_r", machineID: "computer", sessionID: "chat", kind: .permission, toolName: "Lark")
        #expect(Answered.answerLines(ix, r).first?.answer == String(localized: "Approved once; this routine’s standing permission could not be saved"))
        let sent = try JSONSerialization.jsonObject(with: JSONEncoder().encode(Resolution(allow: true, always: true))) as? [String: Any]
        #expect(sent?["standing_permission"] == nil)
        // The decoded receipt itself, encoded again for a request: the field stays out.
        let again = try JSONSerialization.jsonObject(with: JSONEncoder().encode(r.outbound)) as? [String: Any]
        #expect(again?["standing_permission"] == nil && again?["allow"] as? Bool == true)
    }

    /// #18642 review 6: `resolve` posts a receipt the hub sent back without the hub's standing-permission word.
    @Test func resolveNeverSendsTheStandingPermission() async throws {
        let receipt = try JSONDecoder().decode(Resolution.self, from: Data(#"{"allow":true,"standing_permission":"saved","always":true}"#.utf8))
        let hub = FakeHub()
        hub.on("POST", "/api/v1/interactions/ix_r/resolve", json: #"{"ok":true}"#)
        _ = try await hub.client.resolve("ix_r", receipt)
        let sent = hub.sent("POST", "/api/v1/interactions/ix_r/resolve")
        #expect(sent.count == 1)
        let body = try object(sent[0].body)
        #expect(body["standing_permission"] == nil && body["always"] as? Bool == true)
    }

    @Test func theLedgerNamesASendGrantsSend() {
        let a = SentText.allowedBy(SentLetThrough(kind: "routine_grant"))
        #expect(a.label == "此定时任务已获允许" && a.tone == .neutral) // i18n-ignore
    }
}
