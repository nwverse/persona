package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.state.DisconnectPersistenceCoalescer
import persona.spacepro.state.PairingRecoveryGate
import persona.spacepro.state.HubRosterError
import persona.spacepro.state.HubRosterItem
import persona.spacepro.state.HubRosterResult
import persona.spacepro.state.SecureHubStore
import persona.spacepro.state.SpatialHubRosterPolicy
import persona.spacepro.state.SpatialHubRosterReducer
import persona.spacepro.state.SpatialHubRosterState
import java.nio.charset.StandardCharsets
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import kotlin.random.Random

class SpaceProWave49MultiHubRosterTest {

    private class InMemoryStorage(var failWrites: Boolean = false) : SecureHubStore.KeyValueStorage {
        val map = LinkedHashMap<String, Any?>()
        override fun getString(key: String): String? = map[key] as? String
        @Suppress("UNCHECKED_CAST")
        override fun getStringSet(key: String): Set<String>? = map[key] as? Set<String>
        override fun applyBatch(puts: Map<String, Any?>, removes: Set<String>, clearAll: Boolean): Boolean {
            if (failWrites) return false
            if (clearAll) map.clear()
            removes.forEach { map.remove(it) }
            puts.forEach { (k, v) -> if (v == null) map.remove(k) else map[k] = v }
            return true
        }
    }

    private class AesGcmTestCipher(
        private val key: SecretKey = KeyGenerator.getInstance("AES").apply { init(256) }.generateKey(),
        var failEncryptForHub: String? = null,
    ) : SecureHubStore.TokenCipher {
        override fun encrypt(plaintext: String, hubId: String): String? {
            if (failEncryptForHub == hubId) return null
            val aad = "persona-hub-v2:${hubId.trim()}".toByteArray(StandardCharsets.UTF_8)
            return SecureHubStore.encryptWithKey(plaintext, key, aad)?.let { "v2:$it" }
        }

        fun encryptLegacyWithoutAad(plaintext: String): String? =
            SecureHubStore.encryptWithKey(plaintext, key, aad = null)

        override fun decrypt(encoded: String, hubId: String): String? {
            return if (encoded.startsWith("v2:")) {
                val aad = "persona-hub-v2:${hubId.trim()}".toByteArray(StandardCharsets.UTF_8)
                SecureHubStore.decryptWithKey(encoded.removePrefix("v2:"), key, aad)
            } else {
                SecureHubStore.decryptWithKey(encoded, key, aad = null)
            }
        }
    }

    @Test
    fun urlValidationEndpointKeysSurrogatesAndRedactedToStringHold() {
        assertEquals("https://hub-a.example.test:18662", SpatialHubRosterPolicy.normalizeAllowedRoute("https://hub-a.example.test:18662/"))
        assertEquals("https://hub-a.example.test/persona", SpatialHubRosterPolicy.normalizeAllowedRoute("https://hub-a.example.test/persona/"))
        assertEquals("http://localhost:18660", SpatialHubRosterPolicy.normalizeAllowedRoute("http://localhost:18660"))
        // Persisted pairing routes support native LAN HTTP (.local); manual WebView routes remain strict HTTPS/loopback.
        assertEquals("http://mac-studio.local:18660", SpatialHubRosterPolicy.normalizeAllowedRoute("http://mac-studio.local:18660/"))
        assertNull(SpatialHubRosterPolicy.normalizeManualRoute("http://mac-studio.local:18660/"))
        assertNull(SpatialHubRosterPolicy.normalizeAllowedRoute("http://hub-a.example.test:18660"))
        assertNull(SpatialHubRosterPolicy.normalizeAllowedRoute("javascript:alert(1)"))
        assertNull(SpatialHubRosterPolicy.normalizeAllowedRoute("file:///etc/passwd"))
        assertNull(SpatialHubRosterPolicy.normalizeAllowedRoute("https://user:pass@hub-a.example.test:18662"))
        assertNull(SpatialHubRosterPolicy.normalizeAllowedRoute("https://hub-a.example.test:18662?k=v"))
        assertNull(SpatialHubRosterPolicy.normalizeAllowedRoute("https://hub-a.example.test:18662#frag"))

        // Reverse-proxy sub-paths and distinct loopback schemes remain distinct endpoints.
        val pathA = "https://proxy.example.test/a"
        val pathB = "https://proxy.example.test/b"
        assertTrue(SpatialHubRosterPolicy.routeDedupeKey(pathA) != SpatialHubRosterPolicy.routeDedupeKey(pathB))
        assertEquals("https://proxy.example.test:443/a", SpatialHubRosterPolicy.displayRouteLabel(pathA, listOf(pathA, pathB)))
        assertTrue(
            SpatialHubRosterPolicy.routeDedupeKey("http://127.0.0.1:18660") !=
                SpatialHubRosterPolicy.routeDedupeKey("https://127.0.0.1:18660"),
        )

        // Label sanitizer removes ISO controls, U+2028/U+2029, and isolated surrogates while keeping valid pairs whole.
        val cleaned = SpatialHubRosterPolicy.sanitizeLabel("Home\u2028\u2029\uD83D\u0007\uDE00Hub " + "x".repeat(60))
        assertTrue(cleaned.length <= SpatialHubRosterPolicy.MAX_LABEL_CHARS)
        assertFalse(cleaned.contains('\u2028'))
        assertFalse(cleaned.contains('\u2029'))
        assertFalse(cleaned.contains('\u0007'))
        assertFalse(cleaned.contains('\uD83D'))
        assertFalse(cleaned.contains('\uDE00'))
        val pairBoundary = SpatialHubRosterPolicy.sanitizeLabel("a".repeat(47) + "\uD83D\uDE00")
        assertEquals(47, pairBoundary.length)

        val placeholderCred = "sample-credential-value-not-real-987654"
        val hub = SecureHubStore.StoredHub(
            hubId = "hub-1",
            address = "https://hub-a.example.test:18662",
            token = placeholderCred,
            fingerprint = "fp-1",
            deviceId = "dev-1",
            candidates = listOf("https://hub-b.example.test:18662"),
        )
        val entry = SecureHubStore.StoredHubEntry(hub = hub, label = "Studio", lastConnectedMs = 100L)
        val roster = SecureHubStore.StoredHubRoster(entries = listOf(entry), activeHubId = "hub-1")
        val item = SpatialHubRosterPolicy.itemFromStored(entry)
        assertNotNull(item)
        assertFalse(hub.toString().contains(placeholderCred))
        assertFalse(entry.toString().contains(placeholderCred))
        assertFalse(roster.toString().contains(placeholderCred))
        assertFalse(item.toString().contains(placeholderCred))

        val encoded = SpatialHubRosterPolicy.encodeMetadata(SpatialHubRosterState(items = listOf(item!!), activeHubId = "hub-1"))
        assertFalse(encoded.contains(placeholderCred))
        assertEquals("hub-1", SpatialHubRosterPolicy.decodeMetadata(encoded).activeHubId)
    }

    @Test
    fun normalizationRemapsSelectedRouteByKeyAndCapacityFailsClosed() {
        val normalized = SpatialHubRosterState(
            items = listOf(
                HubRosterItem(
                    hubId = "h1",
                    label = "Main",
                    routes = listOf("http://bad.example.test:18660", "https://a.example.test:18662", "https://b.example.test:18662"),
                    activeRouteIndex = 1, // originally points to "a"
                    fingerprint = null,
                    deviceId = null,
                ),
            ),
            activeHubId = "h1",
        ).normalize()
        assertEquals("https://a.example.test:18662", normalized.activeItem?.activeRouteUrl)
        assertEquals(0, normalized.activeItem?.activeRouteIndex)

        var state = normalized
        for (i in 2 until SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB) {
            state = (SpatialHubRosterReducer.addRoute(state, "h1", "https://r$i.example.test:18662") as HubRosterResult.Ok).state
        }
        assertEquals(SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB, state.activeItem?.routes?.size)
        assertEquals(
            HubRosterResult.Err(HubRosterError.TooManyRoutes),
            SpatialHubRosterReducer.addRoute(state, "h1", "https://overflow.example.test:18662"),
        )
        // Re-pairing an 8-route hub with a 9th route must fail with TooManyRoutes rather than truncating.
        assertEquals(
            HubRosterResult.Err(HubRosterError.TooManyRoutes),
            SpatialHubRosterReducer.upsert(state, "h1", "https://overflow.example.test:18662", "tok-new"),
        )
    }

    @Test
    fun secureHubStoreHandlesBlankTokenDupIdsDegradedAadSwapAndMigration() {
        val storage = InMemoryStorage()
        val cipher = AesGcmTestCipher()

        // Absent storage starts clean.
        assertEquals(SecureHubStore.RosterLoadResult.Absent, SecureHubStore.loadRosterResult(storage, cipher))

        // Legacy single-hub plaintext migration & loadRosterResult upgrade.
        storage.applyBatch(
            puts = mapOf(
                "hub_id" to "h-legacy",
                "address" to "https://legacy.example.test:18662",
                "token" to "tok-legacy",
            ),
            removes = emptySet(),
        )
        val migrated = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Complete
        assertEquals("h-legacy", migrated.roster.activeHubId)
        assertEquals("tok-legacy", migrated.roster.activeEntry?.hub?.token)
        assertNull("Legacy plaintext token must be removed", storage.getString("token"))

        // Save two hubs cleanly with AAD bound to hubId.
        val hubA = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub("hA", "https://a.example.test:18662", "tok-a", "fp-a", "d-a", listOf("https://a2.example.test:18662")),
            label = "Alpha",
            lastConnectedMs = 10L,
        )
        val hubB = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub("hB", "https://b.example.test:18662", "tok-b", "fp-b", "d-b"),
            label = "Beta",
            lastConnectedMs = 20L,
        )
        assertTrue(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA, hubB), "hA")))

        // Blank token upsert MUST fail without deleting existing hub A!
        assertFalse(
            SecureHubStore.upsertHub(
                storage,
                cipher,
                hubA.copy(hub = hubA.hub.copy(token = "   ")),
            ),
        )
        val afterBlank = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Complete
        assertEquals(2, afterBlank.roster.entries.size)
        assertEquals("tok-a", afterBlank.roster.entries.first { it.hub.hubId == "hA" }.hub.token)

        // Duplicate normalized ID rejected atomically.
        assertFalse(
            SecureHubStore.saveRoster(
                storage,
                cipher,
                SecureHubStore.StoredHubRoster(listOf(hubA, hubA.copy(hub = hubA.hub.copy(hubId = " hA "))), "hA"),
            ),
        )

        // Encryption failure aborts atomically without partial mutation.
        cipher.failEncryptForHub = "hC"
        val hubC = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub("hC", "https://c.example.test:18662", "tok-c", null, null),
            label = "Gamma",
        )
        assertFalse(SecureHubStore.upsertHub(storage, cipher, hubC))
        cipher.failEncryptForHub = null
        assertEquals(2, SecureHubStore.loadRoster(storage, cipher).entries.size)

        // Re-pairing hA preserves existing label, routes, and timestamp while refreshing trust/device metadata authoritatively.
        assertTrue(
            SecureHubStore.upsertHub(
                storage,
                cipher,
                SecureHubStore.StoredHubEntry(
                    SecureHubStore.StoredHub("hA", "https://a3.example.test:18662", "tok-a-new", null, null),
                    label = "",
                    lastConnectedMs = 0L,
                ),
            ),
        )
        val mergedA = SecureHubStore.loadRoster(storage, cipher).entries.first { it.hub.hubId == "hA" }
        assertEquals("Alpha", mergedA.label)
        assertEquals(10L, mergedA.lastConnectedMs)
        assertNull("Fresh pairing null fingerprint must overwrite stale pin", mergedA.hub.fingerprint)
        assertNull("Fresh pairing null deviceId must overwrite stale device", mergedA.hub.deviceId)
        assertTrue(mergedA.hub.systemOrigins.isEmpty())
        assertTrue(mergedA.hub.candidates.contains("https://a2.example.test:18662"))
        assertTrue(mergedA.hub.candidates.contains("https://a3.example.test:18662"))

        // Direct saveRoster with 9 distinct valid routes MUST fail closed rather than truncating.
        val nineRouteHub = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub(
                "h9",
                "https://r0.example.test:18662",
                "tok-9",
                null,
                null,
                candidates = (1..8).map { "https://r$it.example.test:18662" },
            ),
        )
        assertFalse(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(nineRouteHub), "h9")))

        // Nonzero activeRouteIndex on a new entry is preserved through upsertHub round-trip WITH original route order.
        val multiRouteEntry = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub(
                "hMulti",
                "https://r0.example.test:18662",
                "tok-multi",
                "fp-m",
                "d-m",
                candidates = listOf("https://r1.example.test:18662"),
            ),
            label = "Multi",
            activeRouteIndex = 1,
            lastConnectedMs = 30L,
        )
        assertTrue(SecureHubStore.upsertHub(storage, cipher, multiRouteEntry))
        assertEquals("https://r1.example.test:18662", SecureHubStore.load(storage, cipher)?.address)
        val storedMulti = SecureHubStore.loadRoster(storage, cipher).entries.first { it.hub.hubId == "hMulti" }
        assertEquals("https://r0.example.test:18662", storedMulti.hub.address)
        assertEquals(listOf("https://r1.example.test:18662"), storedMulti.hub.candidates)
        assertEquals(1, storedMulti.activeRouteIndex)

        // Genuine legacy (aad = null) unversioned ciphertext passes decrypt() but MUST be rejected by roster loading.
        val preMultiTokens = storage.getString("roster_tokens_enc_json")!!
        val genuineLegacyBlob = cipher.encryptLegacyWithoutAad("tok-a-legacy")!!
        assertEquals("tok-a-legacy", cipher.decrypt(genuineLegacyBlob, "hA"))
        val unversionedMap = preMultiTokens.replace(Regex("\"hA\":\"v2:[^\"]+\""), "\"hA\":\"$genuineLegacyBlob\"")
        storage.applyBatch(puts = mapOf("roster_tokens_enc_json" to unversionedMap), removes = emptySet())
        val unversionedLoad = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Degraded
        assertTrue("Expected hA rejected without v2 AAD prefix", unversionedLoad.unreadableHubIds.contains("hA"))
        storage.applyBatch(puts = mapOf("roster_tokens_enc_json" to preMultiTokens), removes = emptySet())

        // Swapping ciphertext blobs between hA and hB fails AES-GCM AAD authentication -> Degraded!
        val tokensJson = storage.getString("roster_tokens_enc_json")!!
        val swapped = tokensJson
            .replace("\"hA\"", "\"__TMP__\"")
            .replace("\"hB\"", "\"hA\"")
            .replace("\"__TMP__\"", "\"hB\"")
        storage.applyBatch(puts = mapOf("roster_tokens_enc_json" to swapped), removes = emptySet())
        val degraded = SecureHubStore.loadRosterResult(storage, cipher)
        assertTrue(degraded is SecureHubStore.RosterLoadResult.Degraded)
        // Unreadable active hub (or degraded active) must NEVER silently auto-switch to another hub.
        assertFalse(SecureHubStore.setActiveHub(storage, cipher, "hA"))
        // Destructive mutations (including disconnect clear) MUST refuse to overwrite degraded storage and return false.
        assertFalse(SecureHubStore.upsertHub(storage, cipher, hubC))
        assertFalse(SecureHubStore.removeHub(storage, cipher, "hA"))
        assertFalse(SecureHubStore.setActiveHub(storage, cipher, "hB"))
        assertFalse(SecureHubStore.save(storage, cipher, hubC.hub))
        assertFalse(SecureHubStore.clear(storage, cipher))
        assertTrue(SecureHubStore.loadRosterResult(storage, cipher) is SecureHubStore.RosterLoadResult.Degraded)

        // Missing token JSON still preserves intendedActiveHubId from valid metadata.
        val metaSnapshot = storage.getString("roster_meta_json")!!
        storage.applyBatch(puts = mapOf("roster_meta_json" to metaSnapshot), removes = setOf("roster_tokens_enc_json"))
        val missingTokens = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Degraded
        assertEquals("hMulti", missingTokens.intendedActiveHubId)
        assertTrue(missingTokens.unreadableHubIds.contains("hMulti"))

        // Explicit clearRoster recovers storage cleanly.
        SecureHubStore.clearRoster(storage)
        assertEquals(SecureHubStore.RosterLoadResult.Absent, SecureHubStore.loadRosterResult(storage, cipher))

        // Partial metadata corruption: missing activeHubId, padded activeHubId, mixed valid/invalid route, and bad index are Degraded.
        assertTrue(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA, hubB), "hB")))
        // Unresolved or whitespace-padded activeHubId on saveRoster must fail instead of falling back to the first hub.
        assertFalse(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA, hubB), "missing")))
        assertFalse(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA, hubB), " hB ")))
        val rawMeta = storage.getString("roster_meta_json")!!
        storage.applyBatch(puts = mapOf("roster_meta_json" to rawMeta.replace("\"activeHubId\":\"hB\"", "\"activeHubId\":null")), removes = emptySet())
        assertTrue(SecureHubStore.loadRosterResult(storage, cipher) is SecureHubStore.RosterLoadResult.Degraded)
        assertFalse(SecureHubStore.clear(storage, cipher))

        // Padded wire activeHubId is Degraded and MUST NOT resolve usable credentials via load().
        storage.applyBatch(puts = mapOf("roster_meta_json" to rawMeta.replace("\"activeHubId\":\"hB\"", "\"activeHubId\":\" hB \"")), removes = emptySet())
        val paddedActive = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Degraded
        assertEquals("hB", paddedActive.intendedActiveHubId)
        assertNull("Padded activeHubId must not restore credentials", SecureHubStore.load(storage, cipher))

        storage.applyBatch(puts = mapOf("roster_meta_json" to rawMeta.replace("\"https://b.example.test:18662\"", "\"https://b.example.test:18662\",\"javascript:bad\"")), removes = emptySet())
        assertTrue(SecureHubStore.loadRosterResult(storage, cipher) is SecureHubStore.RosterLoadResult.Degraded)

        storage.applyBatch(puts = mapOf("roster_meta_json" to rawMeta.replace("\"https://b.example.test:18662\"", "\"javascript:bad\"")), removes = emptySet())
        val partialDegraded = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Degraded
        assertNull("Unreadable active hub hB must clear validated activeHubId", partialDegraded.roster.activeHubId)
        assertEquals("hB", partialDegraded.intendedActiveHubId)
        assertNull("Unreadable active hub hB must never silently switch load() to hA", SecureHubStore.load(storage, cipher))

        // Duplicate active hub ID (exact or whitespace-padded in either order) must stay Degraded with null validated activeHubId and load()==null.
        val dupMetaExact = """{"activeHubId":"hA","items":[""" +
            """{"hubId":"hA","label":"A1","routes":["https://a.example.test:18662"],"activeRouteIndex":0},""" +
            """{"hubId":"hA","label":"A2","routes":["https://a2.example.test:18662"],"activeRouteIndex":0}""" +
            """]}"""
        val dupMetaPaddedAfter = """{"activeHubId":"hA","items":[""" +
            """{"hubId":"hA","label":"A1","routes":["https://a.example.test:18662"],"activeRouteIndex":0},""" +
            """{"hubId":" hA ","label":"A2","routes":["https://a2.example.test:18662"],"activeRouteIndex":0}""" +
            """]}"""
        val dupMetaPaddedBefore = """{"activeHubId":"hA","items":[""" +
            """{"hubId":" hA ","label":"A1","routes":["https://a.example.test:18662"],"activeRouteIndex":0},""" +
            """{"hubId":"hA","label":"A2","routes":["https://a2.example.test:18662"],"activeRouteIndex":0}""" +
            """]}"""
        listOf(dupMetaExact, dupMetaPaddedAfter, dupMetaPaddedBefore).forEach { meta ->
            storage.applyBatch(puts = mapOf("roster_meta_json" to meta), removes = emptySet())
            val dupDegraded = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Degraded
            assertNull("Duplicate active hub ID must clear validated activeHubId for $meta", dupDegraded.roster.activeHubId)
            assertEquals("hA", dupDegraded.intendedActiveHubId)
            assertNull("Duplicate active hub ID must not resolve credentials via load() for $meta", SecureHubStore.load(storage, cipher))
        }
        SecureHubStore.clearRoster(storage)

        // Valid empty roster is Complete and clear() succeeds idempotently.
        storage.applyBatch(
            puts = mapOf(
                "roster_meta_json" to """{"activeHubId":null,"items":[]}""",
                "roster_tokens_enc_json" to "{}",
            ),
            removes = emptySet(),
        )
        assertTrue(SecureHubStore.loadRosterResult(storage, cipher) is SecureHubStore.RosterLoadResult.Complete)
        assertTrue(SecureHubStore.clear(storage, cipher))
        assertEquals(SecureHubStore.RosterLoadResult.Absent, SecureHubStore.loadRosterResult(storage, cipher))

        // Unreadable legacy encrypted token must produce Degraded and refuse overwrite during save().
        storage.applyBatch(
            puts = mapOf(
                "hub_id" to "h-leg-locked",
                "address" to "https://legacy-locked.example.test:18662",
                "token_enc" to "v2:not-valid-base64!!!",
            ),
            removes = emptySet(),
        )
        assertTrue(SecureHubStore.loadRosterResult(storage, cipher) is SecureHubStore.RosterLoadResult.Degraded)
        assertFalse(SecureHubStore.save(storage, cipher, hubA.hub))
        assertEquals("h-leg-locked", storage.getString("hub_id"))
        // Targeted clearHub with a mismatched hubId must NOT erase an unrelated degraded legacy hub.
        assertTrue(SecureHubStore.clearHub(storage, cipher, "h-other"))
        assertEquals("h-leg-locked", storage.getString("hub_id"))
        // Matching target clears the degraded legacy single-hub bucket cleanly.
        assertTrue(SecureHubStore.clearHub(storage, cipher, "h-leg-locked"))
        assertEquals(SecureHubStore.RosterLoadResult.Absent, SecureHubStore.loadRosterResult(storage, cipher))

        // Legacy hub with 9 distinct valid routes must fail migration atomically without dropping the hub.
        val legacyEnc = cipher.encrypt("tok-legacy-9", "h-leg-9")!!
        val nineCandidates = (1..8).joinToString("\n") { "https://l$it.example.test:18662" }
        storage.applyBatch(
            puts = mapOf(
                "hub_id" to "h-leg-9",
                "address" to "https://l0.example.test:18662",
                "candidates" to nineCandidates,
                "token_enc" to legacyEnc,
            ),
            removes = emptySet(),
        )
        assertFalse(SecureHubStore.upsertHub(storage, cipher, hubA))
        assertFalse(SecureHubStore.save(storage, cipher, hubA.hub))
        assertEquals("h-leg-9", storage.getString("hub_id"))
        assertEquals(nineCandidates, storage.getString("candidates"))
        assertTrue(SecureHubStore.clearRoster(storage))

        // Legacy plaintext hub with 9 distinct valid routes must fail closed BEFORE mutating storage.
        storage.applyBatch(
            puts = mapOf(
                "hub_id" to "h-leg-plain-9",
                "address" to "https://lp0.example.test:18662",
                "candidates" to nineCandidates,
                "token" to "tok-legacy-plain-9",
            ),
            removes = emptySet(),
        )
        val beforePlainOverflow = LinkedHashMap(storage.map)
        // Simulate pairing pre-read + save sequence: loadNonMigrating + upsertHub/save must leave storage untouched.
        assertEquals("h-leg-plain-9", SecureHubStore.loadNonMigrating(storage, cipher)?.hubId)
        assertFalse(SecureHubStore.upsertHub(storage, cipher, hubA))
        assertFalse(SecureHubStore.save(storage, cipher, hubA.hub))
        assertEquals("Oversized legacy plaintext hub must remain completely unmodified", beforePlainOverflow, storage.map)
        assertTrue(SecureHubStore.clearRoster(storage))

        // Failed legacy plaintext scrub (encrypt fails AND commit fails) must return Degraded, not Absent.
        storage.applyBatch(
            puts = mapOf(
                "hub_id" to "h-leg-scrub",
                "address" to "https://scrub.example.test:18662",
                "token" to "tok-scrub",
            ),
            removes = emptySet(),
        )
        cipher.failEncryptForHub = "h-leg-scrub"
        storage.failWrites = true
        assertTrue(SecureHubStore.loadRosterResult(storage, cipher) is SecureHubStore.RosterLoadResult.Degraded)
        cipher.failEncryptForHub = null
        storage.failWrites = false
        assertTrue(SecureHubStore.clearRoster(storage))

        // Persistence failure propagates Boolean=false across save, upsert, remove, setActive, clear, clearHub, and clearRoster.
        assertTrue(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA, hubB), "hA")))
        storage.failWrites = true
        assertFalse(SecureHubStore.save(storage, cipher, hubC.hub))
        assertFalse(SecureHubStore.upsertHub(storage, cipher, hubC))
        assertFalse(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA), "hA")))
        assertFalse(SecureHubStore.removeHub(storage, cipher, "hB"))
        assertFalse(SecureHubStore.setActiveHub(storage, cipher, "hB"))
        assertFalse(SecureHubStore.clear(storage, cipher))
        assertFalse(SecureHubStore.clearHub(storage, cipher, "hA"))
        assertFalse(SecureHubStore.clearRoster(storage))
        storage.failWrites = false

        // Repeated clearHub(hA) / clearHub(null) is idempotent and must NEVER delete unrelated hub hB.
        assertTrue(SecureHubStore.clearHub(storage, cipher, "hA"))
        assertTrue(SecureHubStore.clearHub(storage, cipher, "hA"))
        assertTrue(SecureHubStore.clearHub(storage, cipher, null))
        val afterRepeatedClearHub = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Complete
        assertEquals(listOf("hB"), afterRepeatedClearHub.roster.entries.map { it.hub.hubId })
        assertEquals("hB", afterRepeatedClearHub.roster.activeHubId)

        // Disconnect clear() removes ONLY the active hub when multiple hubs exist and returns true.
        assertTrue(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA, hubB), "hA")))
        assertTrue(SecureHubStore.clear(storage, cipher))
        val afterDisconnect = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Complete
        assertEquals(listOf("hB"), afterDisconnect.roster.entries.map { it.hub.hubId })
        assertEquals("hB", afterDisconnect.roster.activeHubId)

        // Disconnecting the last remaining hub clears storage cleanly.
        assertTrue(SecureHubStore.clear(storage, cipher))
        assertEquals(SecureHubStore.RosterLoadResult.Absent, SecureHubStore.loadRosterResult(storage, cipher))
    }

    @Test
    fun disconnectCoalescerPreventsRapidRepeatFromInvalidatingPendingRemoval() {
        val storage = InMemoryStorage()
        val cipher = AesGcmTestCipher()
        val hubA = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub("hA", "https://a.example.test:18662", "tok-a", null, null),
        )
        val hubB = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub("hB", "https://b.example.test:18662", "tok-b", null, null),
        )
        assertTrue(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(hubA, hubB), "hA")))

        val coalescer = DisconnectPersistenceCoalescer()
        var gen = 1L
        val first = coalescer.beginOrCoalesce(activeHubId = "hA", isUnpaired = false) { ++gen }
        assertNotNull(first)
        assertEquals(2L, gen)

        // Rapid second disconnect before delayed IO runs MUST coalesce without bumping generation or dropping hA.
        val second = coalescer.beginOrCoalesce(activeHubId = null, isUnpaired = true) { ++gen }
        assertNull(second)
        assertEquals(2L, gen)

        // Delayed IO executes first ticket and removes ONLY hA, promoting hB.
        assertTrue(coalescer.shouldExecute(first!!))
        assertTrue(SecureHubStore.clearHub(storage, cipher, first.hubId))
        coalescer.finish(first)

        // Third disconnect after IO completed targets null (idempotent) and MUST leave hB intact.
        val third = coalescer.beginOrCoalesce(activeHubId = null, isUnpaired = true) { ++gen }
        assertNotNull(third)
        assertNull(third!!.hubId)
        assertTrue(SecureHubStore.clearHub(storage, cipher, third.hubId))
        coalescer.finish(third)

        val remaining = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Complete
        assertEquals(listOf("hB"), remaining.roster.entries.map { it.hub.hubId })
        assertEquals("hB", remaining.roster.activeHubId)

        // Entering Demo advances lifecycleGen but MUST NOT invalidate a pending disconnect removal.
        val demoPending = coalescer.beginOrCoalesce(activeHubId = "hB", isUnpaired = false) { ++gen }!!
        ++gen // simulates enterDemo() advancing lifecycleGen without calling invalidateForLiveReconnect()
        assertTrue("Entering Demo must not invalidate pending disconnect", coalescer.shouldExecute(demoPending))
        assertEquals("Demo transition suppresses spurious probe", false, gen == demoPending.probeGeneration)
        coalescer.finish(demoPending)

        // Connecting an UNRELATED hub B and disconnecting B MUST BOTH preserve A's pending removal ticket.
        val disconnectA = coalescer.beginOrCoalesce(activeHubId = "hA", isUnpaired = false) { ++gen }!!
        ++gen
        coalescer.invalidateForLiveReconnect("hB")
        assertTrue("Reconnecting unrelated hub hB must preserve pending removal of hA", coalescer.shouldExecute(disconnectA))
        val disconnectB = coalescer.beginOrCoalesce(activeHubId = "hB", isUnpaired = false) { ++gen }!!
        assertTrue("Disconnecting hB must preserve hA's pending removal ticket", coalescer.shouldExecute(disconnectA))
        assertTrue("hB's removal ticket must also execute", coalescer.shouldExecute(disconnectB))
        coalescer.finish(disconnectA)
        coalescer.finish(disconnectB)

        // Reconnecting the SAME hub invalidates any stale queued disconnect ticket.
        val stale = coalescer.beginOrCoalesce(activeHubId = "hB", isUnpaired = false) { ++gen }!!
        ++gen
        coalescer.invalidateForLiveReconnect("hB")
        assertFalse(coalescer.shouldExecute(stale))
    }

    @Test
    fun replaceDegradedRosterValidatesAndEncryptsAtomicallyBeforeClearing() {
        val storage = InMemoryStorage()
        val cipher = AesGcmTestCipher()
        val readableHub = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub("hA", "https://a.example.test:18662", "tok-a", "fp-a", "d-a"),
            label = "Readable",
        )
        val unreadableHub = SecureHubStore.StoredHubEntry(
            SecureHubStore.StoredHub("hB", "https://b.example.test:18662", "tok-b", "fp-b", "d-b"),
            label = "CorruptTarget",
        )
        assertTrue(SecureHubStore.saveRoster(storage, cipher, SecureHubStore.StoredHubRoster(listOf(readableHub, unreadableHub), "hB")))
        val rawTokens = storage.getString("roster_tokens_enc_json")!!
        val brokenTokens = rawTokens.replace(Regex("\"hB\":\"v2:[^\"]+\""), "\"hB\":\"v2:bad!!!\"")
        storage.applyBatch(puts = mapOf("roster_tokens_enc_json" to brokenTokens), removes = emptySet())
        assertTrue(SecureHubStore.loadRosterResult(storage, cipher) is SecureHubStore.RosterLoadResult.Degraded)
        val degradedSnapshot = LinkedHashMap(storage.map)

        // Oversized (>8 routes) replacement MUST fail without erasing degraded storage.
        val oversized = SecureHubStore.StoredHub(
            "hNew",
            "https://n0.example.test:18662",
            "tok-new",
            "fp-n",
            "d-n",
            candidates = (1..8).map { "https://n$it.example.test:18662" },
        )
        assertFalse(SecureHubStore.replaceDegradedRosterWithSingleHub(storage, cipher, oversized))
        assertEquals("Oversized replacement must not erase degraded storage", degradedSnapshot, storage.map)

        // Mixed invalid + valid replacement routes (in either position) MUST fail without erasing degraded storage.
        val invalidPrimary = SecureHubStore.StoredHub(
            "hNew",
            "javascript:bad",
            "tok-new",
            "fp-n",
            "d-n",
            candidates = listOf("https://valid.example.test:18662"),
        )
        val invalidCandidate = SecureHubStore.StoredHub(
            "hNew",
            "https://valid.example.test:18662",
            "tok-new",
            "fp-n",
            "d-n",
            candidates = listOf("javascript:bad"),
        )
        assertFalse(SecureHubStore.replaceDegradedRosterWithSingleHub(storage, cipher, invalidPrimary))
        assertEquals("Invalid primary route must not erase degraded storage", degradedSnapshot, storage.map)
        assertFalse(SecureHubStore.replaceDegradedRosterWithSingleHub(storage, cipher, invalidCandidate))
        assertEquals("Invalid candidate route must not erase degraded storage", degradedSnapshot, storage.map)

        // Mutate-before-commit-failure rollback helper restores original in-memory snapshot.
        val prefsLike = LinkedHashMap<String, Any?>(mapOf("k1" to "orig"))
        val rolledBackOk = SecureHubStore.applyCommitWithRollback(
            readAll = { prefsLike },
            applyChanges = {
                prefsLike.clear()
                prefsLike["k1"] = "uncommitted"
                false
            },
            restoreSnapshot = { prev ->
                prefsLike.clear()
                prefsLike.putAll(prev)
                true
            },
        )
        assertFalse(rolledBackOk)
        assertEquals(mapOf<String, Any?>("k1" to "orig"), prefsLike)

        // Encryption failure MUST fail without erasing degraded storage.
        val validReplacement = SecureHubStore.StoredHub("hNew", "https://new.example.test:18662", "tok-new", "fp-n", "d-n")
        cipher.failEncryptForHub = "hNew"
        assertFalse(SecureHubStore.replaceDegradedRosterWithSingleHub(storage, cipher, validReplacement))
        assertEquals("Encryption failure must not erase degraded storage", degradedSnapshot, storage.map)
        cipher.failEncryptForHub = null

        // Write failure MUST fail without erasing degraded storage.
        storage.failWrites = true
        assertFalse(SecureHubStore.replaceDegradedRosterWithSingleHub(storage, cipher, validReplacement))
        assertEquals("Write failure must not erase degraded storage", degradedSnapshot, storage.map)
        storage.failWrites = false

        // Valid replacement atomically replaces degraded storage in a single batch.
        assertTrue(SecureHubStore.replaceDegradedRosterWithSingleHub(storage, cipher, validReplacement))
        val recovered = SecureHubStore.loadRosterResult(storage, cipher) as SecureHubStore.RosterLoadResult.Complete
        assertEquals(listOf("hNew"), recovered.roster.entries.map { it.hub.hubId })
        assertEquals("hNew", recovered.roster.activeHubId)
        assertEquals("tok-new", recovered.roster.activeEntry?.hub?.token)
    }

    @Test
    fun pairingRecoveryGateRetainsCredentialAcrossFailuresBlocksDismissedWorkerAndRejectsStaleQr() {
        val gate = PairingRecoveryGate()
        var saveCalls = 0
        var replaceCalls = 0
        var failNextSave = true
        var degraded = false
        var lifecycleCurrent = true
        val url = "https://rec.example.test:18662"
        val reqKeyA = PairingRecoveryGate.computeRequestKey(url, "code-a", "hRec", "fp-1", emptyList(), emptySet())
        val reqKeyDifferentCode = PairingRecoveryGate.computeRequestKey(url, "code-b", "hRec", "fp-1", emptyList(), emptySet())
        val reqKeyDifferentFp = PairingRecoveryGate.computeRequestKey(url, "code-a", "hRec", "fp-2", emptyList(), emptySet())
        assertTrue(reqKeyA != reqKeyDifferentCode)
        assertTrue(reqKeyA != reqKeyDifferentFp)

        val cred = PairingRecoveryGate.PendingCredential(
            hub = SecureHubStore.StoredHub("hRec", url, "tok-once", "fp-1", null),
            url = url,
            requestKey = reqKeyA,
            isAutoPair = false,
            resetsRoster = false,
        )
        assertFalse(cred.toString().contains(reqKeyA))
        assertFalse(cred.toString().contains("tok-once"))
        gate.retain(cred)

        // Different code or fingerprint at the same URL MUST NOT match the retained credential.
        assertNull(gate.matchingRetained(reqKeyDifferentCode))
        assertNull(gate.matchingRetained(reqKeyDifferentFp))
        assertEquals(cred, gate.matchingRetained(reqKeyA))

        // Prompt epoch authorization matrix: missing, stale, dismissed, and false reset flag MUST NOT authorize reset.
        assertFalse(PairingRecoveryGate.isResetAuthorized(expectedPromptEpoch = null, currentPromptEpoch = 3L, expectedDestructiveReset = true))
        assertFalse(PairingRecoveryGate.isResetAuthorized(expectedPromptEpoch = 2L, currentPromptEpoch = 3L, expectedDestructiveReset = true))
        assertFalse(PairingRecoveryGate.isResetAuthorized(expectedPromptEpoch = 3L, currentPromptEpoch = 4L, expectedDestructiveReset = true))
        assertFalse(PairingRecoveryGate.isResetAuthorized(expectedPromptEpoch = 3L, currentPromptEpoch = 3L, expectedDestructiveReset = false))
        assertTrue(PairingRecoveryGate.isResetAuthorized(expectedPromptEpoch = 3L, currentPromptEpoch = 3L, expectedDestructiveReset = true))

        // Ordinary persistence failure keeps credential retained and uses saveOrdinary (never replaceDegraded).
        val failedOrdinary = gate.commitRetained(
            expected = cred,
            destructiveResetConfirmed = false,
            isStillCurrent = { lifecycleCurrent },
            checkDegraded = { degraded },
            saveOrdinary = {
                saveCalls++
                if (failNextSave) SecureHubStore.SaveOutcome.Failed else SecureHubStore.SaveOutcome.Saved
            },
            replaceDegraded = {
                replaceCalls++
                SecureHubStore.SaveOutcome.Saved
            },
        )
        assertTrue(failedOrdinary is PairingRecoveryGate.CommitDecision.Failed)
        assertFalse((failedOrdinary as PairingRecoveryGate.CommitDecision.Failed).credential.resetsRoster)
        assertEquals(1, saveCalls)
        assertEquals(0, replaceCalls)

        // Storage degrades before retry: unconfirmed manual retry MUST NOT call replaceDegraded!
        degraded = true
        val blockedReset = gate.commitRetained(
            expected = failedOrdinary.credential,
            destructiveResetConfirmed = false,
            isStillCurrent = { lifecycleCurrent },
            checkDegraded = { degraded },
            saveOrdinary = {
                saveCalls++
                SecureHubStore.SaveOutcome.Saved
            },
            replaceDegraded = {
                replaceCalls++
                SecureHubStore.SaveOutcome.Saved
            },
        )
        assertTrue(blockedReset is PairingRecoveryGate.CommitDecision.RequireResetConfirmation)
        assertTrue((blockedReset as PairingRecoveryGate.CommitDecision.RequireResetConfirmation).credential.resetsRoster)
        assertEquals(0, replaceCalls)

        // Explicit dismissal before delayed worker runs MUST ignore commit without mutating storage.
        gate.clearRetained()
        val dismissed = gate.commitRetained(
            expected = blockedReset.credential,
            destructiveResetConfirmed = true,
            isStillCurrent = { lifecycleCurrent },
            checkDegraded = { degraded },
            saveOrdinary = {
                saveCalls++
                SecureHubStore.SaveOutcome.Saved
            },
            replaceDegraded = {
                replaceCalls++
                SecureHubStore.SaveOutcome.Saved
            },
        )
        assertEquals(PairingRecoveryGate.CommitDecision.Ignored, dismissed)
        assertEquals(0, replaceCalls)

        // Re-retained + explicitly confirmed destructive reset succeeds and clears retained credential.
        gate.retain(blockedReset.credential)
        val resetOk = gate.commitRetained(
            expected = blockedReset.credential,
            destructiveResetConfirmed = true,
            isStillCurrent = { lifecycleCurrent },
            checkDegraded = { degraded },
            saveOrdinary = {
                saveCalls++
                SecureHubStore.SaveOutcome.Saved
            },
            replaceDegraded = {
                replaceCalls++
                SecureHubStore.SaveOutcome.Saved
            },
        )
        assertTrue(resetOk is PairingRecoveryGate.CommitDecision.Persisted)
        assertEquals(1, replaceCalls)
        assertNull(gate.currentRetained())

        // Typed TooManyRoutes terminates retained recovery cleanly on BOTH clean and degraded storage.
        listOf(false, true).forEach { isDegradedCase ->
            var overflowSaveCalls = 0
            var overflowReplaceCalls = 0
            gate.retain(cred)
            val overflowDecision = gate.commitRetained(
                expected = cred,
                destructiveResetConfirmed = true,
                isStillCurrent = { lifecycleCurrent },
                checkDegraded = { isDegradedCase },
                saveOrdinary = {
                    overflowSaveCalls++
                    SecureHubStore.SaveOutcome.TooManyRoutes
                },
                replaceDegraded = {
                    overflowReplaceCalls++
                    SecureHubStore.SaveOutcome.TooManyRoutes
                },
            )
            assertEquals(PairingRecoveryGate.CommitDecision.TooManyRoutes, overflowDecision)
            assertEquals(if (isDegradedCase) 0 else 1, overflowSaveCalls)
            assertEquals(if (isDegradedCase) 1 else 0, overflowReplaceCalls)
            assertNull(gate.currentRetained())
        }

        // Lifecycle invalidation prevents ordinary commit even when retained.
        degraded = false
        failNextSave = false
        gate.retain(cred)
        lifecycleCurrent = false
        assertEquals(
            PairingRecoveryGate.CommitDecision.Ignored,
            gate.commitRetained(
                expected = cred,
                destructiveResetConfirmed = false,
                isStillCurrent = { lifecycleCurrent },
                checkDegraded = { degraded },
                saveOrdinary = {
                    saveCalls++
                    SecureHubStore.SaveOutcome.Saved
                },
                replaceDegraded = {
                    replaceCalls++
                    SecureHubStore.SaveOutcome.Saved
                },
            ),
        )
        assertEquals(1, saveCalls)

        // Direct saveWithOutcome distinguishes TooManyRoutes from generic storage failure EVEN on degraded storage.
        val overflowStorage = InMemoryStorage()
        val overflowCipher = AesGcmTestCipher()
        val nineRouteDirect = SecureHubStore.StoredHub(
            "h9",
            "https://r0.example.test:18662",
            "tok-9",
            null,
            null,
            candidates = (1..8).map { "https://r$it.example.test:18662" },
        )
        assertEquals(SecureHubStore.SaveOutcome.TooManyRoutes, SecureHubStore.saveWithOutcome(overflowStorage, overflowCipher, nineRouteDirect))
        overflowStorage.applyBatch(
            puts = mapOf("roster_meta_json" to "{corrupt", "roster_tokens_enc_json" to "{}"),
            removes = emptySet(),
        )
        assertEquals(SecureHubStore.SaveOutcome.TooManyRoutes, SecureHubStore.saveWithOutcome(overflowStorage, overflowCipher, nineRouteDirect))
        assertEquals(
            SecureHubStore.SaveOutcome.TooManyRoutes,
            SecureHubStore.replaceDegradedRosterWithSingleHubWithOutcome(overflowStorage, overflowCipher, nineRouteDirect),
        )

        // Reversed async QR completion order: older nonmatching scan B followed by matching retained rescan A
        // via beginScan() MUST invalidate scan B even on the retained-match fast path.
        gate.retain(cred)
        val (olderNonMatchSeq, olderMatch) = gate.beginScan(reqKeyDifferentCode)
        assertNull(olderMatch)
        val (newerRetainedSeq, newerMatch) = gate.beginScan(reqKeyA)
        assertEquals(cred, newerMatch)
        assertFalse("Matching retained rescan must invalidate older in-flight scan", gate.isCurrentRequest(olderNonMatchSeq))
        assertTrue(gate.isCurrentRequest(newerRetainedSeq))
    }

    @Test
    fun rosterStateMachinePropertyInvariantsHoldOver300SeededSteps() {
        val rng = Random(49_41622L)
        val hubIds = listOf("h1", "h2", "h3", "h4", "", "  ")
        val urls = listOf(
            "https://hub-1.example.test:18662",
            "https://hub-2.example.test:18662",
            "https://hub-3.example.test:18662",
            "https://hub-4.example.test:18662",
            "https://hub-5.example.test:18662",
            "https://proxy.example.test/a",
            "https://proxy.example.test/b",
            "https://proxy.example.test/c",
            "https://proxy.example.test/d",
            "http://localhost:18660",
            "http://insecure.example.test:18660",
            "javascript:bad",
            "https://user:pw@hub-1.example.test:18662",
            "",
        )
        val labels = listOf("", "Office", "Home\nLab", "x".repeat(64), "日本語Hub")
        var state = SpatialHubRosterState()

        repeat(300) { step ->
            val prevEpoch = state.switchEpoch
            val prevActiveHub = state.activeHubId
            val prevActiveRoute = state.activeItem?.activeRouteUrl?.let(SpatialHubRosterPolicy::routeDedupeKey)
            val result: HubRosterResult = when (rng.nextInt(7)) {
                0 -> SpatialHubRosterReducer.upsert(
                    state = state,
                    hubId = hubIds[rng.nextInt(hubIds.size)],
                    primaryUrl = urls[rng.nextInt(urls.size)],
                    token = if (rng.nextInt(8) == 0) "" else "tok-$step",
                    label = labels[rng.nextInt(labels.size)],
                    candidates = listOf(urls[rng.nextInt(urls.size)], urls[rng.nextInt(urls.size)]),
                    lastConnectedMs = rng.nextLong(-10L, 1000L),
                    activate = rng.nextBoolean(),
                )
                1 -> SpatialHubRosterReducer.remove(state, hubIds[rng.nextInt(hubIds.size)])
                2 -> SpatialHubRosterReducer.switchActive(state, hubIds[rng.nextInt(hubIds.size)])
                3 -> SpatialHubRosterReducer.rename(state, hubIds[rng.nextInt(hubIds.size)], labels[rng.nextInt(labels.size)])
                4 -> SpatialHubRosterReducer.addRoute(state, hubIds[rng.nextInt(hubIds.size)], urls[rng.nextInt(urls.size)])
                5 -> SpatialHubRosterReducer.removeRoute(state, hubIds[rng.nextInt(hubIds.size)], urls[rng.nextInt(urls.size)])
                else -> SpatialHubRosterReducer.selectRoute(state, hubIds[rng.nextInt(hubIds.size)], rng.nextInt(-1, 9))
            }
            if (result is HubRosterResult.Ok) {
                state = result.state
            }

            val nextActiveRoute = state.activeItem?.activeRouteUrl?.let(SpatialHubRosterPolicy::routeDedupeKey)
            if (state.activeHubId != prevActiveHub || nextActiveRoute != prevActiveRoute) {
                assertTrue("Step $step: switchEpoch must advance on active endpoint change", state.switchEpoch > prevEpoch)
            } else {
                assertTrue("Step $step: switchEpoch must be monotonic", state.switchEpoch >= prevEpoch)
            }
            val ids = state.items.map { it.hubId }
            assertEquals("Step $step: duplicate hub IDs", ids.size, ids.toSet().size)
            assertTrue("Step $step: blank hub ID", ids.all { it.isNotBlank() })
            if (state.items.isEmpty()) {
                assertNull("Step $step: empty roster must have null activeHubId", state.activeHubId)
            } else {
                assertTrue("Step $step: activeHubId must exist in items", state.items.any { it.hubId == state.activeHubId })
            }
            state.items.forEach { item ->
                assertTrue("Step $step: routes must be non-empty", item.routes.isNotEmpty())
                assertTrue("Step $step: routes cap exceeded", item.routes.size <= SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB)
                assertTrue("Step $step: activeRouteIndex out of bounds", item.activeRouteIndex in item.routes.indices)
                assertTrue("Step $step: label too long", item.label.length <= SpatialHubRosterPolicy.MAX_LABEL_CHARS)
                assertTrue("Step $step: negative lastConnectedMs", item.lastConnectedMs >= 0L)
                item.routes.forEach { route ->
                    assertNotNull("Step $step: invalid route survived: $route", SpatialHubRosterPolicy.normalizeAllowedRoute(route))
                }
            }
        }
    }
}
