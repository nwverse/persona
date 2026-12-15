import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Unit tests for the Feishu meeting bot join view model (`LarkMeetingJoinModel`) and pure rules
/// (`LarkMeetingJoinRules`) against a stubbed HTTP layer (`FakeHub`) driven by the shared schema
/// fixtures in `spec/fixtures/lark-meeting-join/values.json`.
@MainActor struct LarkMeetingJoinTests {
    // MARK: Fixture loader

    private static let fixturesURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .appendingPathComponent("../../spec/fixtures/lark-meeting-join/values.json")

    private static let fixtureValues: [String: Data] = {
        let data = try! Data(contentsOf: fixturesURL)
        let root = try! JSONSerialization.jsonObject(with: data) as! [String: Any]
        let cases = root["cases"] as! [[String: Any]]
        var map: [String: Data] = [:]
        for item in cases {
            let name = item["name"] as! String
            let expected = item["expected"] as! [String: Any]
            let value = expected["value"]!
            map[name] = try! JSONSerialization.data(withJSONObject: value, options: [.sortedKeys, .withoutEscapingSlashes])
        }
        return map
    }()

    private func fixtureData(_ name: String) throws -> Data {
        try #require(Self.fixtureValues[name], "Missing fixture \(name)")
    }

    private func fixtureString(_ name: String) throws -> String {
        String(decoding: try fixtureData(name), as: UTF8.self)
    }

    private func apiError(status: Int, fixture name: String) throws -> APIError {
        let data = try fixtureData(name)
        let decoded = try JSONDecoder().decode(LarkMeetingJoinError.self, from: data)
        return APIError(status: status, message: decoded.error, fields: ["code": decoded.code.rawValue], rawBody: data)
    }

    /// In-memory persistence box for testing relaunch persistence without touching disk.
    private final class MemoryStore: @unchecked Sendable {
        var records: [String: Data] = [:]
        var savedObjects: [String: PersistedLarkMeetingJoin] = [:]

        func save(_ key: String, _ value: PersistedLarkMeetingJoin) {
            savedObjects[key] = value
            let encoder = JSONEncoder()
            encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
            records[key] = try? encoder.encode(value)
        }

        func load(_ key: String) -> PersistedLarkMeetingJoin? {
            guard let data = records[key] else { return nil }
            return try? JSONDecoder().decode(PersistedLarkMeetingJoin.self, from: data)
        }

        func remove(_ key: String) {
            records.removeValue(forKey: key)
            savedObjects.removeValue(forKey: key)
        }
    }

    /// Captures sleep durations requested by poll loops so tests verify exact cadences deterministically.
    private final class FakeClock: @unchecked Sendable {
        var now: Date
        var sleeps: [Duration] = []
        var onSleep: (@MainActor (Int, Duration) -> Void)?

        init(_ iso: String = "2026-12-15T08:15:00Z") {
            self.now = LarkMeetingJoinRules.parseISO8601(iso)!
        }

        @MainActor func sleep(_ duration: Duration) async throws {
            sleeps.append(duration)
            let secs = Double(duration.components.seconds) + Double(duration.components.attoseconds) / 1e18
            now = now.addingTimeInterval(secs)
            onSleep?(sleeps.count, duration)
            await Task.yield()
        }
    }

    private func makeModel(
        hub: FakeHub,
        features: @escaping () -> Set<String> = { [LarkMeetingJoinRules.feature] },
        scope: @escaping () -> String = { "hub-a" },
        store: MemoryStore = MemoryStore(),
        clock: FakeClock = FakeClock()
    ) -> LarkMeetingJoinModel {
        LarkMeetingJoinModel(deps: .init(
            api: { hub.client },
            hubFeatures: features,
            hubScope: scope,
            now: { clock.now },
            locale: { Locale(identifier: "en_US") },
            calendar: {
                var cal = Calendar(identifier: .gregorian)
                cal.timeZone = TimeZone(secondsFromGMT: 0)!
                return cal
            },
            loadPersisted: { key in store.load(key) },
            savePersisted: { key, value in store.save(key, value) },
            removePersisted: { key in store.remove(key) },
            sleep: { duration in try await clock.sleep(duration) }
        ))
    }

    // MARK: Capability gating

    @Test func capabilityGatingHidesEverythingWithoutFeatureAndOnRefusal() async throws {
        let hub = FakeHub()
        var features: Set<String> = []
        let model = makeModel(hub: hub, features: { features })

        #expect(!model.isOffered)
        await model.loadUpcoming()
        await model.join(meetingNo: "123456789")
        #expect(hub.requests.isEmpty, "No routes called without lark_meeting_join capability")

        features = [LarkMeetingJoinRules.feature]
        model.syncHubState()
        #expect(model.isOffered)

        // 409 lark_meeting_join_off hides the option immediately.
        let offErr = try apiError(status: 409, fixture: "error_off")
        hub.on("GET", "/api/v1/meetings/lark/upcoming") { _ in throw offErr }
        await model.loadUpcoming()
        #expect(!model.isOffered)
        #expect(model.hiddenByRefusal)

        // Switching to another hub clears the refusal state.
        var scope = "hub-a"
        let scopedModel = makeModel(hub: hub, features: { [LarkMeetingJoinRules.feature] }, scope: { scope })
        scopedModel.syncHubState()
        hub.on("GET", "/api/v1/meetings/lark/upcoming") { _ in
            throw APIError(status: 403, message: "Forbidden", fields: ["code": "forbidden"],
                           rawBody: Data(#"{"error":"Forbidden","code":"forbidden"}"#.utf8))
        }
        await scopedModel.loadUpcoming()
        #expect(!scopedModel.isOffered)
        scope = "hub-b"
        scopedModel.syncHubState()
        #expect(scopedModel.isOffered)
    }

    // MARK: Input normalization & password rules

    @Test func meetingNumberAndLinkParsingFollowsProtocol() {
        #expect(LarkMeetingJoinRules.extractDigits(from: "123456789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "123 456 789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "123-456-789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://vc.feishu.cn/j/123456789") == "123456789")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://vc.larksuite.com/j/987654321?from=copy") == "987654321")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://meetings.larkoffice.com/j/111222333/") == "111222333")
        #expect(LarkMeetingJoinRules.extractDigits(from: "https://example.com/j/123456789") == nil)
        #expect(LarkMeetingJoinRules.extractDigits(from: "12345678") == nil)
        #expect(LarkMeetingJoinRules.extractDigits(from: "1234567890") == nil)
        #expect(LarkMeetingJoinRules.extractDigits(from: "abc123456789") == nil)
        #expect(LarkMeetingJoinRules.clampPassword(String(repeating: "a", count: 80)).count == 64)
        #expect(LarkMeetingJoinRules.safeExternalURL("https://accounts.example.com/oauth") != nil)
        #expect(LarkMeetingJoinRules.safeExternalURL("javascript:alert(1)") == nil)
        #expect(LarkMeetingJoinRules.safeExternalURL("http://accounts.example.com/oauth") == nil)
    }

    // MARK: Upcoming calendar, needs_grant, and grant_pending with grant_link

    @Test func upcomingReadyLoadsEventsWithOrganizerAndPrivateFlag() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming"))
        let model = makeModel(hub: hub)
        await model.loadUpcoming()

        guard case .ready(let rows) = model.calendarState else {
            Issue.record("Expected ready calendar state, got \(model.calendarState)")
            return
        }
        #expect(rows.count == 2)
        #expect(rows[0].displayTitle == "Weekly sync")
        #expect(rows[0].event.inProgress)
        #expect(!rows[0].event.private)
        #expect(rows[0].organizerLabel == "Alex Doe")
        #expect(!rows[0].startClock.isEmpty && !rows[0].endClock.isEmpty)

        #expect(rows[1].displayTitle == "Planning")
        #expect(!rows[1].event.inProgress)
        #expect(rows[1].event.private)
        #expect(rows[1].organizerLabel == nil)
    }

    @Test func needsGrantPostsCalendarGrantOnceAndPollsUntilReady() async throws {
        let hub = FakeHub()
        let clock = FakeClock()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant", json: try fixtureString("calendar_grant"))
        let model = makeModel(hub: hub, clock: clock)

        await model.loadUpcoming()
        guard case .needsGrant(let pending, let link, false, false) = model.calendarState else {
            Issue.record("Expected needsGrant, got \(model.calendarState)")
            return
        }
        #expect(!pending && link == nil)
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").isEmpty)

        // Owner taps Allow -> POST calendar-grant -> grant_link ready for tap.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").count == 1)
        guard case .needsGrant(true, let grantURL, false, false) = model.calendarState else {
            Issue.record("Expected grant_pending after Allow, got \(model.calendarState)")
            return
        }
        #expect(grantURL?.absoluteString == "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH")

        // Calling requestCalendarGrant again while pending MUST NOT POST again.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").count == 1)

        // While authorization is open, GET upcoming reports grant_pending + grant_link until approved.
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_grant_pending"))
        let readyJSON = try fixtureString("upcoming")
        clock.onSleep = { count, _ in
            if count == 2 {
                hub.on("GET", "/api/v1/meetings/lark/upcoming", json: readyJSON)
            }
        }
        await model.pollUpcomingWhileGrantPending()
        #expect(clock.sleeps == [.seconds(5), .seconds(5)])
        if case .ready(let rows) = model.calendarState {
            #expect(rows.count == 2)
        } else {
            Issue.record("Expected calendar ready after grant completed, got \(model.calendarState)")
        }
    }

    @Test func expiredGrantPendingReturnsToNeedsGrantAllowState() async throws {
        let hub = FakeHub()
        let clock = FakeClock()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_grant_pending"))
        let model = makeModel(hub: hub, clock: clock)
        await model.loadUpcoming()
        #expect(model.isGrantPending)

        // When the open authorization expires, upcoming returns needs_grant without grant_pending.
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        await model.pollUpcomingWhileGrantPending()
        #expect(clock.sleeps == [.seconds(5)])
        #expect(!model.isGrantPending)
        guard case .needsGrant(false, nil, false, false) = model.calendarState else {
            Issue.record("Expected Allow state after grant expiry, got \(model.calendarState)")
            return
        }
    }

    @Test func grantPendingFromUpcomingUsesGrantLinkDirectlyAndNeverPostsCalendarGrant() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_grant_pending"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant", json: try fixtureString("calendar_grant"))
        let model = makeModel(hub: hub)

        await model.loadUpcoming()
        guard case .needsGrant(true, let link, false, false) = model.calendarState else {
            Issue.record("Expected grant_pending with grant_link, got \(model.calendarState)")
            return
        }
        #expect(link?.absoluteString == "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH")

        // Even if invoked again, never POSTs calendar-grant while grant_pending is true.
        await model.requestCalendarGrant()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/calendar-grant").isEmpty)
    }

    @Test func calendarGrantUnavailableFallsBackToNumberEntry() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/meetings/lark/upcoming", json: try fixtureString("upcoming_needs_grant"))
        hub.on("POST", "/api/v1/meetings/lark/calendar-grant") { _ in
            let body = Data(#"{"error":"Not available here.","code":"lark_calendar_grant_unavailable"}"#.utf8)
            throw APIError(status: 503, message: "Not available here.", fields: ["code": "lark_calendar_grant_unavailable"], rawBody: body)
        }
        let model = makeModel(hub: hub)
        await model.loadUpcoming()
        await model.requestCalendarGrant()
        #expect(model.calendarState == .unavailable)
    }

    // MARK: State mapping from retryable and action (never reason)

    @Test func failureAffordancesComeStrictlyFromRetryableAndAction() async throws {
        let hub = FakeHub()
        let model = makeModel(hub: hub)

        // 1. failed_password -> retryable=true, action=password; retrying requires password and sends it.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_password"))
        await model.join(meetingNo: "https://vc.feishu.cn/j/123456789")
        guard case .failed(let pwMsg, true, .password, false, nil, false) = model.status?.phase else {
            Issue.record("Expected failed_password state, got \(String(describing: model.status))")
            return
        }
        #expect(pwMsg == "This meeting needs a password.")
        // Empty password does not retry.
        await model.retryFailed(password: "   ")
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").count == 1)

        // Supplying password retries and succeeds.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("joined"))
        await model.retryFailed(password: "2468")
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").count == 2)
        let secondReqBody = try #require(hub.sent("POST", "/api/v1/meetings/lark/join").last?.body)
        let decodedReq = try JSONDecoder().decode(LarkMeetingJoinRequest.self, from: secondReqBody)
        #expect(decodedReq.meetingNo == "https://vc.feishu.cn/j/123456789")
        #expect(decodedReq.password == "2468")
        guard case .joined(let rid) = model.status?.phase else {
            Issue.record("Expected joined after password retry, got \(String(describing: model.status))")
            return
        }
        #expect(rid.rawValue == "5f0c6d3e-7a91-5b2e-8c44-1f2e3d4c5b6a")
        #expect(model.status?.shouldAutoOpen == true)

        // 2. failed_no_permission -> retryable=true, action=enable_permissions; configure handles apply_url & console_url.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_no_permission"))
        await model.join(meetingNo: "123456789")
        guard case .failed(_, true, .enablePermissions, false, nil, false) = model.status?.phase else {
            Issue.record("Expected failed_no_permission state, got \(String(describing: model.status))")
            return
        }
        hub.on("POST", "/api/v1/bots/feishu/meetings/configure",
               json: #"{"ok":false,"reason":"Admin review needed.","apply_url":"https://open.example.com/apply","console_url":"https://open.example.com/console"}"#)
        await model.enableMeetingPermissions()
        guard case .failed(_, true, .enablePermissions, false, let followUp?, false) = model.status?.phase else {
            Issue.record("Expected apply_url follow-up, got \(String(describing: model.status))")
            return
        }
        #expect(followUp.isApplyLink)
        #expect(followUp.url?.absoluteString == "https://open.example.com/apply")
        #expect(followUp.reason == "Admin review needed.")

        // Fallback to console_url when apply_url is absent.
        hub.on("POST", "/api/v1/bots/feishu/meetings/configure",
               json: #"{"ok":false,"reason":"Open the developer console.","console_url":"https://open.example.com/console"}"#)
        await model.enableMeetingPermissions()
        guard case .failed(_, true, .enablePermissions, false, let consoleFollowUp?, false) = model.status?.phase else {
            Issue.record("Expected console_url follow-up, got \(String(describing: model.status))")
            return
        }
        #expect(!consoleFollowUp.isApplyLink)
        #expect(consoleFollowUp.url?.absoluteString == "https://open.example.com/console")

        // Configure ok=true marks permissionsEnabled.
        hub.on("POST", "/api/v1/bots/feishu/meetings/configure", json: #"{"ok":true,"configured":true,"published":true}"#)
        await model.enableMeetingPermissions()
        guard case .failed(_, true, .enablePermissions, false, nil, true) = model.status?.phase else {
            Issue.record("Expected permissionsEnabled=true, got \(String(describing: model.status))")
            return
        }

        // 3. failed_not_found -> retryable=false, action=none; retryFailed is a no-op.
        let callsBeforeNotFound = hub.sent("POST", "/api/v1/meetings/lark/join").count
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_not_found"))
        await model.join(meetingNo: "123456789")
        guard case .failed(_, false, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected non-retryable failed_not_found, got \(String(describing: model.status))")
            return
        }
        await model.retryFailed()
        #expect(hub.sent("POST", "/api/v1/meetings/lark/join").count == callsBeforeNotFound + 1)

        // 4. failed_agents_not_allowed -> retryable=true, action=none.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("failed_agents_not_allowed"))
        await model.join(meetingNo: "123456789")
        guard case .failed(_, true, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected retryable failed_agents_not_allowed, got \(String(describing: model.status))")
            return
        }

        // 5. Client never derives affordances from `reason`: even mismatched reason follows hub's retryable & action.
        hub.on("POST", "/api/v1/meetings/lark/join",
               json: #"{"state":"failed","reason":"password_required","message":"No retry.","retryable":false,"action":"none"}"#)
        await model.join(meetingNo: "123456789")
        guard case .failed(_, false, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Client must obey retryable/action, not reason")
            return
        }
    }

    // MARK: Persistence without password & relaunch restoration

    @Test func waitingJoinPersistsExactProtocolFieldsWithoutPasswordAndRestoresOnRelaunch() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        let clock = FakeClock()
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        let model = makeModel(hub: hub, store: store, clock: clock)

        let eventID = LarkCalendarEventID("a1b2c3d4-0000-4000-8000-000000000001_1765785600")
        await model.join(meetingNo: "123456789", eventID: eventID, title: "Weekly sync", isPrivate: true, password: "secret-pass-99")

        // Verify exact persisted JSON keys and that the password is NEVER stored.
        let cacheKey = LarkMeetingJoinRules.cacheKey(for: "hub-a")
        let rawBytes = try #require(store.records[cacheKey])
        let rawText = String(decoding: rawBytes, as: UTF8.self)
        #expect(!rawText.contains("secret-pass-99"), "Password must never be persisted")
        #expect(!rawText.contains("password"), "No password key in persisted payload")
        let dict = try #require(try JSONSerialization.jsonObject(with: rawBytes) as? [String: Any])
        #expect(Set(dict.keys) == ["recording_id", "name", "give_up_at", "meeting_no", "event_id"])
        #expect(dict["recording_id"] as? String == "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10")
        #expect(dict["name"] as? String == "Weekly sync")
        #expect(dict["give_up_at"] as? String == "2026-12-15T03:00:00Z")
        #expect(dict["meeting_no"] as? String == "123456789")
        #expect(dict["event_id"] as? String == eventID.rawValue)

        // Private event title is never handed to local device recording (which shows on Lock Screen Live Activity).
        #expect(model.status?.localFallbackTitle == "")

        // Simulate app relaunch: fresh model restores persisted waiting join and immediately polls status.
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)", json: try fixtureString("failed_agents_not_allowed"))
        let relaunched = makeModel(hub: hub, store: store, clock: clock)
        await relaunched.restoreIfNeeded()

        #expect(hub.sent("GET", "/api/v1/meetings/lark/join/\(joinID)").count == 1)
        #expect(store.records[cacheKey] == nil, "Cleared once status is no longer waiting")
        guard case .failed(_, true, .none, false, nil, false) = relaunched.status?.phase else {
            Issue.record("Expected retryable failure after restore poll, got \(String(describing: relaunched.status))")
            return
        }
        // Restored status keeps meeting_no + event_id for Try again (and keeps localFallbackTitle empty).
        #expect(relaunched.status?.localFallbackTitle == "")
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("joined"))
        await relaunched.retryFailed()
        let retryBody = try #require(hub.sent("POST", "/api/v1/meetings/lark/join").last?.body)
        let retryReq = try JSONDecoder().decode(LarkMeetingJoinRequest.self, from: retryBody)
        #expect(retryReq.meetingNo == "123456789")
        #expect(retryReq.eventId == eventID)
        #expect(retryReq.password == nil)
    }

    // MARK: Polling cadence, cancel, and lost-state rule (404 -> GET /api/v1/kb/recordings/{id})

    @Test func waitingPollCadenceAndCancelViaRecordingStop() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        let clock = FakeClock()
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)", json: try fixtureString("waiting"))
        let model = makeModel(hub: hub, store: store, clock: clock)

        await model.join(meetingNo: "123456789", title: "Weekly sync")
        #expect(model.isWaiting)

        let joinedJSON = try fixtureString("joined")
        clock.onSleep = { count, _ in
            if count == 2 {
                hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)", json: joinedJSON)
            }
        }
        await model.runWaitingPollLoop(pollImmediately: true)
        #expect(clock.sleeps == [.seconds(15), .seconds(15)])
        #expect(hub.sent("GET", "/api/v1/meetings/lark/join/\(joinID)").count == 3)
        guard case .joined(let finalID) = model.status?.phase else {
            Issue.record("Expected joined after poll transition, got \(String(describing: model.status))")
            return
        }
        #expect(finalID.rawValue == "5f0c6d3e-7a91-5b2e-8c44-1f2e3d4c5b6a")
        #expect(store.records.isEmpty)

        // Cancel a waiting join through POST /api/v1/recordings/{id}/stop.
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        hub.on("POST", "/api/v1/recordings/\(joinID)/stop", json: #"{"state":"ended"}"#)
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        #expect(model.isWaiting)
        await model.cancelWaiting()
        #expect(hub.sent("POST", "/api/v1/recordings/\(joinID)/stop").count == 1)
        #expect(model.status == nil)
        #expect(store.records.isEmpty)
    }

    @Test func lostStateOn404OpensRecordingOn200AndDropsCardOn404() async throws {
        let hub = FakeHub()
        let store = MemoryStore()
        let joinID = "0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10"
        hub.on("POST", "/api/v1/meetings/lark/join", json: try fixtureString("waiting"))
        let notFoundErr = APIError(
            status: 404,
            message: "Join not found.",
            fields: ["code": "join_not_found"],
            rawBody: Data(#"{"error":"Join not found.","code":"join_not_found"}"#.utf8)
        )
        hub.on("GET", "/api/v1/meetings/lark/join/\(joinID)") { _ in throw notFoundErr }

        // Case 1: GET /api/v1/kb/recordings/{id} returns 200 -> bot joined, open recording.
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)", json: #"{"detail":{"id":"\#(joinID)"}}"#)
        let model = makeModel(hub: hub, store: store)
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.pollJoinStatus()
        #expect(hub.sent("GET", "/api/v1/kb/recordings/\(joinID)").count == 1)
        guard case .joined(let rid) = model.status?.phase else {
            Issue.record("Expected joined on lost-state 200, got \(String(describing: model.status))")
            return
        }
        #expect(rid.rawValue == joinID)
        #expect(model.status?.shouldAutoOpen == true)
        #expect(store.records.isEmpty)
        let opened = model.consumeAutoOpen()
        #expect(opened?.id == joinID && opened?.name == "Weekly sync")
        #expect(model.consumeAutoOpen() == nil)

        // Case 2: GET /api/v1/kb/recordings/{id} returns 404 -> bot never got in, drop card.
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)") { _ in throw APIError(status: 404, message: "not found") }
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.pollJoinStatus()
        #expect(model.status == nil)
        #expect(store.records.isEmpty)

        // Case 3: GET /api/v1/kb/recordings/{id} returns 503 -> transient error keeps waiting card.
        hub.on("GET", "/api/v1/kb/recordings/\(joinID)") { _ in throw APIError(status: 503, message: "offline") }
        await model.join(meetingNo: "123456789", title: "Weekly sync")
        await model.pollJoinStatus()
        #expect(model.isWaiting)
    }

    @Test func invalidMeetingNoRefusalIsNonRetryable() async throws {
        let hub = FakeHub()
        let err = try apiError(status: 400, fixture: "error_invalid_number")
        hub.on("POST", "/api/v1/meetings/lark/join") { _ in throw err }
        let model = makeModel(hub: hub)

        await model.join(meetingNo: "123456789")
        guard case .failed(let msg, false, .none, false, nil, false) = model.status?.phase else {
            Issue.record("Expected non-retryable failed card for invalid_meeting_no, got \(String(describing: model.status))")
            return
        }
        #expect(msg == "Enter the 9-digit meeting number, or paste the meeting link.")
        #expect(model.isOffered)
    }
}
