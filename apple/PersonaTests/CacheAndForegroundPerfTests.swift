import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct CacheAndForegroundPerfTests {
    private func makeItem(_ seq: Int, text: String, role: String = "assistant") -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: .text, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    @Test func chatTraceThrottlesWritesSkipsUnchangedAndFlushesOnDemand() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-trace-throttle-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        var now = Date(timeIntervalSince1970: 1_000)
        let trace = ChatTrace(load: false, folder: dir, saveGap: .seconds(30), observeLifecycle: false) { now }
        let key = SessionKey(machineID: "m1", sessionID: "s1")
        let fileURL = dir.appending(path: "chat-trace.json")

        // First note triggers throttled leading write; flush drains it to disk.
        trace.note(key, "open")
        trace.flush()
        await CacheWrites.drain()
        #expect(FileManager.default.fileExists(atPath: fileURL.path))
        let attrs1 = try FileManager.default.attributesOfItem(atPath: fileURL.path)
        let mod1 = attrs1[.modificationDate] as? Date

        // Sleep briefly so a rewrite would change mtime, then flush with no changes: saveIfChanged skips disk I/O.
        try await Task.sleep(for: .milliseconds(50))
        trace.flush()
        await CacheWrites.drain()
        let attrs2 = try FileManager.default.attributesOfItem(atPath: fileURL.path)
        #expect((attrs2[.modificationDate] as? Date) == mod1)

        // Subsequent note within 30s throttle gap must NOT write immediately before flush.
        now += 1
        trace.note(key, "step 2")
        try await Task.sleep(for: .milliseconds(60))
        await CacheWrites.drain()
        let beforeFlushData = try Data(contentsOf: fileURL)
        #expect(!String(decoding: beforeFlushData, as: UTF8.self).contains("step 2"))

        // Explicit flush (background/resignActive/terminate) persists immediately.
        trace.flush()
        await CacheWrites.drain()
        let afterFlushData = try Data(contentsOf: fileURL)
        #expect(String(decoding: afterFlushData, as: UTF8.self).contains("step 2"))
    }

    @Test func devSnapshotSkipsHeartbeatOnlyAndUnchangedWrites() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("dev-snapshot-skip-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()
        model.linkHooksForTests = (transport: { _ in Data("{}".utf8) }, socket: { SyncSocket() })
        model.connectOnly(.demo)

        let m1 = try JSON.decoder.decode(Machine.self, from: Data(
            #"{"id":"m1","name":"Mac","kind":"darwin","online":true,"last_seen":"2027-01-15T08:00:00Z"}"#.utf8
        ))
        model.replaceMachines("", [m1])
        model.flushSnapshot()
        await CacheWrites.drain()

        let snapURL = dir.appending(path: "dev.json")
        #expect(FileManager.default.fileExists(atPath: snapURL.path))
        let attrs1 = try FileManager.default.attributesOfItem(atPath: snapURL.path)
        let mod1 = attrs1[.modificationDate] as? Date

        // Heartbeat-only update (only lastSeen changed) must not rewrite dev.json.
        try await Task.sleep(for: .milliseconds(50))
        let m2 = try JSON.decoder.decode(Machine.self, from: Data(
            #"{"id":"m1","name":"Mac","kind":"darwin","online":true,"last_seen":"2027-01-15T08:05:00Z"}"#.utf8
        ))
        model.replaceMachines("", [m2])
        model.flushSnapshot()
        await CacheWrites.drain()
        let attrs2 = try FileManager.default.attributesOfItem(atPath: snapURL.path)
        #expect((attrs2[.modificationDate] as? Date) == mod1)
    }

    @Test func foregroundRefreshGateDefersColdLaunchAndSkipsQuickSwitch() {
        var gate = ForegroundRefreshGate(
            initialDelay: .milliseconds(800),
            tier2Cooldown: 45,
            shortBackgroundThreshold: 20
        )
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)

        // Initial cold launch defers Tier 2.
        #expect(gate.becameActive(isInitial: true, at: t0) == .deferBy(.milliseconds(800)))

        // Background for 5s and return within 45s cooldown -> skip Tier 2.
        gate.enteredBackground(at: t0.addingTimeInterval(10))
        #expect(gate.becameActive(isInitial: false, at: t0.addingTimeInterval(15)) == .skip)

        // Background for 25s (>= 20s threshold) -> run Tier 2 immediately.
        gate.enteredBackground(at: t0.addingTimeInterval(16))
        #expect(gate.becameActive(isInitial: false, at: t0.addingTimeInterval(41)) == .runNow)

        // Background for 5s, but cooldown (45s since t0+41) has expired -> run Tier 2 immediately.
        gate.enteredBackground(at: t0.addingTimeInterval(90))
        #expect(gate.becameActive(isInitial: false, at: t0.addingTimeInterval(95)) == .runNow)
    }

    @Test func chatStoreTailSliceRendersImmediatelyAndMergesFullHistory() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-tail-slice-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m1", sessionID: "big-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        // Build > 256 KB chat (> 30 items) so ChatCache.save creates both .json and .tail.json.
        let body = String(repeating: "abcdefghij", count: 400) // ~4 KB each
        let items = (1...80).map { makeItem($0, text: "msg-\($0) \(body)") }
        ChatCache.save(key, items: items, hasMore: false, history: "h1", covered: 80, in: dir)

        let tailPath = try #require(ChatCache.tailURL(key, in: dir))
        #expect(FileManager.default.fileExists(atPath: tailPath.path))

        // Small chat removes .tail.json.
        let smallKey = SessionKey(machineID: "m1", sessionID: "small-chat")
        ChatCache.save(smallKey, items: Array(items.prefix(5)), hasMore: false, history: "h2", covered: 5, in: dir)
        let smallTailPath = try #require(ChatCache.tailURL(smallKey, in: dir))
        #expect(!FileManager.default.fileExists(atPath: smallTailPath.path))

        // Whole-seq alignment: a seq with multiple parts is never split in half.
        var multiPart: [Item] = []
        for seq in 1...40 {
            multiPart.append(Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: .text, text: "a",
                                  toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil))
            multiPart.append(Item(id: "\(seq)#1", seq: seq, ts: nil, role: "assistant", kind: .text, text: "b",
                                  toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil))
        }
        let sliced = ChatCache.tailSlice(multiPart, limit: 30)
        #expect(sliced.first?.id.hasSuffix("#0") == true)

        // Opening ChatStore on the large chat paints the 30-item tail synchronously on init.
        let store = ChatStore(key: key, cacheFolder: dir)
        #expect(store.items.count == ChatCache.tailItemLimit)
        #expect(store.items.first?.seq == 51)
        #expect(store.items.last?.seq == 80)
        #expect(store.loadingCachedHistory)

        // Wait for async full-history merge to complete seamlessly without losing tail items.
        for _ in 0..<100 where store.loadingCachedHistory {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(!store.loadingCachedHistory)
        #expect(store.items.count == 80)
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 80)
        #expect(!store.hasMore)
    }

    @Test func chatPrewarmCacheEnforcesLRUBoundsAndInvalidation() {
        let cache = ChatPrewarmCache(maxEntries: 2, maxTotalItems: 10)
        let k1 = SessionKey(machineID: "m", sessionID: "1")
        let k2 = SessionKey(machineID: "m", sessionID: "2")
        let k3 = SessionKey(machineID: "m", sessionID: "3")

        func entry(_ count: Int) -> ChatPrewarmCache.Prewarmed {
            let items = (1...count).map { makeItem($0, text: "x\($0)") }
            let rows = ChatStore.buildRows(items)
            return ChatPrewarmCache.Prewarmed(
                items: items, hasMore: false, history: nil, covered: count, clearFloorSeq: nil,
                rows: rows, blocks: ChatBlock.build(rows), tasks: TaskIndex.build(items)
            )
        }

        cache.store(entry(4), for: k1)
        cache.store(entry(4), for: k2)
        #expect(cache.count == 2)
        #expect(cache.totalItemCount == 8)

        // Adding k3 evicts oldest (k1) by both maxEntries and maxTotalItems.
        cache.store(entry(4), for: k3)
        #expect(!cache.contains(k1))
        #expect(cache.contains(k2))
        #expect(cache.contains(k3))
        #expect(cache.count == 2)

        // Invalidate removes k2; take removes and returns k3.
        cache.invalidate(k2)
        #expect(!cache.contains(k2))
        let taken = cache.take(k3)
        #expect(taken?.items.count == 4)
        #expect(cache.count == 0)
        #expect(cache.totalItemCount == 0)
    }
}
