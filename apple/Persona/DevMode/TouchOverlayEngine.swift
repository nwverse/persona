import CoreGraphics
import Foundation

/// Local device preference for Settings › About › Developing Persona › Show Touches (iOS screen-recording aid).
/// Defaults to off and stays local to this device.
nonisolated enum TouchOverlayPrefs {
    static let enabledKey = "dev.showTouches"
    static let defaultEnabled = false

    static func isEnabled(defaults: UserDefaults = .standard) -> Bool {
        guard defaults.object(forKey: enabledKey) != nil else { return defaultEnabled }
        return defaults.bool(forKey: enabledKey)
    }

    static func setEnabled(_ enabled: Bool, defaults: UserDefaults = .standard) {
        defaults.set(enabled, forKey: enabledKey)
    }
}

/// Stable identifier for one live finger touch tracked by `TouchOverlayEngine`.
nonisolated struct TouchOverlayID: Hashable, Sendable {
    let rawValue: UInt64

    init(rawValue: UInt64) {
        self.rawValue = rawValue
    }

    init(_ object: AnyObject) {
        self.rawValue = UInt64(UInt(bitPattern: ObjectIdentifier(object)))
    }
}

/// Stable identifier for the source window delivering touches.
nonisolated struct TouchOverlayWindowID: Hashable, Sendable {
    let rawValue: UInt64

    init(rawValue: UInt64) {
        self.rawValue = rawValue
    }

    init(_ object: AnyObject) {
        self.rawValue = UInt64(UInt(bitPattern: ObjectIdentifier(object)))
    }
}

/// Timing and retention parameters for `TouchOverlayEngine`.
nonisolated struct TouchOverlayConfig: Equatable, Sendable {
    var trailLifetime: TimeInterval
    var fadeDuration: TimeInterval
    var pressDuration: TimeInterval
    var pressInitialScale: CGFloat
    var releaseFinalScale: CGFloat
    var maxTrailPoints: Int
    var minSampleDistance: CGFloat
    var staleActiveTimeout: TimeInterval

    init(
        trailLifetime: TimeInterval = Theme.TouchOverlay.trailLifetime,
        fadeDuration: TimeInterval = Theme.TouchOverlay.fadeDuration,
        pressDuration: TimeInterval = Theme.TouchOverlay.pressDuration,
        pressInitialScale: CGFloat = Theme.TouchOverlay.pressInitialScale,
        releaseFinalScale: CGFloat = Theme.TouchOverlay.releaseFinalScale,
        maxTrailPoints: Int = Theme.TouchOverlay.maxTrailPoints,
        minSampleDistance: CGFloat = Theme.TouchOverlay.minSampleDistance,
        staleActiveTimeout: TimeInterval = Theme.TouchOverlay.staleActiveTimeout
    ) {
        self.trailLifetime = max(0, trailLifetime)
        self.fadeDuration = max(0, fadeDuration)
        self.pressDuration = max(0, pressDuration)
        self.pressInitialScale = pressInitialScale
        self.releaseFinalScale = releaseFinalScale
        self.maxTrailPoints = max(1, maxTrailPoints)
        self.minSampleDistance = max(0, minSampleDistance)
        self.staleActiveTimeout = max(1, staleActiveTimeout)
    }
}

/// One sampled position along a finger's drag path.
nonisolated struct TouchTrailSample: Equatable, Sendable {
    let point: CGPoint
    let timestamp: TimeInterval
}

/// Lifecycle phase of a tracked touch.
nonisolated enum TouchOverlayPhase: Equatable, Sendable {
    case active
    case ending(endedAt: TimeInterval)

    var isActive: Bool {
        if case .active = self { return true }
        return false
    }
}

/// State held per finger until its fade-out finishes.
nonisolated struct TouchOverlayTrack: Equatable, Sendable {
    let id: TouchOverlayID
    let windowID: TouchOverlayWindowID
    var location: CGPoint
    let startedAt: TimeInterval
    var lastUpdatedAt: TimeInterval
    var phase: TouchOverlayPhase
    var trail: [TouchTrailSample]
}

/// One rendered segment along a touch's fading swipe trail.
nonisolated struct TouchTrailSegment: Equatable, Sendable {
    let start: CGPoint
    let end: CGPoint
    /// Normalized opacity factor in `0...1` (scaled by `Theme.TouchOverlay.trailMaxOpacity` when drawn).
    let opacity: Double
    /// Normalized width factor in `trailTailWidthScale...1.0`.
    let widthScale: CGFloat
}

/// Frame snapshot for one touch indicator and its fading trail.
nonisolated struct TouchOverlayRenderState: Equatable, Sendable {
    let id: TouchOverlayID
    let location: CGPoint
    let opacity: Double
    let scale: CGFloat
    let isEnding: Bool
    let trailSegments: [TouchTrailSegment]
}

/// Pure, deterministic touch lifecycle and trail state machine.
/// Tracks simultaneous multi-touch points, coalesces and bounds trail samples, fades ended/cancelled touches,
/// and expires stale touches so no orphaned indicator can linger.
nonisolated struct TouchOverlayEngine: Sendable {
    let config: TouchOverlayConfig
    private(set) var tracks: [TouchOverlayID: TouchOverlayTrack] = [:]
    private var order: [TouchOverlayID] = []

    init(config: TouchOverlayConfig = TouchOverlayConfig()) {
        self.config = config
    }

    /// True when no active or fading touches remain (display link and overlay window can sleep).
    var isIdle: Bool { tracks.isEmpty }

    /// Count of touches currently pressed on screen.
    var activeCount: Int {
        tracks.values.reduce(into: 0) { count, track in
            if track.phase.isActive { count += 1 }
        }
    }

    /// Total count of active plus fading touches.
    var trackCount: Int { tracks.count }

    /// Starts tracking a touch at `point`. A duplicate `id` replaces its previous state cleanly.
    mutating func begin(
        id: TouchOverlayID,
        windowID: TouchOverlayWindowID,
        at point: CGPoint,
        now: TimeInterval
    ) {
        guard Self.isValidPoint(point) else { return }
        if tracks[id] == nil {
            order.append(id)
        }
        tracks[id] = TouchOverlayTrack(
            id: id,
            windowID: windowID,
            location: point,
            startedAt: now,
            lastUpdatedAt: now,
            phase: .active,
            trail: [TouchTrailSample(point: point, timestamp: now)]
        )
    }

    /// Updates an active touch's location and appends a coalesced trail sample when travel exceeds `minSampleDistance`.
    mutating func move(id: TouchOverlayID, at point: CGPoint, now: TimeInterval) {
        guard Self.isValidPoint(point), var track = tracks[id], track.phase.isActive else { return }
        track.location = point
        track.lastUpdatedAt = max(track.lastUpdatedAt, now)
        Self.pruneTrail(&track.trail, now: now, lifetime: config.trailLifetime)

        if let last = track.trail.last {
            let distance = hypot(point.x - last.point.x, point.y - last.point.y)
            if distance >= config.minSampleDistance {
                track.trail.append(TouchTrailSample(point: point, timestamp: now))
            }
        } else {
            track.trail.append(TouchTrailSample(point: point, timestamp: now))
        }

        if track.trail.count > config.maxTrailPoints {
            track.trail.removeFirst(track.trail.count - config.maxTrailPoints)
        }
        tracks[id] = track
    }

    /// Transitions an active touch to fade-out after finger lift.
    mutating func end(id: TouchOverlayID, at point: CGPoint? = nil, now: TimeInterval) {
        guard var track = tracks[id], track.phase.isActive else { return }
        if let point, Self.isValidPoint(point) {
            track.location = point
            if let last = track.trail.last {
                let distance = hypot(point.x - last.point.x, point.y - last.point.y)
                if distance >= config.minSampleDistance {
                    track.trail.append(TouchTrailSample(point: point, timestamp: now))
                    if track.trail.count > config.maxTrailPoints {
                        track.trail.removeFirst(track.trail.count - config.maxTrailPoints)
                    }
                }
            }
        }
        track.lastUpdatedAt = max(track.lastUpdatedAt, now)
        track.phase = .ending(endedAt: now)
        tracks[id] = track
    }

    /// Transitions an active touch to fade-out after system or gesture cancellation.
    mutating func cancel(id: TouchOverlayID, now: TimeInterval) {
        end(id: id, at: nil, now: now)
    }

    /// Keeps an active stationary touch alive (e.g., during a long push-to-talk hold) while its `UITouch` is still live.
    mutating func heartbeat(id: TouchOverlayID, now: TimeInterval) {
        guard var track = tracks[id], track.phase.isActive else { return }
        track.lastUpdatedAt = max(track.lastUpdatedAt, now)
        tracks[id] = track
    }

    /// Cancels every active touch originating from `windowID` (e.g., when a sheet or popover window hides).
    mutating func cancelWindow(_ windowID: TouchOverlayWindowID, now: TimeInterval) {
        for id in order {
            guard var track = tracks[id], track.windowID == windowID, track.phase.isActive else { continue }
            track.lastUpdatedAt = max(track.lastUpdatedAt, now)
            track.phase = .ending(endedAt: now)
            tracks[id] = track
        }
    }

    /// Cancels every active touch across all windows.
    mutating func cancelAll(now: TimeInterval) {
        for id in order {
            guard var track = tracks[id], track.phase.isActive else { continue }
            track.lastUpdatedAt = max(track.lastUpdatedAt, now)
            track.phase = .ending(endedAt: now)
            tracks[id] = track
        }
    }

    /// Clears swipe trails while keeping active fingertip positions (used on rotation or fold/unfold resize).
    mutating func clearTrails(now: TimeInterval) {
        for id in order {
            guard var track = tracks[id] else { continue }
            if track.phase.isActive {
                track.trail = [TouchTrailSample(point: track.location, timestamp: now)]
                tracks[id] = track
            } else {
                tracks.removeValue(forKey: id)
            }
        }
        order.removeAll { tracks[$0] == nil }
    }

    /// Immediately wipes all tracked touches and trails (used on toggle-off, resign active, or backgrounding).
    mutating func removeAll() {
        tracks.removeAll(keepingCapacity: false)
        order.removeAll(keepingCapacity: false)
    }

    /// Prunes expired trail samples, removes finished fade-outs, and expires stale active touches.
    mutating func prune(now: TimeInterval) {
        guard !tracks.isEmpty else { return }
        var removedAny = false
        for id in order {
            guard var track = tracks[id] else { continue }
            Self.pruneTrail(&track.trail, now: now, lifetime: config.trailLifetime)
            switch track.phase {
            case .active:
                if now - track.lastUpdatedAt >= config.staleActiveTimeout {
                    tracks.removeValue(forKey: id)
                    removedAny = true
                } else {
                    tracks[id] = track
                }
            case .ending(let endedAt):
                let elapsed = max(0, now - endedAt)
                if config.fadeDuration <= 0 || elapsed >= config.fadeDuration {
                    tracks.removeValue(forKey: id)
                    removedAny = true
                } else {
                    tracks[id] = track
                }
            }
        }
        if removedAny {
            order.removeAll { tracks[$0] == nil }
        }
    }

    /// Computes render states in insertion order for the current frame.
    func renderStates(at now: TimeInterval, reduceMotion: Bool = false) -> [TouchOverlayRenderState] {
        guard !order.isEmpty else { return [] }
        var result: [TouchOverlayRenderState] = []
        result.reserveCapacity(order.count)

        for id in order {
            guard let track = tracks[id] else { continue }
            let opacity: Double
            let scale: CGFloat
            let isEnding: Bool

            switch track.phase {
            case .active:
                isEnding = false
                opacity = 1
                if reduceMotion || config.pressDuration <= 0 {
                    scale = 1
                } else {
                    let progress = Self.clamp01((now - track.startedAt) / config.pressDuration)
                    let eased = 1 - pow(1 - progress, 2)
                    scale = config.pressInitialScale + (1 - config.pressInitialScale) * CGFloat(eased)
                }
            case .ending(let endedAt):
                isEnding = true
                guard config.fadeDuration > 0 else { continue }
                let progress = Self.clamp01((now - endedAt) / config.fadeDuration)
                guard progress < 1 else { continue }
                let remaining = 1 - progress
                opacity = remaining * remaining
                if reduceMotion {
                    scale = 1
                } else {
                    scale = 1 + (config.releaseFinalScale - 1) * CGFloat(progress)
                }
            }

            guard opacity > Theme.TouchOverlay.minimumVisibleOpacity else { continue }
            let segments = Self.trailSegments(
                for: track.trail,
                now: now,
                lifetime: config.trailLifetime,
                overallOpacity: opacity
            )
            result.append(TouchOverlayRenderState(
                id: id,
                location: track.location,
                opacity: opacity,
                scale: scale,
                isEnding: isEnding,
                trailSegments: segments
            ))
        }
        return result
    }

    private static func trailSegments(
        for trail: [TouchTrailSample],
        now: TimeInterval,
        lifetime: TimeInterval,
        overallOpacity: Double
    ) -> [TouchTrailSegment] {
        guard trail.count >= 2, lifetime > 0 else { return [] }
        var segments: [TouchTrailSegment] = []
        segments.reserveCapacity(trail.count - 1)

        let tailScale = Theme.TouchOverlay.trailTailWidthScale
        let totalSegments = Double(trail.count - 1)

        for idx in 1..<trail.count {
            let start = trail[idx - 1]
            let end = trail[idx]
            let age = max(0, now - end.timestamp)
            let freshness = clamp01(1 - age / lifetime)
            let positionFactor = Double(idx) / totalSegments
            let opacity = freshness * positionFactor * overallOpacity
            guard opacity > Theme.TouchOverlay.minimumVisibleOpacity else { continue }
            let widthScale = tailScale + (1 - tailScale) * CGFloat(freshness * positionFactor)
            segments.append(TouchTrailSegment(
                start: start.point,
                end: end.point,
                opacity: opacity,
                widthScale: widthScale
            ))
        }
        return segments
    }

    private static func pruneTrail(_ trail: inout [TouchTrailSample], now: TimeInterval, lifetime: TimeInterval) {
        guard !trail.isEmpty else { return }
        if lifetime <= 0 {
            trail.removeAll(keepingCapacity: true)
            return
        }
        let cutoff = now - lifetime
        if let firstFresh = trail.firstIndex(where: { $0.timestamp >= cutoff }) {
            // Keep one anchor point immediately before `firstFresh` so the tail shrinks smoothly instead of snapping.
            let dropCount = max(0, firstFresh - 1)
            if dropCount > 0 {
                trail.removeFirst(dropCount)
            }
        } else {
            trail.removeAll(keepingCapacity: true)
        }
    }

    private static func clamp01(_ value: Double) -> Double {
        guard value.isFinite else { return 0 }
        return min(1, max(0, value))
    }

    private static func isValidPoint(_ point: CGPoint) -> Bool {
        point.x.isFinite && point.y.isFinite
    }
}
