import Foundation
import Network
import Observation

/// What the top of the main screens says about the link to the hub, the way Telegram does it (docs/apple/ios.md「Connection status」):
/// no banner, the title itself turns into a small spinner and Waiting for Network / Connecting… / Updating…, and quietly back.
@Observable
final class ConnectionStatus {
    enum Phase: Equatable {
        case online
        /// The phone has no network at all (NWPathMonitor).
        case waitingForNetwork
        /// There is a network but the hub does not answer: the socket is down, being opened, or stalled.
        case connecting
        /// Connected again and fetching what was missed (interactions, the open chats' backlog).
        case updating
        /// The hub answers but turns this device's credential down (401, LiveConnection.rejected): revoked, or a
        /// pairing that never got its own token. Only pairing again fixes it, so the titles say so instead of Connecting….
        case rejected
        /// The hub rejected this app's protocol/build at admission (WS 1008 or HTTP 409 `app_too_old`): updating the app fixes it.
        case appTooOld
        /// This app requires a newer Hub protocol than the server implements (WS 1008 or HTTP 409 `hub_too_old`).
        case hubTooOld

        var title: String {
            switch self {
            case .online: ""
            case .waitingForNetwork: String(localized: "Waiting for Network")
            case .connecting: String(localized: "Connecting… [Connection Status ee9ebe]")
            case .updating: String(localized: "Updating…")
            case .rejected: String(localized: "Pairing Expired")
            case .appTooOld: String(localized: "App Update Required")
            case .hubTooOld: String(localized: "Hub Update Required")
            }
        }
    }

    /// What the titles show: `phase` once it has lasted `delay`. Reconnecting after coming back to the app or
    /// switching networks usually takes well under that, and the title would just flash. A socket that dropped while
    /// connected counts as connected for its grace (8 s, 30 s for a hub restart: LiveConnection.inGrace); when that
    /// runs out the titles change at once.
    private(set) var shown: Phase = .online {
        didSet {
            guard shown != oldValue else { return }
            onShown?(shown)
            #if DEBUG
            traceShown?(shown)
            #endif
        }
    }
    /// Told of each new `shown` as it is set (the iPhone shell's floating link pill: docs/apple/shell.md「Connection status and toasts」).
    @ObservationIgnored var onShown: ((Phase) -> Void)?
    #if DEBUG
    /// Told of each new `shown` too, for the open chats' traces in DEBUG and UI test builds (`AppModel.traceLink`, #25684).
    @ObservationIgnored var traceShown: ((Phase) -> Void)?
    /// Fires with catch-up start/completion/timeout milestones in debug builds (`ChatTrace`).
    @ObservationIgnored var traceCatchUp: ((String) -> Void)?
    @ObservationIgnored private var catchUpStartedAt: [String: Date] = [:]
    #endif
    private(set) var networkUp = true
    private(set) var catchingUp = false
    /// The last time everything was fine (for the details: 「上次连上 3 分钟前」).
    private(set) var lastOnline: Date?
    static let delay: Duration = .milliseconds(1500)
    /// A catch-up that never finishes (a chat whose machine went away) stops counting after this.
    static let catchUpLimit: Duration = .seconds(8)

    /// Everything is fetched again after a reconnect: messages that waited for the network can go.
    @ObservationIgnored var onCaughtUp: (() -> Void)?

    /// Every group's socket (docs/protocol/multi-hub.md); one while there is one group.
    @ObservationIgnored var lives: () -> [LiveConnection] = { [] }
    /// The network is up on another path (Wi-Fi, cellular, a VPN on or off): sockets on a fallback address try the
    /// preferred one again (AppModel.recheckRoutes).
    @ObservationIgnored var onPathChange: (() -> Void)?
    @ObservationIgnored private(set) var routeTransport: HubRoute.Transport = .other
    @ObservationIgnored private(set) var pathGeneration = 0
    @ObservationIgnored private var initialPathWaiters: [UUID: CheckedContinuation<Void, Never>] = [:]
    /// The last path a change was taken from: an update with the same one is not a change (#41143).
    @ObservationIgnored private var lastPath: PathSignature?
    @ObservationIgnored private let monitor = NWPathMonitor()
    @ObservationIgnored private var due: Task<Void, Never>?
    /// What each group is still fetching after its reconnect.
    @ObservationIgnored private var awaiting: [String: Set<String>] = [:]
    @ObservationIgnored private var catchUpIDs: [String: Int] = [:]
    #if DEBUG
    /// `-showConnection waiting|connecting|updating|rejected|appTooOld|hubTooOld`: the titles show that state (screenshots).
    @ObservationIgnored private let forced: Phase? = switch UserDefaults.standard.string(forKey: "showConnection") {
    case "waiting": .waitingForNetwork
    case "connecting": .connecting
    case "updating": .updating
    case "rejected": .rejected
    case "appTooOld": .appTooOld
    case "hubTooOld": .hubTooOld
    default: nil
    }
    /// `-showConnectionCycle <waiting|connecting|updating>:<off>:<on>`: the link is fine for `off` seconds, then in that
    /// state for `on` seconds, over and over (UI tests of what shows it, coming and going, whenever they are ready).
    @ObservationIgnored private let cycle: (phase: Phase, at: Double, length: Double)? = {
        let parts = (UserDefaults.standard.string(forKey: "showConnectionCycle") ?? "").split(separator: ":")
        guard parts.count == 3, let at = Double(parts[1]), let length = Double(parts[2]) else { return nil }
        let phase: Phase? = switch parts[0] {
        case "waiting": .waitingForNetwork
        case "connecting": .connecting
        case "updating": .updating
        default: nil
        }
        return phase.map { ($0, at, length) }
    }()
    /// `-simulateOffline YES`: the network path reads as down (the simulator always has the Mac's network).
    @ObservationIgnored private let offline = UserDefaults.standard.bool(forKey: "simulateOffline")
    #endif

    init(startMonitor: Bool = true) {
        #if DEBUG
        if let forced { shown = forced }
        if offline { networkUp = false }
        if let cycle {
            Task { @MainActor [weak self] in
                while self != nil {
                    try? await Task.sleep(for: .seconds(cycle.at))
                    self?.shown = cycle.phase
                    try? await Task.sleep(for: .seconds(cycle.length))
                    self?.shown = .online
                }
            }
        }
        #endif
        guard startMonitor else { return }
        monitor.pathUpdateHandler = { [weak self] path in
            let up = path.status == .satisfied
            let interface = path.availableInterfaces.first(where: { path.usesInterfaceType($0.type) })?.type
            let transport: HubRoute.Transport = switch interface {
            case .wifi: .wifi
            case .cellular: .cellular
            case .wiredEthernet: .wired
            default: .other
            }
            // the telemetry's link: every event and span says which network and how it is metered (SDKLink)
            let link = SDKLink.Path(up: up, transport: transport, expensive: path.isExpensive, constrained: path.isConstrained)
            let signature = PathSignature(path)
            Task { @MainActor in self?.received(signature, link: link, up: up, transport: transport) }
        }
        monitor.start(queue: .main)
    }

    /// The state the links are in right now, before the delay.
    var phase: Phase {
        let lives = lives()
        let p = Self.phase(network: networkUp, links: lives.map { ($0.inGrace ? .connected : $0.state, $0.inGrace ? false : $0.stalled) },
                           catchingUp: catchingUp)
        let active = lives.filter { $0.state != .idle }
        return Self.refined(p, rejected: active.map(\.rejected), incompatible: active.map(\.incompatible))
    }

    /// Connecting… because every group's hub turned its credential down: Pairing Expired. One group refused while another is
    /// still trying stays Connecting… (the hub list says which).
    static func refined(_ phase: Phase, rejected: [Bool]) -> Phase {
        refined(phase, rejected: rejected, incompatible: [])
    }

    /// Connecting… because every active link was refused at admission: incompatibility takes precedence over generic
    /// Connecting… and Pairing Expired so disconnected clients retain their update prompt immediately.
    static func refined(_ phase: Phase, rejected: [Bool], incompatible: [HubCompat]) -> Phase {
        guard phase == .connecting else { return phase }
        if !incompatible.isEmpty, incompatible.allSatisfy({ $0 != .ok }) {
            return incompatible.contains(.appTooOld) ? .appTooOld : .hubTooOld
        }
        return !rejected.isEmpty && rejected.allSatisfy { $0 } ? .rejected : phase
    }

    /// How long a phase must last before the titles show it: none after a drop's grace ran out (it waited already).
    static func showDelay(graceOver: Bool) -> Duration { graceOver ? .zero : delay }

    static func phase(network: Bool, link: LiveConnection.State, stalled: Bool, catchingUp: Bool) -> Phase {
        if link == .idle { return .online } // not paired, or in the background (the socket is closed on purpose)
        if !network { return .waitingForNetwork }
        if link != .connected || stalled { return .connecting }
        return catchingUp ? .updating : .online
    }

    /// Several groups (docs/protocol/multi-hub.md「What the user sees」): connecting only while none of them is up — one group out of reach
    /// (a work hub behind a VPN) would otherwise keep every title on Connecting…; the hub list and the group chips say which
    /// one is down. One group: exactly the single-link rule.
    static func phase(network: Bool, links: [(state: LiveConnection.State, stalled: Bool)], catchingUp: Bool) -> Phase {
        let active = links.filter { $0.state != .idle }
        guard active.count > 1 else {
            let one = active.first ?? (.idle, false)
            return phase(network: network, link: one.state, stalled: one.stalled, catchingUp: catchingUp)
        }
        if !network { return .waitingForNetwork }
        if !active.contains(where: { $0.state == .connected && !$0.stalled }) { return .connecting }
        return catchingUp ? .updating : .online
    }

    /// Something that decides the phase changed: show it after the delay, or go back to the title right away.
    func update() {
        #if DEBUG
        if forced != nil || cycle != nil { return }
        #endif
        let now = phase
        if now == .online {
            due?.cancel()
            due = nil
            lastOnline = .now
            if shown != .online { shown = .online }
            return
        }
        if shown != .online {
            if shown != now { shown = now }
            return
        }
        let wait = (now == .appTooOld || now == .hubTooOld) ? .zero : Self.showDelay(graceOver: lives().contains { $0.graceOver })
        if wait == .zero {
            due?.cancel()
            due = nil
            shown = now
            return
        }
        guard due == nil else { return }
        due = Task { @MainActor [weak self] in
            try? await Task.sleep(for: wait)
            guard let self, !Task.isCancelled else { return }
            self.due = nil
            let p = self.phase
            if p != .online { self.shown = p }
        }
    }

    /// An update from the path monitor. It also says the same path again (on some phones every few seconds): each is
    /// counted, and only a different path rechecks the routes and pings the sockets (#41143). Another Wi-Fi network (its
    /// gateway), a VPN on or off (its interface), cellular, Low Data Mode or the network going down each differ.
    func received(_ signature: PathSignature, link: SDKLink.Path, up: Bool, transport: HubRoute.Transport) {
        let changed = signature != lastPath
        SDKLink.pathUpdated(changed: changed)
        guard changed else {
            // The same path said again: no recheck and no redial, but the sockets are still pinged (one frame each), so
            // a change the signature cannot see (a new cellular address, the network under a VPN) shows a dead socket
            // within seconds, as every update did before.
            if up { pingSockets() }
            return
        }
        lastPath = signature
        SDKLink.pathChanged(link)
        pathChanged(up, transport: transport)
    }

    #if DEBUG
    /// Counts the pings of an unchanged path's update instead of sending them (tests).
    @ObservationIgnored var pingSocketsForTests: (() -> Void)?
    #endif

    private func pingSockets() {
        #if DEBUG
        if let count = pingSocketsForTests { count(); return }
        #endif
        for live in lives() { live.probe() }
    }

    /// Waits briefly on cold start for `NWPathMonitor` to deliver its initial path so multi-address route selection
    /// reads the real transport (Wi-Fi / cellular) and records its result on the same `pathGeneration`.
    func waitForInitialPath(timeout: Duration = .milliseconds(80)) async {
        guard pathGeneration == 0, !Task.isCancelled else { return }
        let id = UUID()
        let timeoutTask = Task { @MainActor [weak self] in
            try? await Task.sleep(for: timeout)
            self?.initialPathWaiters.removeValue(forKey: id)?.resume()
        }
        await withTaskCancellationHandler {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                if pathGeneration > 0 || Task.isCancelled {
                    continuation.resume()
                    return
                }
                initialPathWaiters[id] = continuation
            }
        } onCancel: {
            Task { @MainActor [weak self] in
                self?.initialPathWaiters.removeValue(forKey: id)?.resume()
            }
        }
        timeoutTask.cancel()
    }

    private func resumeInitialPathWaiters() {
        guard !initialPathWaiters.isEmpty else { return }
        let waiters = initialPathWaiters
        initialPathWaiters.removeAll()
        for continuation in waiters.values { continuation.resume() }
    }

    private func pathChanged(_ up: Bool, transport: HubRoute.Transport) {
        #if DEBUG
        if offline {
            resumeInitialPathWaiters()
            return
        }
        #endif
        let was = networkUp
        routeTransport = transport
        pathGeneration += 1
        networkUp = up
        resumeInitialPathWaiters()
        if up && pathGeneration > 1 {
            HubHTTPPool.shared.reset()
        }
        for live in lives() where up {
            // A socket can still look connected after an interval without a path.
            // Give that SSH route the same bounded probe as a direct interface switch.
            if pathGeneration > 1, live.state == .connected, !live.suspended,
               let config = live.currentConfig, let recover = SSHTunnels.shared.pathRecovery(for: config) {
                live.probe(replaceAfter: LiveConnection.probeReplaceAfter) { [weak self, pathGeneration] in
                    guard self?.pathGeneration == pathGeneration else { return false }
                    recover()
                    return true
                }
            } else if !was || (pathGeneration > 1 && live.state != .connected && live.state != .idle) {
                // Preserve the 60-second rejected-credential retry floor (docs/lessons/ios.md) so repeated
                // VPN/interface flaps do not spam authenticated handshakes after a 401.
                guard !live.rejected else { continue }
                live.reconnectNow() // the backoff may be at 20 s: Telegram reconnects the moment the network is back
            } else {
                // Another interface (e.g. Wi-Fi ↔ cellular): a socket on the old path can go silently dead, so replace
                // it promptly if the probe gets no response instead of waiting for the steady-state heartbeat timeout.
                live.probe(replaceAfter: LiveConnection.probeReplaceAfter)
            }
        }
        onPathChange?()
        update()
    }

    /// After a group's reconnect: `parts` are what is being fetched again; each reports back with `caughtUp`.
    func startCatchUp(_ group: String = "", _ parts: [String]) {
        catchUpIDs[group, default: 0] += 1
        let id = catchUpIDs[group]!
        awaiting[group] = parts.isEmpty ? nil : Set(parts)
        catchingUp = !awaiting.isEmpty
        #if DEBUG
        if !parts.isEmpty {
            catchUpStartedAt[group] = Date()
            traceCatchUp?("catchUp start [\(parts.sorted().joined(separator: ","))]")
        }
        #endif
        update()
        guard awaiting[group] != nil else { onCaughtUp?(); return }
        Task { @MainActor [weak self] in
            try? await Task.sleep(for: Self.catchUpLimit)
            guard let self, self.catchUpIDs[group] == id, let pending = self.awaiting[group] else { return }
            #if DEBUG
            let ms = self.catchUpStartedAt[group].map { max(0, Int((Date.now.timeIntervalSince($0) * 1000).rounded())) } ?? 0
            self.traceCatchUp?("catchUp timeout +\(ms)ms remaining=[\(pending.sorted().joined(separator: ","))]")
            self.catchUpStartedAt[group] = nil
            #endif
            self.awaiting[group] = nil
            self.finishCatchUp()
        }
    }

    func caughtUp(_ part: String) {
        guard catchingUp, let group = awaiting.first(where: { $0.value.contains(part) })?.key else { return }
        awaiting[group]?.remove(part)
        #if DEBUG
        let left = awaiting[group]?.count ?? 0
        let ms = catchUpStartedAt[group].map { max(0, Int((Date.now.timeIntervalSince($0) * 1000).rounded())) } ?? 0
        traceCatchUp?("catchUp done \(part) +\(ms)ms left=\(left)")
        #endif
        guard awaiting[group]?.isEmpty == true else { return }
        #if DEBUG
        catchUpStartedAt[group] = nil
        #endif
        awaiting[group] = nil
        finishCatchUp()
    }

    private func finishCatchUp() {
        catchingUp = !awaiting.isEmpty
        update()
        onCaughtUp?()
    }
}

/// What a network path is, for telling a new path from the same one said again (#41143): its status, its interfaces
/// (type and name: a VPN adds one), its gateways (another Wi-Fi network has another), what it supports and how it is
/// metered. Kept in memory only, never sent.
nonisolated struct PathSignature: Hashable, Sendable {
    var status: String
    var interfaces: [String]
    var gateways: [String]
    var ipv4: Bool, ipv6: Bool, dns: Bool
    var expensive: Bool, constrained: Bool

    init(status: String, interfaces: [String], gateways: [String], ipv4: Bool, ipv6: Bool, dns: Bool,
         expensive: Bool, constrained: Bool) {
        self.status = status; self.interfaces = interfaces; self.gateways = gateways
        self.ipv4 = ipv4; self.ipv6 = ipv6; self.dns = dns; self.expensive = expensive; self.constrained = constrained
    }

    init(_ path: NWPath) {
        self.init(status: "\(path.status)", interfaces: path.availableInterfaces.map { "\($0.type):\($0.name)" },
                  gateways: path.gateways.map { "\($0)" }, ipv4: path.supportsIPv4, ipv6: path.supportsIPv6,
                  dns: path.supportsDNS, expensive: path.isExpensive, constrained: path.isConstrained)
    }
}
