package persona.core.data

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import java.io.File
import persona.core.contracts.PeopleLookupChangedEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.MessagingSourceID
import persona.core.contracts.api.PeopleLookupApi
import persona.core.contracts.api.PeopleLookupCard
import persona.core.contracts.api.PeopleLookupFeature
import persona.core.contracts.api.PeopleLookupPersonID
import persona.core.contracts.api.PeopleLookupPrefix
import persona.core.contracts.api.PeopleLookupProviderState
import persona.core.contracts.api.PeopleLookupState
import persona.core.contracts.api.PeopleLookupUserID
import persona.core.contracts.api.ResolvedPerson
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.ExtensionID
import persona.core.contracts.generated.ExtensionMessagingChatOpened
import persona.core.contracts.generated.ExtensionPeopleLookupContributionID

@OptIn(ExperimentalCoroutinesApi::class)
class PeopleLookupRepositoryTest {
    private class FakeHubConnection(initialFeatures: List<String>) : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 32)
        override var lastHello: Hello? = Hello(features = initialFeatures)
        override val currentHello = MutableStateFlow<SocketHello?>(SocketHello(1L, Hello(features = initialFeatures)))
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = false

        fun pushHello(features: List<String>, resumed: Boolean?) {
            val h = Hello(features = features, resumed = resumed)
            lastHello = h
            currentHello.value = SocketHello((currentHello.value?.generation ?: 0L) + 1L, h)
            events.tryEmit(h)
        }
    }

    private class FakePeopleLookupApi : PeopleLookupApi {
        var stateCalls = 0
        var available = true
        var supportsSourcelessUri = false
        var providers: List<PeopleLookupProviderState> = emptyList()
        var failResolve = false
        val resolveBatches = mutableListOf<List<String>>()
        val directory = mutableMapOf<String, ResolvedPerson>()

        override suspend fun state(): PeopleLookupState {
            stateCalls++
            return PeopleLookupState(
                available = available,
                supportsSourcelessUri = supportsSourcelessUri,
                providers = providers,
            )
        }

        override suspend fun resolve(queries: List<String>, source: String?): List<ResolvedPerson> {
            resolveBatches += queries
            if (failResolve) error("transient timeout")
            return queries.mapNotNull { directory[it] }
        }

        override suspend fun card(
            extension: ExtensionID,
            contribution: ExtensionPeopleLookupContributionID,
            id: PeopleLookupPersonID,
        ): PeopleLookupCard = PeopleLookupCard(found = true, id = id, name = "Card ${id.raw}")

        override suspend fun avatar(path: String): ByteArray = byteArrayOf(1, 2, 3)

        override suspend fun openChat(messagingSource: MessagingSourceID, userId: PeopleLookupUserID): ExtensionMessagingChatOpened =
            ExtensionMessagingChatOpened(conversationId = "conv_${userId.raw}")
    }

    private fun person(query: String, name: String) = ResolvedPerson(
        query = query,
        extension = ExtensionID("dir"),
        contribution = ExtensionPeopleLookupContributionID("corp"),
        id = PeopleLookupPersonID("id_$query"),
        name = name,
        handle = query,
        sourceLabel = "Directory",
        hasCard = true,
    )

    @Test fun ignoresQueriesWhenFeatureFlagIsAbsent() = runTest {
        val conn = FakeHubConnection(initialFeatures = emptyList())
        val api = FakePeopleLookupApi().apply { directory["alice"] = person("alice", "Alice") }
        val repo = PeopleLookupRepository("hub/1", api, conn, backgroundScope, now = { testScheduler.currentTime })

        repo.ask(listOf("alice"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()

        assertEquals(0, api.stateCalls)
        assertEquals(0, api.resolveBatches.size)
        assertNull(repo.resolved("alice"))
    }

    @Test fun debouncesBatchesUpToThirtyAndCachesPositiveAndNegativeHits() = runTest {
        val conn = FakeHubConnection(initialFeatures = listOf(PeopleLookupFeature))
        val api = FakePeopleLookupApi().apply {
            for (i in 1..35) directory["u$i"] = person("u$i", "User $i")
        }
        val repo = PeopleLookupRepository("hub/1", api, conn, backgroundScope, now = { testScheduler.currentTime })

        val queries = (1..35).map { "u$it" } + listOf("u1", "missing_user")
        repo.ask(queries.take(15))
        repo.ask(queries.drop(15))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()

        assertEquals(1, api.stateCalls)
        assertEquals(2, api.resolveBatches.size)
        assertEquals(30, api.resolveBatches[0].size)
        assertEquals(6, api.resolveBatches[1].size)
        assertEquals("User 1", repo.resolved("u1")?.name)
        assertEquals("User 35", repo.resolved("u35")?.name)
        assertNull(repo.resolved("missing_user"))

        // Positive and negative cache hits skip re-querying within TTL.
        repo.ask(listOf("u1", "missing_user"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(2, api.resolveBatches.size)

        // After 60s negative TTL expires, missing_user is re-queried while u1 stays positively cached (5m).
        api.directory["missing_user"] = person("missing_user", "Newly Added")
        advanceTimeBy(PeopleLookupRepository.NEGATIVE_TTL_MS + 10)
        repo.ask(listOf("u1", "missing_user"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(3, api.resolveBatches.size)
        assertEquals(listOf("missing_user"), api.resolveBatches.last())
        assertEquals("Newly Added", repo.resolved("missing_user")?.name)

        // After 5m positive TTL expires, u1 is re-queried.
        advanceTimeBy(PeopleLookupRepository.POSITIVE_TTL_MS + 10)
        repo.ask(listOf("u1"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(4, api.resolveBatches.size)
        assertEquals(listOf("u1"), api.resolveBatches.last())
    }

    @Test fun transientResolveFailureDoesNotWriteNegativeCache() = runTest {
        val conn = FakeHubConnection(initialFeatures = listOf(PeopleLookupFeature))
        val api = FakePeopleLookupApi().apply {
            directory["alice"] = person("alice", "Alice")
            failResolve = true
        }
        val repo = PeopleLookupRepository("hub/1", api, conn, backgroundScope, now = { testScheduler.currentTime })

        repo.ask(listOf("alice"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertNull(repo.resolved("alice"))
        assertEquals(1, api.resolveBatches.size)

        // Next attempt succeeds immediately without waiting for negative TTL.
        api.failResolve = false
        repo.ask(listOf("alice"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(2, api.resolveBatches.size)
        assertEquals("Alice", repo.resolved("alice")?.name)
    }

    @Test fun invalidatesCachesOnPeopleLookupChangedAndNonResumedReconnectButKeepsOnResumedHello() = runTest {
        val conn = FakeHubConnection(initialFeatures = listOf(PeopleLookupFeature))
        val api = FakePeopleLookupApi().apply {
            directory["alice"] = person("alice", "Alice")
        }
        val repo = PeopleLookupRepository("hub/1", api, conn, backgroundScope, now = { testScheduler.currentTime })

        repo.ask(listOf("alice", "ghost"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertNotNull(repo.resolved("alice"))
        assertNull(repo.resolved("ghost"))
        val revBefore = repo.revision.value

        // Resumed hello preserves positive/negative cache and only clears state cache.
        conn.pushHello(listOf(PeopleLookupFeature), resumed = true)
        runCurrent()
        assertNotNull(repo.resolved("alice"))
        assertEquals(revBefore, repo.revision.value)

        // Non-resumed hello clears both positive and negative caches and bumps revision.
        conn.pushHello(listOf(PeopleLookupFeature), resumed = false)
        runCurrent()
        assertNull(repo.resolved("alice"))
        assertEquals(revBefore + 1L, repo.revision.value)

        // Re-populate and then broadcast people_lookup_changed.
        api.directory["ghost"] = person("ghost", "Ghost Found")
        repo.ask(listOf("alice", "ghost"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals("Ghost Found", repo.resolved("ghost")?.name)

        val revBeforeChanged = repo.revision.value
        conn.events.tryEmit(PeopleLookupChangedEvent)
        runCurrent()
        assertNull(repo.resolved("alice"))
        assertNull(repo.resolved("ghost"))
        assertEquals(revBeforeChanged + 1L, repo.revision.value)
    }

    @Test fun prefetchesAndPublishesProviderDeclaredPrefixesAndClearsOnReset() = runTest {
        val conn = FakeHubConnection(initialFeatures = listOf(PeopleLookupFeature))
        val api = FakePeopleLookupApi().apply {
            providers = listOf(
                PeopleLookupProviderState(
                    extension = ExtensionID("custom-dir"),
                    contribution = ExtensionPeopleLookupContributionID("corp"),
                    name = "Corp Directory",
                    prefixes = listOf("Dir", "corp", "bad prefix!"),
                ),
            )
        }
        val repo = PeopleLookupRepository("hub/1", api, conn, backgroundScope, now = { testScheduler.currentTime })

        assertEquals(emptySet<PeopleLookupPrefix>(), repo.prefixes())
        val rev0 = repo.revision.value

        repo.prefetchState()
        runCurrent()

        assertEquals(1, api.stateCalls)
        assertEquals(
            setOf(PeopleLookupPrefix.parse("dir"), PeopleLookupPrefix.parse("corp")),
            repo.prefixes(),
        )
        assertEquals(rev0 + 1L, repo.revision.value)

        // Second prefetch within TTL reuses cached state.
        repo.prefetchState()
        runCurrent()
        assertEquals(1, api.stateCalls)

        // people_lookup_changed clears prefixes and increments revision.
        conn.events.tryEmit(PeopleLookupChangedEvent)
        runCurrent()
        assertEquals(emptySet<PeopleLookupPrefix>(), repo.prefixes())
        assertEquals(rev0 + 2L, repo.revision.value)
    }

    @Test fun fallsBackToBareIdForSourcelessUriOnOlderHubAndPreservesUriOnNewerHub() = runTest {
        val conn = FakeHubConnection(initialFeatures = listOf(PeopleLookupFeature))
        val api = FakePeopleLookupApi().apply {
            supportsSourcelessUri = false
            directory["alice"] = person("alice", "Alice Legacy")
            directory["persona://person/alice"] = person("persona://person/alice", "Alice Modern")
        }
        val repo = PeopleLookupRepository("hub/1", api, conn, backgroundScope, now = { testScheduler.currentTime })

        // Older hub (supportsSourcelessUri=false): sends bare "alice", stores hit under "persona://person/alice".
        repo.ask(listOf("persona://person/alice"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(listOf(listOf("alice")), api.resolveBatches)
        assertEquals("Alice Legacy", repo.resolved("persona://person/alice")?.name)
        assertEquals("persona://person/alice", repo.resolved("persona://person/alice")?.query)

        // Newer hub (supportsSourcelessUri=true): sends full "persona://person/alice" verbatim.
        api.resolveBatches.clear()
        api.supportsSourcelessUri = true
        repo.reset()
        repo.ask(listOf("persona://person/alice"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(listOf(listOf("persona://person/alice")), api.resolveBatches)
        assertEquals("Alice Modern", repo.resolved("persona://person/alice")?.name)

        // Direct ask callers with a 120-code-point source-less URI:
        // - Older hub: bare 120-code-point fallback fits within 128 and resolves.
        // - Newer hub: 137-code-point wire URI is skipped individually without failing siblings.
        val longId120 = "u".repeat(120)
        val longUri = "persona://person/$longId120"
        api.directory[longId120] = person(longId120, "Long Legacy")

        api.resolveBatches.clear()
        api.supportsSourcelessUri = false
        repo.reset()
        repo.ask(listOf(longUri, "persona://person/alice"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(listOf(listOf(longId120, "alice")), api.resolveBatches)
        assertEquals("Long Legacy", repo.resolved(longUri)?.name)
        assertEquals(longUri, repo.resolved(longUri)?.query)
        assertEquals("Alice Legacy", repo.resolved("persona://person/alice")?.name)

        api.resolveBatches.clear()
        api.supportsSourcelessUri = true
        repo.reset()
        repo.ask(listOf(longUri, "persona://person/alice"))
        advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
        runCurrent()
        assertEquals(listOf(listOf("persona://person/alice")), api.resolveBatches)
        assertNull(repo.resolved(longUri))
        assertEquals("Alice Modern", repo.resolved("persona://person/alice")?.name)
    }

    private fun fixtureFile(): File {
        System.getProperty("persona.repo.root")?.let { root ->
            val candidate = File(root, "spec/fixtures/people-lookup-bounds/cases.json")
            if (candidate.isFile) return candidate
        }
        var dir: File? = File(System.getProperty("user.dir")).canonicalFile
        while (dir != null) {
            val candidate = File(dir, "spec/fixtures/people-lookup-bounds/cases.json")
            if (candidate.isFile) return candidate
            dir = dir.parentFile
        }
        error("Unable to locate spec/fixtures/people-lookup-bounds/cases.json")
    }

    private fun expandFixtureString(el: JsonElement): String = when (el) {
        is JsonPrimitive -> el.content
        is JsonObject -> el.getValue("prefix").jsonPrimitive.content +
            el.getValue("repeat").jsonPrimitive.content.repeat(el.getValue("count").jsonPrimitive.int)
        else -> error("Unexpected fixture string element: $el")
    }

    @Test fun replaysSharedPeopleLookupBoundsClientWireFixtures() = runTest {
        val root = JsonCodec.parseToJsonElement(fixtureFile().readText()).jsonObject
        assertEquals(1, root.getValue("version").jsonPrimitive.int)
        val cases = root.getValue("client_wire_cases").jsonArray
        assertTrue(cases.isNotEmpty())
        for (el in cases) {
            val tc = el.jsonObject
            val name = tc.getValue("name").jsonPrimitive.content
            val input = tc.getValue("input").jsonObject
            val supportsSourceless = input.getValue("supports_sourceless_uri").jsonPrimitive.boolean
            val queries = input.getValue("queries").jsonArray.map(::expandFixtureString)
            val expectedWire = tc.getValue("expected").jsonObject.getValue("wire_queries").jsonArray.map(::expandFixtureString)

            val conn = FakeHubConnection(initialFeatures = listOf(PeopleLookupFeature))
            val api = FakePeopleLookupApi().apply { supportsSourcelessUri = supportsSourceless }
            val repo = PeopleLookupRepository("hub/fixture-$name", api, conn, backgroundScope, now = { testScheduler.currentTime })

            repo.ask(queries)
            advanceTimeBy(PeopleLookupRepository.DEBOUNCE_MS + 10)
            runCurrent()
            assertEquals("Fixture case '$name'", listOf(expectedWire), api.resolveBatches)
        }
    }
}
