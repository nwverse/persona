import Foundation
import os
#if os(iOS) && canImport(Sentry)
@preconcurrency import Sentry
import MetricKit
import QuartzCore
import UIKit
#endif

/// One hub message's synchronous work on the main thread, begun by `SDKOperations.beginLanding`: only the outermost of
/// nested landings is recorded.
nonisolated struct SDKLandingToken: Sendable {
    let source: String
    let land: String
    let start: Date
    let t0: Double
    let outer: Bool
}

/// Where the app tells `SDKOperations` what happens (#40918). Each is a no-op unless the SDK runs (iOS); none reads more
/// than a count, a flag or a code-chosen name.
extension SDKOperations {
    /// The page in front, as `SDKTelemetry.screen` hears it (a code-chosen name), closed to `values["page"]`.
    private static let page = OSAllocatedUnfairLock<String>(initialState: "other")

    static func screen(_ name: String) {
        let p = closed("page", name) ?? "other"
        page.withLock { $0 = p }
    }

    static var currentPage: String { page.withLock { $0 } }

    /// The stores a message of each kind changes when it lands (a read passes its own).
    static let landStores: [String: Set<String>] = [
        "sessions": ["sessions"], "assistant_feed": ["feed"], "task_plan": ["feed"], "interaction": ["interactions"],
        "counts": ["counts"], "todos": [], "inbox": [], "hello": [], "items": [], "live": [], "machines": [],
    ]

    @MainActor static func started() {
        #if os(iOS) && canImport(Sentry)
        #if DEBUG
        // `-telemetryOperations NO`: the same build without these, to measure what they cost (#40918).
        if UserDefaults.standard.object(forKey: "telemetryOperations") as? Bool == false { return }
        #endif
        guard Live.shared == nil else { return }
        let live = Live()
        Live.shared = live
        live.start()
        #endif
    }

    @MainActor static func stopped() {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.stop()
        Live.shared = nil
        #endif
    }

    /// A hub message (`source` `ws`) or a read's answer (`read`) starts landing on the main thread.
    @MainActor static func beginLanding(_ source: String, _ land: String) -> SDKLandingToken? {
        #if os(iOS) && canImport(Sentry)
        return Live.shared?.beginLanding(source, land)
        #else
        return nil
        #endif
    }

    /// The landing `token` began has done its synchronous work; `changed`: the stores it changed (else its kind's).
    @MainActor static func endLanding(_ token: SDKLandingToken?, changed: Set<String>? = nil, rows: Int = 0) {
        #if os(iOS) && canImport(Sentry)
        guard let token else { return }
        Live.shared?.endLanding(token, changed: changed ?? landStores[token.land] ?? [], rows: rows)
        #endif
    }

    /// A conversation is being opened (`kind`: `assistant` or `agent`).
    @MainActor static func chatSwitchBegan(kind: String) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.switchBegan(kind: kind)
        #endif
    }

    /// The next conversation opened comes from a link or a notification.
    @MainActor static func switchInput(_ input: String) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.inputHint = (input, CACurrentMediaTime())
        #endif
    }

    /// The opened conversation's lines are there (`count` of them).
    @MainActor static func chatLinesReady(_ count: Int) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.linesReady(count)
        #endif
    }

    /// The opened conversation's first rows are on screen.
    @MainActor static func chatDrawn(lines: Int, streaming: Bool) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.drawn(lines: lines, streaming: streaming)
        #endif
    }

    /// The transcript's scrolling: a finger on it (`dragging`), or still (`idle`).
    @MainActor static func chatScroll(dragging: Bool, idle: Bool, lines: Int, streaming: Bool) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.scroll(dragging: dragging, idle: idle, lines: lines, streaming: streaming)
        #endif
    }

    /// Older history was asked for while scrolling.
    @MainActor static func olderLoaded() {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.older = true
        #endif
    }

    /// An action bar appeared (+1) or went (-1).
    @MainActor static func barShown(_ delta: Int) {
        #if os(iOS) && canImport(Sentry)
        if let live = Live.shared { live.bars = max(0, live.bars + delta) }
        #endif
    }
}

#if os(iOS) && canImport(Sentry)
extension SDKOperations {
    /// The recorder while the SDK runs, on the main actor.
    @MainActor final class Live: NSObject, MXMetricManagerSubscriber {
        static var shared: Live?

        /// An operation (`chat.switch`, `chat.scroll`, `composer.input`) in progress: its live transaction (so the SDK
        /// counts its frames and profiles it) and what it gathered.
        final class Op {
            let name: String
            let tx: any Span
            let t0: Double
            var data: [String: Any] = [:]
            var intervals: [Double] = []
            var keys: [Double] = []
            var pendingKey: Double?
            init(name: String, tx: any Span, t0: Double) { self.name = name; self.tx = tx; self.t0 = t0 }
        }

        private var switching: Op?
        private var switchGeneration = 0
        private var scrolling: Op?
        private var typing: Op?
        private var typingEnd: DispatchWorkItem?
        private var typingMenu = "none"
        var inputHint: (String, Double)?
        var older = false
        var bars = 0
        private let startedAt = CACurrentMediaTime()

        private var depth = 0
        private var pending: [(SDKLandingToken, Double, Double, Set<String>, Int)] = []
        private var collector = Collector()
        private var dataTx: (any Span)?
        private var windowGeneration = 0
        private var observer: CFRunLoopObserver?
        private var link: CADisplayLink?
        private var lastFrame: Double?
        /// Each operation's recordings in the current minute, and how many were left out.
        private var budget: [String: (minute: Int, recorded: Int, skipped: Int)] = [:]
        private static let perMinute = ["chat.switch": 30, "chat.scroll": 10, "composer.input": 10]

        func start() {
            let obs = CFRunLoopObserverCreateWithHandler(kCFAllocatorDefault, CFRunLoopActivity.beforeWaiting.rawValue, true,
                                                         2_100_000) { [weak self] _, _ in
                MainActor.assumeIsolated { self?.idle() }
            }
            if let obs { CFRunLoopAddObserver(CFRunLoopGetMain(), obs, .commonModes); observer = obs }
            // UIKit posts both on the main thread, which calls these at once.
            NotificationCenter.default.addObserver(self, selector: #selector(textChanged(_:)),
                                                   name: UITextView.textDidChangeNotification, object: nil)
            NotificationCenter.default.addObserver(self, selector: #selector(wentToBackground(_:)),
                                                   name: UIApplication.didEnterBackgroundNotification, object: nil)
            MXMetricManager.shared.add(self)
        }

        func stop() {
            background()
            if let observer { CFRunLoopRemoveObserver(CFRunLoopGetMain(), observer, .commonModes) }
            observer = nil
            NotificationCenter.default.removeObserver(self)
            MXMetricManager.shared.remove(self)
        }

        @objc private func textChanged(_ note: Notification) {
            guard let view = note.object as? ComposerTextView else { return }
            key(view.text ?? "")
        }

        @objc private func wentToBackground(_ note: Notification) { background() }

        // MARK: Operations

        private func allowed(_ name: String) -> Int? {
            let minute = Int(CACurrentMediaTime() / 60)
            var b = budget[name] ?? (minute, 0, 0)
            if b.minute != minute { b = (minute, 0, b.skipped) }
            guard b.recorded < (Self.perMinute[name] ?? 10) else { b.skipped += 1; budget[name] = b; return nil }
            let skipped = b.skipped
            budget[name] = (minute, b.recorded + 1, 0)
            return skipped
        }

        private func begin(_ name: String) -> Op? {
            guard let skipped = allowed(name) else { return nil }
            let op = Op(name: name, tx: SentrySDK.startTransaction(name: name, operation: "ui.action"), t0: CACurrentMediaTime())
            op.data["page"] = SDKOperations.currentPage
            if skipped > 0 { op.data["skipped"] = skipped }
            frames(on: true)
            return op
        }

        private func finish(_ op: Op, cancelled: Bool = false) {
            var data = op.data
            data["status"] = cancelled ? "cancelled" : "ok"
            for (k, v) in SDKOperations.frameStats(op.intervals) { data[k] = v }
            if op.name == "composer.input" { for (k, v) in SDKOperations.keyStats(op.keys) { data[k] = v } }
            for (k, v) in SDKOperations.sanitized(op.name, data) { op.tx.setData(value: v, key: k) }
            op.tx.finish(status: cancelled ? .cancelled : .ok)
            frames(on: switching != nil || scrolling != nil || typing != nil)
        }

        func switchBegan(kind: String) {
            if let open = switching { switching = nil; finish(open, cancelled: true) }
            guard let op = begin("chat.switch") else { return }
            let now = CACurrentMediaTime()
            let hinted = inputHint.flatMap { now - $0.1 < 3 ? $0.0 : nil }
            inputHint = nil
            op.data["input"] = hinted ?? (now - startedAt < 10 ? "restore" : "tap")
            op.data["kind"] = kind
            op.data["conv_bucket"] = SDKOperations.bucket(AppModel.shared.allSessions.count, SDKOperations.conversationEdges)
            switching = op
            switchGeneration += 1
            let generation = switchGeneration
            DispatchQueue.main.asyncAfter(deadline: .now() + 15) { [weak self] in
                MainActor.assumeIsolated {
                    guard let self, self.switchGeneration == generation, let open = self.switching else { return }
                    self.switching = nil
                    self.finish(open, cancelled: true)
                }
            }
        }

        func linesReady(_ count: Int) {
            guard let op = switching, op.data["t.data"] == nil, count > 0 else { return }
            let ms = (CACurrentMediaTime() - op.t0) * 1000
            op.data["t.data"] = ms
            op.data["cached"] = ms <= 100 // there before a read could have come back: what the app held
        }

        func drawn(lines: Int, streaming: Bool) {
            guard let op = switching else { return }
            op.data["t.paint"] = (CACurrentMediaTime() - op.t0) * 1000
            op.data["lines_bucket"] = SDKOperations.bucket(lines, SDKOperations.lineEdges)
            op.data["streaming"] = streaming
            switching = nil
            finish(op)
        }

        func scroll(dragging: Bool, idle: Bool, lines: Int, streaming: Bool) {
            if dragging, scrolling == nil, let op = begin("chat.scroll") {
                older = false
                op.data["streaming"] = streaming
                scrolling = op
            }
            if idle, let op = scrolling {
                op.data["lines_bucket"] = SDKOperations.bucket(lines, SDKOperations.lineEdges)
                op.data["older"] = older
                scrolling = nil
                finish(op)
            }
        }

        private func key(_ text: String) {
            if typing == nil {
                guard let op = begin("composer.input") else { return }
                typing = op
                typingMenu = "none"
            }
            guard let op = typing else { return }
            op.pendingKey = CACurrentMediaTime()
            let menu = Self.menu(text)
            if menu == "slash" || (menu == "mention" && typingMenu == "none") { typingMenu = menu }
            op.data["menu"] = typingMenu
            op.data["len_bucket"] = SDKOperations.bucket(text.count, SDKOperations.lengthEdges)
            typingEnd?.cancel()
            let end = DispatchWorkItem { [weak self] in MainActor.assumeIsolated { self?.endTyping() } }
            typingEnd = end
            DispatchQueue.main.asyncAfter(deadline: .now() + 1, execute: end)
            if CACurrentMediaTime() - op.t0 > 60 { endTyping() }
        }

        private func endTyping() {
            typingEnd?.cancel()
            typingEnd = nil
            guard let op = typing else { return }
            typing = nil
            finish(op)
        }

        /// The menu the text calls up, from its shape only: a leading `/`, or an `@` word last.
        static func menu(_ text: String) -> String {
            if text.hasPrefix("/") { return "slash" }
            if let at = text.lastIndex(of: "@"), !text[at...].contains(where: \.isWhitespace) { return "mention" }
            return "none"
        }

        private func background() {
            if let op = switching { switching = nil; finish(op, cancelled: true) }
            if let op = scrolling { scrolling = nil; finish(op, cancelled: true) }
            endTyping()
            closeWindow()
        }

        // MARK: Frames (only while an operation runs)

        private func frames(on: Bool) {
            if on, link == nil {
                let l = CADisplayLink(target: self, selector: #selector(frame(_:)))
                l.add(to: .main, forMode: .common)
                link = l
                lastFrame = nil
            } else if !on, let l = link {
                l.invalidate()
                link = nil
            }
        }

        @objc private func frame(_ link: CADisplayLink) {
            let t = link.timestamp
            if let last = lastFrame {
                let ms = (t - last) * 1000
                for op in [switching, scrolling, typing].compactMap({ $0 }) where op.intervals.count < 2000 { op.intervals.append(ms) }
            }
            lastFrame = t
        }

        // MARK: Data landing

        func beginLanding(_ source: String, _ land: String) -> SDKLandingToken {
            defer { depth += 1 }
            return SDKLandingToken(source: source, land: land, start: .now, t0: CACurrentMediaTime(), outer: depth == 0)
        }

        func endLanding(_ token: SDKLandingToken, changed: Set<String>, rows: Int) {
            depth = max(0, depth - 1)
            guard token.outer else { return }
            let end = CACurrentMediaTime()
            pending.append((token, (end - token.t0) * 1000, end, changed, rows))
        }

        /// The main thread is about to wait: after the commit of what the landings and keys changed.
        private func idle() {
            let now = CACurrentMediaTime()
            if let op = typing, let k = op.pendingKey { op.keys.append((now - k) * 1000); op.pendingKey = nil }
            guard !pending.isEmpty else { return }
            let landed = pending
            pending = []
            let inOperation = switching != nil || scrolling != nil || typing != nil
            for (token, mainMS, end, changed, rows) in landed {
                let l = Landing(source: token.source, land: token.land, changed: changed, rows: rows, start: token.start,
                                mainMS: mainMS, renderMS: (now - end) * 1000, page: SDKOperations.currentPage, bar: bars > 0,
                                inOperation: inOperation)
                if let window = collector.take(l) { send(window) }
                openWindowIfNeeded()
            }
        }

        private func openWindowIfNeeded() {
            guard dataTx == nil, let start = collector.start else { return }
            let tx = SentrySDK.startTransaction(name: "app.data", operation: "app.data")
            tx.startTimestamp = start
            dataTx = tx
            windowGeneration += 1
            let generation = windowGeneration
            DispatchQueue.main.asyncAfter(deadline: .now() + SDKOperations.collectFor) { [weak self] in
                MainActor.assumeIsolated {
                    guard let self, self.windowGeneration == generation else { return }
                    self.closeWindow()
                }
            }
        }

        private func closeWindow() {
            if let window = collector.close(at: .now) { send(window) }
            if let tx = dataTx { dataTx = nil; tx.finish() }
        }

        /// The window's span and its landings as child spans (made now, with their own times).
        private func send(_ window: Collected) {
            guard let tx = dataTx else { return }
            dataTx = nil
            for child in window.children {
                let s = tx.startChild(operation: "push.land", description: SDKOperations.closed("land", child.land) ?? "other")
                s.startTimestamp = child.start
                for (k, v) in child.data { s.setData(value: v, key: k) }
                s.timestamp = child.start.addingTimeInterval((child.mainMS + child.renderMS) / 1000)
                s.finish()
            }
            for (k, v) in window.data { tx.setData(value: v, key: k) }
            tx.timestamp = window.end
            tx.finish()
        }

        // MARK: MetricKit's daily metrics

        nonisolated func didReceive(_ payloads: [MXMetricPayload]) {
            for p in payloads {
                let d = SDKOperations.sanitized("metrickit.daily", Self.daily(p))
                let tx = SentrySDK.startTransaction(name: "metrickit.daily", operation: "metrickit")
                tx.startTimestamp = p.timeStampBegin
                for (k, v) in d { tx.setData(value: v, key: k) }
                tx.timestamp = p.timeStampEnd
                tx.finish()
            }
        }

        /// A day's metrics as counts and durations: the scroll hitch ratio, the hangs (how many, how long, how many over a
        /// second), the launch's time to first draw and the resume time.
        nonisolated static func daily(_ p: MXMetricPayload) -> [String: Any] {
            var d: [String: Any] = ["days": p.timeStampEnd.timeIntervalSince(p.timeStampBegin) / 86_400]
            if let ratio = p.animationMetrics?.scrollHitchTimeRatio { d["scroll_hitch_ms_per_s"] = ratio.value }
            if let hangs = p.applicationResponsivenessMetrics?.histogrammedApplicationHangTime {
                let b = buckets(hangs)
                d["hangs"] = b.reduce(0) { $0 + $1.count }
                d["hang_ms"] = b.reduce(0.0) { $0 + Double($1.count) * ($1.low + $1.high) / 2 }
                d["hangs_over_1s"] = b.filter { $0.low >= 1000 }.reduce(0) { $0 + $1.count }
            }
            if let launch = p.applicationLaunchMetrics?.histogrammedTimeToFirstDraw {
                let b = buckets(launch)
                if let p50 = median(b) { d["launch_ms_p50"] = p50 }
                if let top = b.last(where: { $0.count > 0 })?.high { d["launch_ms_max"] = top }
            }
            if let resume = p.applicationLaunchMetrics?.histogrammedApplicationResumeTime, let p50 = median(buckets(resume)) {
                d["resume_ms_p50"] = p50
            }
            return d
        }

        nonisolated private static func buckets(_ h: MXHistogram<UnitDuration>) -> [(low: Double, high: Double, count: Int)] {
            var out: [(low: Double, high: Double, count: Int)] = []
            for case let b as MXHistogramBucket<UnitDuration> in h.bucketEnumerator {
                out.append((low: b.bucketStart.converted(to: .milliseconds).value, high: b.bucketEnd.converted(to: .milliseconds).value,
                            count: b.bucketCount))
            }
            return out.sorted { $0.low < $1.low }
        }

        nonisolated private static func median(_ b: [(low: Double, high: Double, count: Int)]) -> Double? {
            let total = b.reduce(0) { $0 + $1.count }
            guard total > 0 else { return nil }
            var seen = 0
            for x in b { seen += x.count; if seen * 2 >= total { return (x.low + x.high) / 2 } }
            return nil
        }
    }
}
#endif
