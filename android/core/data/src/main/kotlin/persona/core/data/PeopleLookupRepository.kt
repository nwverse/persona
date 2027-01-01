package persona.core.data

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import persona.core.contracts.FeaturesChangedEvent
import persona.core.contracts.Hello
import persona.core.contracts.PeopleLookupChangedEvent
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.MessagingSourceID
import persona.core.contracts.api.PeopleLookupApi
import persona.core.contracts.api.PeopleLookupCard
import persona.core.contracts.api.PeopleLookupFeature
import persona.core.contracts.api.PeopleLookupPrefix
import persona.core.contracts.api.PeopleLookupState
import persona.core.contracts.api.PeopleLookupStore
import persona.core.contracts.api.PeopleLookupUserID
import persona.core.contracts.api.ResolvedPerson
import persona.core.contracts.generated.ExtensionMessagingChatOpened
import persona.core.domain.PersonRefs

/**
 * Pairing-scoped client batching, TTL cache, and invalidation store for `people_lookup`
 * (mirrors `web/src/lib/people-lookup.ts`).
 *
 * - Queries only when the hub advertises [PeopleLookupFeature] (`people_lookup`) and
 *   `GET /api/v1/people-lookup/state` reports `available: true`.
 * - Debounces bursts across messages into bounded batches (`<= 30` queries).
 * - Keeps positive entries for 5 minutes and negative entries for 60 seconds; transient HTTP/network
 *   failures never write negative cache entries.
 * - Drops all positive, negative, and provider-state caches on `people_lookup_changed`, non-resumed
 *   `hello` reconnects, feature removal, or explicit [reset] (credential/hub switch). On resumed
 *   `hello`, clears only the cached provider-state probe.
 */
class PeopleLookupRepository(
    override val scopeKey: String,
    private val api: PeopleLookupApi,
    private val connection: HubConnection?,
    private val scope: CoroutineScope,
    private val now: () -> Long = System::currentTimeMillis,
    private val featureEnabled: (() -> Boolean)? = null,
) : PeopleLookupStore {
    private data class CacheEntry(val person: ResolvedPerson?, val at: Long)
    private data class StateCache(val value: PeopleLookupState, val at: Long)

    private val lock = Any()
    private val known = LinkedHashMap<String, CacheEntry>()
    private val waiting = LinkedHashSet<String>()
    private val asking = HashSet<String>()
    private var flushJob: Job? = null
    private var generation: Long = 0L
    private var stateCache: StateCache? = null
    private var stateFlight: CompletableDeferred<PeopleLookupState>? = null
    private var knownPrefixes: Set<PeopleLookupPrefix> = emptySet()
    @Volatile private var advertisedFeatures: Set<String> = connection?.lastHello?.features.orEmpty().toSet()

    private val _revision = MutableStateFlow(0L)
    override val revision: StateFlow<Long> = _revision.asStateFlow()

    init {
        connection?.let { conn ->
            scope.launch {
                conn.currentHello.collect { socketHello ->
                    val hello = socketHello?.hello ?: return@collect
                    advertisedFeatures = hello.features.toSet()
                }
            }
            scope.launch {
                conn.events.collect { event ->
                    when (event) {
                        PeopleLookupChangedEvent -> reset()
                        is Hello -> {
                            advertisedFeatures = event.features.toSet()
                            if (event.resumed != true) {
                                // Non-resumed reconnect may have missed people_lookup_changed while offline.
                                reset()
                            } else {
                                synchronized(lock) {
                                    stateCache = null
                                    stateFlight = null
                                }
                            }
                        }
                        is FeaturesChangedEvent -> {
                            val hadFeature = PeopleLookupFeature in advertisedFeatures
                            val next = event.features.toSet()
                            advertisedFeatures = next
                            val hasFeature = PeopleLookupFeature in next
                            if (hadFeature != hasFeature) {
                                reset()
                            } else {
                                synchronized(lock) {
                                    stateCache = null
                                    stateFlight = null
                                }
                            }
                        }
                        else -> Unit
                    }
                }
            }
        }
    }

    private fun hasFeature(): Boolean {
        featureEnabled?.let { return it() }
        val conn = connection ?: return false
        val features = conn.currentHello.value?.hello?.features
            ?: conn.lastHello?.features
            ?: advertisedFeatures
        return PeopleLookupFeature in features
    }

    private fun isFresh(entry: CacheEntry?, at: Long): Boolean {
        if (entry == null) return false
        val ttl = if (entry.person != null) POSITIVE_TTL_MS else NEGATIVE_TTL_MS
        return at - entry.at < ttl
    }

    private fun boundLocked(at: Long) {
        if (known.size <= MAX_CACHE_ENTRIES) return
        val expired = known.entries.filter { !isFresh(it.value, at) }.map { it.key }
        expired.forEach { known.remove(it) }
        val iterator = known.keys.iterator()
        while (known.size > MAX_CACHE_ENTRIES && iterator.hasNext()) {
            val _ = iterator.next()
            iterator.remove()
        }
    }

    override fun prefixes(): Set<PeopleLookupPrefix> = synchronized(lock) { knownPrefixes }

    override fun prefetchState() {
        if (!hasFeature()) return
        val at = now()
        val gen: Long
        synchronized(lock) {
            val cached = stateCache
            if (cached != null && at - cached.at < STATE_TTL_MS) return
            if (stateFlight != null) return
            gen = generation
        }
        scope.launch { ensureAvailable(gen) }
    }

    override fun ask(queries: Collection<String>) {
        if (queries.isEmpty() || !hasFeature()) return
        val at = now()
        val shouldSchedule: Boolean
        synchronized(lock) {
            var added = false
            for (raw in queries) {
                val q = raw.trim()
                if (q.isEmpty() || q in asking || isFresh(known[q], at)) continue
                waiting.add(q)
                added = true
            }
            shouldSchedule = added && flushJob?.isActive != true
            if (shouldSchedule) {
                val gen = generation
                flushJob = scope.launch {
                    delay(DEBOUNCE_MS)
                    val batchAll: List<String>
                    synchronized(lock) {
                        flushJob = null
                        if (gen != generation || waiting.isEmpty()) return@launch
                        batchAll = waiting.toList()
                        waiting.clear()
                    }
                    runBatches(gen, batchAll)
                }
            }
        }
    }

    override fun resolved(query: String): ResolvedPerson? {
        if (query.isEmpty()) return null
        val at = now()
        return synchronized(lock) {
            val entry = known[query] ?: return@synchronized null
            if (!isFresh(entry, at)) null else entry.person
        }
    }

    override suspend fun fetchCard(person: ResolvedPerson): PeopleLookupCard =
        api.card(person.extension, person.contribution, person.id)

    override suspend fun loadAvatar(path: String): ByteArray = api.avatar(path)

    override suspend fun openChat(messagingSource: MessagingSourceID, userId: PeopleLookupUserID): ExtensionMessagingChatOpened =
        api.openChat(messagingSource, userId)

    override fun reset() {
        synchronized(lock) {
            generation++
            flushJob?.cancel()
            flushJob = null
            known.clear()
            waiting.clear()
            asking.clear()
            stateCache = null
            stateFlight = null
            knownPrefixes = emptySet()
        }
        _revision.value = _revision.value + 1L
    }

    private suspend fun ensureAvailable(gen: Long): Boolean {
        if (!hasFeature()) return false
        val at = now()
        val flight: CompletableDeferred<PeopleLookupState>
        val owner: Boolean
        synchronized(lock) {
            if (gen != generation) return false
            val cached = stateCache
            if (cached != null && at - cached.at < STATE_TTL_MS) {
                return cached.value.available
            }
            val existing = stateFlight
            if (existing != null) {
                flight = existing
                owner = false
            } else {
                flight = CompletableDeferred()
                stateFlight = flight
                owner = true
            }
        }
        if (owner) {
            val fetched = try {
                api.state()
            } catch (cancelled: CancellationException) {
                synchronized(lock) {
                    if (stateFlight === flight) stateFlight = null
                }
                flight.cancel(cancelled)
                throw cancelled
            } catch (_: Exception) {
                // Transient failure: do not lock out subsequent lookups for the full state TTL.
                synchronized(lock) {
                    if (stateFlight === flight) stateFlight = null
                }
                flight.complete(PeopleLookupState(available = false))
                return false
            }
            val finishedAt = now()
            var prefixesChanged = false
            synchronized(lock) {
                if (stateFlight === flight) stateFlight = null
                if (gen == generation) {
                    stateCache = StateCache(fetched, finishedAt)
                    val nextPrefixes = fetched.declaredPrefixes()
                    if (nextPrefixes != knownPrefixes) {
                        knownPrefixes = nextPrefixes
                        prefixesChanged = true
                    }
                }
            }
            flight.complete(fetched)
            if (prefixesChanged) {
                _revision.value = _revision.value + 1L
            }
            return fetched.available
        }
        return try {
            flight.await().available
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            false
        }
    }

    private suspend fun runBatches(gen: Long, batchAll: List<String>) {
        val available = ensureAvailable(gen)
        if (!available) {
            val at = now()
            synchronized(lock) {
                if (gen != generation) return
                // Only write negative cache when the hub positively confirmed available == false.
                val confirmedUnavailable = stateCache?.let { !it.value.available && at - it.at < STATE_TTL_MS } == true
                if (confirmedUnavailable) {
                    for (q in batchAll) {
                        known[q] = CacheEntry(person = null, at = at)
                    }
                    boundLocked(at)
                }
            }
            return
        }
        for (chunk in batchAll.chunked(MAX_BATCH_SIZE)) {
            scope.launch { resolveBatch(gen, chunk) }
        }
    }

    private suspend fun resolveBatch(gen: Long, queries: List<String>) {
        val supportsSourceless: Boolean
        synchronized(lock) {
            if (gen != generation) return
            asking.addAll(queries)
            supportsSourceless = stateCache?.value?.supportsSourcelessUri == true
        }
        // Rolling-upgrade compatibility (new client -> older hub): older hubs do not rewrite
        // source-less `persona://person/<id>` URIs before calling pre-upgrade providers, so fall
        // back to sending the bare `<id>` on the wire and map matches back to the original query key.
        // Guard the final wire query against the hub's 128-rune bound so one overlong query
        // (for example passed directly to `ask`) is skipped instead of failing the entire batch.
        val wireByOrig = LinkedHashMap<String, String>(queries.size)
        val wireQueries = ArrayList<String>(queries.size)
        val wireSeen = HashSet<String>(queries.size)
        for (q in queries) {
            val bare = if (!supportsSourceless) PersonRefs.sourcelessPersonaPersonId(q) else null
            val wq = (bare ?: q).trim()
            if (wq.isEmpty() ||
                wq.codePointCount(0, wq.length) > PersonRefs.MAX_QUERY_CODE_POINTS ||
                wq.any { it == '\r' || it == '\n' || it == '\u0000' }
            ) {
                continue
            }
            wireByOrig[q] = wq
            if (wireSeen.add(wq)) {
                wireQueries.add(wq)
            }
        }
        val matched: Map<String, ResolvedPerson>? = if (wireQueries.isEmpty()) {
            emptyMap()
        } else {
            try {
                api.resolve(wireQueries).associateBy { it.query }
            } catch (cancelled: CancellationException) {
                synchronized(lock) { asking.removeAll(queries.toSet()) }
                throw cancelled
            } catch (_: Exception) {
                // Transient failure: leave plain text and do not write negative cache entries.
                null
            }
        }
        val at = now()
        var changed = false
        synchronized(lock) {
            asking.removeAll(queries.toSet())
            if (gen != generation || matched == null) return
            for (q in queries) {
                val prev = known[q]?.person
                val wq = wireByOrig[q]
                val rawHit = if (wq != null) matched[wq] else null
                val next = rawHit?.let { if (it.query == q) it else it.copy(query = q) }
                known.remove(q)
                known[q] = CacheEntry(person = next, at = at)
                if (prev?.id != next?.id ||
                    prev?.name != next?.name ||
                    prev?.avatarUrl != next?.avatarUrl ||
                    prev?.extension != next?.extension ||
                    prev?.contribution != next?.contribution ||
                    prev?.handle != next?.handle
                ) {
                    changed = true
                }
            }
            boundLocked(at)
        }
        if (changed) {
            _revision.value = _revision.value + 1L
        }
    }

    companion object {
        const val POSITIVE_TTL_MS = 5 * 60_000L
        const val NEGATIVE_TTL_MS = 60_000L
        const val STATE_TTL_MS = 60_000L
        const val MAX_BATCH_SIZE = 30
        const val DEBOUNCE_MS = 60L
        const val MAX_CACHE_ENTRIES = 2000
    }
}
