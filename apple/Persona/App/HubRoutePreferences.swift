import Foundation
import os
import PersonaWire

extension HubRoute {
    enum Transport: String, Hashable, Sendable, CaseIterable {
        case wifi, cellular, wired, other
    }

    /// Bounded persistence of the last-connected route URL per `(group, transport)` backed by `StateCache` + an
    /// in-memory map so neither cold start nor route callbacks perform disk I/O or `UserDefaults` writes on the
    /// main actor. Purely an ordering hint: every dial still verifies the candidate against the current registry
    /// and `/api/v1/health`.
    nonisolated final class PreferenceStore: @unchecked Sendable {
        static let shared = PreferenceStore()
        static let cacheName = "hub-route-preferred"
        private static let maxGroups = 32

        private enum PendingEdit {
            case set(String)
            case clear
        }

        private struct State {
            var loaded = false
            var map: [String: [String: String]] = [:]
            var pendingEdits: [String: [String: PendingEdit]] = [:]
            var waiters: [CheckedContinuation<Void, Never>] = []
        }

        private let cacheName: String
        private let folder: URL?
        private let state = OSAllocatedUnfairLock(initialState: State())

        init(cacheName: String = cacheName, folder: URL? = nil) {
            self.cacheName = cacheName
            self.folder = folder
            CacheWrites.enqueue {
                self.loadFromDisk()
            }
        }

        /// Awaits completion of the one-time background `StateCache` load without blocking the caller's thread.
        func waitUntilLoaded() async {
            if state.withLock({ $0.loaded }) { return }
            CacheWrites.hurry()
            await withCheckedContinuation { continuation in
                let resumeNow = state.withLock { s -> Bool in
                    if s.loaded { return true }
                    s.waiters.append(continuation)
                    return false
                }
                if resumeNow { continuation.resume() }
            }
        }

        /// Pure in-memory lookup (zero disk I/O).
        func preferred(group: String, transport: Transport) -> String? {
            state.withLock { s in
                guard let urlKey = s.map[group]?[transport.rawValue], !urlKey.isEmpty else { return nil }
                return urlKey
            }
        }

        /// Pure in-memory snapshot for one group (zero disk I/O).
        func load(group: String) -> [Transport: String] {
            state.withLock { s in
                guard let perTransport = s.map[group] else { return [:] }
                var out: [Transport: String] = [:]
                for (rawTransport, urlKey) in perTransport {
                    if let transport = Transport(rawValue: rawTransport), !urlKey.isEmpty {
                        out[transport] = urlKey
                    }
                }
                return out
            }
        }

        /// Updates the in-memory cache immediately and persists off the main actor via `StateCache.saveIfChanged`.
        func save(_ urlKey: String?, group: String, transport: Transport) {
            let next = urlKey?.isEmpty == false ? urlKey : nil
            let snapshot = state.withLock { s -> [String: [String: String]]? in
                let changed = Self.apply(next, group: group, transport: transport.rawValue, to: &s.map)
                if !s.loaded {
                    var groupEdits = s.pendingEdits[group] ?? [:]
                    groupEdits[transport.rawValue] = next.map(PendingEdit.set) ?? .clear
                    s.pendingEdits[group] = groupEdits
                    return nil
                }
                return changed ? s.map : nil
            }
            if let snapshot {
                StateCache.saveIfChanged(cacheName, snapshot, in: folder)
            }
        }

        private func loadFromDisk() {
            let disk = StateCache.load(cacheName, as: [String: [String: String]].self, in: folder) ?? [:]
            let (waiters, dirtySnapshot) = state.withLock { s -> ([CheckedContinuation<Void, Never>], [String: [String: String]]?) in
                var merged = disk
                let hadPendingEdits = !s.pendingEdits.isEmpty
                for (group, edits) in s.pendingEdits {
                    for (rawTransport, edit) in edits {
                        let resolved: String? = switch edit {
                        case .set(let urlKey): urlKey
                        case .clear: nil
                        }
                        _ = Self.apply(resolved, group: group, transport: rawTransport, to: &merged)
                    }
                }
                s.map = merged
                s.pendingEdits.removeAll()
                s.loaded = true
                let waiters = s.waiters
                s.waiters.removeAll()
                return (waiters, hadPendingEdits ? merged : nil)
            }
            if let dirtySnapshot, let url = StateCache.fileURL(cacheName, in: folder),
               let data = try? CacheWrites.encoder.encode(dirtySnapshot) {
                CacheWrites.writeIfChanged(data, to: url)
            }
            for waiter in waiters { waiter.resume() }
        }

        private static func apply(
            _ urlKey: String?,
            group: String,
            transport: String,
            to all: inout [String: [String: String]]
        ) -> Bool {
            var perTransport = all[group] ?? [:]
            guard perTransport[transport] != urlKey else { return false }
            perTransport[transport] = urlKey
            if perTransport.isEmpty {
                all.removeValue(forKey: group)
            } else {
                all[group] = perTransport
                if all.count > Self.maxGroups {
                    for drop in all.keys.sorted().prefix(all.count - Self.maxGroups) where drop != group {
                        all.removeValue(forKey: drop)
                    }
                }
            }
            return true
        }
    }

    /// Verified RTT hints belong to one hub link; only the last-connected URL per transport is persisted as a cold-start
    /// ordering hint when backed by a `PreferenceStore`.
    struct Preferences {
        private struct Sample {
            var rtt: Duration
            var measured: ContinuousClock.Instant
            var deferredUntil: ContinuousClock.Instant?
        }

        private struct History {
            var samples: [String: Sample] = [:]
            var preferred: String?
        }

        private enum Reason: Equatable { case faster, activeFailed }

        private struct Challenge: Equatable {
            var active: Candidate
            var alternative: Candidate
            var transport: Transport
            var reason: Reason
        }

        private var histories: [Transport: History] = [:]
        private var previous: Challenge?
        private let persistedGroup: String?
        private let store: PreferenceStore?

        init(group: String? = nil, store: PreferenceStore? = nil) {
            self.persistedGroup = group
            self.store = store
        }

        func warmPersistedHints() async {
            await store?.waitUntilLoaded()
        }

        private func effectivePreferred(on transport: Transport) -> String? {
            if let preferred = histories[transport]?.preferred {
                return preferred
            }
            guard let persistedGroup, let store else { return nil }
            return store.preferred(group: persistedGroup, transport: transport)
        }

        func order(_ candidates: [Candidate], on transport: Transport) -> [Candidate] {
            guard candidates.count > 1, !HubRoute.usesManualOrder(candidates) else {
                return candidates
            }
            let history = histories[transport]
            let preferred = effectivePreferred(on: transport)
            guard history != nil || preferred != nil else {
                return candidates
            }
            let now = ContinuousClock.now
            let indexed = candidates.enumerated().map { index, candidate -> (index: Int, candidate: Candidate, preferred: Bool, rtt: Duration?) in
                let key = HubRoute.key(candidate.url)
                let sample = history?.samples[key]
                let freshRTT = sample.flatMap { now - $0.measured < .seconds(1800) ? $0.rtt : nil }
                let deferred = sample?.deferredUntil.map { now < $0 } ?? false
                let isPreferred = key == preferred && !deferred
                return (index, candidate, isPreferred, freshRTT)
            }
            return indexed.sorted { a, b in
                if a.preferred != b.preferred { return a.preferred }
                switch (a.rtt, b.rtt) {
                case (let aRTT?, let bRTT?):
                    if aRTT != bRTT { return aRTT < bRTT }
                    return a.index < b.index
                case (.some, .none):
                    return true
                case (.none, .some):
                    return false
                case (.none, .none):
                    return a.index < b.index
                }
            }.map(\.candidate)
        }

        func isDeferred(_ candidate: Candidate, on transport: Transport) -> Bool {
            guard let until = histories[transport]?.samples[HubRoute.key(candidate.url)]?.deferredUntil else { return false }
            return ContinuousClock.now < until
        }

        mutating func socketResult(_ candidate: Candidate, outcome: HubOutcome, on transport: Transport) {
            guard outcome != .unknown else { return }
            let key = HubRoute.key(candidate.url)
            if outcome == .answers {
                var history = histories[transport] ?? History()
                history.samples[key]?.deferredUntil = nil
                history.preferred = key
                histories[transport] = history
                persist(preferred: key, on: transport)
            } else {
                let isCurrentPreferred = effectivePreferred(on: transport) == key
                guard histories[transport]?.samples[key] != nil || isCurrentPreferred else { return }
                histories[transport]?.samples[key]?.deferredUntil = ContinuousClock.now.advanced(by: .seconds(900))
                if isCurrentPreferred {
                    histories[transport]?.preferred = nil
                    persist(preferred: nil, on: transport)
                }
            }
        }

        mutating func record(_ tried: [Tried], winner: Candidate?, on transport: Transport) {
            let now = ContinuousClock.now
            var history = histories[transport] ?? History()
            history.samples = history.samples.filter { now - $0.value.measured < .seconds(1800) }
            for attempt in tried where attempt.outcome == .answers {
                guard let rtt = attempt.rtt else { continue }
                let key = HubRoute.key(attempt.candidate.url)
                let old = history.samples[key]
                let average = old.map { ($0.rtt + rtt) / 2 } ?? rtt
                history.samples[key] = Sample(rtt: average, measured: now, deferredUntil: old?.deferredUntil)
            }
            if let winner, tried.contains(where: { $0.candidate == winner && $0.outcome == .answers && $0.rtt != nil }) {
                let winnerKey = HubRoute.key(winner.url)
                history.preferred = winnerKey
                persist(preferred: winnerKey, on: transport)
            }
            let overflow = history.samples.count - 32
            if overflow > 0 {
                for (key, _) in history.samples.sorted(by: { $0.value.measured < $1.value.measured }).prefix(overflow) {
                    history.samples[key] = nil
                }
            }
            histories[transport] = history
        }

        private func persist(preferred: String?, on transport: Transport) {
            guard let persistedGroup, let store else { return }
            store.save(preferred, group: persistedGroup, transport: transport)
        }

        mutating func resetRecheck() { previous = nil }

        mutating func challenger(_ tried: [Tried], active: Candidate, on transport: Transport) -> Candidate? {
            record(tried, winner: nil, on: transport)
            let last = previous
            previous = nil
            guard let current = tried.first(where: { $0.candidate == active }), current.outcome != .unknown,
                  let history = histories[transport] else { return nil }
            let reason: Reason = current.outcome == .answers ? .faster : .activeFailed
            let activeAverage = history.samples[HubRoute.key(active.url)]?.rtt
            var best: (candidate: Candidate, average: Duration)?
            for sample in tried where sample.candidate != active && sample.outcome == .answers {
                guard !isDeferred(sample.candidate, on: transport), let rtt = sample.rtt,
                      let average = history.samples[HubRoute.key(sample.candidate.url)]?.rtt else { continue }
                if reason == .faster {
                    guard let currentRTT = current.rtt, let activeAverage,
                          Self.faster(rtt, than: currentRTT), Self.faster(average, than: activeAverage) else { continue }
                }
                if best.map({ average < $0.average }) ?? true { best = (sample.candidate, average) }
            }
            guard let best else { return nil }
            let next = Challenge(active: active, alternative: best.candidate, transport: transport, reason: reason)
            previous = next
            return next == last ? best.candidate : nil
        }

        private static func faster(_ alternative: Duration, than active: Duration) -> Bool {
            let gain = active - alternative
            return gain >= .milliseconds(50) && gain >= active / 4
        }
    }
}
