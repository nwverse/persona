import Foundation
import Observation
import PersonaWire

// MARK: - Wire (`people_lookup`, #51808)

/// `GET /api/v1/people-lookup/state`: whether any enabled `people_lookup` extension is ready.
nonisolated struct PeopleLookupState: Decodable, Equatable, Sendable {
    nonisolated struct Provider: Decodable, Equatable, Sendable {
        var `extension`: String
        var contribution: String
        var name: String
        var prefixes: [String]?

        init(extensionID: String, contribution: String, name: String, prefixes: [String]? = nil) {
            self.`extension` = extensionID
            self.contribution = contribution
            self.name = name
            self.prefixes = prefixes
        }
    }

    var available = false
    var providers: [Provider] = []

    static let unavailable = PeopleLookupState()

    enum CodingKeys: String, CodingKey { case available, providers }

    init(available: Bool = false, providers: [Provider] = []) {
        self.available = available
        self.providers = providers
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        available = try c.decodeIfPresent(Bool.self, forKey: .available) ?? false
        providers = try c.decodeIfPresent([Provider].self, forKey: .providers) ?? []
    }
}

/// One localized profile field on a resolved person or full card.
nonisolated struct PeopleLookupField: Codable, Equatable, Hashable, Sendable {
    var label: String
    var value: String
}

/// One action offered by a resolved person or profile card.
nonisolated struct PeopleLookupAction: Codable, Equatable, Hashable, Sendable {
    enum Kind: Hashable, Sendable, Codable {
        case openURL
        case copyID
        case openChat
        case unknown(String)

        var rawValue: String {
            switch self {
            case .openURL: "open_url"
            case .copyID: "copy_id"
            case .openChat: "open_chat"
            case .unknown(let raw): raw
            }
        }

        init(rawValue: String) {
            switch rawValue {
            case "open_url": self = .openURL
            case "copy_id": self = .copyID
            case "open_chat": self = .openChat
            default: self = .unknown(rawValue)
            }
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.singleValueContainer()
            let raw = (try? c.decode(String.self)) ?? ""
            self.init(rawValue: raw)
        }

        func encode(to encoder: Encoder) throws {
            var c = encoder.singleValueContainer()
            try c.encode(rawValue)
        }
    }

    var kind: Kind
    var label: String
    var url: String?
    var value: String?
    var messagingSource: String?
    var userID: String?

    enum CodingKeys: String, CodingKey {
        case kind, label, url, value
        case messagingSource = "messaging_source"
        case userID = "user_id"
    }

    init(
        kind: Kind,
        label: String,
        url: String? = nil,
        value: String? = nil,
        messagingSource: String? = nil,
        userID: String? = nil
    ) {
        self.kind = kind
        self.label = label
        self.url = url
        self.value = value
        self.messagingSource = messagingSource
        self.userID = userID
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        kind = try c.decodeIfPresent(Kind.self, forKey: .kind) ?? .unknown("")
        label = try c.decodeIfPresent(String.self, forKey: .label) ?? ""
        url = try c.decodeIfPresent(String.self, forKey: .url)
        value = try c.decodeIfPresent(String.self, forKey: .value)
        messagingSource = try c.decodeIfPresent(String.self, forKey: .messagingSource)
        userID = try c.decodeIfPresent(String.self, forKey: .userID)
    }
}

/// Decodes an array of actions while gracefully dropping any malformed element instead of failing the whole person/card.
private nonisolated struct LossyActionList: Decodable, Sendable {
    let values: [PeopleLookupAction]

    init(from decoder: Decoder) throws {
        var container = try decoder.unkeyedContainer()
        var out: [PeopleLookupAction] = []
        while !container.isAtEnd {
            if let action = try? container.decode(PeopleLookupAction.self) {
                out.append(action)
            } else {
                _ = try? container.decode(JSONValue.self)
            }
        }
        values = out
    }
}

/// One matched person returned by `POST /api/v1/people-lookup/resolve`.
nonisolated struct ResolvedPerson: Codable, Equatable, Hashable, Sendable, Identifiable {
    var query: String
    var `extension`: String
    var contribution: String
    var id: String
    var name: String
    var handle: String?
    var subtitle: String?
    var avatarURL: String?
    var url: String?
    var sourceLabel: String
    var cardFields: [PeopleLookupField]
    var actions: [PeopleLookupAction]
    var hasCard: Bool

    enum CodingKeys: String, CodingKey {
        case query, `extension`, contribution, id, name, handle, subtitle, url, actions
        case avatarURL = "avatar_url"
        case sourceLabel = "source_label"
        case cardFields = "card_fields"
        case hasCard = "has_card"
    }

    init(
        query: String,
        extensionID: String,
        contribution: String,
        id: String,
        name: String,
        handle: String? = nil,
        subtitle: String? = nil,
        avatarURL: String? = nil,
        url: String? = nil,
        sourceLabel: String,
        cardFields: [PeopleLookupField] = [],
        actions: [PeopleLookupAction] = [],
        hasCard: Bool = false
    ) {
        self.query = query
        self.`extension` = extensionID
        self.contribution = contribution
        self.id = id
        self.name = name
        self.handle = handle
        self.subtitle = subtitle
        self.avatarURL = avatarURL
        self.url = url
        self.sourceLabel = sourceLabel
        self.cardFields = cardFields
        self.actions = actions
        self.hasCard = hasCard
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        query = try c.decodeIfPresent(String.self, forKey: .query) ?? ""
        `extension` = try c.decodeIfPresent(String.self, forKey: .`extension`) ?? ""
        contribution = try c.decodeIfPresent(String.self, forKey: .contribution) ?? ""
        id = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        handle = try c.decodeIfPresent(String.self, forKey: .handle)
        subtitle = try c.decodeIfPresent(String.self, forKey: .subtitle)
        avatarURL = try c.decodeIfPresent(String.self, forKey: .avatarURL)
        url = try c.decodeIfPresent(String.self, forKey: .url)
        sourceLabel = try c.decodeIfPresent(String.self, forKey: .sourceLabel) ?? ""
        cardFields = try c.decodeIfPresent([PeopleLookupField].self, forKey: .cardFields) ?? []
        actions = (try? c.decodeIfPresent(LossyActionList.self, forKey: .actions))?.values ?? []
        hasCard = try c.decodeIfPresent(Bool.self, forKey: .hasCard) ?? false
    }

    /// Stable fingerprint for detecting visual changes in cached entries.
    var visualSignature: String {
        "\(query)\u{1F}\(`extension`)\u{1F}\(contribution)\u{1F}\(id)\u{1F}\(name)\u{1F}\(avatarURL ?? "")"
    }
}

/// On-demand full profile card returned by `POST /api/v1/people-lookup/card`.
nonisolated struct PeopleLookupCard: Decodable, Equatable, Sendable {
    var found: Bool
    var `extension`: String?
    var contribution: String?
    var id: String?
    var name: String?
    var handle: String?
    var subtitle: String?
    var avatarURL: String?
    var url: String?
    var sourceLabel: String?
    var cardFields: [PeopleLookupField]
    var actions: [PeopleLookupAction]

    enum CodingKeys: String, CodingKey {
        case found, `extension`, contribution, id, name, handle, subtitle, url, actions
        case avatarURL = "avatar_url"
        case sourceLabel = "source_label"
        case cardFields = "card_fields"
    }

    init(
        found: Bool,
        extensionID: String? = nil,
        contribution: String? = nil,
        id: String? = nil,
        name: String? = nil,
        handle: String? = nil,
        subtitle: String? = nil,
        avatarURL: String? = nil,
        url: String? = nil,
        sourceLabel: String? = nil,
        cardFields: [PeopleLookupField] = [],
        actions: [PeopleLookupAction] = []
    ) {
        self.found = found
        self.`extension` = extensionID
        self.contribution = contribution
        self.id = id
        self.name = name
        self.handle = handle
        self.subtitle = subtitle
        self.avatarURL = avatarURL
        self.url = url
        self.sourceLabel = sourceLabel
        self.cardFields = cardFields
        self.actions = actions
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        found = try c.decodeIfPresent(Bool.self, forKey: .found) ?? false
        `extension` = try c.decodeIfPresent(String.self, forKey: .`extension`)
        contribution = try c.decodeIfPresent(String.self, forKey: .contribution)
        id = try c.decodeIfPresent(String.self, forKey: .id)
        name = try c.decodeIfPresent(String.self, forKey: .name)
        handle = try c.decodeIfPresent(String.self, forKey: .handle)
        subtitle = try c.decodeIfPresent(String.self, forKey: .subtitle)
        avatarURL = try c.decodeIfPresent(String.self, forKey: .avatarURL)
        url = try c.decodeIfPresent(String.self, forKey: .url)
        sourceLabel = try c.decodeIfPresent(String.self, forKey: .sourceLabel)
        cardFields = try c.decodeIfPresent([PeopleLookupField].self, forKey: .cardFields) ?? []
        actions = (try? c.decodeIfPresent(LossyActionList.self, forKey: .actions))?.values ?? []
    }
}

private nonisolated struct PeopleLookupResolveRequest: Encodable, Sendable {
    var queries: [String]
}

private nonisolated struct PeopleLookupResolveResponse: Decodable, Sendable {
    var matches: [ResolvedPerson]

    enum CodingKeys: String, CodingKey { case matches }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        matches = try c.decodeIfPresent([ResolvedPerson].self, forKey: .matches) ?? []
    }
}

private nonisolated struct PeopleLookupCardRequest: Encodable, Sendable {
    var `extension`: String
    var contribution: String
    var id: String
}

private nonisolated struct MessagingDirectChatResponse: Decodable, Sendable {
    var conversationID: String?

    enum CodingKeys: String, CodingKey {
        case conversationID = "conversation_id"
    }
}

// MARK: - Model

/// Client-side batching, TTL caching, and invalidation model for the `people_lookup` extension point (#51808).
/// Mirrors `web/src/lib/people-lookup.ts` and `TextLookupModel`:
/// - Completely inert unless the hub advertises `people_lookup` in `hello.features` and `GET /api/v1/people-lookup/state`
///   reports `available: true`.
/// - Debounces candidate queries across visible non-streaming messages into deduplicated batches of at most 30.
/// - Positive cache TTL 5 minutes, negative cache TTL 60 seconds, bounded to 2,000 entries (P11).
/// - Transient network errors are never written to the negative cache, so later attempts can succeed.
/// - Clears all positive/negative/state caches and bumps `revision` on `people_lookup_changed`, non-resumed reconnect,
///   and hub/account switch so subscribed views re-query cleanly.
@Observable final class PeopleLookupModel {
    struct Deps {
        var api: () -> APIClient?
        /// The active hub's advertised hello features.
        var features: () -> Set<String>
        var now: () -> Date = Date.init
        /// Current UI language sent in `Accept-Language` for localized card fields.
        var language: () -> String = { LanguageStore.shared.launched }
        /// Debounce window before flushing queued resolve batches.
        var debounce: Duration = .milliseconds(60)
    }

    static let feature = "people_lookup"
    static let basePath = "/api/v1/people-lookup"
    static let statePath = basePath + "/state"
    static let resolvePath = basePath + "/resolve"
    static let cardPath = basePath + "/card"

    static let positiveTTL: TimeInterval = 5 * 60
    static let negativeTTL: TimeInterval = 60
    static let stateTTL: TimeInterval = 60
    static let batchLimit = 30
    static let cacheLimit = 2000

    /// Bumped whenever any resolved person changes or caches are invalidated: what subscribed views observe (P5, P7).
    private(set) var revision = 0
    /// Bumped when caches are invalidated (`people_lookup_changed`, non-resumed reconnect, hub switch) so views re-ask.
    private(set) var invalidationRevision = 0

    private struct Entry {
        var person: ResolvedPerson?
        var at: Date
    }

    private struct PeopleLookupStateCache {
        var value: PeopleLookupState
        var at: Date
    }

    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private var known: [String: Entry] = [:]
    @ObservationIgnored private var knownOrder: [String] = []
    @ObservationIgnored private var waiting: [String] = []
    @ObservationIgnored private var waitingSet: Set<String> = []
    @ObservationIgnored private var asking: Set<String> = []
    @ObservationIgnored private var flushTask: Task<Void, Never>?
    @ObservationIgnored private var inflightTasks: [UUID: Task<Void, Never>] = [:]
    @ObservationIgnored private var stateCache: PeopleLookupStateCache?
    @ObservationIgnored private var stateTask: Task<PeopleLookupState?, Never>?
    @ObservationIgnored private var generation = 0

    init(deps: Deps) {
        self.deps = deps
    }

    var hasFeature: Bool {
        deps.features().contains(Self.feature) && deps.api() != nil
    }

    /// Return the last known cached `ResolvedPerson` for `query`, or `nil` if unknown / unmatched / invalidated.
    /// Positive entries stay readable past `positiveTTL` so rendered pills remain visible and tappable until refreshed
    /// or explicitly invalidated; pass `refreshIfExpired: true` from interactive handlers (such as tapping a pill) to
    /// schedule a silent background re-resolve when the entry's TTL has elapsed.
    func resolved(_ query: String, refreshIfExpired: Bool = false) -> ResolvedPerson? {
        _ = revision
        guard let entry = known[query], let person = entry.person else { return nil }
        if refreshIfExpired, !isFresh(entry, now: deps.now()) {
            ask([query])
        }
        return person
    }

    /// Return a map of `query -> ResolvedPerson` for the subset of `queries` currently known as matched people.
    /// Keeps last valid summaries readable past `positiveTTL` so rendered pills never disappear on redraw before a
    /// background refresh settles (mirrors `web/src/lib/people-lookup.ts`).
    func resolvedMap(for queries: [String]) -> [String: ResolvedPerson] {
        _ = revision
        guard !queries.isEmpty else { return [:] }
        var out: [String: ResolvedPerson] = [:]
        for q in queries {
            if let person = known[q]?.person {
                out[q] = person
            }
        }
        return out
    }

    /// Enqueue candidate queries for debounced batch resolution. Safe to call repeatedly from `.task(id:)`.
    func ask(_ queries: [String]) {
        guard !queries.isEmpty, hasFeature else { return }
        let now = deps.now()
        var added = false
        for raw in queries {
            let q = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !q.isEmpty else { continue }
            if asking.contains(q) || waitingSet.contains(q) { continue }
            if let entry = known[q], isFresh(entry, now: now) { continue }
            waitingSet.insert(q)
            waiting.append(q)
            added = true
        }
        if added, flushTask == nil {
            let gen = generation
            let delay = deps.debounce
            flushTask = Task { [weak self] in
                if delay > .zero {
                    try? await Task.sleep(for: delay)
                }
                guard let self, !Task.isCancelled, self.generation == gen else { return }
                self.flush()
            }
        }
    }

    /// Fetch the full on-demand profile card for a resolved person, passing the current interface `Accept-Language`.
    func fetchCard(for person: ResolvedPerson) async throws -> PeopleLookupCard {
        guard hasFeature, let api = deps.api() else {
            return PeopleLookupCard(found: false)
        }
        let body = PeopleLookupCardRequest(
            extension: person.extension,
            contribution: person.contribution,
            id: person.id
        )
        let headers = Self.languageHeaders(deps.language())
        return try await api.post(Self.cardPath, body: body, timeout: 10, extraHeaders: headers, as: PeopleLookupCard.self)
    }

    /// Open a direct messaging conversation for an `open_chat` card action via
    /// `POST /api/v1/messaging/{source}/users/{id}/chat`. Returns the `conversation_id` when the server supplies one.
    func openDirectChat(source: String, userID: String) async throws -> String? {
        guard let api = deps.api() else {
            throw APIError(status: 0, message: String(localized: "Not connected to the hub yet"))
        }
        let path = Self.directChatPath(source: source, userID: userID)
        let headers = Self.languageHeaders(deps.language())
        let res = try await api.post(path, body: [String: String](), timeout: 15, extraHeaders: headers, as: MessagingDirectChatResponse.self)
        let id = res.conversationID?.trimmingCharacters(in: .whitespacesAndNewlines)
        return id?.isEmpty == false ? id : nil
    }

    /// Encoded hub path `POST /api/v1/messaging/{source}/users/{id}/chat` for an `open_chat` action.
    nonisolated static func directChatPath(source: String, userID: String) -> String {
        let allowed = CharacterSet.urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))
        let encSource = source.addingPercentEncoding(withAllowedCharacters: allowed) ?? source
        let encUser = userID.addingPercentEncoding(withAllowedCharacters: allowed) ?? userID
        return "/api/v1/messaging/\(encSource)/users/\(encUser)/chat"
    }

    /// Handle a WebSocket `hello` event:
    /// - Non-resumed reconnect may have missed `people_lookup_changed` broadcasts while offline → clear all caches.
    /// - Resumed reconnect replays missed broadcasts → keep positive cache intact, only drop state probe cache.
    func handleHello(resumed: Bool) {
        if !resumed {
            reset()
        } else {
            stateCache = nil
            stateTask?.cancel()
            stateTask = nil
        }
    }

    /// Clear all cached positive, negative, and state entries (on `people_lookup_changed`, non-resumed reconnect,
    /// hub/account switch, or extension uninstall/upgrade) and notify subscribed views to re-query.
    func reset() {
        generation &+= 1
        flushTask?.cancel()
        flushTask = nil
        stateTask?.cancel()
        stateTask = nil
        for task in inflightTasks.values { task.cancel() }
        inflightTasks.removeAll()
        let hadEntries = !known.isEmpty
        known.removeAll()
        knownOrder.removeAll()
        waiting.removeAll()
        waitingSet.removeAll()
        asking.removeAll()
        stateCache = nil
        if hadEntries {
            revision &+= 1
        }
        invalidationRevision &+= 1
    }

    /// Wait for any scheduled debounce flush and in-flight network requests to settle (for deterministic unit tests).
    func settle() async {
        while true {
            if let task = flushTask {
                await task.value
                continue
            }
            if let task = stateTask {
                _ = await task.value
                continue
            }
            if let task = inflightTasks.values.first {
                await task.value
                continue
            }
            break
        }
    }

    // MARK: - Private batching & caching

    private func flush() {
        flushTask = nil
        let batchAll = waiting
        waiting.removeAll()
        waitingSet.removeAll()
        guard !batchAll.isEmpty else { return }

        // Reserve every flushed query in `asking` immediately so a second debounce window while `/state` is still
        // in flight cannot enqueue and dispatch duplicate `/resolve` calls for the same query.
        for q in batchAll { asking.insert(q) }

        let gen = generation
        let taskID = UUID()
        let task = Task { [weak self] in
            await self?.runBatches(batchAll, generation: gen)
            self?.inflightTasks[taskID] = nil
        }
        inflightTasks[taskID] = task
    }

    private func runBatches(_ batchAll: [String], generation gen: Int) async {
        var handedOff = false
        defer {
            if !handedOff {
                releaseAsking(batchAll, generation: gen)
            }
        }

        let availability = await ensureAvailable(generation: gen)
        guard !Task.isCancelled, gen == generation else { return }
        switch availability {
        case .none:
            // Transient `/state` error (timeout, 5xx, network failure, cancellation): do not poison negative cache.
            return
        case .some(false):
            // Server explicitly confirmed `available: false` (or feature disabled): write short negative cache.
            let at = deps.now()
            for q in batchAll {
                store(q, person: nil, at: at)
            }
            boundCache(now: at)
            return
        case .some(true):
            break
        }

        handedOff = true
        var index = 0
        while index < batchAll.count {
            let end = min(index + Self.batchLimit, batchAll.count)
            let chunk = Array(batchAll[index..<end])
            index = end
            let subID = UUID()
            let subTask = Task { [weak self] in
                await self?.resolveBatch(chunk, generation: gen)
                self?.inflightTasks[subID] = nil
            }
            inflightTasks[subID] = subTask
        }
    }

    /// Probes `GET /api/v1/people-lookup/state`:
    /// - `true`: server confirmed providers are available.
    /// - `false`: feature is off or server explicitly answered `available: false`.
    /// - `nil`: transient network/server/cancellation failure (must not write negative cache).
    private func ensureAvailable(generation gen: Int) async -> Bool? {
        guard hasFeature, let api = deps.api() else { return false }
        let now = deps.now()
        if let cached = stateCache, now.timeIntervalSince(cached.at) < Self.stateTTL {
            return cached.value.available
        }
        if let running = stateTask {
            return (await running.value)?.available
        }
        let task = Task<PeopleLookupState?, Never> { [weak self] in
            defer {
                if let self, self.generation == gen {
                    self.stateTask = nil
                }
            }
            do {
                let res = try await api.get(Self.statePath, timeout: 10, as: PeopleLookupState.self)
                if let self, !Task.isCancelled, self.generation == gen {
                    self.stateCache = PeopleLookupStateCache(value: res, at: self.deps.now())
                }
                return res
            } catch {
                // Transient error: leave `stateCache` untouched and return `nil` so callers retry immediately later.
                return nil
            }
        }
        stateTask = task
        return (await task.value)?.available
    }

    private func resolveBatch(_ queries: [String], generation gen: Int) async {
        defer { releaseAsking(queries, generation: gen) }
        guard let api = deps.api() else { return }
        var matched: [String: ResolvedPerson]?
        do {
            let headers = Self.languageHeaders(deps.language())
            let res = try await api.post(
                Self.resolvePath,
                body: PeopleLookupResolveRequest(queries: queries),
                timeout: 10,
                extraHeaders: headers,
                as: PeopleLookupResolveResponse.self
            )
            var map: [String: ResolvedPerson] = [:]
            for person in res.matches where !person.query.isEmpty && !person.id.isEmpty && !person.name.isEmpty {
                if map[person.query] == nil {
                    map[person.query] = person
                }
            }
            matched = map
        } catch {
            // Transient failure: do not write negative cache entries; keep plain text until next attempt.
        }
        guard !Task.isCancelled, gen == generation, let matched else { return }
        let at = deps.now()
        var changed = false
        for q in queries {
            let prev = known[q]?.person
            let next = matched[q]
            store(q, person: next, at: at)
            if prev?.visualSignature != next?.visualSignature {
                changed = true
            }
        }
        boundCache(now: at)
        if changed {
            revision &+= 1
        }
    }

    private func releaseAsking(_ queries: [String], generation gen: Int) {
        guard gen == generation else { return }
        for q in queries { asking.remove(q) }
    }

    private func isFresh(_ entry: Entry, now: Date) -> Bool {
        let ttl = entry.person != nil ? Self.positiveTTL : Self.negativeTTL
        return now.timeIntervalSince(entry.at) < ttl
    }

    private func store(_ query: String, person: ResolvedPerson?, at: Date) {
        if known[query] == nil {
            knownOrder.append(query)
        }
        known[query] = Entry(person: person, at: at)
    }

    private func boundCache(now: Date) {
        guard known.count > Self.cacheLimit else { return }
        knownOrder.removeAll { key in
            guard let entry = known[key] else { return true }
            if !isFresh(entry, now: now) {
                known.removeValue(forKey: key)
                return true
            }
            return false
        }
        while known.count > Self.cacheLimit, !knownOrder.isEmpty {
            let oldest = knownOrder.removeFirst()
            known.removeValue(forKey: oldest)
        }
    }

    private nonisolated static func languageHeaders(_ lang: String) -> [String: String] {
        let trimmed = lang.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? [:] : ["Accept-Language": trimmed]
    }
}
