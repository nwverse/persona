import Foundation
import os
import PersonaWire
#if os(iOS) && canImport(Sentry)
@preconcurrency import Sentry
#endif

/// The official Sentry SDK (sentry-cocoa) for crashes, hangs, screens and launch traces (#35649, docs/apple/ios.md
/// "Sentry SDK"). It runs only while the server offers `telemetry_sdk` (docs/protocol/protocol.md "Sentry SDK
/// envelopes") and sends every envelope through the server (`POST /api/v1/telemetry/envelope`), which forwards it to a
/// Sentry-compatible backend: the app never has the backend's address or key. While it runs it has the app's reports
/// (`ErrorReports.handOff`): the uncaught-exception handler and MetricKit write nothing, and a log report becomes a
/// message.
///
/// What it records, and what it never does, is set in `options()`; `SDKEnvelope` holds every envelope to the app's
/// rules on the way out.
nonisolated enum SDKTelemetry {
    static let feature = "telemetry_sdk"
    static let path = "/api/v1/telemetry/envelope"
    /// The last hello of the hub-level group offered the SDK: the next launch starts it first thing, so a crash while
    /// launching is caught too.
    static let onKey = "telemetry.sdk.on"
    /// The host of the placeholder DSN the SDK needs to start; `EnvelopeProtocol` answers it, nothing dials it.
    static let host = "persona.invalid"
    static let dsn = "https://persona@\(host)/1"
    /// The share of screen loads and launches traced.
    static let tracesSampleRate = 0.2

    /// What the SDK is told about one envelope it sent.
    enum Answer: Equatable, Sendable {
        /// An HTTP answer with these headers.
        case response(Int, [String: String])
        /// No answer: the SDK keeps the envelope and tries again later.
        case retry
    }

    /// What the server's answer to an envelope means to the SDK, which deletes an envelope on any HTTP status and keeps
    /// it only when there was no answer. A 2xx was forwarded. A 429 comes back with its `Retry-After` and
    /// `X-Sentry-Rate-Limits`, which the SDK waits out. 400, 413, 415 and the server's 422 refuse this envelope for good.
    /// Anything else did not get through (the server's 502 when the backend failed, a 5xx, a 401 or 403 of this
    /// device's credential, a 404 from a server without the route): no answer, so it goes again.
    static func answer(status: Int, headers: [String: String]) -> Answer {
        switch status {
        case 200..<300: .response(200, [:])
        case 429: .response(429, headers.filter { ["Retry-After", "X-Sentry-Rate-Limits"].contains($0.key) })
        case 400, 413, 415, 422: .response(status, [:])
        default: .retry
        }
    }

    /// A W3C `traceparent` (version 00) for a trace and span id; nil unless both are lowercase hex of the right
    /// length and not all zeros (the hub ignores anything else, docs/server/server.md "Operations", its Trace context).
    static func traceparent(trace: String, span: String, sampled: Bool) -> String? {
        func valid(_ id: String, _ count: Int) -> Bool {
            id.utf8.count == count && id.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) } && id.contains { $0 != "0" }
        }
        guard valid(trace, 32), valid(span, 16) else { return nil }
        return "00-\(trace)-\(span)-\(sampled ? "01" : "00")"
    }

    /// The release the dSYMs are uploaded under: persona-ios@<version>+<build>.
    static var release: String {
        let info = Bundle.main.infoDictionary
        let version = info?["CFBundleShortVersionString"] as? String ?? "0"
        return "persona-ios@\(version)+\(build)"
    }

    static var build: String { Bundle.main.infoDictionary?["CFBundleVersion"] as? String ?? "0" }

    /// development (a debug build), beta (TestFlight: its receipt is the sandbox's) or production.
    static var environment: String {
        #if DEBUG
        return "development"
        #else
        // Through key-value coding: the property is deprecated, and its replacement (StoreKit's AppTransaction) can ask
        // the user to sign in to the App Store.
        let receipt = Bundle.main.value(forKey: "appStoreReceiptURL") as? URL
        return receipt?.lastPathComponent == "sandboxReceipt" ? "beta" : "production"
        #endif
    }

    // MARK: The client envelopes go through

    /// The hub-level group's client, as its last hello left it; nil before one.
    private static let client = OSAllocatedUnfairLock<APIClient?>(initialState: nil)

    static func setClient(_ api: APIClient?) { client.withLock { $0 = api } }

    /// Sends one envelope the SDK handed over (gzip-compressed when `encoding` says so) through `api` (the hub-level
    /// group's client) and says what to answer it. Without a server yet it is kept for later; an envelope that cannot
    /// be read is dropped.
    static func send(_ body: Data?, encoding: String?) async -> Answer {
        await send(body, encoding: encoding, via: client.withLock { $0 })
    }

    static func send(_ body: Data?, encoding: String?, via api: APIClient?) async -> Answer {
        guard let api else { return .retry }
        let plain = encoding?.lowercased() == "gzip" ? body.flatMap(SDKEnvelope.gunzipped) : body
        guard let plain, let kept = SDKEnvelope.scrubbed(plain, bundleID: Bundle.main.bundleIdentifier) else {
            return .response(400, [:])
        }
        do {
            let (status, headers) = try await api.postEnvelope(path, body: kept)
            return answer(status: status, headers: headers)
        } catch {
            return .retry
        }
    }
}

#if os(iOS) && canImport(Sentry)
nonisolated extension SDKTelemetry {
    /// At launch, first: starts the SDK when the last hello offered it.
    @MainActor static func launch() {
        guard UserDefaults.standard.bool(forKey: onKey) else { return }
        start()
    }

    /// A hello or a `machines` message of the hub-level group: the client to send through, and the SDK started or
    /// stopped as its `features` say.
    @MainActor static func hubSaid(features: Set<String>, api: APIClient) {
        setClient(api)
        let on = features.contains(feature)
        if UserDefaults.standard.bool(forKey: onKey) != on { UserDefaults.standard.set(on, forKey: onKey) }
        if on, !SentrySDK.isEnabled {
            start()
        } else if !on, SentrySDK.isEnabled {
            stop()
        }
    }

    @MainActor private static func start() {
        SentrySDK.start(options: options())
        RequestClientMetadata.traceparent.withLock { $0 = { currentTraceparent() } }
        ErrorReports.handOff.withLock { $0 = { report in capture(report) } }
        lastScreen.withLock { $0 = nil }
        #if DEBUG
        // `-telemetrySDKCheck YES`: one message to read in what the mock hub kept (docs/operations/testing.md, MOCK_TELEMETRY_SDK).
        if checking { SentrySDK.capture(message: "telemetry_sdk_check") }
        #endif
    }

    #if DEBUG
    /// `-telemetrySDKCheck YES`: every screen load traced and a check message sent, to see what leaves.
    static var checking: Bool { UserDefaults.standard.bool(forKey: "telemetrySDKCheck") }
    #endif

    /// The server no longer offers it: the app's own reports again, and what the SDK kept to send goes too.
    @MainActor private static func stop() {
        ErrorReports.handOff.withLock { $0 = nil }
        RequestClientMetadata.traceparent.withLock { $0 = nil }
        SentrySDK.close()
        let kept = URL(fileURLWithPath: Options().cacheDirectoryPath).appending(path: "io.sentry", directoryHint: .isDirectory)
        Task.detached(priority: .utility) { try? FileManager.default.removeItem(at: kept) }
    }

    /// The SDK's options. Every switch that keeps something on the device is set here, whatever the SDK's default, and
    /// `optionValues` lists them for the tests.
    static func options() -> Options {
        let o = Options()
        o.dsn = dsn
        o.releaseName = release
        o.dist = build
        o.environment = environment
        o.urlSession = session
        // What it records: crashes, app hangs (2 s, the SDK's default) and watchdog terminations, sessions, screen loads
        // and launches; MetricKit's CPU, disk-write, memory and slow-launch diagnostics (its hang reports would repeat the
        // SDK's own). Not taps, requests or file access (their spans name hosts and paths).
        o.tracesSampleRate = NSNumber(value: tracesSampleRate)
        #if DEBUG
        if checking { o.tracesSampleRate = 1 }
        #endif
        o.enableUserInteractionTracing = false
        o.enableNetworkTracking = false
        o.enableFileIOTracing = false
        o.enableCoreDataTracing = false
        o.enableMetricKit = true
        o.experimental.metrickit.enabledDiagnosticReports = [.cpuException, .diskWriteException, .appLaunch, .memoryException]
        // Frames are counted from the display's updates, not a CADisplayLink that wakes the main thread every frame.
        o.experimental.enableUIUpdateLinkFramesTracking = true
        // Never: a screenshot, the view hierarchy, a session replay, the user's IP address, network breadcrumbs, an event
        // for a failed request (it carries the URL, its query and headers), the SDK's sentry-trace and baggage headers
        // (the hub ignores a trace that brings baggage; `traceparent` is the app's own).
        o.sendDefaultPii = false
        o.attachScreenshot = false
        o.attachViewHierarchy = false
        o.sessionReplay.sessionSampleRate = 0
        o.sessionReplay.onErrorSampleRate = 0
        o.enableNetworkBreadcrumbs = false
        o.enableCaptureFailedRequests = false
        o.tracePropagationTargets = []
        o.enablePropagateTraceparent = false
        return o
    }

    /// `options()`'s switches by name, for the tests (which do not import the SDK).
    static func optionValues() -> [String: String] {
        let o = options()
        return [
            "dsn": o.dsn ?? "", "release": o.releaseName ?? "", "environment": o.environment,
            "sendDefaultPii": "\(o.sendDefaultPii)", "attachScreenshot": "\(o.attachScreenshot)",
            "attachViewHierarchy": "\(o.attachViewHierarchy)",
            "replaySession": "\(o.sessionReplay.sessionSampleRate)", "replayOnError": "\(o.sessionReplay.onErrorSampleRate)",
            "networkBreadcrumbs": "\(o.enableNetworkBreadcrumbs)", "failedRequests": "\(o.enableCaptureFailedRequests)",
            "networkTracking": "\(o.enableNetworkTracking)", "fileIOTracing": "\(o.enableFileIOTracing)",
            "userInteractionTracing": "\(o.enableUserInteractionTracing)", "tracePropagationTargets": "\(o.tracePropagationTargets.count)",
            "propagateTraceparent": "\(o.enablePropagateTraceparent)", "urlSession": o.urlSession === session ? "app" : "other",
            "appHangTracking": "\(o.enableAppHangTracking)", "crashHandler": "\(o.enableCrashHandler)",
            "watchdogTerminations": "\(o.enableWatchdogTerminationTracking)", "sessions": "\(o.enableAutoSessionTracking)",
        ]
    }

    /// The session the SDK uploads through: its requests go to `EnvelopeProtocol`, never to the network.
    static let session: URLSession = {
        let c = URLSessionConfiguration.ephemeral
        c.protocolClasses = [EnvelopeProtocol.self] + (c.protocolClasses ?? [])
        return URLSession(configuration: c)
    }()

    /// The trace the app is in now: the SDK's active span (a screen load, the launch), if any.
    static func currentTraceparent() -> String? {
        guard let span = SentrySDK.span else { return nil }
        return traceparent(trace: span.traceId.sentryIdString, span: span.spanId.sentrySpanIdString, sampled: span.sampled == .yes)
    }

    /// A report the app made while the SDK has its reports (a `log` line such as the New Chat check's): a message
    /// with the report's level and tags.
    static func capture(_ r: ExtensionErrorReport) {
        let level: SentryLevel = switch r.level {
        case "fatal": .fatal
        case "error": .error
        case "warning": .warning
        default: .info
        }
        SentrySDK.capture(message: r.message ?? r.kind) { scope in
            scope.setLevel(level)
            scope.setTag(value: r.kind, key: "kind")
            for (key, value) in r.tags ?? [:] { scope.setTag(value: value, key: key) }
        }
    }

    private static let lastScreen = OSAllocatedUnfairLock<String?>(initialState: nil)

    /// The screen in front changed (`DevMode`, a code-chosen name): a navigation breadcrumb, and the `screen` tag every
    /// later event carries.
    static func screen(_ name: String) {
        guard SentrySDK.isEnabled, lastScreen.withLock({ last in
            defer { last = name }
            return last != name
        }) else { return }
        let crumb = Breadcrumb(level: .info, category: "navigation")
        crumb.type = "navigation"
        crumb.data = ["screen": name]
        SentrySDK.addBreadcrumb(crumb)
        SentrySDK.configureScope { $0.setTag(value: name, key: "screen") }
    }
}

/// Answers the SDK's uploads (to the placeholder DSN's host) by handing each envelope to `SDKTelemetry.send`.
nonisolated final class EnvelopeProtocol: URLProtocol, @unchecked Sendable {
    /// An envelope larger than this is not read: the server takes at most 1 MiB.
    static let maxBody = 4 * 1024 * 1024

    private let sending = OSAllocatedUnfairLock<Task<Void, Never>?>(initialState: nil)

    override class func canInit(with request: URLRequest) -> Bool { request.url?.host == SDKTelemetry.host }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let request = request
        let body = Self.body(of: request)
        let encoding = request.value(forHTTPHeaderField: "Content-Encoding")
        let url = request.url
        // The loading system keeps the protocol until it finishes or stops loading; its client takes calls from any thread.
        nonisolated(unsafe) let owner = self
        let task = Task.detached(priority: .utility) {
            let answer = await SDKTelemetry.send(body, encoding: encoding)
            guard !Task.isCancelled else { return }
            owner.finish(answer, url: url)
        }
        sending.withLock { $0 = task }
    }

    /// Tells the SDK the answer: an HTTP response with its headers, or a failure that keeps the envelope.
    private func finish(_ answer: SDKTelemetry.Answer, url: URL?) {
        switch answer {
        case let .response(status, headers):
            guard let url, let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: "HTTP/1.1", headerFields: headers) else {
                return
            }
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: Data())
            client?.urlProtocolDidFinishLoading(self)
        case .retry:
            client?.urlProtocol(self, didFailWithError: URLError(.cannotConnectToHost))
        }
    }

    override func stopLoading() {
        sending.withLock { $0?.cancel() }
    }

    /// The request's body: its data, or what its stream holds (a session hands a protocol the body as a stream).
    static func body(of request: URLRequest) -> Data? {
        if let data = request.httpBody { return data }
        guard let stream = request.httpBodyStream else { return nil }
        stream.open()
        defer { stream.close() }
        var out = Data()
        var buffer = [UInt8](repeating: 0, count: 64 * 1024)
        while out.count <= maxBody {
            let n = stream.read(&buffer, maxLength: buffer.count)
            if n <= 0 { break }
            out.append(buffer, count: n)
        }
        return out.count <= maxBody ? out : nil
    }
}
#endif
