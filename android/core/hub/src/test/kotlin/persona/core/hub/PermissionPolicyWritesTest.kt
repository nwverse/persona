package persona.core.hub

import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.PermissionMigrationSource
import persona.core.contracts.api.PermissionPolicyWrite
import persona.core.contracts.api.PermissionPreset
import persona.core.contracts.api.PermissionWorkspaceTier
import persona.core.contracts.api.decodePermissionPolicyProjection
import persona.core.contracts.api.permissionPresetPolicy
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

/**
 * Single-write save / reconcile / downgrade endpoints for the canonical 3+1 permission policy
 * (RFC #51621): one PUT carrying only `permission_policy`, escalation confirmation, full state sync
 * from the returned assistant view, and clean N-1 behavior on older hubs.
 */
class PermissionPolicyWritesTest {
    private val strictProjection = """
        {"preset":"strict_control",
         "trigger":{"automation_tier":"draft","external_tier":"ignore"},
         "workspace":{"tier":"ask_every_time","confirm_high_risk_changes":true},
         "personal":{
           "money_spending":{"tier":"ask_every_time","scope":{}},
           "health_privacy":{"tier":"ask_every_time","scope":{}},
           "speaking_as_owner":{"tier":"ask_every_time","scope":{}}},
         "credentials":{
           "passwords_login":{"tier":"owner_isolated_only"},
           "second_factor":{"tier":"owner_isolated_only"},
           "device_physical_lock":{"tier":"owner_isolated_only"},
           "policy_settings_mutation":{"tier":"owner_isolated_only"}}}
    """.trimIndent()

    private val developerVelocityProjection = """
        {"preset":"developer_velocity",
         "trigger":{"automation_tier":"rule_allowlist","external_tier":"read_only_draft"},
         "workspace":{"tier":"full_access","confirm_high_risk_changes":true},
         "personal":{
           "money_spending":{"tier":"ask_every_time","scope":{}},
           "health_privacy":{"tier":"ask_every_time","scope":{}},
           "speaking_as_owner":{"tier":"ask_every_time","scope":{}}},
         "credentials":{
           "passwords_login":{"tier":"owner_isolated_only"},
           "second_factor":{"tier":"owner_isolated_only"},
           "device_physical_lock":{"tier":"owner_isolated_only"},
           "policy_settings_mutation":{"tier":"owner_isolated_only"}}}
    """.trimIndent()

    private val fullCustodyProjection = """
        {"preset":"full_custody",
         "trigger":{"automation_tier":"full_delegation","external_tier":"full_delegation"},
         "workspace":{"tier":"full_access","confirm_high_risk_changes":false},
         "personal":{
           "money_spending":{"tier":"full_delegation","scope":{}},
           "health_privacy":{"tier":"full_delegation","scope":{}},
           "speaking_as_owner":{"tier":"full_delegation","scope":{}}},
         "credentials":{
           "passwords_login":{"tier":"full_delegation"},
           "second_factor":{"tier":"full_delegation"},
           "device_physical_lock":{"tier":"full_delegation"},
           "policy_settings_mutation":{"tier":"full_delegation"}}}
    """.trimIndent()

    private val legacyProjection = """
        {"preset":"custom",
         "trigger":{"automation_tier":"draft","external_tier":"read_only_draft"},
         "workspace":{"tier":"ask_every_time","confirm_high_risk_changes":true},
         "personal":{
           "money_spending":{"tier":"ask_every_time","scope":{}},
           "health_privacy":{"tier":"ask_every_time","scope":{}},
           "speaking_as_owner":{"tier":"ask_every_time","scope":{}}},
         "credentials":{
           "passwords_login":{"tier":"owner_isolated_only"},
           "second_factor":{"tier":"owner_isolated_only"},
           "device_physical_lock":{"tier":"owner_isolated_only"},
           "policy_settings_mutation":{"tier":"owner_isolated_only"}}}
    """.trimIndent()

    /** Builds an assistant view answering a write, with [projection]'s blocks beside the echoed preset. */
    private fun savedBody(projection: String, source: String = "explicit_policy", manager: String = "assistant"): String {
        val inner = projection.trim().removePrefix("{").trim().removeSuffix("}").trim()
        val preset = Regex("\"preset\"\\s*:\\s*\"([^\"]*)\"").find(projection)!!.groupValues[1]
        val blocks = inner.replaceFirst(Regex("^\"preset\"\\s*:\\s*\"[^\"]*\"\\s*,\\s*"), "")
        return """{"manager":"$manager","permission_tier":"bypassPermissions","permission_tier_explicit":true,
            "orchestration_policy":"autonomous","legacy_mixed":false,"reconciliation_required":false,
            "permission_policy":{"preset":"$preset",$blocks},
            "permission_migration":{"source":"$source","legacy_mixed":false,"reconciliation_required":false}}"""
    }

    @Test fun presetWriteSendsOnlyPermissionPolicyAndSyncsTheReturnedState() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody(savedBody(developerVelocityProjection)))
            val writes = PermissionPolicyWrites(api, expectedManager = "assistant")
            val result = writes.savePreset(PermissionPreset.DeveloperVelocity)
            val request = server.takeRequest()
            assertEquals("PUT", request.method)
            assertEquals("/api/v1/assistant?manager=assistant", request.path)
            assertEquals("assistant", request.getHeader(ManagerHeader))
            assertEquals("""{"permission_policy":{"preset":"developer_velocity"}}""", request.body.readUtf8())
            assertTrue(result is PermissionPolicyWriteResult.Saved)
            val config = (result as PermissionPolicyWriteResult.Saved).config
            assertEquals(PermissionPreset.DeveloperVelocity, config.permissionPolicy?.preset)
            assertEquals(PermissionWorkspaceTier.FullAccess, config.permissionPolicy?.policy?.workspace?.tier)
            assertEquals(PermissionMigrationSource.ExplicitPolicy, config.permissionMigration?.source)
            assertEquals("bypassPermissions", config.permissionTier?.wire)
            assertEquals("assistant", config.manager)
        }
    }

    /** The server refuses a permission write that names no assistant, so that a late save cannot follow a changed default. */
    @Test fun writeNamesTheAssistantWhoseSettingsWereReadTheDefaultOneIncluded() = runBlocking {
        // The default assistant's client names no manager; another assistant's is pinned to it.
        for ((selected, owner) in listOf(null to "assistant", "work" to "work")) {
            okhttp3.mockwebserver.MockWebServer().use { server ->
                val saved = mapOf("assistant" to AtomicReference(strictProjection), "work" to AtomicReference(strictProjection))
                val default = AtomicReference("assistant")
                val writes = CopyOnWriteArrayList<RecordedRequest>()
                server.dispatcher = object : Dispatcher() {
                    override fun dispatch(request: RecordedRequest): MockResponse {
                        if (request.requestUrl?.encodedPath != "/api/v1/assistant") return MockResponse().setResponseCode(404)
                        val named = request.getHeader(ManagerHeader)
                        if (request.method == "PUT") {
                            writes += request
                            if (named == null) return MockResponse().setResponseCode(400).setBody("""{"error":"name the assistant"}""")
                            saved.getValue(named).set(developerVelocityProjection)
                        }
                        val manager = named ?: default.get()
                        return MockResponse().setBody(savedBody(saved.getValue(manager).get(), manager = manager))
                    }
                }
                val base = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
                val page = if (selected == null) base else base.forManager(selected)
                val loaded = page.config()
                default.set("work")
                val result = PermissionPolicyWrites(page, expectedManager = loaded.manager)
                    .savePreset(PermissionPreset.DeveloperVelocity)
                assertTrue("$owner: $result", result is PermissionPolicyWriteResult.Saved)
                assertEquals(listOf("/api/v1/assistant?manager=$owner"), writes.map { it.path })
                val readBack = saved.keys.associateWith { base.forManager(it).config().permissionPolicy?.preset }
                assertEquals(
                    saved.keys.associateWith { if (it == owner) PermissionPreset.DeveloperVelocity else PermissionPreset.StrictControl },
                    readBack,
                )
            }
        }
    }

    @Test fun writeWithoutAKnownOwnerNamesNoneAndReportsTheRefusal() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            for (unknown in listOf(null, "")) {
                server.enqueue(MockResponse().setResponseCode(400).setBody("""{"error":"name the assistant"}"""))
                val refused = PermissionPolicyWrites(api, expectedManager = unknown).savePreset(PermissionPreset.StrictControl)
                assertEquals(PermissionPolicyWriteResult.Failed(null), refused)
                val request = server.takeRequest()
                assertEquals("/api/v1/assistant", request.path)
                assertNull(request.getHeader(ManagerHeader))
            }
            assertEquals(2, server.requestCount)
        }
    }

    @Test fun escalationAsksForConfirmationThenSendsConfirmFlagOnTheRetry() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setResponseCode(400)
                .setBody("""{"code":"permission_policy_confirmation_required","error":"confirmation required"}"""))
            server.enqueue(MockResponse().setBody(savedBody(fullCustodyProjection)))
            val writes = PermissionPolicyWrites(api)
            val first = writes.savePreset(PermissionPreset.FullCustody)
            val firstRequest = server.takeRequest()
            assertEquals("""{"permission_policy":{"preset":"full_custody"}}""", firstRequest.body.readUtf8())
            assertTrue(first is PermissionPolicyWriteResult.ConfirmationRequired)
            val write = (first as PermissionPolicyWriteResult.ConfirmationRequired).write
            assertEquals(PermissionPolicyWrite.Preset(PermissionPreset.FullCustody), write)

            val confirmed = writes.save(write, confirmed = true)
            val confirmedRequest = server.takeRequest()
            assertEquals(
                """{"permission_policy":{"preset":"full_custody"},"confirm_autonomous":true}""",
                confirmedRequest.body.readUtf8(),
            )
            assertTrue(confirmed is PermissionPolicyWriteResult.Saved)
            assertEquals(PermissionPreset.FullCustody,
                (confirmed as PermissionPolicyWriteResult.Saved).config.permissionPolicy?.preset)
        }
    }

    @Test fun reconfirmWritesTheUnchangedCompleteDocumentWithoutPresetOrConfirmFlag() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            val projection = decodePermissionPolicyProjection(JsonCodec.parseToJsonElement(legacyProjection))!!
            server.enqueue(MockResponse().setBody(savedBody(legacyProjection)))
            val result = PermissionPolicyWrites(api).reconfirm(projection.policy)
            val body = JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()) as JsonObject
            assertEquals(setOf("permission_policy"), body.keys)
            val policy = body.getValue("permission_policy") as JsonObject
            assertEquals(setOf("trigger", "workspace", "personal", "credentials"), policy.keys)
            assertFalse("a reconciliation write never names a preset", policy.containsKey("preset"))
            assertTrue("the server's full-document path requires every personal scope object",
                (policy.getValue("personal") as JsonObject).getValue("money_spending").let { (it as JsonObject).containsKey("scope") })
            assertTrue(result is PermissionPolicyWriteResult.Saved)
            assertEquals(PermissionMigrationSource.ExplicitPolicy,
                (result as PermissionPolicyWriteResult.Saved).config.permissionMigration?.source)
        }
    }

    @Test fun downgradeWritesStrictControlPreset() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody(savedBody(strictProjection)))
            val result = PermissionPolicyWrites(api).downgradeToStrictControl()
            assertEquals("""{"permission_policy":{"preset":"strict_control"}}""", server.takeRequest().body.readUtf8())
            assertTrue(result is PermissionPolicyWriteResult.Saved)
            assertEquals(permissionPresetPolicy(PermissionPreset.StrictControl),
                (result as PermissionPolicyWriteResult.Saved).config.permissionPolicy?.policy)
        }
    }

    @Test fun mismatchedEchoManagerOrPresetFailsWithoutPretendingSaved() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            // The server answers with Strict control while Developer velocity was requested.
            server.enqueue(MockResponse().setBody(savedBody(strictProjection)))
            val mismatch = PermissionPolicyWrites(api).savePreset(PermissionPreset.DeveloperVelocity)
            assertEquals(PermissionPolicyWriteResult.Failed(PermissionPolicyWrites.PERMISSION_POLICY_UNCONFIRMED), mismatch)

            server.enqueue(MockResponse().setBody(savedBody(developerVelocityProjection)))
            val wrongManager = PermissionPolicyWrites(api, expectedManager = "other")
                .savePreset(PermissionPreset.DeveloperVelocity)
            assertEquals(PermissionPolicyWriteResult.Failed(PermissionPolicyWrites.PERMISSION_POLICY_UNCONFIRMED), wrongManager)
        }
    }

    @Test fun olderHubAnswerWithoutPolicyDecodesLegacyWithoutInventingOne() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"manager":"assistant","permission_tier":"auto","orchestration_policy":"guided"}"""))
            val result = PermissionPolicyWrites(api).savePreset(PermissionPreset.StrictControl)
            assertEquals(PermissionPolicyWriteResult.Failed(PermissionPolicyWrites.PERMISSION_POLICY_UNCONFIRMED), result)

            server.enqueue(MockResponse().setBody("""{"manager":"assistant","permission_tier":"auto","orchestration_policy":"guided"}"""))
            val config: AssistantConfig = api.updateConfig(AssistantConfigUpdate(
                permissionPolicy = PermissionPolicyWrite.Preset(PermissionPreset.StrictControl),
            ))
            assertNull(config.permissionPolicy)
            assertNull(config.permissionMigration)
            assertFalse(config.supportsPermissionPolicy)
            assertEquals("auto", config.effectivePermissionTier?.wire)
            assertEquals("guided", config.orchestrationPolicy?.wire)
        }
    }

    @Test fun nonConfirmationFailureReportsTheServerCodeAndNonSelectablePresetsNeverWrite() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setResponseCode(400)
                .setBody("""{"code":"permission_policy_conflict","error":"cannot mix"}"""))
            val failed = PermissionPolicyWrites(api).savePreset(PermissionPreset.DeveloperVelocity)
            assertEquals(PermissionPolicyWriteResult.Failed("permission_policy_conflict"), failed)

            val refused = PermissionPolicyWrites(api).savePreset(PermissionPreset.Custom)
            assertEquals(PermissionPolicyWriteResult.Failed(null), refused)
            assertEquals(1, server.requestCount)
        }
    }
}
