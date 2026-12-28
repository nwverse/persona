import Foundation
import Testing
@testable import Persona

private let splitAnchor = Date(timeIntervalSince1970: 1_800_000_000)

struct RecordingDaySplitStorageTests {
    private func makeFixture() -> (root: URL, id: UUID, folder: URL) {
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent("day-split-\(UUID().uuidString)", isDirectory: true)
        let id = UUID()
        let folder = root.appendingPathComponent(id.uuidString, isDirectory: true)
        return (root, id, folder)
    }

    private func makeStore(root: URL, now: Date = splitAnchor.addingTimeInterval(6000),
                           writeDelay: TimeInterval = 3600, arrivalWriteDelay: TimeInterval = 3600) -> RecordingDayStore {
        RecordingDayStore(
            root: root,
            isDeleted: { _ in false },
            now: { now },
            writeDelay: writeDelay,
            arrivalWriteDelay: arrivalWriteDelay
        )
    }

    private func header(id: UUID, seq: Int) -> RecordingDayHeader {
        RecordingDayHeader(
            recording: id,
            recordingStartedAt: splitAnchor,
            tz: "Asia/Shanghai",
            day: "2027-01-15",
            seq: seq,
            startedAt: splitAnchor.addingTimeInterval(Double(seq * 60)),
            duration: 59,
            level: -30
        )
    }

    private func seedLargeDay(store: RecordingDayStore, id: UUID, chunkCount: Int = 80) async throws {
        let longText = String(repeating: "This is a realistic full-day transcript sentence payload for disk write verification. ", count: 12)
        for seq in 0..<chunkCount {
            _ = try store.store(header: header(id: id, seq: seq), audio: Data(repeating: UInt8(seq % 251), count: 32))
        }
        await store.update(id) { record in
            for seq in 0..<chunkCount {
                record.chunks[seq]?.state = .transcribed
                record.chunks[seq]?.sentences = [RecordingSentence(start: 0, end: 59, text: longText)]
            }
        }
        await store.flush(id)
    }

    @Test func hotSyncAndTranscriptUpdatesAvoidRewritingDayJSON() async throws {
        let fx = makeFixture()
        defer { try? FileManager.default.removeItem(at: fx.root) }

        let store = makeStore(root: fx.root)
        try await seedLargeDay(store: store, id: fx.id, chunkCount: 80)

        let dayURL = fx.folder.appendingPathComponent("day.json")
        let syncURL = fx.folder.appendingPathComponent("sync-state.json")
        let logURL = fx.folder.appendingPathComponent("transcripts.jsonl")

        let initialAttrs = try FileManager.default.attributesOfItem(atPath: dayURL.path)
        let initialSize = (initialAttrs[.size] as? NSNumber)?.intValue ?? 0
        let initialMod = initialAttrs[.modificationDate] as? Date
        #expect(initialSize > 50_000)
        #expect(!FileManager.default.fileExists(atPath: syncURL.path))

        // Sleep briefly so an accidental rewrite would bump day.json mtime.
        try await Task.sleep(for: .milliseconds(50))

        // Simulate 10 hot sync cursor / audioUploadedParts / transcript updates.
        for step in 1...10 {
            await store.update(fx.id) { record in
                if record.parts.isEmpty {
                    record.parts = [RecordingDayPart(hubID: fx.id, part: 1, startedAt: splitAnchor)]
                }
                record.parts[0].created = true
                record.parts[0].next = step
                record.parts[0].count = step
                record.chunks[step - 1]?.audioUploadedParts = [1]
                if step == 10 {
                    var sentences = record.chunks[0]?.sentences ?? []
                    sentences.append(RecordingSentence(start: 59, end: 60, text: "Incremental sentence"))
                    record.chunks[0]?.sentences = sentences
                }
            }
            await store.flushSyncState(fx.id)
        }

        // day.json must NOT have been rewritten during hot sync updates.
        let afterAttrs = try FileManager.default.attributesOfItem(atPath: dayURL.path)
        #expect((afterAttrs[.modificationDate] as? Date) == initialMod)
        #expect(FileManager.default.fileExists(atPath: syncURL.path))
        #expect(FileManager.default.fileExists(atPath: logURL.path))

        // Verify >95% write volume reduction for sync-state.json vs day.json.
        let syncSize = ((try FileManager.default.attributesOfItem(atPath: syncURL.path)[.size]) as? NSNumber)?.intValue ?? 0
        #expect(syncSize > 0)
        #expect(syncSize * 20 < initialSize)

        // Crash recovery: a brand-new store over the same folder reconstructs exact durable state.
        let recoveredStore = makeStore(root: fx.root, now: splitAnchor.addingTimeInterval(6100))
        let recovered = await recoveredStore.record(fx.id)
        #expect(recovered?.parts.first?.next == 10)
        #expect(recovered?.chunks[9]?.audioUploadedParts == [1])
        #expect(recovered?.chunks[0]?.sentences?.last?.text == "Incremental sentence")

        // Static durable reader agrees with recovered store.
        let durable = RecordingDayStore.readDurableOnDisk(root: fx.root, id: fx.id)
        #expect(durable == recovered)

        // Explicit flush compacts back to day.json and removes overlays.
        await store.flush(fx.id)
        #expect(!FileManager.default.fileExists(atPath: syncURL.path))
        #expect(!FileManager.default.fileExists(atPath: logURL.path))
        let afterCompact = RecordingDayStore.readDurableOnDisk(root: fx.root, id: fx.id)
        #expect(afterCompact?.parts.first?.next == 10)
        #expect(afterCompact?.chunks[0]?.sentences?.last?.text == "Incremental sentence")
    }

    @Test func staleOverlayWithMismatchedBaseHashIsIgnored() async throws {
        let fx = makeFixture()
        defer { try? FileManager.default.removeItem(at: fx.root) }

        let store = makeStore(root: fx.root)
        try await seedLargeDay(store: store, id: fx.id, chunkCount: 4)
        await store.update(fx.id) { record in
            var part = RecordingDayPart(hubID: fx.id, part: 1, startedAt: splitAnchor)
            part.created = true
            part.next = 5
            part.count = 5
            record.parts = [part]
        }
        await store.flush(fx.id)

        // Inject a stale sync-state.json with wrong baseHash (simulating crash between day.json replace and overlay unlink).
        var stalePart = RecordingDayPart(hubID: fx.id, part: 1, startedAt: splitAnchor)
        stalePart.next = 1
        let staleOverlay = RecordingDaySyncOverlay(
            baseHash: 12_345,
            parts: [stalePart],
            problem: nil,
            unsupportedUntilHello: false,
            audioUploadedParts: [:]
        )
        let staleData = try JSONEncoder().encode(staleOverlay)
        try staleData.write(to: fx.folder.appendingPathComponent("sync-state.json"), options: .atomic)

        let fresh = makeStore(root: fx.root, now: splitAnchor.addingTimeInterval(6200))
        let loaded = await fresh.record(fx.id)
        #expect(loaded?.parts.first?.next == 5)
    }

    @Test func legacyDayJSONWithoutOverlaysLoadsIdentically() async throws {
        let fx = makeFixture()
        defer { try? FileManager.default.removeItem(at: fx.root) }

        let store = makeStore(root: fx.root)
        try await seedLargeDay(store: store, id: fx.id, chunkCount: 3)
        await store.update(fx.id) { record in
            var part = RecordingDayPart(hubID: fx.id, part: 1, startedAt: splitAnchor)
            part.created = true
            part.next = 2
            record.parts = [part]
        }
        await store.flush(fx.id)

        // Ensure no overlay files exist (legacy day.json only).
        #expect(!FileManager.default.fileExists(atPath: fx.folder.appendingPathComponent("sync-state.json").path))
        #expect(!FileManager.default.fileExists(atPath: fx.folder.appendingPathComponent("transcripts.jsonl").path))

        let expected = await store.record(fx.id)
        let reopened = makeStore(root: fx.root, now: splitAnchor.addingTimeInterval(6300))
        let loaded = await reopened.record(fx.id)
        #expect(loaded == expected)
    }

    @Test func crashRecoveryWithEraseEventPreservesNeedsRepairOverSyncOverlayAndEmptyUploadedParts() async throws {
        let fx = makeFixture()
        defer { try? FileManager.default.removeItem(at: fx.root) }

        let store = makeStore(root: fx.root)
        try await seedLargeDay(store: store, id: fx.id, chunkCount: 4)
        // Base `day.json` has part with `needsRepair = false` and no sentences on chunk 0 yet.
        await store.update(fx.id) { record in
            var part = RecordingDayPart(hubID: fx.id, part: 1, startedAt: splitAnchor)
            part.created = true
            part.next = 4
            part.count = 4
            part.needsRepair = false
            record.parts = [part]
        }
        await store.flush(fx.id)

        // Write hot overlays (`transcripts.jsonl` + `sync-state.json` with matching `baseHash`):
        // - chunk 0 gets an uploaded transcript sentence in the window that will be erased
        // - chunk 1 gets an explicit empty `audioUploadedParts = []` (distinct from `nil`)
        // - `sync-state.json` records `needsRepair = false`
        let eraseTargetStart = splitAnchor.addingTimeInterval(5)
        let eraseTargetEnd = splitAnchor.addingTimeInterval(15)
        await store.update(fx.id) { record in
            record.chunks[0]?.sentences = [
                RecordingSentence(start: 5, end: 15, text: "Secret erased sentence"),
                RecordingSentence(start: 20, end: 25, text: "Kept sentence"),
            ]
            record.chunks[0]?.positions = [
                RecordingDayPosition(part: 1, pos: 0),
                RecordingDayPosition(part: 1, pos: 1),
            ]
            record.chunks[1]?.audioUploadedParts = []
            record.parts[0].next = 5
            record.parts[0].count = 5
            record.parts[0].needsRepair = false
        }
        await store.flushSyncState(fx.id)
        #expect(FileManager.default.fileExists(atPath: fx.folder.appendingPathComponent("transcripts.jsonl").path))
        #expect(FileManager.default.fileExists(atPath: fx.folder.appendingPathComponent("sync-state.json").path))

        // Persist an `.erase` event directly via `store(event:)` (appends to `events.log` + `journal.log` without
        // compacting `day.json`), simulating a crash immediately after receiving the erase event.
        let eraseEvent = RecordingDayEvent.erase(
            0,
            id: UUID(),
            from: eraseTargetStart,
            to: eraseTargetEnd,
            seqs: []
        )
        let envelope = RecordingDayEventEnvelope(
            recording: fx.id,
            recordingStartedAt: splitAnchor,
            tz: "UTC",
            day: "2027-01-15",
            event: eraseEvent
        )
        _ = try store.store(event: envelope)

        // Cold restart: reconcile must apply `transcripts.jsonl` + `sync-state.json` BEFORE `events.log`
        // so the erasure drops the post-overlay sentence AND sets `needsRepair = true` without being clobbered.
        let fresh = makeStore(root: fx.root, now: splitAnchor.addingTimeInterval(6400))
        let loaded = try #require(await fresh.record(fx.id))
        #expect(loaded.parts.first?.needsRepair == true)
        let remainingTexts = loaded.chunks[0]?.sentences?.map(\.text) ?? []
        #expect(!remainingTexts.contains("Secret erased sentence"))
        #expect(remainingTexts.contains("Kept sentence"))
        // Explicit empty `[]` on `audioUploadedParts` must survive overlay round-trip without collapsing to `nil`.
        #expect(loaded.chunks[1]?.audioUploadedParts == [])
    }
}
