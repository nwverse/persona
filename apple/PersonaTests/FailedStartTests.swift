import Foundation
import Testing
@testable import Persona

/// A first message whose start failed (#1368): whether it may have started, and the op id its Resend goes with (the old one, but
/// for a start that the hub says failed; `FailedStartTableTests` plays them through).
@MainActor
struct FailedStartTests {
    private func message(mayHaveStarted: Bool) -> FailedStart.Message {
        FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: UUID(), mayHaveStarted: mayHaveStarted,
                            reason: nil, at: Date(timeIntervalSince1970: 1_700_000_000))
    }

    @Test func eachPageHoldsItsOwnFailedFirstMessage() {
        let home = message(mayHaveStarted: false)
        var work = home, health = home, healthFromWork = home
        work.manager = "m-1"
        health.space = "health"
        healthFromWork.space = "health"
        healthFromWork.manager = "m-1"
        #expect(!work.samePage(home), "another manager's Persona page")
        #expect(work.samePage(work) && health.samePage(healthFromWork), "Health is one page, whichever manager was shown")
        #expect(!health.samePage(home))
    }

    /// A space's page (Health's, a domain space's, #19500) draws and waits on its own failed first message alone: Persona's
    /// page's and another space's never hold its composer, and one sent while another manager was shown is still its own.
    @Test func aSpacePageTakesOnlyItsOwnFailedFirstMessage() {
        let persona = message(mayHaveStarted: false)
        var work = message(mayHaveStarted: false), health = message(mayHaveStarted: false), trip = message(mayHaveStarted: false)
        work.manager = "m-1"
        health.space = Session.healthSpace
        health.manager = "m-1"
        trip.space = "trip"
        #expect(FailedStart.own([persona, work], space: Session.healthSpace) == nil, "Persona's pages' failures are theirs")
        #expect(FailedStart.own([trip], space: Session.healthSpace) == nil, "another space's failure is that space's")
        #expect(FailedStart.own([health, persona, trip, work], space: Session.healthSpace) == health)
        #expect(FailedStart.own([health, persona, trip, work], space: "trip") == trip)
    }

    /// Why it failed is said once where it shows (#19633): Persona's page leaves a refusal to its readiness card
    /// (onboarding 5.2), whichever page sent it; a space's own page, which has no card, says it under the message (#19500).
    @Test func aRefusalIsSaidOnceWhereItShows() {
        let words = "That launcher isn't on the computer"
        let persona = FailedStart.why(words, refused: true, onCard: true, space: nil)
        #expect(persona.reason == nil && persona.refusal == nil, "Persona's page: its card says it")
        let health = FailedStart.why(words, refused: true, onCard: true, space: Session.healthSpace)
        #expect(health.reason == nil, "not again over Persona's composer, where a space's start goes back to")
        #expect(health.refusal == words, "Health's page says it")
        #expect(FailedStart.why(words, refused: true, onCard: false, space: nil).reason == words, "another manager's page has no card up")
        let cut = FailedStart.why("Cut off", refused: false, onCard: true, space: Session.healthSpace)
        #expect(cut.reason == "Cut off" && cut.refusal == nil, "anything else is the line on either page")

        var m = message(mayHaveStarted: false)
        m.space = Session.healthSpace
        m.refusal = words
        #expect(m.spaceReason == words)
        m.refusal = nil
        m.reason = "Cut off"
        #expect(m.spaceReason == "Cut off")
    }

    /// A message saved without a refusal, as every one before #19633, reads as it was (kept across launches).
    @Test func aMessageSavedWithoutARefusalReads() throws {
        let m = message(mayHaveStarted: true)
        let data = try JSONEncoder().encode(m)
        #expect(!String(decoding: data, as: UTF8.self).contains("refusal"))
        #expect(!String(decoding: data, as: UTF8.self).contains("choice"))
        #expect(try JSONDecoder().decode(FailedStart.Message.self, from: data) == m)
    }

    @Test func aFailedStartKeepsItsOwnSelectionWhenSaved() throws {
        var failed = message(mayHaveStarted: true)
        failed.choice = .init(launcher: "claude", model: "opus", effort: "high", permissionMode: nil, main: true)
        let data = try JSONEncoder().encode(failed)
        #expect(try JSONDecoder().decode(FailedStart.Message.self, from: data) == failed)
    }

    @Test func whatLeavesItPossiblyStarted() {
        #expect(FailedStart.mayHaveStarted(APIError(status: 502, message: "", fields: ["code": "assistant_in_doubt", "delivered": "unknown"])))
        #expect(FailedStart.mayHaveStarted(APIError(status: 202, message: "", fields: ["code": OpReceipt.unknownCode])))
        #expect(FailedStart.mayHaveStarted(URLError(.networkConnectionLost)))
        #expect(FailedStart.mayHaveStarted(URLError(.timedOut)))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 409, message: "", fields: ["code": "launcher_missing"])))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 503, message: "", fields: ["code": "assistant_offline"])))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 400, message: "bad request")))
        #expect(FailedStart.mayHaveStarted(APIError(status: 520, message: "Web server returned an unknown error")), "not the hub's word")
    }

    /// After a try that may have started it, only an answer kept for the id as a failure ends the doubt.
    @Test func aLaterErrorDoesNotEndTheDoubt() {
        let offline = APIError(status: 503, message: "", fields: ["code": "assistant_offline"])
        #expect(FailedStart.mayHaveStarted(offline, before: true) && !FailedStart.mayHaveStarted(offline))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 409, message: "", fields: ["code": "launcher_missing"]), before: true))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 409, message: "", fields: ["code": "op_id_reused"]), before: true), "its own id is no use")
        #expect(FailedStart.mayHaveStarted(APIError(status: 409, message: "", fields: ["code": "app_too_old"]), before: true), "nobody looked for the id")
    }

    @Test func resendAsksTheHubOnlyWhenItMayHaveStarted() async {
        let hub = FakeHub()
        let m = message(mayHaveStarted: false)
        hub.on("GET", "/api/v1/ops/\(m.op.uuidString.lowercased())", json: #"{"state":"done"}"#)
        let again = await FailedStart.again(m, api: hub.client, receipts: true)
        #expect(again.op != m.op && again.fresh)
        #expect(hub.requests.isEmpty)
        #expect(await FailedStart.again(message(mayHaveStarted: true), api: hub.client, receipts: false).op != m.op)
        #expect(hub.requests.isEmpty)
        #expect(FailedStart.canGoAgain(m, features: []), "it never started: nothing to ask")
        #expect(!FailedStart.canGoAgain(message(mayHaveStarted: true), features: []), "no hello yet: nobody knows whether the hub can say")
        #expect(FailedStart.canGoAgain(message(mayHaveStarted: true), features: ["client_ops"]))
    }

    /// `fresh`: nothing was started under the id, so whether it becomes the main conversation goes by how things are now.
    @Test(arguments: [false, true]) func resendKeepsTheOpUnlessThatStartFailed(triedAgain: Bool) async {
        for (state, keeps, fresh) in [("done", true, false), ("pending", true, false), ("failed", false, true), ("unknown", !triedAgain, triedAgain)] {
            let hub = FakeHub()
            var m = message(mayHaveStarted: true)
            m.triedAgain = triedAgain ? true : nil
            hub.on("GET", "/api/v1/ops/\(m.op.uuidString.lowercased())", json: #"{"state":"\#(state)"}"#)
            let again = await FailedStart.again(m, api: hub.client, receipts: true)
            #expect((again.op == m.op) == keeps && again.fresh == fresh, "\(state)")
        }
        let hub = FakeHub() // no such op (404): it starts now, once
        let m = message(mayHaveStarted: true)
        #expect(await FailedStart.again(m, api: hub.client, receipts: true) == FailedStart.Again(op: m.op, fresh: true))
        hub.on("GET", "/api/v1/ops/\(m.op.uuidString.lowercased())") { _ in throw URLError(.notConnectedToInternet) }
        #expect(await FailedStart.again(m, api: hub.client, receipts: true) == FailedStart.Again(op: m.op, fresh: false), "no answer")
    }
}
