import XCTest

/// The voice avatar's video on the call screen (#29298, docs/apple/calls.md "The avatar's video"), against
/// scripts/mock/mock_hub.py with MOCK_VOICE=1, whose voice extension has a made-up talking face when asked
/// (`/mock/voice2?avatar=on`: a teal face between replies, an orange one while it speaks, scripts/mock/avatar):
///   MOCK_VOICE=1 PORT=<port> python3 scripts/mock/mock_hub.py
///   TEST_RUNNER_PERSONA_VOICE_HUB=http://127.0.0.1:<port>
///   TEST_RUNNER_PERSONA_SHOTS=<dir>     screenshots and avatar-flow.json, for the PR
/// A real call on the Simulator's stand-in for the system's calls, as `CallScreenTests`' real path (the Simulator
/// records through the Mac's microphone). What shows is read off the screen's pixels where the avatar is: the face's
/// colours are the mock's, the assistant's own picture has neither.
final class CallAvatarVideoTests: XCTestCase {
    private static let main = ["-app.tab", "assistant", "-tab", "assistant", "-openAssistant", "server/b2e4d6f8-0000-4000-8000-000000000001"]

    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    override func tearDownWithError() throws {
        if let hub = try? hub { _ = try? get(hub, "/mock/voice2?avatar=off&avatar_video=on&avatar_reply=off&avatar_answer=200") }
    }

    private var hub: String {
        get throws {
            guard let hub = ProcessInfo.processInfo.environment["PERSONA_VOICE_HUB"] else {
                throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_VOICE=1 (PERSONA_VOICE_HUB)")
            }
            return hub
        }
    }

    @discardableResult private func get(_ hub: String, _ path: String) throws -> [String: Any] {
        let data = try Data(contentsOf: URL(string: hub + path)!)
        return try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private func launch(largest: Bool = false) throws -> XCUIApplication {
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + (try hub).addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-AppleLanguages", "(zh-Hans)", "-UIPreferredContentSizeCategoryName",
                               largest ? "UICTContentSizeCategoryAccessibilityXXXL" : "UICTContentSizeCategoryL"] + Self.main
        app.launchPinned()
        let board = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        for label in ["允许", "Allow"] where board.buttons[label].waitForExistence(timeout: 2) { // i18n-ignore: the system's own button
            board.buttons[label].tap()
        }
        return app
    }

    @MainActor private func shot(_ name: String, _ app: XCUIApplication) {
        let image = app.screenshot()
        let attachment = XCTAttachment(screenshot: image)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        try? image.pngRepresentation.write(to: URL(fileURLWithPath: dir + "/\(name).png"))
    }

    private func element(_ app: XCUIApplication, _ id: String) -> XCUIElement {
        app.descendants(matching: .any)[id].firstMatch
    }

    /// A call to the main conversation from its phone icon, on the call screen and connected.
    @MainActor private func call(_ app: XCUIApplication) {
        let icon = element(app, "shell-composer-voice")
        XCTAssertTrue(icon.waitForExistence(timeout: 90), "no phone icon:\n\(app.debugDescription)")
        sleep(2)
        icon.tap()
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        let allow = springboard.buttons.matching(NSPredicate(format: "label IN %@", ["Allow", "允许"])).firstMatch // i18n-ignore: the system's own button
        if allow.waitForExistence(timeout: 5) { allow.tap() }
        XCTAssertTrue(element(app, "call-screen").waitForExistence(timeout: 15), "no call screen\n\(app.debugDescription)")
        titleFrame = .zero
        XCTAssertTrue(element(app, "call-duration").waitForExistence(timeout: 30),
                      "the call never connected (the Simulator must be allowed to record, docs/operations/testing.md)\n\(app.debugDescription)")
    }

    /// What the avatar's place shows: the mock's idle face (teal), its speaking face (orange), or neither (the assistant's
    /// own picture). Read off the pixels in a box above the name, where the avatar is.
    enum Face: String {
        case idle, speaking, own
    }

    /// The name's frame, read once a call is up: every query takes a snapshot of the app's accessibility tree on its main
    /// thread, which would hold up the very pictures being looked at.
    private var titleFrame = CGRect.zero
    private var screenWidth: CGFloat = 0

    @MainActor private func face(_ app: XCUIApplication) -> Face {
        if titleFrame.width == 0 {
            titleFrame = element(app, "call-title").frame
            screenWidth = app.frame.width
        }
        let title = titleFrame
        let image = XCUIScreen.main.screenshot().image
        guard let cg = image.cgImage, title.width > 0, screenWidth > 0 else { return .own }
        let scale = CGFloat(cg.width) / screenWidth
        let box = CGRect(x: title.midX - 30, y: max(0, title.minY - 130), width: 60, height: 100)
        let crop = CGRect(x: box.minX * scale, y: box.minY * scale, width: box.width * scale, height: box.height * scale).integral
        guard let part = cg.cropping(to: crop) else { return .own }
        let w = part.width, h = part.height
        var pixels = [UInt8](repeating: 0, count: w * h * 4)
        let ctx = CGContext(data: &pixels, width: w, height: h, bitsPerComponent: 8, bytesPerRow: w * 4,
                            space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)
        ctx?.draw(part, in: CGRect(x: 0, y: 0, width: w, height: h))
        var teal = 0, orange = 0
        for i in stride(from: 0, to: pixels.count, by: 4) {
            let r = Int(pixels[i]), g = Int(pixels[i + 1]), b = Int(pixels[i + 2])
            if r < 60, (120...185).contains(g), (125...195).contains(b) { teal += 1 }
            if r > 200, (80...160).contains(g), b < 70 { orange += 1 }
        }
        // The mock's faces fill the avatar's circle with their colour; the assistant's own picture has at most a dot of it.
        let enough = w * h / 4
        if orange > enough, orange > teal { return .speaking }
        if teal > enough { return .idle }
        return .own
    }

    /// Waits up to `timeout` for the avatar's place to show `want`.
    @MainActor private func wait(for want: Face, _ app: XCUIApplication, timeout: TimeInterval = 15) -> Bool {
        let deadline = Date.now.addingTimeInterval(timeout)
        while Date.now < deadline {
            if face(app) == want { return true }
            Thread.sleep(forTimeInterval: 0.25)
        }
        shot("avatar-no-\(want.rawValue)-face", app)
        return false
    }

    /// The avatar on a call: negotiated (Show Avatar on the call screen, on), its idle face as it comes, its speaking face
    /// while the voice speaks, its last idle face at once after Interrupt Voice and nothing of the cut reply (the mock
    /// sends its pictures on until 300 ms after the avatar's answer to the clear), the assistant's own picture when the pictures stop and again with Show Avatar off, and the video
    /// asked for only while the call screen shows (minimised: `avatar_view` off).
    @MainActor func testTheAvatarsVideoOnACall() throws {
        let hub = try hub
        try get(hub, "/mock/voice2?avatar=on&avatar_video=on&avatar_reply=off")
        let app = try launch()
        call(app)
        let start = try XCTUnwrap((try get(hub, "/mock/voice2")["starts"] as? [[String: Any]])?.last)
        XCTAssertEqual(start["avatar"] as? [String: [String]], ["video": ["h264"], "audio": ["opus"]])
        let toggle = element(app, "call-avatar-switch")
        XCTAssertTrue(toggle.waitForExistence(timeout: 10), "no Show Avatar\n\(app.debugDescription)")
        XCTAssertTrue(toggle.isSelected, "Show Avatar is on by default")
        XCTAssertTrue(wait(for: .idle, app), "no idle face")
        shot("avatar-idle", app)

        try get(hub, "/mock/voice2?avatar_reply=on")
        XCTAssertTrue(wait(for: .speaking, app, timeout: 8), "no speaking face")
        shot("avatar-speaking", app)
        // Interrupt Voice: the avatar is a button while the voice speaks. The avatar answers the clear 1.5 s later, and
        // its cut reply's pictures come until 300 ms after that (5.13): hidden, while its last idle picture shows.
        try get(hub, "/mock/voice2?avatar_answer=1500")
        element(app, "call-avatar").tap()
        let cut = Date.now
        var after: [String] = []
        while Date.now.timeIntervalSince(cut) < 2 {
            let seen = face(app)
            after.append(seen.rawValue)
            if Date.now.timeIntervalSince(cut) > 0.6 {
                XCTAssertEqual(seen, .idle, "not the idle face \(Int(Date.now.timeIntervalSince(cut) * 1000)) ms after the clear, its cut reply's pictures still coming: \(after)")
            }
            Thread.sleep(forTimeInterval: 0.1)
        }
        try get(hub, "/mock/voice2?avatar_answer=200")
        XCTAssertTrue(wait(for: .idle, app, timeout: 5), "the idle face did not come back after the clear")
        shot("avatar-after-clear", app)
        var log = try get(hub, "/mock/voice2")
        XCTAssertFalse((log["avatar_clears"] as? [Int] ?? []).isEmpty, "no clear")
        XCTAssertGreaterThanOrEqual((log["avatar_sent"] as? [String: Int])?["stale"] ?? 0, 1, "no late pictures to drop")

        // The pictures stop: the assistant's own picture after a second; back, the face again.
        try get(hub, "/mock/voice2?avatar_video=stop")
        XCTAssertTrue(wait(for: .own, app, timeout: 5), "the video did not give way when its pictures stopped")
        shot("avatar-stalled", app)
        try get(hub, "/mock/voice2?avatar_video=on")
        XCTAssertTrue(wait(for: .idle, app), "the face did not come back")

        // Show Avatar off: the assistant's own picture, and the hub is told nobody views it.
        toggle.tap()
        XCTAssertTrue(wait(for: .own, app, timeout: 5), "the video stayed with Show Avatar off")
        XCTAssertFalse(toggle.isSelected)
        shot("avatar-switch-off", app)
        log = try get(hub, "/mock/voice2")
        XCTAssertEqual((log["avatar_views"] as? [Bool])?.last, false)
        toggle.tap()
        XCTAssertTrue(wait(for: .idle, app), "the face did not come back with Show Avatar on")

        // Minimised: nobody sees it, the hub stops the video; back, it comes again.
        app.buttons["call-minimise"].tap()
        XCTAssertTrue(app.buttons["call-return-bar"].waitForExistence(timeout: 10), "no bar back to the call")
        sleep(1)
        log = try get(hub, "/mock/voice2")
        XCTAssertEqual((log["avatar_views"] as? [Bool])?.last, false, "the video was still asked for while minimised")
        let sockets = log["avatar_sockets"] as? Int ?? 0
        app.buttons["call-return-bar"].tap()
        XCTAssertTrue(wait(for: .idle, app), "the face did not come back on the call screen")
        log = try get(hub, "/mock/voice2")
        XCTAssertEqual((log["avatar_views"] as? [Bool])?.last, true)
        XCTAssertGreaterThan(log["avatar_sockets"] as? Int ?? 0, sockets, "a new video socket on the way back")
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            let record: [String: Any] = ["after_clear": after, "views": log["avatar_views"] ?? [], "sockets": log["avatar_sockets"] ?? 0,
                                         "sent": log["avatar_sent"] ?? [:], "clears": log["avatar_clears"] ?? []]
            let data = try JSONSerialization.data(withJSONObject: record, options: [.prettyPrinted, .sortedKeys])
            try data.write(to: URL(fileURLWithPath: dir + "/avatar-flow.json"))
        }
        app.buttons["call-end"].tap()
        XCTAssertTrue(element(app, "call-screen").waitForNonExistence(timeout: 15), "the ended call stayed")
        app.terminate()
    }

    /// The assistant's own picture stands in whenever the avatar does not speak (5.13): a reply the avatar did not answer
    /// in time comes as the extension's PCM, with the avatar still live (also one whose start came first, going on as PCM
    /// inside that reply); a packet lost on its way ends a run and the
    /// pictures come back from the next keyframe; the avatar leaving the room turns it off (lost). A session that failed
    /// before `ready` (off, create_failed) shows Show Avatar and the assistant's own picture.
    @MainActor func testTheAssistantsOwnPictureStandsIn() throws {
        let hub = try hub
        try get(hub, "/mock/voice2?avatar=on&avatar_video=on&avatar_reply=off")
        let app = try launch()
        call(app)
        XCTAssertTrue(wait(for: .idle, app), "no idle face")
        try get(hub, "/mock/voice2?avatar_reply=pcm")
        XCTAssertTrue(wait(for: .own, app, timeout: 5), "the video stayed while a reply came as PCM")
        shot("avatar-pcm-reply", app)
        XCTAssertGreaterThan((try get(hub, "/mock/voice2")["avatar_sent"] as? [String: Int])?["pcm"] ?? 0, 0)
        try get(hub, "/mock/voice2?avatar_reply=off")
        XCTAssertTrue(wait(for: .idle, app, timeout: 10), "the video did not come back after the PCM reply")
        // A reply whose start came and whose avatar audio does not: 1.5 s on it goes on as PCM inside that same reply.
        try get(hub, "/mock/voice2?avatar_reply=late")
        XCTAssertTrue(wait(for: .own, app, timeout: 6), "the video stayed while the late reply came as PCM")
        try get(hub, "/mock/voice2?avatar_reply=off")
        XCTAssertTrue(wait(for: .idle, app, timeout: 10), "the video did not come back after the late reply")
        try get(hub, "/mock/voice2?avatar_loss=1")
        XCTAssertTrue(wait(for: .idle, app, timeout: 5), "the pictures did not come back from the next keyframe")
        try get(hub, "/mock/voice2?avatar_state=lost")
        XCTAssertTrue(wait(for: .own, app, timeout: 5), "the video stayed with the avatar gone")
        shot("avatar-lost", app)
        app.buttons["call-end"].tap()
        XCTAssertTrue(element(app, "call-screen").waitForNonExistence(timeout: 15), "the ended call stayed")
        app.terminate()

        try get(hub, "/mock/voice2?avatar=failed")
        let again = try launch()
        call(again)
        XCTAssertTrue(element(again, "call-avatar-switch").waitForExistence(timeout: 10), "no Show Avatar with the avatar negotiated")
        sleep(2)
        XCTAssertEqual(face(again), .own)
        let log = try get(hub, "/mock/voice2")
        XCTAssertEqual((log["starts"] as? [[String: Any]])?.last?["avatar"] as? [String: [String]], ["video": ["h264"], "audio": ["opus"]])
        again.buttons["call-end"].tap()
        XCTAssertTrue(element(again, "call-screen").waitForNonExistence(timeout: 15), "the ended call stayed")
        again.terminate()
    }

    /// At the largest text size the avatar's video keeps its place and Show Avatar its round button beside Minimize.
    @MainActor func testTheAvatarAtTheLargestTextSize() throws {
        let hub = try hub
        try get(hub, "/mock/voice2?avatar=on&avatar_video=on&avatar_reply=off")
        let app = try launch(largest: true)
        call(app)
        let toggle = element(app, "call-avatar-switch")
        XCTAssertTrue(toggle.waitForExistence(timeout: 10) && toggle.isHittable, "no Show Avatar\n\(app.debugDescription)")
        XCTAssertGreaterThanOrEqual(toggle.frame.width, 44)
        XCTAssertTrue(wait(for: .idle, app), "no idle face at the largest text size")
        shot("avatar-ax", app)
        app.buttons["call-end"].tap()
        XCTAssertTrue(element(app, "call-screen").waitForNonExistence(timeout: 15), "the ended call stayed")
        app.terminate()
    }

    /// An extension without an avatar (an older hub): the start still offers it, nothing new happens: no Show Avatar, the
    /// assistant's own picture, no video asked for, and the voice's audio goes as before.
    @MainActor func testAnOlderHubIsUnchanged() throws {
        let hub = try hub
        try get(hub, "/mock/voice2?avatar=off")
        let before = try get(hub, "/mock/voice2")
        let app = try launch()
        call(app)
        sleep(3)
        XCTAssertFalse(element(app, "call-avatar-switch").exists, "Show Avatar without an avatar")
        XCTAssertEqual(face(app), .own)
        shot("avatar-older-hub", app)
        let log = try get(hub, "/mock/voice2")
        XCTAssertEqual((log["avatar_views"] as? [Bool])?.count, (before["avatar_views"] as? [Bool])?.count, "avatar_view sent to an older hub")
        XCTAssertEqual(log["avatar_sockets"] as? Int, before["avatar_sockets"] as? Int, "a video socket to an older hub")
        XCTAssertGreaterThan(log["audio"] as? Int ?? 0, before["audio"] as? Int ?? 0, "no audio up")
        app.buttons["call-end"].tap()
        XCTAssertTrue(element(app, "call-screen").waitForNonExistence(timeout: 15), "the ended call stayed")
        app.terminate()
    }
}
