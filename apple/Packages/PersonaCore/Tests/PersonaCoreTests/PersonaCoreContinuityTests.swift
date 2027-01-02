import Foundation
import Synchronization
import XCTest
@testable import PersonaCore
import PersonaCoreTestSupport

final class PersonaCoreContinuityTests: XCTestCase {
    func testEveryFixtureThroughTheRealCBinding() async throws {
        let result = try await ContinuityBindingReplay.replayAll()
        XCTAssertEqual(result.cases, 39)
        XCTAssertEqual(result.steps, 95)
        print("PersonaCore C binding: \(result.cases) cases, \(result.steps) steps, \(result.patches) drained patches")
    }

    func testColdStorageThroughTheRealCBinding() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let scope = "group"
        let chat = "group|machine/session"
        let callbacks = PersonaCoreCallbacks(run: { _ in XCTFail("A local restore needs no effect") })
        let first = try PersonaCoreClient(config: Config(), callbacks: callbacks)
        let raw = #"{ "id":"first", "id":false, "seq":1, "role":"assistant","kind":"text" }"#
        let snapshot = LaunchSnapshot(machinesJson: "[]", sessionsJson: #"[ { "session": {} } ]"#,
            interactionsJson: "[]", assistantJson: nil, managersJson: "[]", defaultManager: nil,
            pickedJson: "{}", pickedManager: nil, savedAtUnix: 102)
        try first.dispatch(.addScope(id: scope, path: dir.path))
        try first.dispatch(.openChatStored(chat: chat))
        try first.dispatch(.chat(chat: chat, event: .latest(batch: WireBatch(itemsJson: "[\(raw)]", history: "h",
            fromSeq: nil, toSeq: 1, committedToSeq: nil, backlog: true, hasMore: false, moreAfter: false))))
        try first.dispatch(.tick(now_unix: 100))
        try first.dispatch(.saveLaunch(scope: scope, snapshot: snapshot))
        try first.dispatch(.tick(now_unix: 102))
        try first.dispatch(.flushStorage)
        try first.flush()
        closeSynchronously(first)

        let client = try PersonaCoreClient(config: CoreConfig(scopes: [StorageScope(id: scope, path: dir.path)]),
                                           callbacks: callbacks)
        defer { client.close() }
        try client.dispatch(.restoreLaunch(scope: scope))
        try client.dispatch(.openChatStored(chat: chat))
        try client.flush()
        XCTAssertEqual(try client.drainLaunch(scope: scope).snapshot, snapshot)
        XCTAssertEqual(try client.drainLaunch(scope: scope).version, 0)
        XCTAssertEqual(try client.drain(chat: chat).ops, [.insert(index: 0, id: "first", json: raw)])
    }

    func testRepeatedItemUsesUpdateAndIndependentChatWakes() throws {
        let changes = Mutex<[String: [UInt64]]>([:])
        let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(changed: { version in
            // The version is global but does not identify a chat. This smoke test uses the drain below for each chat;
            // two callbacks before either drain proves the old global wake loss cannot reappear.
            changes.withLock { $0["wake", default: []].append(version) }
        }, changedChat: { chat, version in
            changes.withLock { $0["wake", default: []].append(version) }
        }, run: { _ in }))
        for chat in ["a", "b"] {
            try client.dispatch(.openChat(chat: chat, snapshot: ChatSnapshot(
                itemsJson: #"[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"old"}]"#,
                history: "h", covered: 1, hasMore: false, loadedOnce: true
            )))
        }
        try client.flush()
        XCTAssertEqual(changes.withLock { $0["wake"]?.count }, 2)
        for chat in ["a", "b"] {
            let patch = try client.drain(chat: chat)
            XCTAssertEqual(patch.ops.count, 1)
        }
        let newest = WireBatch(
            itemsJson: #"[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"newest"}]"#,
            history: "h", fromSeq: 0, toSeq: 1, committedToSeq: nil, backlog: false, hasMore: nil, moreAfter: false
        )
        try client.dispatch(.chat(chat: "a", event: .pushed(batch: newest)))
        try client.flush()
        let patch = try client.drain(chat: "a")
        guard patch.ops.count == 1, case let .update(index: index, id: id, json: json) = patch.ops[0] else {
            return XCTFail("a newer full item must be one Update, got \(patch.ops)")
        }
        XCTAssertEqual(index, 0)
        XCTAssertEqual(id, "1#0")
        XCTAssertTrue(json.contains("newest"))
        client.close()
    }

    func testChatTargetedWakeKeepsIndependentChatIdentity() throws {
        let wakes = Mutex<[(String, UInt64)]>([])
        let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(changedChat: { chat, version in
            wakes.withLock { $0.append((chat, version)) }
        }, run: { _ in }))
        for chat in ["a", "b"] {
            try client.dispatch(.openChat(chat: chat, snapshot: ChatSnapshot(
                itemsJson: #"[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"old"}]"#,
                history: "h", covered: 1, hasMore: false, loadedOnce: true
            )))
        }
        try client.flush()
        XCTAssertEqual(wakes.withLock { $0.map(\.0) }, ["a", "b"])
        let patch = try client.drain(chat: "a")
        XCTAssertEqual(patch.ops.count, 1)
        try client.dispatch(.chat(chat: "b", event: .pushed(batch: WireBatch(
            itemsJson: #"[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"newest"}]"#,
            history: "h", fromSeq: 0, toSeq: 1, committedToSeq: nil, backlog: false, hasMore: nil, moreAfter: false
        ))))
        try client.flush()
        XCTAssertEqual(wakes.withLock { $0.last?.0 }, "b")
        XCTAssertEqual(try client.drain(chat: "b").ops.count, 2)
        client.close()
    }

    func testLegacyChangedCallbackStillRunsWhenTargetedWakeIsAbsent() throws {
        let versions = Mutex<[UInt64]>([])
        let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(changed: { version in
            versions.withLock { $0.append(version) }
        }, run: { _ in }))
        try client.dispatch(.openChat(chat: "legacy", snapshot: ChatSnapshot(
            itemsJson: "[]", history: nil, covered: 0, hasMore: nil, loadedOnce: false
        )))
        try client.flush()
        XCTAssertEqual(versions.withLock { $0.count }, 1)
        client.close()
    }

    func testCallbackErrorAppearsInItsFlushAndMainThreadCloseReturns() async throws {
        let client = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(run: { _ in
            struct CallbackFailure: Error {}
            throw CallbackFailure()
        }))
        try client.dispatch(.openChat(chat: "failure", snapshot: ChatSnapshot(
            itemsJson: #"[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"old"}]"#,
            history: "h", covered: 1, hasMore: false, loadedOnce: true
        )))
        try client.dispatch(.chat(chat: "failure", event: .pushed(batch: WireBatch(
            itemsJson: #"[{"id":"3#0","seq":3,"role":"assistant","kind":"text","text":"new"}]"#,
            history: "h", fromSeq: 2, toSeq: 3, committedToSeq: nil, backlog: false, hasMore: nil, moreAfter: false
        ))))
        do {
            try client.flush()
            XCTFail("the effect callback error must be reported by its flush")
        } catch let PersonaCoreError.callbackFailed(reason) {
            XCTAssertFalse(reason.isEmpty)
        }
        await MainActor.run { client.close() }
        try await Task.sleep(for: .milliseconds(100))
        var temporary: PersonaCoreClient? = try PersonaCoreClient(config: Config(), callbacks: PersonaCoreCallbacks(run: { _ in }))
        XCTAssertNotNil(temporary)
        await MainActor.run { temporary = nil }
        try await Task.sleep(for: .milliseconds(100))
    }

    // MARK: - Storage fault, downgrade, temp cleanup and scope retirement coverage

    /// `close()` defers the native free when it runs on the main thread, while the Rust directory lease fences a
    /// second runtime for the same scope until that free completes. A global queue's synchronous block can still
    /// report the main thread, so free on an asynchronous worker and wait for it to return.
    private func closeSynchronously(_ client: PersonaCoreClient) {
        let freed = DispatchSemaphore(value: 0)
        DispatchQueue.global(qos: .utility).async {
            client.close()
            freed.signal()
        }
        freed.wait()
    }

    private func launchSnapshot(marker: String, savedAtUnix: Int64) -> LaunchSnapshot {
        LaunchSnapshot(machinesJson: "[]", sessionsJson: "[ { \"session\": { \"marker\": \"\(marker)\" } } ]",
            interactionsJson: "[]", assistantJson: nil, managersJson: "[]", defaultManager: nil,
            pickedJson: "{}", pickedManager: nil, savedAtUnix: savedAtUnix)
    }

    private func latestBatch(itemsJson: String, toSeq: Int64) -> WireBatch {
        WireBatch(itemsJson: itemsJson, history: "h", fromSeq: nil, toSeq: toSeq,
            committedToSeq: nil, backlog: true, hasMore: false, moreAfter: false)
    }

    private func localCallbacks() -> PersonaCoreCallbacks {
        PersonaCoreCallbacks(run: { _ in XCTFail("A local restore needs no effect") })
    }

    /// Seeds one scope with a committed launch snapshot and a committed chat tail. The launch snapshot is written
    /// by the tick at 102, so its stored `saved_at_unix` is 102.
    private func seedScope(dir: URL, scope: String, chat: String, raw: String, launch: LaunchSnapshot) throws {
        let callbacks = localCallbacks()
        let client = try PersonaCoreClient(config: Config(), callbacks: callbacks)
        try client.dispatch(.addScope(id: scope, path: dir.path))
        try client.dispatch(.openChatStored(chat: chat))
        try client.dispatch(.chat(chat: chat, event: .latest(batch: latestBatch(itemsJson: "[\(raw)]", toSeq: 1))))
        try client.dispatch(.tick(now_unix: 100))
        try client.dispatch(.saveLaunch(scope: scope, snapshot: launch))
        try client.dispatch(.tick(now_unix: 102))
        try client.dispatch(.flushStorage)
        try client.flush()
        closeSynchronously(client)
    }

    func testCorruptCacheFilesAreQuarantinedAndRecoverOnNextWriteThroughTheRealCBinding() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let scope = "group"
        let chat = "group|machine/session"
        let callbacks = localCallbacks()
        let raw = #"{ "id":"first", "id":false, "seq":1, "role":"assistant","kind":"text" }"#
        let fresh = #"{ "id":"recovered", "seq":1, "role":"assistant","kind":"text" }"#
        let launch = launchSnapshot(marker: "seeded", savedAtUnix: 102)
        let recovered = launchSnapshot(marker: "recovered", savedAtUnix: 202)

        for fault in ["magic", "crc", "truncated"] {
            for target in ["launch", "chat"] {
                let label = "\(fault)/\(target)"
                let dir = root.appendingPathComponent("\(fault)-\(target)")
                try seedScope(dir: dir, scope: scope, chat: chat, raw: raw, launch: launch)
                let launchURL = dir.appendingPathComponent("snapshot.bin")
                let chatURL = dir.appendingPathComponent("chats/machine__session.bin")
                XCTAssertTrue(FileManager.default.fileExists(atPath: launchURL.path), label)
                XCTAssertTrue(FileManager.default.fileExists(atPath: chatURL.path), label)
                let launchGood = try Data(contentsOf: launchURL)
                let chatGood = try Data(contentsOf: chatURL)
                let targetURL = target == "launch" ? launchURL : chatURL
                let good = target == "launch" ? launchGood : chatGood
                var damaged = good
                switch fault {
                case "magic": damaged[0] = damaged[0] ^ 1
                case "crc": damaged[damaged.count - 1] = damaged[damaged.count - 1] ^ 1
                default: damaged = Data(good.prefix(5))
                }
                try damaged.write(to: targetURL, options: .atomic)
                let quarantineURL = URL(fileURLWithPath: targetURL.path + ".corrupt-1")

                // Restarting reads the damaged target as a safe cold miss and quarantines it byte for byte.
                let second = try PersonaCoreClient(
                    config: CoreConfig(scopes: [StorageScope(id: scope, path: dir.path)]), callbacks: callbacks)
                try second.dispatch(.restoreLaunch(scope: scope))
                try second.dispatch(.openChatStored(chat: chat))
                try second.flush()
                let restoredLaunch = try second.drainLaunch(scope: scope)
                let restoredChat = try second.drain(chat: chat)
                XCTAssertGreaterThan(restoredLaunch.version, 0, label)
                if target == "launch" {
                    XCTAssertNil(restoredLaunch.snapshot, label)
                    XCTAssertEqual(restoredChat.ops, [.insert(index: 0, id: "first", json: raw)], label)
                } else {
                    XCTAssertEqual(restoredLaunch.snapshot, launch, label)
                    XCTAssertTrue(restoredChat.ops.isEmpty, label)
                }
                XCTAssertFalse(FileManager.default.fileExists(atPath: targetURL.path), label)
                XCTAssertEqual(try Data(contentsOf: quarantineURL), damaged, label)

                // The next successful write of the target removes its quarantine and restores fresh data.
                if target == "launch" {
                    try second.dispatch(.tick(now_unix: 200))
                    try second.dispatch(.saveLaunch(scope: scope, snapshot: recovered))
                    try second.dispatch(.tick(now_unix: 202))
                    try second.dispatch(.flushStorage)
                } else {
                    try second.dispatch(.chat(chat: chat,
                        event: .latest(batch: latestBatch(itemsJson: "[\(fresh)]", toSeq: 1))))
                    try second.dispatch(.flushStorage)
                }
                try second.flush()
                XCTAssertFalse(FileManager.default.fileExists(atPath: quarantineURL.path), label)
                if target == "launch" {
                    XCTAssertEqual(try Data(contentsOf: chatURL), chatGood, label)
                } else {
                    XCTAssertEqual(try Data(contentsOf: launchURL), launchGood, label)
                }
                closeSynchronously(second)

                let third = try PersonaCoreClient(
                    config: CoreConfig(scopes: [StorageScope(id: scope, path: dir.path)]), callbacks: callbacks)
                try third.dispatch(.restoreLaunch(scope: scope))
                try third.dispatch(.openChatStored(chat: chat))
                try third.flush()
                let thirdLaunch = try third.drainLaunch(scope: scope)
                let thirdChat = try third.drain(chat: chat)
                if target == "launch" {
                    XCTAssertEqual(thirdLaunch.snapshot, recovered, label)
                    XCTAssertEqual(thirdChat.ops, [.insert(index: 0, id: "first", json: raw)], label)
                } else {
                    XCTAssertEqual(thirdLaunch.snapshot, launch, label)
                    XCTAssertEqual(thirdChat.ops, [.insert(index: 0, id: "recovered", json: fresh)], label)
                }
                closeSynchronously(third)
            }
        }
    }

    func testNewerManifestVersionsAreRefusedWithoutRewritingFilesThroughTheRealCBinding() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let scope = "group"
        let chat = "group|machine/session"
        let callbacks = localCallbacks()
        let raw = #"{ "id":"first", "id":false, "seq":1, "role":"assistant","kind":"text" }"#
        let fresh = #"{ "id":"replacement", "seq":1, "role":"assistant","kind":"text" }"#
        let launch = launchSnapshot(marker: "seeded", savedAtUnix: 102)
        let future = launchSnapshot(marker: "future", savedAtUnix: 202)

        // disk.rs rejects both a higher envelope_version and a higher content_version at manifest decode time.
        for field in ["envelope_version", "content_version"] {
            let dir = root.appendingPathComponent(field)
            try seedScope(dir: dir, scope: scope, chat: chat, raw: raw, launch: launch)
            let manifestURL = dir.appendingPathComponent("manifest.json")
            let launchURL = dir.appendingPathComponent("snapshot.bin")
            let chatURL = dir.appendingPathComponent("chats/machine__session.bin")
            let manifestText = try String(contentsOf: manifestURL, encoding: .utf8)
            let manifest = try XCTUnwrap(
                JSONSerialization.jsonObject(with: Data(manifestText.utf8)) as? [String: Any])
            XCTAssertEqual(manifest["scope"] as? String, scope, field)
            XCTAssertEqual(manifest["envelope_version"] as? Int, 1, field)
            XCTAssertEqual(manifest["content_version"] as? Int, 1, field)
            XCTAssertNotNil(manifest["created_by"] as? String, field)
            let replacement = manifestText.replacingOccurrences(of: "\"\(field)\":1", with: "\"\(field)\":2")
            XCTAssertNotEqual(replacement, manifestText, field)
            let futureManifest = try XCTUnwrap(
                JSONSerialization.jsonObject(with: Data(replacement.utf8)) as? [String: Any])
            XCTAssertEqual(futureManifest[field] as? Int, 2, field)
            try Data(replacement.utf8).write(to: manifestURL, options: .atomic)
            let manifestBytes = try Data(contentsOf: manifestURL)
            let launchBytes = try Data(contentsOf: launchURL)
            let chatBytes = try Data(contentsOf: chatURL)

            let client = try PersonaCoreClient(
                config: CoreConfig(scopes: [StorageScope(id: scope, path: dir.path)]), callbacks: callbacks)
            try client.dispatch(.restoreLaunch(scope: scope))
            try client.dispatch(.openChatStored(chat: chat))
            try client.flush()
            let restored = try client.drainLaunch(scope: scope)
            XCTAssertGreaterThan(restored.version, 0, field)
            XCTAssertNil(restored.snapshot, field)
            XCTAssertTrue(try client.drain(chat: chat).ops.isEmpty, field)

            // The directory stays foreign: later saves, ticks and chat pages must not touch it.
            try client.dispatch(.saveLaunch(scope: scope, snapshot: future))
            try client.dispatch(.tick(now_unix: 200))
            try client.dispatch(.tick(now_unix: 202))
            try client.dispatch(.chat(chat: chat,
                event: .latest(batch: latestBatch(itemsJson: "[\(fresh)]", toSeq: 1))))
            try client.dispatch(.flushStorage)
            try client.flush()
            closeSynchronously(client)

            XCTAssertEqual(try Data(contentsOf: manifestURL), manifestBytes, field)
            XCTAssertEqual(try Data(contentsOf: launchURL), launchBytes, field)
            XCTAssertEqual(try Data(contentsOf: chatURL), chatBytes, field)
            XCTAssertFalse(FileManager.default.fileExists(atPath: launchURL.path + ".corrupt-1"), field)
            XCTAssertFalse(FileManager.default.fileExists(atPath: chatURL.path + ".corrupt-1"), field)
            XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: dir.path).sorted(),
                           ["chats", "manifest.json", "snapshot.bin"], field)
            XCTAssertEqual(
                try FileManager.default.contentsOfDirectory(atPath: dir.appendingPathComponent("chats").path).sorted(),
                ["machine__session.bin"], field)
        }
    }

    func testInterruptedTemporaryFilesAreCleanedWithoutDisturbingCommittedFilesThroughTheRealCBinding() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let scope = "group"
        let chat = "group|machine/session"
        let callbacks = localCallbacks()
        let raw = #"{ "id":"first", "id":false, "seq":1, "role":"assistant","kind":"text" }"#
        let launch = launchSnapshot(marker: "seeded", savedAtUnix: 102)
        try seedScope(dir: dir, scope: scope, chat: chat, raw: raw, launch: launch)

        let manifestURL = dir.appendingPathComponent("manifest.json")
        let launchURL = dir.appendingPathComponent("snapshot.bin")
        let chatURL = dir.appendingPathComponent("chats/machine__session.bin")
        let manifestBytes = try Data(contentsOf: manifestURL)
        let launchBytes = try Data(contentsOf: launchURL)
        let chatBytes = try Data(contentsOf: chatURL)
        let partial = Data("partial".utf8)
        let temps = [
            dir.appendingPathComponent("manifest.json.tmp"),
            dir.appendingPathComponent("snapshot.bin.tmp"),
            dir.appendingPathComponent("chats/machine__session.bin.tmp"),
        ]
        let unrelated = [
            dir.appendingPathComponent("other.tmp"),
            dir.appendingPathComponent("chats/unrelated.tmp"),
        ]
        for file in temps + unrelated { try partial.write(to: file, options: .atomic) }

        let client = try PersonaCoreClient(
            config: CoreConfig(scopes: [StorageScope(id: scope, path: dir.path)]), callbacks: callbacks)
        try client.dispatch(.restoreLaunch(scope: scope))
        try client.dispatch(.openChatStored(chat: chat))
        try client.flush()
        let restored = try client.drainLaunch(scope: scope)
        XCTAssertGreaterThan(restored.version, 0)
        XCTAssertEqual(restored.snapshot, launch)
        XCTAssertEqual(try client.drain(chat: chat).ops, [.insert(index: 0, id: "first", json: raw)])
        for file in temps {
            XCTAssertFalse(FileManager.default.fileExists(atPath: file.path), file.lastPathComponent)
        }
        for file in unrelated {
            XCTAssertTrue(FileManager.default.fileExists(atPath: file.path), file.lastPathComponent)
            XCTAssertEqual(try Data(contentsOf: file), partial, file.lastPathComponent)
        }
        XCTAssertEqual(try Data(contentsOf: manifestURL), manifestBytes)
        XCTAssertEqual(try Data(contentsOf: launchURL), launchBytes)
        XCTAssertEqual(try Data(contentsOf: chatURL), chatBytes)
        closeSynchronously(client)
    }

    func testScopeRetirementFencesPendingWritesAndPatchesWithoutTouchingSiblingScopeThroughTheRealCBinding() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let scopeA = "scope-a"
        let scopeB = "scope-b"
        let chatA = "scope-a|machine-a/session-a"
        let chatB = "scope-b|machine-b/session-b"
        let rawA = #"{ "id":"a1", "seq":1, "role":"assistant","kind":"text" }"#
        let rawA2 = #"{ "id":"a2", "seq":2, "role":"assistant","kind":"text" }"#
        let rawB = #"{ "id":"b1", "seq":1, "role":"assistant","kind":"text" }"#
        let rawB2 = #"{ "id":"b2", "seq":2, "role":"assistant","kind":"text" }"#
        let launchA = launchSnapshot(marker: "seeded-a", savedAtUnix: 102)
        let launchB = launchSnapshot(marker: "seeded-b", savedAtUnix: 102)
        let launchALate = launchSnapshot(marker: "late-a", savedAtUnix: 202)
        let launchBNew = launchSnapshot(marker: "new-b", savedAtUnix: 202)
        let dirA = root.appendingPathComponent("a")
        let dirB = root.appendingPathComponent("b")
        let callbacks = localCallbacks()

        // One client mounts both scopes, persists data for each and shuts down cleanly.
        let first = try PersonaCoreClient(config: Config(), callbacks: callbacks)
        try first.dispatch(.addScope(id: scopeA, path: dirA.path))
        try first.dispatch(.addScope(id: scopeB, path: dirB.path))
        for (chat, raw) in [(chatA, rawA), (chatB, rawB)] {
            try first.dispatch(.openChatStored(chat: chat))
            try first.dispatch(.chat(chat: chat, event: .latest(batch: latestBatch(itemsJson: "[\(raw)]", toSeq: 1))))
        }
        try first.dispatch(.tick(now_unix: 100))
        try first.dispatch(.saveLaunch(scope: scopeA, snapshot: launchA))
        try first.dispatch(.saveLaunch(scope: scopeB, snapshot: launchB))
        try first.dispatch(.tick(now_unix: 102))
        try first.dispatch(.flushStorage)
        try first.flush()
        closeSynchronously(first)

        let launchAURL = dirA.appendingPathComponent("snapshot.bin")
        let chatAURL = dirA.appendingPathComponent("chats/machine-a__session-a.bin")
        let launchBURL = dirB.appendingPathComponent("snapshot.bin")
        let chatBURL = dirB.appendingPathComponent("chats/machine-b__session-b.bin")
        let launchABefore = try Data(contentsOf: launchAURL)
        let chatABefore = try Data(contentsOf: chatAURL)
        let launchBBefore = try Data(contentsOf: launchBURL)
        let chatBBefore = try Data(contentsOf: chatBURL)

        // Pause the worker inside chatA's publish so the retirement is queued while its pending tail is still dirty.
        let gateArmed = Mutex<Bool>(false)
        let entered = DispatchSemaphore(value: 0)
        let release = DispatchSemaphore(value: 0)
        let gated = PersonaCoreCallbacks(changedChat: { chat, _ in
            guard chat == chatA, gateArmed.withLock({ armed in
                defer { armed = false }
                return armed
            }) else { return }
            entered.signal()
            _ = release.wait(timeout: .now() + 5)
        }, run: { _ in XCTFail("A local restore needs no effect") })

        let second = try PersonaCoreClient(config: CoreConfig(scopes: [
            StorageScope(id: scopeA, path: dirA.path),
            StorageScope(id: scopeB, path: dirB.path),
        ]), callbacks: gated)
        try second.dispatch(.restoreLaunch(scope: scopeA))
        try second.dispatch(.restoreLaunch(scope: scopeB))
        try second.flush()
        XCTAssertEqual(try second.drainLaunch(scope: scopeB).snapshot, launchB)
        // scopeA's restored launch patch stays undrained.
        try second.dispatch(.openChatStored(chat: chatA))
        try second.dispatch(.openChatStored(chat: chatB))
        try second.flush()
        // chatB's restore patch is consumed; chatA's restore patch stays undrained.
        XCTAssertEqual(try second.drain(chat: chatB).ops, [.insert(index: 0, id: "b1", json: rawB)])
        // A pending launch save for scopeA is never ticked or flushed before retirement.
        try second.dispatch(.saveLaunch(scope: scopeA, snapshot: launchALate))

        gateArmed.withLock { $0 = true }
        try second.dispatch(.chat(chat: chatA,
            event: .latest(batch: latestBatch(itemsJson: "[\(rawA),\(rawA2)]", toSeq: 2))))
        XCTAssertEqual(entered.wait(timeout: .now() + 5), .success, "the worker must pause inside chatA's publish")
        try second.dispatch(.removeScope(id: scopeA))
        release.signal()
        try second.flush()

        // Retirement discards both the undrained patches and the pending launch and chat writes for scopeA.
        let drainedLaunchA = try second.drainLaunch(scope: scopeA)
        XCTAssertEqual(drainedLaunchA.version, 0)
        XCTAssertNil(drainedLaunchA.snapshot)
        let drainedChatA = try second.drain(chat: chatA)
        XCTAssertEqual(drainedChatA.version, 0)
        XCTAssertTrue(drainedChatA.ops.isEmpty)

        // Late writes for the retired scope are ignored while the sibling scope still saves and flushes.
        try second.dispatch(.saveLaunch(scope: scopeA, snapshot: launchALate))
        try second.dispatch(.saveLaunch(scope: scopeB, snapshot: launchBNew))
        try second.dispatch(.chat(chat: chatB,
            event: .latest(batch: latestBatch(itemsJson: "[\(rawB),\(rawB2)]", toSeq: 2))))
        try second.dispatch(.flushStorage)
        try second.flush()
        closeSynchronously(second)

        XCTAssertEqual(try Data(contentsOf: launchAURL), launchABefore)
        XCTAssertEqual(try Data(contentsOf: chatAURL), chatABefore)
        XCTAssertEqual(
            try FileManager.default.contentsOfDirectory(atPath: dirA.appendingPathComponent("chats").path).sorted(),
            ["machine-a__session-a.bin"])
        XCTAssertNotEqual(try Data(contentsOf: launchBURL), launchBBefore)
        XCTAssertNotEqual(try Data(contentsOf: chatBURL), chatBBefore)
        XCTAssertEqual(
            try FileManager.default.contentsOfDirectory(atPath: dirB.appendingPathComponent("chats").path).sorted(),
            ["machine-b__session-b.bin"])

        // A fresh client sees scopeA's last committed data and scopeB's new data.
        let third = try PersonaCoreClient(config: CoreConfig(scopes: [
            StorageScope(id: scopeA, path: dirA.path),
            StorageScope(id: scopeB, path: dirB.path),
        ]), callbacks: callbacks)
        try third.dispatch(.restoreLaunch(scope: scopeA))
        try third.dispatch(.restoreLaunch(scope: scopeB))
        try third.dispatch(.openChatStored(chat: chatA))
        try third.dispatch(.openChatStored(chat: chatB))
        try third.flush()
        XCTAssertEqual(try third.drainLaunch(scope: scopeA).snapshot, launchA)
        XCTAssertEqual(try third.drainLaunch(scope: scopeB).snapshot, launchBNew)
        XCTAssertEqual(try third.drain(chat: chatA).ops, [.insert(index: 0, id: "a1", json: rawA)])
        XCTAssertEqual(try third.drain(chat: chatB).ops, [
            .insert(index: 0, id: "b1", json: rawB),
            .insert(index: 1, id: "b2", json: rawB2),
        ])
        closeSynchronously(third)
    }
}
