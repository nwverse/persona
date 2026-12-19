package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.HealthDomain
import persona.core.contracts.api.HealthIntakeDraft
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthItemId
import persona.core.contracts.api.HealthItemKind
import persona.core.contracts.api.HealthItemSource
import persona.core.contracts.api.HealthItemsStaleException
import persona.core.contracts.api.HealthNodeOutdatedException
import persona.core.contracts.api.HealthReportStatus
import persona.core.contracts.api.HealthRouteUnsupportedException
import persona.core.contracts.api.HealthWorkoutActivity
import persona.core.contracts.api.HealthWorkoutHeartRatePoint
import persona.core.contracts.api.HealthWorkoutSplit
import persona.core.contracts.api.HealthWorkoutUpload
import java.net.InetAddress
import java.security.MessageDigest
import java.util.Base64
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpHealthApiTest {

    @After
    fun cleanup() = AssistantManagerChoice.reset()

    @Test
    fun allHealthRoutesNeverSendSecondaryManagerHeaderEvenThroughHubHttpClient() = runBlocking {
        val certificate = HeldCertificate.Builder().commonName("example.com").build()
        val tls = HandshakeCertificates.Builder().heldCertificate(certificate).build()
        MockWebServer().use { server ->
            server.useHttps(tls.sslSocketFactory(), false)
            server.start(InetAddress.getLoopbackAddress(), 0)
            val pin = Base64.getUrlEncoder().withoutPadding()
                .encodeToString(MessageDigest.getInstance("SHA-256").digest(certificate.certificate.publicKey.encoded))
            val baseUrl = server.url("/").newBuilder().host(InetAddress.getLoopbackAddress().hostAddress!!).build().toString()

            // Select a secondary manager in the ambient switcher: Health routes MUST still omit X-Persona-Manager.
            AssistantManagerChoice.choose("test-hub", "m-2", "assistant")
            HubHttpClient("test-hub", pin, "test").use { hub ->
                val api = HttpHealthApi(baseUrl, "secret-token", hub.client)

                server.enqueue(
                    MockResponse().setBody(
                        """{"machine_id":"mac-1","conversations":[{"machine_id":"mac-1","session_id":"h-1","title":"Checkup","assistant":true,"space":"health"}]}""",
                    ),
                )
                val space = api.spaceConversations()
                assertEquals("mac-1", space.machineId)
                assertEquals(1, space.conversations.size)

                server.enqueue(
                    MockResponse().setBody(
                        """{"catalog":[{"id":"water","source":"persona"},{"id":"future_x","source":"future_src"}],"items":["water","future_x"],"revision":3,"saved":true}""",
                    ),
                )
                val items = api.items()
                assertEquals(3L, items.revision)
                assertEquals(HealthItemSource.UNKNOWN, items.catalog[1].source)
                assertEquals(HealthItemKind.UNKNOWN, items.items[1].kind)
                assertEquals("future_x", items.items[1].wireValue)

                server.enqueue(
                    MockResponse().setBody(
                        """{"items":["water"],"water":{"today":250,"goal":2000},"protein":{"today":0,"goal":60}}""",
                    ),
                )
                api.intake(days = 7)

                server.enqueue(MockResponse().setBody("""{"accepted":true}"""))
                api.submitWorkoutReport(
                    HealthWorkoutUpload(
                        id = "hc-strength-1",
                        title = "Upper body",
                        activity = HealthWorkoutActivity.STRENGTH_TRAINING,
                        source = "Health Connect",
                        start = "2026-12-15T06:00:00Z",
                        end = "2026-12-15T06:45:00Z",
                        enabledAt = "2026-12-15T06:00:00Z",
                        durationSeconds = 2700.0,
                    ),
                )

                server.enqueue(MockResponse().setBody("""{"files":[]}"""))
                api.memory()

                server.enqueue(MockResponse().setBody("""{"reports":[]}"""))
                api.reports("mac-1")

                repeat(6) {
                    val req = server.takeRequest()
                    assertNull("Health route ${req.path} must not send X-Persona-Manager", req.getHeader(ManagerHeader))
                    assertNull("Health route ${req.path} must not send ?manager=", req.requestUrl?.queryParameter(ManagerQuery))
                    assertEquals("Bearer secret-token", req.getHeader("Authorization"))
                }
            }
        }
    }

    @Test
    fun saveItemsHandlesSuccessAnd409OptimisticLockConflict() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpHealthApi(server.url("/").toString(), "token", OkHttpClient())

            // Success round-trip sends revision and preserves unknown IDs.
            server.enqueue(
                MockResponse().setBody(
                    """{"catalog":[{"id":"water","source":"persona"},{"id":"protein","source":"persona"}],"items":["protein","future_id","water"],"revision":5,"saved":true}""",
                ),
            )
            val saved = api.saveItems(
                items = listOf(HealthItemId.parse("protein"), HealthItemId.parse("future_id"), HealthItemId.parse("water")),
                revision = 4L,
            )
            assertEquals(5L, saved.revision)
            val putReq = server.takeRequest()
            assertEquals("PUT", putReq.method)
            assertEquals("/api/v1/assistant/health/items?space=health", putReq.path)
            assertNull(putReq.getHeader(ManagerHeader))
            val sentBody = Json.parseToJsonElement(putReq.body.readUtf8()).jsonObject
            assertEquals(4L, sentBody["revision"]?.jsonPrimitive?.content?.toLong())
            assertEquals(
                listOf("protein", "future_id", "water"),
                sentBody["items"]?.jsonArray?.map { it.jsonPrimitive.content },
            )

            // 409 returns remote HealthItemsState directly (mirrors server/internal/modules/health/health_items.go).
            server.enqueue(
                MockResponse()
                    .setResponseCode(409)
                    .setBody(
                        """{"catalog":[{"id":"water","source":"persona"}],"items":["water"],"revision":9,"saved":true}""",
                    ),
            )
            try {
                api.saveItems(listOf(HealthItemId.parse("protein")), revision = 5L)
                fail("Expected HealthItemsStaleException")
            } catch (stale: HealthItemsStaleException) {
                assertEquals(9L, stale.current.revision)
                assertEquals(listOf("water"), stale.current.items.map { it.wireValue })
            }
        }
    }

    @Test
    fun intakeReadLogAndUndoMatchServerWireContract() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpHealthApi(server.url("/").toString(), "token", OkHttpClient())

            server.enqueue(
                MockResponse().setBody(
                    """{
                      "items":["water","protein"],
                      "water":{"today":500,"goal":2000,"entries":[{"id":"e1","kind":"water","amount":250,"at":"2026-12-15T09:00:00Z","note":"cup","seq":1}]},
                      "protein":{"today":30,"goal":80,"entries":[]},
                      "days":[{"date":"2026-12-15","water":500,"protein":30}],
                      "zone":"Asia/Shanghai",
                      "water_extension":"pending"
                    }""",
                ),
            )
            val snap = api.intake(days = 7)
            assertEquals(500.0, snap.water.today, 0.01)
            assertEquals(2000, snap.water.goal)
            assertEquals(1, snap.water.entries.size)
            assertTrue(snap.waterExtensionPending)
            assertEquals("/api/v1/assistant/health/intake?days=7&space=health", server.takeRequest().path)

            server.enqueue(
                MockResponse().setBody(
                    """{"entry":{"id":"u-1","kind":"protein","amount":35,"at":"2026-12-15T12:00:00Z","note":"lunch","seq":2},"today":{"water":500,"protein":65},"zone":"Asia/Shanghai"}""",
                ),
            )
            val logged = api.logIntake(
                HealthIntakeDraft(id = "u-1", kind = HealthIntakeKind.PROTEIN, amount = 35.0, note = "lunch"),
            )
            assertEquals(65.0, logged.today.protein, 0.01)
            val postReq = server.takeRequest()
            assertEquals("POST", postReq.method)
            assertEquals("/api/v1/assistant/health/intake?space=health", postReq.path)
            val postJson = Json.parseToJsonElement(postReq.body.readUtf8()).jsonObject
            assertEquals("u-1", postJson["id"]?.jsonPrimitive?.content)
            assertEquals("protein", postJson["kind"]?.jsonPrimitive?.content)

            server.enqueue(MockResponse().setBody("""{"today":{"water":500,"protein":30},"zone":"Asia/Shanghai"}"""))
            val undone = api.undoIntake("u-1")
            assertEquals(30.0, undone.today.protein, 0.01)
            val delReq = server.takeRequest()
            assertEquals("DELETE", delReq.method)
            assertEquals("/api/v1/assistant/health/intake/u-1?space=health", delReq.path)
        }
    }

    @Test
    fun reportsReadUploadDeleteWorkoutAndMemoryRoutesWorkAndMapErrors() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpHealthApi(server.url("/").toString(), "token", OkHttpClient())

            // List reports
            server.enqueue(
                MockResponse().setBody(
                    """{"reports":[{"name":"2026-annual.pdf","title":"Annual Physical","path":"reports/2026-annual.pdf","record_path":"records/2026-annual.md","size":12345,"modified_at":"2026-12-10T00:00:00Z"}]}""",
                ),
            )
            val reports = api.reports("mac-1")
            assertEquals(1, reports.size)
            assertEquals(HealthReportStatus.RECORDED, reports[0].status)
            assertEquals("/api/v1/machines/mac-1/health/reports", server.takeRequest().path)

            // Read report markdown record (`GET /api/v1/machines/{mid}/file?path=...` returns `{"text": ...}`).
            server.enqueue(MockResponse().setBody("""{"text":"# Annual Physical\nAll markers normal."}"""))
            val record = api.reportRecord("mac-1", "records/2026-annual.md")
            assertTrue(record.contains("Annual Physical"))
            assertEquals("/api/v1/machines/mac-1/file?path=records%2F2026-annual.md", server.takeRequest().path)

            // Upload report raw bytes
            server.enqueue(MockResponse().setBody("""{"path":"reports/lab.pdf","name":"lab.pdf","size":4}"""))
            val uploaded = api.uploadReport("mac-1", "lab.pdf", byteArrayOf(1, 2, 3, 4), "application/pdf")
            assertEquals("reports/lab.pdf", uploaded.path)
            val upReq = server.takeRequest()
            assertEquals("POST", upReq.method)
            assertEquals("/api/v1/machines/mac-1/files?name=lab.pdf&dest=health", upReq.path)
            assertEquals(4L, upReq.bodySize)

            // Delete report
            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.deleteReport("mac-1", "2026-annual.pdf")
            val rmReq = server.takeRequest()
            assertEquals("DELETE", rmReq.method)
            assertEquals("/api/v1/machines/mac-1/health/reports/2026-annual.pdf", rmReq.path)

            // Submit workout report: verifies strict UUID normalization, blank title fallback to "Workout report", and exact Title-Case "Strength training" wire string!
            server.enqueue(MockResponse().setBody("""{"accepted":true}"""))
            val accepted = api.submitWorkoutReport(
                HealthWorkoutUpload(
                    id = "hc-strength-workout-42",
                    title = "   ",
                    activity = HealthWorkoutActivity.STRENGTH_TRAINING,
                    source = "health_connect",
                    start = "2026-12-15T06:00:00Z",
                    end = "2026-12-15T06:35:00Z",
                    enabledAt = "2026-12-15T06:00:00Z",
                    durationSeconds = 2100.0,
                    distanceMeters = 5200.0,
                    heartRate = listOf(HealthWorkoutHeartRatePoint(minute = 5, bpm = 148.0)),
                    splits = listOf(HealthWorkoutSplit(km = 1, seconds = 395.0)),
                ),
            )
            assertTrue(accepted)
            val workoutReq = server.takeRequest()
            assertEquals("POST", workoutReq.method)
            assertEquals("/api/v1/assistant/health/workouts", workoutReq.path)
            val workoutJson = Json.parseToJsonElement(workoutReq.body.readUtf8()).jsonObject
            assertEquals(HealthDomain.normalizeWorkoutUuid("hc-strength-workout-42"), workoutJson["id"]?.jsonPrimitive?.content)
            assertEquals("Workout report", workoutJson["title"]?.jsonPrimitive?.content)
            assertEquals("Strength training", workoutJson["activity"]?.jsonPrimitive?.content)

            // Memory list & delete
            server.enqueue(
                MockResponse().setBody(
                    """{"files":[{"name":"MEMORY.md","content":"idx"},{"name":"sleep.md","content":"# Sleep\nTarget 8h","updated_at":"2026-12-14"}]}""",
                ),
            )
            val mem = api.memory()
            assertEquals(1, mem.size)
            assertEquals("Sleep", mem[0].title)
            // The server's cards (title, description) are asked for like the settings list does.
            assertEquals("/api/v1/assistant/memory?space=health&view=cards", server.takeRequest().path)

            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.deleteMemory("sleep.md")
            val delMemReq = server.takeRequest()
            assertEquals("DELETE", delMemReq.method)
            assertEquals("/api/v1/assistant/memory/sleep.md?space=health", delMemReq.path)

            // 404/501 -> HealthRouteUnsupportedException
            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
            try {
                api.intake()
                fail("Expected HealthRouteUnsupportedException")
            } catch (_: HealthRouteUnsupportedException) {
            }

            // 409 node_outdated -> HealthNodeOutdatedException
            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"node_outdated","error":"update node"}"""))
            try {
                api.reports("mac-1")
                fail("Expected HealthNodeOutdatedException")
            } catch (_: HealthNodeOutdatedException) {
            }
        }
    }

    @Test
    fun pairingGuardCancelsStaleScopeImmediately() = runBlocking {
        MockWebServer().use { server ->
            var current = true
            val api = HttpHealthApi(server.url("/").toString(), "token", OkHttpClient()) { current }
            current = false
            try {
                api.items()
                fail("Expected CancellationException")
            } catch (_: CancellationException) {
            }
            assertEquals(0, server.requestCount)
        }
    }

    @Test
    fun logIntakeRejectsOver4096ByteOrNulNoteWithoutSendingRequest() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpHealthApi(server.url("/").toString(), "token", OkHttpClient())
            try {
                api.logIntake(
                    HealthIntakeDraft(
                        id = "00000000-0000-0000-0000-000000000002",
                        kind = HealthIntakeKind.PROTEIN,
                        amount = 30.0,
                        note = "蛋".repeat(1366), // 4098 UTF-8 bytes
                    ),
                )
                fail("Expected HubFailure for oversized note")
            } catch (failure: HubFailure) {
                assertEquals(HubError.Protocol, failure.kind)
                assertEquals(false, failure.retryable)
            }
            try {
                api.logIntake(
                    HealthIntakeDraft(
                        id = "00000000-0000-0000-0000-000000000003",
                        kind = HealthIntakeKind.PROTEIN,
                        amount = 30.0,
                        note = "abc\u0000def",
                    ),
                )
                fail("Expected HubFailure for NUL note")
            } catch (failure: HubFailure) {
                assertEquals(HubError.Protocol, failure.kind)
                assertEquals(false, failure.retryable)
            }
            assertEquals(0, server.requestCount)
        }
    }
}
