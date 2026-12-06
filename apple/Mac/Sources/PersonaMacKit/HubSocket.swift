import Foundation

/// One event from the hub's socket: its `type` and the whole object.
public struct HubEvent: Sendable {
    public let type: String
    public let json: Data

    public init(type: String, json: Data) {
        self.type = type
        self.json = json
    }

    public static func decode(_ text: String) -> HubEvent? {
        let data = Data(text.utf8)
        guard let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let type = object["type"] as? String, !type.isEmpty else { return nil }
        return HubEvent(type: type, json: data)
    }
}

/// The connection state the shell shows (the web's ConnectionPill): connecting, live, or waiting to retry.
public enum HubLink: Equatable, Sendable {
    case connecting
    case live
    case retrying(after: TimeInterval)
    case signedOut

    public var name: String {
        switch self {
        case .connecting: return "connecting"
        case .live: return "live"
        case .retrying: return "retrying"
        case .signedOut: return "signed_out"
        }
    }
}

/// The client features this app asks for (`?features=`), the subset of the web client's `CLIENT_FEATURES`
/// (web/src/lib/api.ts) whose events the Mac screens handle. scripts/test/test_mac_web_parity.py keeps the two lists in step:
/// a feature the web adds must be listed here or in the parity file's `client_features_deferred`.
public enum MacClientFeatures {
    public static let requested = ["elicitation", "managers", "approval_mirrors", "counts_view", "feed_full", "tool_views", "agent_message_hold"]
}

/// Keeps the event socket open with backoff (1 s doubling to 30 s), the way the web client reconnects.
public final class HubSocket: NSObject, URLSessionWebSocketDelegate {
    public var onEvent: ((HubEvent) -> Void)?
    public var onLink: ((HubLink) -> Void)?

    private let client: HubClient
    private let pin: HubPin?
    private var session: URLSession?
    private var task: URLSessionWebSocketTask?
    private var delay: TimeInterval = 1
    private var stopped = false

    public init(client: HubClient, pin: HubPin?) {
        self.client = client
        self.pin = pin
    }

    public func start() {
        stopped = false
        connect()
    }

    public func stop() {
        stopped = true
        task?.cancel(with: .goingAway, reason: nil)
        task = nil
        session?.invalidateAndCancel()
        session = nil
        onLink?(.signedOut)
    }

    private func connect() {
        guard !stopped, let url = client.socketURL(features: MacClientFeatures.requested) else { return }
        onLink?(.connecting)
        let pinned = PinnedSessionDelegate(pin: pin)
        self.session?.invalidateAndCancel()
        let session = URLSession(configuration: .ephemeral, delegate: pinned, delegateQueue: .main)
        self.session = session
        let task = session.webSocketTask(with: url)
        self.task = task
        task.resume()
        receive(on: task)
    }

    private func receive(on task: URLSessionWebSocketTask) {
        task.receive { [weak self] result in
            DispatchQueue.main.async {
                guard let self, self.task === task else { return }
                switch result {
                case let .success(message):
                    self.delay = 1
                    self.onLink?(.live)
                    if case let .string(text) = message, let event = HubEvent.decode(text) { self.onEvent?(event) }
                    self.receive(on: task)
                case .failure:
                    self.retry()
                }
            }
        }
    }

    private func retry() {
        guard !stopped else { return }
        let wait = delay
        delay = min(delay * 2, 30)
        onLink?(.retrying(after: wait))
        DispatchQueue.main.asyncAfter(deadline: .now() + wait) { [weak self] in self?.connect() }
    }
}
