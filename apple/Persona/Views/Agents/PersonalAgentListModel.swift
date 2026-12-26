import Foundation
import Observation

/// Entry availability is independent of the personal list's search, unread filters and removed rows.
@MainActor @Observable final class PersonalAgentEntryModel {
    nonisolated struct Connection: Hashable, Sendable {
        var configuration: ServerConfig
        var group: String

        init(_ api: APIClient) { configuration = api.config; group = api.group }
    }

    private struct KnownSession: Equatable {
        var source: String
        var botChat: SessionKey?
    }

    private var connection: Connection?
    private var available = false
    private var sessions: Int?
    /// Open Home Chat keys (`botChat(group:)`) of configured bots currently listed in Bots (#42034).
    /// Empty until both `/api/v1/agents` and `/api/v1/agents/sessions` succeed, and cleared on error or hub switch.
    private var listedBots: Set<SessionKey> = []
    @ObservationIgnored private var revision: UInt64 = 0
    @ObservationIgnored private var configuredSources: Set<String> = []
    @ObservationIgnored private var configuredBotSources: Set<String> = []
    @ObservationIgnored private var sourcesReadAt: ContinuousClock.Instant?
    @ObservationIgnored private var listRevision: String?
    @ObservationIgnored private var knownSessions: [String: KnownSession] = [:]
    @ObservationIgnored private var listHasMore = false
    @ObservationIgnored private var listTotal: Int?
    @ObservationIgnored private let sync: PersonalAgentSync?
    @ObservationIgnored private let clock: (@Sendable () -> ContinuousClock.Instant)?

    init(sync: PersonalAgentSync? = nil, clock: (@Sendable () -> ContinuousClock.Instant)? = nil) {
        self.sync = sync
        self.clock = clock
    }

    func isAvailable(for api: APIClient?) -> Bool {
        guard let api, connection == Connection(api) else { return false }
        return available
    }

    /// How many personal agent conversations the entry leads to, for its heading; nil while unknown.
    func count(for api: APIClient?) -> Int? {
        guard isAvailable(for: api) else { return nil }
        return sessions
    }

    /// Open Home Chats of bots that currently have a visible row in Bots for `api`; empty until loaded or when Bots is hidden.
    func botChats(for api: APIClient?) -> Set<SessionKey> {
        guard isAvailable(for: api) else { return [] }
        return listedBots
    }

    /// Subscribe before loading so an account/session created during the first request is not missed.
    func watch(_ api: APIClient?) async {
        guard let api else { reset(for: nil); return }
        let changes = (sync ?? .shared).changes()
        await refresh(api)
        for await change in changes {
            guard !Task.isCancelled else { return }
            await apply(change, api: api)
        }
    }

    /// Full read (first load, pull to refresh, empty `agents` event, or reconnect): sources + base page.
    func refresh(_ api: APIClient) async {
        await performRefresh(api, includeSources: true, incremental: false)
    }

    /// Responds to a hub `agents` event: empty events read sources and a fresh page; named-session events read only
    /// changed rows from the last revision, refreshing sources alongside once they are a minute old.
    func apply(_ change: PersonalAgentChange, api: APIClient) async {
        if change.everything {
            await performRefresh(api, includeSources: true, incremental: false)
        } else {
            await performRefresh(api, includeSources: false, incremental: true)
        }
    }

    private func now() -> ContinuousClock.Instant { clock?() ?? .now }

    private func sourcesAreStale(at time: ContinuousClock.Instant) -> Bool {
        guard let readAt = sourcesReadAt else { return true }
        return readAt.duration(to: time) >= PersonalAgentSync.sourcesFreshness
    }

    private func publish(available nextAvailable: Bool, sessions nextSessions: Int?, botChats nextBots: Set<SessionKey>) {
        let resolvedBots = nextAvailable ? nextBots : []
        if available != nextAvailable { available = nextAvailable }
        if sessions != nextSessions { sessions = nextSessions }
        if listedBots != resolvedBots { listedBots = resolvedBots }
    }

    private func reset(for key: Connection?) {
        connection = key
        configuredSources = []
        configuredBotSources = []
        sourcesReadAt = nil
        clearListBaseline()
        publish(available: false, sessions: nil, botChats: [])
    }

    private func clearListBaseline() {
        listRevision = nil
        knownSessions = [:]
        listHasMore = false
        listTotal = nil
    }

    private static func configured(from sources: [PersonalAgentSourceStatus]) -> Set<String> {
        Set(sources.filter {
            $0.enabled && !["missing", "disabled", "no_accounts"].contains($0.setup ?? "")
                && !($0.accounts ?? []).isEmpty
        }.map(\.source))
    }

    private static func configuredBots(from sources: [PersonalAgentSourceStatus]) -> Set<String> {
        Set(sources.filter {
            $0.enabled && !["missing", "disabled", "no_accounts"].contains($0.setup ?? "")
                && !($0.accounts ?? []).isEmpty
                && (($0.providers ?? []).contains { $0.provider == "bot" }
                    || ($0.accounts ?? []).contains { $0.provider == "bot" })
        }.map(\.source))
    }

    private static func botChats(in known: [String: KnownSession], configured: Set<String>) -> Set<SessionKey> {
        var out: Set<SessionKey> = []
        for item in known.values where configured.contains(item.source) {
            if let chat = item.botChat { out.insert(chat) }
        }
        return out
    }

    /// Reads the `provider=bot` subset only when the main list has more pages and a configured bot source exists,
    /// so bots beyond page 1 are still recognized without adding network traffic to non-bot or single-page lists.
    private func fetchPagedBotChats(_ api: APIClient, configured: Set<String>, group: String) async -> Set<SessionKey> {
        var out: Set<SessionKey> = []
        var next: String?
        var cursors = Set<String>()
        var pages = 0
        do {
            repeat {
                let page = try await api.personalAgentListPage(SessionListQuery(provider: "bot"), cursor: next)
                pages += 1
                for row in page.sessions where configured.contains(row.source) {
                    if let chat = row.botChat(group: group) { out.insert(chat) }
                }
                if page.hasMore == true, pages < 5, let cursor = page.nextCursor, cursors.insert(cursor).inserted {
                    next = cursor
                } else {
                    next = nil
                }
            } while next != nil
        } catch {}
        return out
    }

    private func performRefresh(_ api: APIClient, includeSources: Bool, incremental: Bool) async {
        let key = Connection(api)
        let sameConnection = connection == key
        if !sameConnection { reset(for: key) }
        revision &+= 1
        let request = revision
        do {
            let configured: Set<String>
            let botSources: Set<String>
            if includeSources || !sameConnection || sourcesAreStale(at: now()) {
                let sources = try await api.personalAgentSources()
                let readAt = now()
                let nextConfigured = Self.configured(from: sources)
                let nextBotSources = Self.configuredBots(from: sources)
                guard !Task.isCancelled, connection == key, revision == request else { return }
                configuredSources = nextConfigured
                configuredBotSources = nextBotSources
                sourcesReadAt = readAt
                configured = nextConfigured
                botSources = nextBotSources
            } else {
                configured = configuredSources
                botSources = configuredBotSources
            }
            if configured.isEmpty {
                guard !Task.isCancelled, connection == key, revision == request else { return }
                clearListBaseline()
                publish(available: false, sessions: 0, botChats: [])
                return
            }
            if incremental && sameConnection, let since = listRevision {
                if try await refreshIncremental(api, since: since, configured: configured, botSources: botSources,
                                                key: key, request: request) {
                    return
                }
            }
            let page = try await api.personalAgentListPage(SessionListQuery())
            guard !Task.isCancelled, connection == key, revision == request else { return }
            let extra: Set<SessionKey>
            if page.hasMore == true && !botSources.isEmpty {
                extra = await fetchPagedBotChats(api, configured: configured, group: key.group)
                guard !Task.isCancelled, connection == key, revision == request else { return }
            } else {
                extra = []
            }
            applyBasePage(page, configured: configured, group: key.group, extraBotChats: extra)
        } catch {
            guard !Task.isCancelled, connection == key, revision == request else { return }
            clearListBaseline()
            publish(available: false, sessions: nil, botChats: [])
        }
    }

    /// Fetches `since` delta pages and merges every upserted/removed row (including previously unknown new sessions)
    /// into `knownSessions`. Returns `false` when a fresh base page read is needed (e.g., 409 expired revision
    /// or all page-1 rows were removed while `total > 0`).
    private func refreshIncremental(_ api: APIClient, since: String, configured: Set<String>, botSources: Set<String>,
                                    key: Connection, request: UInt64) async throws -> Bool {
        var next: String?
        var cursors = Set<String>()
        var upserts: [String: KnownSession] = [:]
        var removals = Set<String>()
        var target: String?
        var deltaTotal: Int?
        do {
            repeat {
                let page = try await api.personalAgentListPage(SessionListQuery(), cursor: next, since: since)
                guard !Task.isCancelled, connection == key, revision == request else { return true }
                if !page.isPaged {
                    let extra: Set<SessionKey>
                    if page.hasMore == true && !botSources.isEmpty {
                        extra = await fetchPagedBotChats(api, configured: configured, group: key.group)
                        guard !Task.isCancelled, connection == key, revision == request else { return true }
                    } else {
                        extra = []
                    }
                    applyBasePage(page, configured: configured, group: key.group, extraBotChats: extra)
                    return true
                }
                if let target, target != page.revision { throw APIError(status: 409, message: "List delta changed") }
                target = page.revision
                for row in page.sessions {
                    upserts[row.id] = KnownSession(source: row.source, botChat: row.botChat(group: key.group))
                }
                removals.formUnion(page.remove ?? [])
                deltaTotal = page.total ?? deltaTotal
                if page.hasMore == true {
                    guard let cursor = page.nextCursor, cursors.insert(cursor).inserted else {
                        throw APIError(status: 409, message: "Invalid list cursor")
                    }
                    next = cursor
                } else {
                    next = nil
                }
            } while next != nil
        } catch let error as APIError where error.status == 409 {
            return false
        }
        guard !Task.isCancelled, connection == key, revision == request else { return true }
        var updatedKnown = knownSessions
        for id in removals { updatedKnown.removeValue(forKey: id) }
        for (id, item) in upserts where !removals.contains(id) { updatedKnown[id] = item }
        let updatedTotal = deltaTotal ?? listTotal
        let shown = updatedKnown.values.filter { configured.contains($0.source) }.count
        if shown == 0, let updatedTotal, updatedTotal > 0 {
            return false
        }
        let unconfigured = updatedKnown.count - shown
        let updatedHasMore = updatedTotal.map { $0 > updatedKnown.count } ?? listHasMore
        let extra: Set<SessionKey>
        if updatedHasMore && !botSources.isEmpty {
            extra = await fetchPagedBotChats(api, configured: configured, group: key.group)
            guard !Task.isCancelled, connection == key, revision == request else { return true }
        } else {
            extra = []
        }
        knownSessions = updatedKnown
        listRevision = target
        listHasMore = updatedHasMore
        listTotal = updatedTotal
        let nextAvailable = shown > 0
        let nextSessions = updatedHasMore ? updatedTotal.map { max(shown, $0 - unconfigured) } : shown
        let nextBots = Self.botChats(in: updatedKnown, configured: configured).union(extra)
        publish(available: nextAvailable, sessions: nextSessions, botChats: nextBots)
        return true
    }

    private func applyBasePage(_ page: SessionListPage<PersonalAgentSession>, configured: Set<String>,
                               group: String, extraBotChats: Set<SessionKey>) {
        let known = Dictionary(
            page.sessions.map { ($0.id, KnownSession(source: $0.source, botChat: $0.botChat(group: group))) },
            uniquingKeysWith: { _, latest in latest }
        )
        knownSessions = known
        listRevision = page.isPaged ? page.revision : nil
        listHasMore = page.hasMore == true
        listTotal = page.total
        let shown = known.values.filter { configured.contains($0.source) }.count
        let unconfigured = known.count - shown
        let nextAvailable = shown > 0
        // A first page with more after it counts what the hub says there is in all, excluding known unconfigured rows.
        let nextSessions = listHasMore ? listTotal.map { max(shown, $0 - unconfigured) } : shown
        let nextBots = Self.botChats(in: known, configured: configured).union(extraBotChats)
        publish(available: nextAvailable, sessions: nextSessions, botChats: nextBots)
    }
}

@MainActor @Observable final class PersonalAgentListModel {
    private(set) var page: SessionListModel<PersonalAgentSession>?
    /// Removed here and not re-pulled yet: their rows leave at once, and come back if the hub refuses.
    private(set) var going: Set<String> = []
    /// What the folded Removed (N) section lists (GET /agents/hidden); empty on a hub without it.
    private(set) var removed: [PersonalAgentSession] = []
    private(set) var sources: [PersonalAgentSourceStatus] = []
    private(set) var error: String?
    private var configuration: ServerConfig?
    private var group: String?
    @ObservationIgnored private var sourcesReadAt: ContinuousClock.Instant?
    @ObservationIgnored private var sourcesSeq: UInt64 = 0
    @ObservationIgnored private var activeSourceReads = 0
    @ObservationIgnored private var removedSeq: UInt64 = 0
    @ObservationIgnored private var metadataLoaded = false
    @ObservationIgnored private let clock: (@Sendable () -> ContinuousClock.Instant)?
    @ObservationIgnored private let waitForHints: (@MainActor () async throws -> Void)?

    init(clock: (@Sendable () -> ContinuousClock.Instant)? = nil,
         waitForHints: (@MainActor () async throws -> Void)? = nil) {
        self.clock = clock
        self.waitForHints = waitForHints
    }

    func connect(_ api: APIClient) {
        guard configuration != api.config || group != api.group else { return }
        page?.cancel()
        configuration = api.config
        group = api.group
        removed = []
        sources = []
        error = nil
        sourcesReadAt = nil
        sourcesSeq &+= 1
        activeSourceReads = 0
        removedSeq &+= 1
        metadataLoaded = false
        let hintWait = waitForHints ?? { try await Task.sleep(for: .milliseconds(150)) }
        page = SessionListModel(id: { $0.id }, removalID: { $0 },
            fetch: { try await api.personalAgentListPage($0, cursor: $1, since: $2) },
            counts: { try await api.sessionListCounts($0, personal: true) },
            waitForHints: hintWait)
        page?.changed = { PersonalAgentIndex.update($0) }
        page?.published = { [weak self] in
            guard let self, self.matches(api) else { return }
            if self.page?.error == nil { self.error = nil }
        }
    }

    private func now() -> ContinuousClock.Instant { clock?() ?? .now }

    private func sourcesAreStale(at time: ContinuousClock.Instant) -> Bool {
        guard let readAt = sourcesReadAt else { return true }
        return readAt.duration(to: time) >= PersonalAgentSync.sourcesFreshness
    }

    private func matches(_ api: APIClient) -> Bool {
        configuration == api.config && group == api.group
    }

    /// Full load (initial visit, query/connection change, empty `agents` event, reconnect): reads preferences,
    /// source status, rows, and the removed list.
    func load(_ api: APIClient, query: SessionListQuery, prefs: PersonalAgentPrefsStore = .shared) async {
        connect(api)
        async let p: Void = prefs.load(api)
        async let st: Void = readSources(api)
        await page?.select(query)
        await st
        guard !Task.isCancelled, matches(api) else {
            _ = await p
            return
        }
        if let failure = page?.error {
            // Say it plainly instead of showing stale rows as if they were current (§6 step 1).
            error = String(localized: "Can't connect to personal agents: \(failure)")
        } else {
            error = nil
        }
        await loadRemoved(api)
        _ = await p
        if !Task.isCancelled, matches(api) { metadataLoaded = true }
    }

    /// Pull-to-refresh: reloads rows from scratch and reads preferences, source status, and removed list.
    func refresh(_ api: APIClient, query: SessionListQuery, prefs: PersonalAgentPrefsStore = .shared) async {
        connect(api)
        await page?.reload()
        guard !Task.isCancelled, matches(api) else { return }
        await load(api, query: query, prefs: prefs)
    }

    /// Handles a hub `agents` event: empty events read prefs, source status, removed list and rows; named-session
    /// events re-read only the rows (from the last revision when paged), refreshing source status alongside once it
    /// is a minute old.
    func handle(_ change: PersonalAgentChange, api: APIClient, query: SessionListQuery,
                prefs: PersonalAgentPrefsStore = .shared) async {
        let reconnected = !matches(api)
        let wasLoaded = !reconnected && page?.loaded == true
        let wasLoading = !reconnected && page?.loading == true
        if change.everything || reconnected || (!metadataLoaded && !wasLoaded && !wasLoading) {
            await load(api, query: query, prefs: prefs)
            guard !Task.isCancelled, matches(api) else { return }
            if wasLoaded || wasLoading {
                // a delta only updates rows already shown, so an empty page (a source that started answering) reads afresh
                if page?.rows.isEmpty == true { await page?.reload() } else { page?.invalidate() }
            }
            return
        }
        let readStaleSources = activeSourceReads == 0 && sourcesAreStale(at: now())
        async let st: Void = readStaleSources ? readSources(api) : ()
        var awaitedRowRead = false
        if page?.loaded != true && page?.loading != true {
            await page?.select(query)
            awaitedRowRead = true
        } else if page?.rows.isEmpty == true && page?.loaded == true {
            await page?.reload()
            awaitedRowRead = true
        } else {
            page?.invalidate()
        }
        await st
        if awaitedRowRead, !Task.isCancelled, matches(api) {
            if let failure = page?.error {
                error = String(localized: "Can't connect to personal agents: \(failure)")
            } else {
                error = nil
            }
        }
    }

    private func readSources(_ api: APIClient) async {
        guard matches(api) else { return }
        sourcesSeq &+= 1
        let mine = sourcesSeq
        activeSourceReads += 1
        defer { if matches(api), activeSourceReads > 0 { activeSourceReads -= 1 } }
        guard let fetched = try? await api.personalAgentSources() else { return }
        let readAt = now()
        guard !Task.isCancelled, matches(api), sourcesSeq == mine else { return }
        sources = fetched
        sourcesReadAt = readAt
    }

    func loadRemoved(_ api: APIClient) async {
        let startConfig = configuration
        let startGroup = group
        guard (startConfig == nil && startGroup == nil) || matches(api) else { return }
        removedSeq &+= 1
        let mine = removedSeq
        let fetched = (try? await api.hiddenPersonalAgents()) ?? []
        guard !Task.isCancelled, removedSeq == mine else { return }
        // Accept when connected to the same hub, or when called standalone before `connect(_:)` (configuration still nil).
        guard (startConfig == nil && configuration == nil && startGroup == nil && group == nil)
            || matches(api) else { return }
        removed = fetched
    }

    /// Remove from List: the row goes at once and stays gone while the list is pulled again (the returned task); a
    /// refusal puts it back and is thrown for the caller to say. Returns once the hub took it, so Undo shows at once.
    @discardableResult
    func remove(_ s: PersonalAgentSession, api: APIClient) async throws -> Task<Void, Never> {
        going.insert(s.id)
        do {
            try await api.hidePersonalAgent(s.id)
        } catch {
            going.remove(s.id)
            throw error
        }
        return Task {
            await pull(api)
            going.remove(s.id)
        }
    }

    /// Restore (and the toast's Undo): back in the list.
    func restore(_ s: PersonalAgentSession, api: APIClient) async throws {
        removed.removeAll { $0.id == s.id }
        do {
            try await api.unhidePersonalAgent(s.id)
        } catch {
            await loadRemoved(api)
            throw error
        }
        await pull(api)
    }

    private func pull(_ api: APIClient) async {
        if let page { if page.paged { await page.synchronize() } else { await page.reload() } }
        await loadRemoved(api)
    }
}
