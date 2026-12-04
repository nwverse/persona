package persona.platform.notify

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.ExtensionAlertCategory
import persona.core.contracts.generated.ExtensionAlertCategories
import persona.core.contracts.generated.ExtensionAlertCategoryID
import persona.core.contracts.generated.ExtensionAlertPriority
import persona.core.contracts.generated.ExtensionID
import java.io.IOException
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/**
 * Round-1 GPT finding for the HubService trigger (#23066): synchronization must be driven by each non-null
 * identity-checked `currentHello` generation plus the selected-connection identity, not by an Online edge on
 * `connection.state`. These tests hold the extracted [collectExtensionChannelSyncs] coordinator. The collector
 * runs on a background dispatcher (as the service scope does); the test thread only drives the StateFlow and waits
 * on latches, so a slow in-flight fetch can be superseded deterministically.
 */
class ExtensionChannelSyncTriggerTest {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    @After fun tearDown() {
        scope.cancel()
    }

    private fun category(extension: String, id: String = "cat") = ExtensionAlertCategory(
        extension = ExtensionID(extension),
        extensionName = extension,
        id = ExtensionAlertCategoryID(id),
        title = id,
        priority = ExtensionAlertPriority.P1,
    )

    private fun key(
        connectionId: String = "hub-a",
        generation: Long = 1,
        features: Set<String> = setOf(ExtensionNotificationChannels.FEATURE),
    ) = ExtensionChannelSyncKey(connectionId, generation, features)

    private fun awaitUntil(timeoutMs: Long = 5_000, condition: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (condition()) return
            Thread.sleep(10)
        }
        throw AssertionError("condition not met within ${timeoutMs}ms")
    }

    private fun startCollector(
        keys: MutableStateFlow<ExtensionChannelSyncKey?>,
        fetches: CopyOnWriteArrayList<ExtensionChannelSyncKey> = CopyOnWriteArrayList(),
        applied: CopyOnWriteArrayList<ExtensionChannelSyncKey> = CopyOnWriteArrayList(),
        apply: suspend (ExtensionChannelSyncKey, List<ExtensionAlertCategory>) -> Unit = { key, _ -> applied.add(key) },
        fetch: suspend (ExtensionChannelSyncKey) -> ExtensionAlertCategories?,
    ) {
        scope.launch {
            collectExtensionChannelSyncs(
                generations = keys,
                fetchCategories = { key -> fetches.add(key); fetch(key) },
                applyCategories = apply,
            )
        }
    }

    @Test fun gracePeriodReconnectWithStateStayingOnlineSyncsEachNewSocketGeneration() {
        // Production shape: OkHttpHubConnection keeps state == Online through the 8/30 s grace; only the
        // identity-checked currentHello generation moves (socket number 1 -> 2).
        val keys = MutableStateFlow<ExtensionChannelSyncKey?>(key(generation = 1))
        val applied = CopyOnWriteArrayList<ExtensionChannelSyncKey>()
        startCollector(keys, applied = applied) {
            ExtensionAlertCategories(listOf(category("hub-a", "digest")))
        }

        awaitUntil { applied.size == 1 }
        assertEquals(1L, applied.first().socketGeneration)

        keys.value = key(generation = 2)
        awaitUntil { applied.size == 2 }
        assertEquals(listOf(1L, 2L), applied.map { it.socketGeneration })
        assertTrue(applied.all { it.connectionId == "hub-a" })
    }

    @Test fun switchingBetweenAlreadyOnlineHubsSyncsTheNewSelectedConnection() {
        // Two selected groups are both Online; the coarse state flow never edges. Socket generations restart at 1
        // per connection, so the stable connection id is part of the trigger identity.
        val keys = MutableStateFlow<ExtensionChannelSyncKey?>(key(connectionId = "hub-a", generation = 1))
        val applied = CopyOnWriteArrayList<String>()
        startCollector(
            keys,
            apply = { generation, categories ->
                applied.add("${generation.connectionId}:${categories.single().extension.raw}")
            },
        ) { generation ->
            ExtensionAlertCategories(listOf(category(generation.connectionId, "digest")))
        }

        awaitUntil { applied.size == 1 }
        keys.value = key(connectionId = "hub-b", generation = 1)
        awaitUntil { applied.size == 2 }
        assertEquals(listOf("hub-a:hub-a", "hub-b:hub-b"), applied)
    }

    @Test fun aGenerationWithoutTheFeatureDoesNotFetch() {
        val keys = MutableStateFlow<ExtensionChannelSyncKey?>(null)
        val fetches = CopyOnWriteArrayList<ExtensionChannelSyncKey>()
        startCollector(keys, fetches = fetches, apply = { _, _ -> error("a feature-less generation must not apply") }) {
            ExtensionAlertCategories(emptyList())
        }
        keys.value = key(features = emptySet())
        Thread.sleep(200)
        assertEquals(0, fetches.size)
    }

    @Test fun aNullListSkipsApplyButTheNextGenerationStillSyncs() {
        val keys = MutableStateFlow<ExtensionChannelSyncKey?>(key(generation = 1))
        val applied = CopyOnWriteArrayList<Long>()
        val calls = CopyOnWriteArrayList<Long>()
        startCollector(keys, apply = { generation, _ -> applied.add(generation.socketGeneration) }) { generation ->
            calls.add(generation.socketGeneration)
            if (generation.socketGeneration == 1L) null else ExtensionAlertCategories(emptyList())
        }
        awaitUntil { calls.size == 1 }
        Thread.sleep(150)
        assertTrue("a null answer must not apply", applied.isEmpty())

        keys.value = key(generation = 2)
        awaitUntil { applied.size == 1 }
        assertEquals(listOf(2L), applied)
    }

    @Test fun aFetchFailureIsContainedAndDoesNotKillTheCollector() {
        val keys = MutableStateFlow<ExtensionChannelSyncKey?>(key(generation = 1))
        val applied = CopyOnWriteArrayList<Long>()
        val calls = CopyOnWriteArrayList<Long>()
        startCollector(keys, apply = { generation, _ -> applied.add(generation.socketGeneration) }) { generation ->
            calls.add(generation.socketGeneration)
            if (generation.socketGeneration == 1L) throw IOException("list unavailable")
            else ExtensionAlertCategories(emptyList())
        }
        awaitUntil { calls.size == 1 }
        Thread.sleep(150)
        assertTrue(applied.isEmpty())

        keys.value = key(generation = 2)
        awaitUntil { applied.size == 1 }
        assertEquals(listOf(2L), applied)
    }

    @Test fun aStaleResponseFromASupersededGenerationIsFencedBeforeApply() {
        val keys = MutableStateFlow<ExtensionChannelSyncKey?>(key(connectionId = "hub-a", generation = 1))
        val applied = CopyOnWriteArrayList<String>()
        val aEntered = CountDownLatch(1)
        val releaseA = CompletableDeferred<Unit>()
        startCollector(
            keys,
            apply = { generation, categories ->
                applied.add("${generation.connectionId}:${categories.single().id.raw}")
            },
        ) { generation ->
            if (generation.connectionId == "hub-a") {
                aEntered.countDown()
                // Model a fetch whose stale answer is produced after the generation changes (a call that does not
                // abort its result on cancellation). The coordinator's generation fence must drop that answer.
                try {
                    releaseA.await()
                } catch (cancelled: CancellationException) {
                    // Supersession cancelled the in-flight fetch; fall through with the stale list to reach the fence.
                }
                ExtensionAlertCategories(listOf(category("hub-a", "a-cat")))
            } else {
                ExtensionAlertCategories(listOf(category("hub-b", "b-cat")))
            }
        }

        assertTrue("generation A fetch did not start", aEntered.await(5, TimeUnit.SECONDS))
        // A newer selected generation supersedes A while A's list is still in flight.
        keys.value = key(connectionId = "hub-b", generation = 1)
        awaitUntil { applied.contains("hub-b:b-cat") }

        // Let the cancelled A block reach its fence; without the fence it would append hub-a's stale channel.
        Thread.sleep(300)
        assertEquals(listOf("hub-b:b-cat"), applied)
        releaseA.complete(Unit)
    }
}
