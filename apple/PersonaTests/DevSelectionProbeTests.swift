import Foundation
import Testing
import UIKit
@testable import Persona

/// Developing Persona's selection-drift probe: a ring of the newest samples, nothing installed or recorded unless the
/// switch started it, a handle's drag sampled from the touch to after the lift, and only geometry in what it writes.
@Suite(.serialized) @MainActor struct DevSelectionProbeTests {
    /// What the probe wrote.
    private final class Sink: @unchecked Sendable {
        private let lock = NSLock()
        private var written: [[String: Any]] = []
        func add(_ fields: [String: Any]) { lock.withLock { written.append(fields) } }
        var lines: [[String: Any]] { lock.withLock { written } }
    }

    /// A page as the probe meets it: a scroll view taller than its window holding a label with a key in it, and a
    /// selection handle (the system's grabber, found by its identifier) over the label.
    @MainActor private struct Page {
        let window: UIWindow
        let scroll: UIScrollView
        let handle: UIView

        init() {
            window = UIWindow(frame: CGRect(x: 0, y: 0, width: 400, height: 800))
            scroll = UIScrollView(frame: window.bounds)
            scroll.contentSize = CGSize(width: 400, height: 4000)
            scroll.contentOffset = CGPoint(x: 0, y: 1200)
            window.addSubview(scroll)
            let label = UILabel(frame: CGRect(x: 20, y: 1500, width: 360, height: 40))
            label.text = "relay key sk-live-PLACEHOLDER-1234"
            label.accessibilityLabel = label.text
            scroll.addSubview(label)
            handle = UIView(frame: CGRect(x: 120, y: 1530, width: 16, height: 16))
            handle.accessibilityIdentifier = "com.apple.text.grabber.trailing"
            scroll.addSubview(handle)
        }

        /// The handle's middle in the window.
        var knob: CGPoint {
            let r = handle.convert(handle.bounds, to: window)
            return CGPoint(x: r.midX, y: r.midY)
        }
    }

    private static let quick = DevSelectionProbe.Tuning(rate: 30, capacity: 5, tail: 0.5, reach: 30)

    // MARK: The ring

    @Test func theRingKeepsTheNewestInOrderAndCountsTheRest() {
        var ring = DevRing<Int>(capacity: 3)
        #expect(ring.isEmpty)
        for n in 1...2 { ring.append(n) }
        #expect(ring.elements == [1, 2])
        #expect(ring.dropped == 0)
        for n in 3...7 { ring.append(n) }
        #expect(ring.elements == [5, 6, 7], "oldest first, newest kept")
        #expect(ring.count == 3)
        #expect(ring.dropped == 4)
        ring.removeAll()
        #expect(ring.isEmpty && ring.dropped == 0)
        ring.append(9)
        #expect(ring.elements == [9])
    }

    // MARK: Gating

    @Test func offItWatchesNoWindowAndRecordsNothing() {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        #expect(!probe.isEnabled)
        probe.watch(page.window)
        #expect(page.window.gestureRecognizers?.contains { $0 is DevSelectionProbe.Watcher } != true, "a recognizer on a window while off")
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.touchEnded(now: 0.1)
        probe.sample(now: 5)
        #expect(sink.lines.isEmpty)
        #expect(probe.watchedWindows == 0)
    }

    @Test func stoppedItTakesItsRecognizersOffAndDropsADragUnderWay() {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        probe.watch(page.window)
        #expect(page.window.gestureRecognizers?.contains { $0 is DevSelectionProbe.Watcher } == true)
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.stop()
        #expect(!probe.isEnabled)
        #expect(page.window.gestureRecognizers?.contains { $0 is DevSelectionProbe.Watcher } != true, "the recognizer stays after stop")
        probe.touchEnded(now: 0.1)
        probe.sample(now: 5)
        #expect(sink.lines.isEmpty, "a stopped probe wrote a drag")
    }

    @Test func aTouchAwayFromAHandleIsNotADrag() {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: CGPoint(x: 300, y: 100), in: page.window, now: 0)
        probe.touchEnded(now: 0.1)
        probe.sample(now: 5)
        #expect(sink.lines.isEmpty, "a touch on the page was sampled as a handle's drag")
    }

    // MARK: A drag

    @Test func aHandlesDragIsSampledUntilAfterTheLiftAndWrittenOnce() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        let start = page.knob
        probe.touchBegan(at: start, in: page.window, now: 10)
        probe.touchMoved(to: CGPoint(x: start.x, y: start.y - 40))
        page.scroll.contentOffset.y = 1100 // the page moves while the finger is held
        probe.sample(now: 10.1)
        probe.sample(now: 10.2)
        probe.touchEnded(now: 10.25)
        page.scroll.contentOffset.y = 1000 // and goes on moving after the lift
        probe.sample(now: 10.5)
        #expect(sink.lines.isEmpty, "written before its tail was over")
        probe.sample(now: 10.8)

        #expect(sink.lines.count == 1)
        let line = try #require(sink.lines.first)
        #expect(line["host"] as? String == "stack")
        #expect(line["columns"] as? [String] == DevSelectionSample.columns)
        let samples = try #require(line["samples"] as? [[Any]])
        #expect(samples.count == 4, "the touch, two while held, one in the tail")
        let column = { (name: String) in DevSelectionSample.columns.firstIndex(of: name)! }
        #expect(samples.map { $0[column("offset_y")] as? Double } == [1200, 1100, 1100, 1000])
        #expect(samples.map { $0[column("touching")] as? Bool } == [true, true, true, false])
        #expect(samples[1][column("finger_y")] as? Double == Double(start.y - 40))
        #expect(samples[0][column("content_height")] as? Double == 4000)
        #expect(samples.allSatisfy { $0[column("handle")] is [Double] }, "the handle's frame is missing")
        #expect((line["duration_ms"] as? Int ?? 0) >= 800)
    }

    @Test func aLongDragKeepsItsNewestSamples() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        for n in 1...20 { probe.sample(now: Double(n) / 30) }
        probe.touchEnded(now: 1)
        probe.sample(now: 2)
        let line = try #require(sink.lines.first)
        #expect((line["samples"] as? [[Any]])?.count == Self.quick.capacity)
        #expect(line["dropped"] as? Int == 21 - Self.quick.capacity, "the touch's sample and 20 more, the newest kept")
    }

    // MARK: No text

    @Test func nothingThePageSaysReachesTheLine() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.sample(now: 0.1)
        probe.touchEnded(now: 0.2)
        probe.sample(now: 1)
        let line = try #require(sink.lines.first)
        let json = String(decoding: try JSONSerialization.data(withJSONObject: line), as: UTF8.self)
        #expect(!json.contains("PLACEHOLDER") && !json.contains("relay") && !json.contains("grabber"), "\(json)")
        #expect(Set(line.keys) == ["host", "duration_ms", "dropped", "columns", "samples"])
        #expect(DevSelectionProbe.Host.allCases.map(\.rawValue).contains(line["host"] as? String ?? ""))
        // Every value in a sample is a number, yes / no, a frame's four numbers or nothing.
        for sample in line["samples"] as? [[Any]] ?? [] {
            for value in sample {
                let ok = value is Int || value is Double || value is Bool || value is NSNull || value is [Double]
                #expect(ok, "a sample holds \(type(of: value))")
            }
        }
    }

    @Test func aSampleHasNoTextField() {
        let sample = DevSelectionSample(ms: 0, touching: true, fingerX: 0, fingerY: 0, offsetY: 0, contentHeight: 0, viewHeight: 0,
                                        insetTop: 0, insetBottom: 0, safeTop: 0, safeBottom: 0,
                                        handle: .init(.zero), loupe: nil, tabBar: nil)
        func strings(_ value: Any) -> [String] {
            if value is String { return ["\(value)"] }
            return Mirror(reflecting: value).children.flatMap { strings($0.value) }
        }
        #expect(strings(sample).isEmpty, "a sample can carry text")
        #expect(Mirror(reflecting: sample).children.count == DevSelectionSample.columns.count)
    }

    // MARK: Into the package

    @Test func theRecorderWritesTheDragAsOneLineOnTheScreenInFront() throws {
        let dir = FileManager.default.temporaryDirectory.appending(path: "dev-selection-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: dir) }
        let recorder = DevRecorder(store: DevStore(directory: dir), build: "1")
        recorder.selectionDrag(["host": "list"])
        recorder.settle()
        #expect(recorder.store.eventFiles().isEmpty, "written while the switch is off")
        recorder.start(active: true, page: "settings", device: .init())
        recorder.selectionDrag(["host": "list", "samples": [[0, true]]])
        recorder.settle()
        let lines = recorder.store.eventFiles().flatMap { url in
            ((try? String(contentsOf: url, encoding: .utf8)) ?? "").split(separator: "\n").compactMap {
                (try? JSONSerialization.jsonObject(with: Data($0.utf8))) as? [String: Any]
            }
        }
        let drag = try #require(lines.first { $0["kind"] as? String == "selection_drag" })
        #expect(drag["page"] as? String == "settings")
        #expect(drag["host"] as? String == "list")
    }
}
