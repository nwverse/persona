import Foundation
import Testing
@testable import Persona

/// Resend on a new conversation's first message: what became of the first request, by what happens when the person taps Resend.
/// The hub answers as docs/protocol/protocol.md says ("Operation receipts", `assistant_start`): one id opens one conversation, a
/// repeat gets the first answer, and a manager that lost its reply finds the conversation again under the same id. The rule: never
/// a second conversation, unless the person sent it again after a try with the old id ended as unclear as the first.
@MainActor
struct FailedStartTableTests {
    nonisolated enum Fate: String, CaseIterable, Sendable {
        /// The hub refused it. / It got lost on its way. / It started, the answer got lost. / It started and the hub is still at it.
        case refused, neverArrived, started, running
        /// It started and the manager's reply got lost: a manager that finds it again under its id, and an older one that cannot.
        case inDoubt, inDoubtForGood
        /// It started and its computer dropped: a hub before v0.21.0 says so without a word of delivery. / Its computer answered with
        /// an error that says nothing of delivery: a 409 whose end is not known.
        case computerDropped, computerUnclear
        /// It started, and something in front of the hub answered with an error of its own.
        case proxyError
        /// It started, the answer got lost, and the assistant was restarting for every try after that in the same send.
        case startedThenOffline
    }

    nonisolated enum Moment: String, CaseIterable, Sendable {
        /// The hub answers. / It does not say what became of the old id, and then takes the request. / It is away for the first tap.
        case answers, askFails, away
        /// The assistant is still restarting at the first tap: refused before anybody looks for the id.
        case assistantOffline
        /// The app was killed and started again before Resend.
        case relaunched
    }

    @MainActor private final class Hub {
        let fake = FakeHub()
        var kept: [String: String] = [:]
        /// The ids that opened a conversation.
        var opened: [String] = [], posted: [String] = []
        var asksFail = false, away = false, assistantOffline = false
        private var askedWhileRunning = false

        init(_ first: Fate) {
            fake.on("POST", "/api/v1/assistant/conversations") { [unowned self] request in
                let id = try #require(request.headers[OpRetry.header]?.lowercased()), isFirst = posted.isEmpty
                posted.append(id)
                fake.on("GET", "/api/v1/ops/\(id)") { [unowned self] _ in
                    guard !asksFail, !away else { throw URLError(.notConnectedToInternet) }
                    guard let state = kept[id] else { throw APIError(status: 404, message: "no such operation") }
                    return Data(#"{"state":"\#(state)"}"#.utf8)
                }
                if isFirst { return try answerFirst(id, first) }
                guard !away else { throw URLError(.notConnectedToInternet) }
                guard !assistantOffline else { throw Self.offline }
                switch kept[id] {
                case "failed"?: throw Self.refusal
                case "unknown"? where first == .inDoubtForGood: throw Self.inDoubt
                case "unknown"? where first == .computerDropped: throw Self.dropped
                case "unknown"? where first == .computerUnclear: throw Self.unclear
                case "pending"?:
                    defer { askedWhileRunning = true }
                    guard askedWhileRunning else { return Data(#"{"state":"pending"}"#.utf8) }
                case nil: opened.append(id)
                default: break
                }
                kept[id] = "done"
                return Self.session
            }
        }

        private func answerFirst(_ id: String, _ first: Fate) throws -> Data {
            switch first {
            case .refused: kept[id] = "failed"
            case .neverArrived: break
            case .started, .proxyError, .startedThenOffline: kept[id] = "done"
            case .running: kept[id] = "pending"
            case .inDoubt, .inDoubtForGood, .computerDropped, .computerUnclear: kept[id] = "unknown"
            }
            if first != .refused, first != .neverArrived { opened.append(id) }
            switch first {
            case .refused: throw Self.refusal
            case .inDoubt, .inDoubtForGood: throw Self.inDoubt
            case .computerDropped: throw Self.dropped
            case .computerUnclear: throw Self.unclear
            case .startedThenOffline:
                assistantOffline = true
                throw URLError(.timedOut)
            case .proxyError: throw APIError(status: 520, message: "Web server returned an unknown error")
            default: throw URLError(.timedOut)
            }
        }

        static let refusal = APIError(status: 409, message: "That launcher isn't on the computer", fields: ["code": "launcher_missing"])
        static let inDoubt = APIError(status: 502, message: "The assistant restarted", fields: ["code": "assistant_in_doubt", "delivered": "unknown"])
        static let dropped = APIError(status: 502, message: "The computer didn't answer", fields: ["code": "node_unreachable"])
        static let unclear = APIError(status: 409, message: "Writing is not allowed there", fields: ["code": "write_boundary", "delivered": "unknown"])
        static let offline = APIError(status: 503, message: "The assistant is restarting", fields: ["code": "assistant_offline"])
        static let session = Data(#"{"session":{"machine_id":"m","session_id":"new","title":"t","cwd":"/tmp/p","status":"idle","state":"idle"}}"#.utf8)
    }

    /// One start as the page makes it; the message it leaves when it failed.
    private func start(_ hub: Hub, op: UUID, resending: FailedStart.Message?, triesOn: Bool = false) async -> FailedStart.Message? {
        var mayHaveStarted = resending?.op == op && resending?.mayHaveStarted == true // as `AssistantView.start`
        do {
            // The first request is sent once but for `triesOn`: what a gap's own tries do is `AssistantStartTests`'.
            _ = try await AssistantStart.run(receipts: true, op: op, keepTrying: { (triesOn || resending != nil) && !hub.away },
                                             restartWait: { _ in }, gapWait: { _, _ in }, unclear: { mayHaveStarted = true }) { op in
                try await hub.fake.client.startConversation(prompt: "Plan a weekend trip.", opID: op)
            }
            return nil
        } catch {
            return FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: op,
                                       mayHaveStarted: FailedStart.mayHaveStarted(error, before: mayHaveStarted),
                                       reason: error.shown, at: .now, triedAgain: FailedStart.triedAgain(error, op: op, resending: resending))
        }
    }

    @Test(arguments: Fate.allCases, Moment.allCases) func resendOpensNoSecondConversation(fate: Fate, moment: Moment) async throws {
        let hub = Hub(fate)
        var failed = try #require(await start(hub, op: UUID(), resending: nil, triesOn: fate == .startedThenOffline))
        if moment == .relaunched { failed = try JSONDecoder().decode(FailedStart.Message.self, from: JSONEncoder().encode(failed)) }
        hub.asksFail = moment == .askFails
        hub.away = moment == .away
        hub.assistantOffline = moment == .assistantOffline
        let forGood = fate == .inDoubtForGood || fate == .computerDropped || fate == .computerUnclear
        var taps = 0, left: FailedStart.Message? = failed
        while let message = left, taps < 5 {
            taps += 1
            let again = await FailedStart.again(message, api: hub.fake.client, receipts: true)
            left = await start(hub, op: again.op, resending: message)
            hub.asksFail = false
            hub.away = false
            hub.assistantOffline = false
        }
        #expect(left == nil, "it never started")
        // Sent again after the old id was tried once more and the hub still could not say: the person's choice.
        #expect(hub.opened.count == (forGood ? 2 : 1), "opened \(hub.opened.count) of \(hub.posted.count) requests")
        #expect(taps == 1 + (forGood ? 1 : 0) + (moment == .away || moment == .assistantOffline ? 1 : 0), "\(taps) taps")
    }
}
