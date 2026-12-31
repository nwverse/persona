import Foundation
import Testing
@testable import Persona

/// Live Activity token/end reporting retry, backoff, and recovery (#7641).
@MainActor
struct LiveActivityReportTests {
    private struct SentReport: Equatable {
        var group: String
        var destination: String
        var activityID: String?
        var pushToken: String?
        var pushToStartToken: String?
        var ended: Bool?
    }

    private struct DecodedBody: Decodable {
        var activityID: String?
        var pushToken: String?
        var pushToStartToken: String?
        var ended: Bool?
        enum CodingKeys: String, CodingKey {
            case ended
            case activityID = "activity_id", pushToken = "push_token", pushToStartToken = "push_to_start_token"
        }
    }

    @MainActor
    private final class FakeReportSystem {
        var target: LiveActivityController.ReportTarget?
        var pushToStartToken: String?
        var runningActivity: LiveActivityController.RunningActivity?
        var refusing = false
        var now = Date(timeIntervalSince1970: 1_800_000_000)
        var sleep: @MainActor (Duration) async -> Bool = { _ in false }
        var onSend: (@MainActor (_ target: LiveActivityController.ReportTarget, _ body: DecodedBody) async throws -> Void)?

        private(set) var sent: [SentReport] = []
        private(set) var inFlight = 0
        private(set) var maxInFlight = 0
        var waits: [Duration] = []

        var system: LiveActivityController.ReportSystem {
            LiveActivityController.ReportSystem(
                target: { self.target },
                pushToStartToken: { self.pushToStartToken },
                runningActivity: { self.runningActivity },
                send: { target, body in
                    let data = try JSONEncoder().encode(body)
                    let decoded = try JSONDecoder().decode(DecodedBody.self, from: data)
                    self.inFlight += 1
                    self.maxInFlight = max(self.maxInFlight, self.inFlight)
                    defer { self.inFlight -= 1 }
                    self.sent.append(SentReport(
                        group: target.group,
                        destination: target.destination,
                        activityID: decoded.activityID,
                        pushToken: decoded.pushToken,
                        pushToStartToken: decoded.pushToStartToken,
                        ended: decoded.ended
                    ))
                    if let onSend = self.onSend {
                        try await onSend(target, decoded)
                        return
                    }
                    if self.refusing {
                        throw URLError(.notConnectedToInternet)
                    }
                },
                now: { self.now },
                sleep: { duration in
                    self.waits.append(duration)
                    return await self.sleep(duration)
                }
            )
        }
    }

    private func makeController(_ fake: FakeReportSystem) -> LiveActivityController {
        LiveActivityController(reportSystem: fake.system)
    }

    @Test func stagesReportsWithoutHubAPIAndFlushesOnPairingRecovery() async {
        let fake = FakeReportSystem()
        let controller = makeController(fake)

        // Before pairing or keychain unlock, target is nil: stage everything without sending or spinning timers.
        #expect(controller.reportPushToStartToken("start-1") == nil)
        #expect(controller.reportActivityEnded(activityID: "act-old") == nil)
        #expect(controller.reportActivityPushToken(activityID: "act-1", token: "tok-1") == nil)
        #expect(fake.sent.isEmpty)
        #expect(fake.waits.isEmpty)

        // Once the first group's hub becomes available, pairingRecovered flushes ended + coalesced active tokens.
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)
        await controller.pairingRecovered()?.value

        #expect(fake.sent == [
            SentReport(group: "g1", destination: "g1|https://hub-a.example", activityID: "act-old", ended: true),
            SentReport(group: "g1", destination: "g1|https://hub-a.example", activityID: "act-1", pushToken: "tok-1", pushToStartToken: "start-1"),
        ])

        // Already delivered: foreground and reconnect are idempotent no-ops.
        await controller.foreground()?.value
        await controller.reconnected(group: "g1")?.value
        #expect(fake.sent.count == 2)
    }

    @Test func failedReportRetriesWithExponentialBackoffWhileOpen() async {
        let fake = FakeReportSystem()
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)
        fake.refusing = true
        fake.sleep = { duration in
            fake.now += TimeInterval(duration.components.seconds)
            if fake.waits.count == 2 {
                fake.refusing = false
            }
            return fake.waits.count <= 3
        }

        let controller = makeController(fake)
        await controller.reportActivityPushToken(activityID: "act-1", token: "tok-1")?.value

        for _ in 0..<200 where fake.sent.count < 3 {
            await Task.yield()
        }

        #expect(fake.sent.count == 3)
        #expect(fake.waits == [
            .seconds(LiveActivityController.reportBackoff(1)),
            .seconds(LiveActivityController.reportBackoff(2)),
        ])
        #expect(LiveActivityController.reportBackoff(1) == 5)
        #expect(LiveActivityController.reportBackoff(2) == 10)
        #expect(LiveActivityController.reportBackoff(3) == 20)
        #expect(LiveActivityController.reportBackoff(20) == 300)
    }

    @Test func foregroundRespectsBackoffAndRetriesOnceDue() async {
        let fake = FakeReportSystem()
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)
        fake.refusing = true

        let controller = makeController(fake)
        await controller.reportActivityPushToken(activityID: "act-1", token: "tok-1")?.value
        #expect(fake.sent.count == 1)

        // Immediate return before backoff elapses does not hammer the hub.
        fake.now += 2
        await controller.foreground()?.value
        #expect(fake.sent.count == 1)

        // Once the first backoff elapses, foreground retries and doubles the wait on failure.
        fake.now += LiveActivityController.reportBackoff(1) - 2
        await controller.foreground()?.value
        #expect(fake.sent.count == 2)

        fake.now += LiveActivityController.reportBackoff(1)
        await controller.foreground()?.value
        #expect(fake.sent.count == 2)

        // After the second backoff elapses and the hub recovers, foreground delivers the token.
        fake.refusing = false
        fake.now += LiveActivityController.reportBackoff(2) - LiveActivityController.reportBackoff(1)
        await controller.foreground()?.value
        #expect(fake.sent.count == 3)
        #expect(fake.sent.last?.pushToken == "tok-1")
    }

    @Test func reconnectBypassesBackoffAndReportsLiveSnapshotTokens() async {
        let fake = FakeReportSystem()
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)
        fake.refusing = true

        let controller = makeController(fake)
        await controller.reportPushToStartToken("start-1")?.value
        #expect(fake.sent.count == 1)

        // A push-started activity appeared while suspended and was not yet delivered via stream callback.
        fake.runningActivity = .init(id: "act-push", pushToken: "tok-push")
        fake.refusing = false

        // Another group reconnecting does not trigger a report to g1.
        #expect(controller.reconnected(group: "g2") == nil)
        #expect(fake.sent.count == 1)

        // First group reconnecting clears backoff immediately and sends both tokens together.
        await controller.reconnected(group: "g1")?.value
        #expect(fake.sent.count == 2)
        #expect(fake.sent.last == SentReport(
            group: "g1",
            destination: "g1|https://hub-a.example",
            activityID: "act-push",
            pushToken: "tok-push",
            pushToStartToken: "start-1"
        ))

        // Already up to date on subsequent reconnect.
        await controller.reconnected(group: "g1")?.value
        #expect(fake.sent.count == 2)
    }

    @Test func undeliveredEndedStateFlushesOnReconnectAndSupersedesFailedToken() async {
        let fake = FakeReportSystem()
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)

        let controller = makeController(fake)
        await controller.reportActivityPushToken(activityID: "act-1", token: "tok-1")?.value
        #expect(fake.sent.count == 1)

        // Activity ends while offline: ended report fails and stays pending.
        fake.refusing = true
        await controller.reportActivityEnded(activityID: "act-1")?.value
        #expect(fake.sent.count == 2)
        #expect(fake.sent.last == SentReport(group: "g1", destination: "g1|https://hub-a.example", activityID: "act-1", ended: true))

        // Reconnect flushes the undelivered ended report.
        fake.refusing = false
        await controller.reconnected(group: "g1")?.value
        #expect(fake.sent.count == 3)
        #expect(fake.sent.last == SentReport(group: "g1", destination: "g1|https://hub-a.example", activityID: "act-1", ended: true))

        // Next activity starts while offline and ends before recovery: only `ended` goes out (no stale pushToken).
        fake.refusing = true
        await controller.reportActivityPushToken(activityID: "act-2", token: "tok-2")?.value
        await controller.reportActivityEnded(activityID: "act-2")?.value
        let beforeRecovery = fake.sent.count

        fake.refusing = false
        await controller.reconnected(group: "g1")?.value
        #expect(fake.sent.count == beforeRecovery + 1)
        #expect(fake.sent.last == SentReport(group: "g1", destination: "g1|https://hub-a.example", activityID: "act-2", ended: true))
    }

    @Test func concurrentTriggersAndMidFlightRotationStaySerialized() async throws {
        let fake = FakeReportSystem()
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)

        var firstSendContinuation: CheckedContinuation<Void, any Error>?
        var attempts = 0
        fake.onSend = { _, _ in
            attempts += 1
            if attempts == 1 {
                try await withCheckedThrowingContinuation { firstSendContinuation = $0 }
            }
        }

        let controller = makeController(fake)
        let firstTask = controller.reportActivityPushToken(activityID: "act-1", token: "tok-1")
        for _ in 0..<100 where firstSendContinuation == nil {
            await Task.yield()
        }
        try #require(firstSendContinuation != nil)

        // While the first POST is in flight, token rotates and multiple recovery triggers fire.
        _ = controller.reportActivityPushToken(activityID: "act-1", token: "tok-2")
        _ = controller.foreground()
        _ = controller.reconnected(group: "g1")
        #expect(fake.inFlight == 1)

        firstSendContinuation?.resume()
        await firstTask?.value

        #expect(fake.maxInFlight == 1)
        #expect(fake.sent == [
            SentReport(group: "g1", destination: "g1|https://hub-a.example", activityID: "act-1", pushToken: "tok-1"),
            SentReport(group: "g1", destination: "g1|https://hub-a.example", activityID: "act-1", pushToken: "tok-2"),
        ])
    }

    @Test func pushRegistrationRecoveryForceReReportsAfterHubRetirement() async {
        let fake = FakeReportSystem()
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)

        let controller = makeController(fake)
        await controller.reportPushToStartToken("start-1")?.value
        await controller.reportActivityPushToken(activityID: "act-1", token: "tok-1")?.value
        #expect(fake.sent.count == 2)

        // Non-forced registration notice does not duplicate already-delivered tokens.
        await controller.pushRegistrationRecovered(groups: ["g1"], force: false)?.value
        #expect(fake.sent.count == 2)

        // Forced recovery (e.g. after 409 retirement or missing-route re-registration) re-sends current tokens.
        await controller.pushRegistrationRecovered(groups: ["g1"], force: true)?.value
        #expect(fake.sent.count == 3)
        #expect(fake.sent.last == SentReport(
            group: "g1",
            destination: "g1|https://hub-a.example",
            activityID: "act-1",
            pushToken: "tok-1",
            pushToStartToken: "start-1"
        ))
    }

    @Test func forgetHubReportsAndHubSwitchKeepStartTokenAndDropOldEnded() async {
        let fake = FakeReportSystem()
        fake.target = .init(group: "g1", destination: "g1|https://hub-a.example", api: nil)

        let controller = makeController(fake)
        await controller.reportPushToStartToken("start-1")?.value
        await controller.reportActivityPushToken(activityID: "act-a", token: "tok-a")?.value
        fake.refusing = true
        await controller.reportActivityEnded(activityID: "act-a")?.value

        // Sign out / unpair clears hub-scoped delivery and old ended state, while keeping the device's push-to-start token.
        controller.forgetHubReports()
        fake.target = nil
        // Late `.ended` from `endAll()` during unpair must not leak to the next paired hub.
        #expect(controller.reportActivityEnded(activityID: "act-a") == nil)

        fake.target = .init(group: "g2", destination: "g2|https://hub-b.example", api: nil)
        fake.refusing = false

        let countBeforeNewHub = fake.sent.count
        await controller.pairingRecovered()?.value
        #expect(fake.sent.count == countBeforeNewHub + 1)
        #expect(fake.sent.last == SentReport(
            group: "g2",
            destination: "g2|https://hub-b.example",
            pushToStartToken: "start-1"
        ))
    }
}
