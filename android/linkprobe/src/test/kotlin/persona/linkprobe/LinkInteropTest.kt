package persona.linkprobe

import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.util.concurrent.CopyOnWriteArrayList

/**
 * Against a real hub and manager, which write a pairing link to `-PlinkProbePairFile` and then drive the phone's side:
 * drop the link once, then revoke it (linkprobe/README.md "Interoperability"). Skipped without one.
 */
class LinkInteropTest {
    @Test fun pairsConnectsReconnectsAndStopsWhenRevoked() = runBlocking {
        val path = System.getProperty("linkprobe.pairFile")
        assumeTrue("no hub to pair with", path != null)
        val file = File(path!!)
        withTimeout(120_000) { while (!file.exists()) delay(100) }
        var saved: LinkConfig? = null
        val store = object : LinkStore {
            override fun load() = saved
            override fun save(config: LinkConfig) { saved = config }
            override fun clear() { saved = null }
        }
        val config = LinkClient.pair(PairLink.parse(file.readText())!!, "Test phone", store)
        assertEquals("laptop", config.machine)
        val states = CopyOnWriteArrayList<LinkState>()
        val client = LinkClient(store, NodeResponder("Test phone", "arm64", "7d1f5f6e-52a5-4bb5-9d55-0b6a4c1f0d11"), "linkprobe",
            { System.nanoTime() / 1_000_000 }, { states += it })
        val run = launch { client.run() }
        withTimeout(90_000) { while (states.lastOrNull() != LinkState.Revoked) delay(50) }
        run.cancelAndJoin()
        println("states: " + states.map { it.javaClass.simpleName })
        assertNull("the credential outlived its revocation", saved)
        // Twice: at first, and again after the hub dropped the link.
        val connections = states.filterIndexed { i, s -> s is LinkState.Connected && states.getOrNull(i - 1) !is LinkState.Connected }
        assertEquals(2, connections.size)
    }
}
