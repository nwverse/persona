package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantSpace
import persona.core.contracts.api.HealthApi
import persona.core.contracts.api.HealthCatalogItem
import persona.core.contracts.api.HealthDomain
import persona.core.contracts.api.HealthIntakeDay
import persona.core.contracts.api.HealthIntakeDraft
import persona.core.contracts.api.HealthIntakeEntry
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthIntakeKindSummary
import persona.core.contracts.api.HealthIntakeMutation
import persona.core.contracts.api.HealthIntakeSnapshot
import persona.core.contracts.api.HealthIntakeTotals
import persona.core.contracts.api.HealthItemId
import persona.core.contracts.api.HealthItemSource
import persona.core.contracts.api.HealthItemsStaleException
import persona.core.contracts.api.HealthItemsState
import persona.core.contracts.api.HealthMemoryEntry
import persona.core.contracts.api.HealthNodeOutdatedException
import persona.core.contracts.api.HealthReport
import persona.core.contracts.api.HealthReportKind
import persona.core.contracts.api.HealthReportStatus
import persona.core.contracts.api.HealthRouteUnsupportedException
import persona.core.contracts.api.HealthSpaceConversations
import persona.core.contracts.api.HealthUploadedFile
import persona.core.contracts.api.HealthWorkoutActivity
import persona.core.contracts.api.HealthWorkoutUpload
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.RequestManager

/**
 * Hub HTTP transport for the Health space (`#4052`, `docs/assistant/health.md`, `docs/protocol/protocol.md`).
 *
 * Every call is fenced by [isCurrent] before and after network I/O and explicitly scoped to [pinnedManager]:
 * a non-default manager sends `X-Persona-Manager`, while null/default pins [RequestManager] to `""` so an
 * ambient secondary manager choice never leaks into Health requests.
 */
class HttpHealthApi private constructor(
    private val execute: suspend (
        path: String,
        method: String,
        body: RequestBody?,
        headers: Map<String, String>,
        readTimeoutSeconds: Long?,
        writeTimeoutSeconds: Long?,
    ) -> Response,
    private val isCurrent: () -> Boolean,
) : HealthApi {

    constructor(
        connection: OkHttpHubConnection,
        isCurrent: () -> Boolean = { true },
    ) : this(
        execute = { path, method, body, headers, readTimeout, writeTimeout ->
            connection.request(
                path = path,
                method = method,
                body = body,
                headers = headers,
                readTimeoutSeconds = readTimeout,
                writeTimeoutSeconds = writeTimeout,
            )
        },
        isCurrent = isCurrent,
    )

    constructor(
        baseUrl: String,
        token: String,
        client: OkHttpClient,
        isCurrent: () -> Boolean = { true },
    ) : this(
        execute = directExecutor(baseUrl, token, client),
        isCurrent = isCurrent,
    )

    private fun checkScope() {
        if (!isCurrent()) throw CancellationException("Pairing changed")
    }

    /** Health space always belongs to the hub's default manager: never attach a secondary X-Persona-Manager header. */
    private fun scopedHeaders(): Map<String, String> = emptyMap()

    private suspend fun sendJson(
        path: String,
        method: String = "GET",
        body: JsonElement? = null,
        readTimeoutSeconds: Long? = null,
        writeTimeoutSeconds: Long? = null,
    ): JsonObject = withContext(Dispatchers.IO + RequestManager("")) {
        checkScope()
        val requestBody = body?.toString()?.toRequestBody(JsonMediaType)
            ?: if (method == "POST") ByteArray(0).toRequestBody(null) else null
        try {
            execute(path, method, requestBody, scopedHeaders(), readTimeoutSeconds, writeTimeoutSeconds).use { response ->
                checkScope()
                if (!response.isSuccessful) throw HubFailure.from(response)
                val text = response.body?.string().orEmpty()
                if (text.isBlank()) buildJsonObject { }
                else JsonCodec.parseToJsonElement(text).jsonObject
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            checkScope()
            throw failure
        }
    }

    override suspend fun spaceConversations(): HealthSpaceConversations {
        val obj = mapUnsupported {
            sendJson(apiPath(listOf("api", "v1", "assistant"), mapOf("space" to AssistantSpace.HEALTH)))
        }
        val machineId = obj.stringOrNull("machine_id")?.takeIf(String::isNotBlank)
        val rawList = (obj["conversations"] as? JsonArray).orEmpty()
        val conversations = rawList.mapNotNull { element ->
            val session = try {
                JsonCodec.decodeFromJsonElement<Session>(element)
            } catch (_: Exception) {
                return@mapNotNull null
            }
            if (session.deleted) return@mapNotNull null
            session.copy(
                space = session.space ?: AssistantSpace.HEALTH,
                machineId = session.machineId.ifEmpty { machineId.orEmpty() },
            )
        }
        return HealthSpaceConversations(machineId = machineId, conversations = conversations)
    }

    override suspend fun items(): HealthItemsState {
        val obj = mapUnsupported {
            sendJson(apiPath(listOf("api", "v1", "assistant", "health", "items"), mapOf("space" to AssistantSpace.HEALTH)))
        }
        return decodeItemsState(obj)
    }

    override suspend fun saveItems(items: List<HealthItemId>, revision: Long): HealthItemsState {
        val payload = buildJsonObject {
            put("items", buildJsonArray {
                items.forEach { add(JsonPrimitive(it.wireValue)) }
            })
            put("revision", revision)
        }
        val obj = try {
            sendJson(
                path = apiPath(listOf("api", "v1", "assistant", "health", "items"), mapOf("space" to AssistantSpace.HEALTH)),
                method = "PUT",
                body = payload,
            )
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            if (failure.status == 409) {
                val staleBody = failure.body?.takeIf(String::isNotBlank)?.let { raw ->
                    try {
                        JsonCodec.parseToJsonElement(raw).jsonObject
                    } catch (_: Exception) {
                        null
                    }
                }
                if (staleBody != null && staleBody["items"] is JsonArray) {
                    throw HealthItemsStaleException(decodeItemsState(staleBody))
                }
            }
            if (isUnsupported(failure)) throw HealthRouteUnsupportedException(failure.message)
            throw failure
        }
        return decodeItemsState(obj)
    }

    override suspend fun intake(days: Int): HealthIntakeSnapshot {
        val boundedDays = days.coerceIn(1, 366)
        val obj = mapUnsupported {
            sendJson(
                apiPath(
                    listOf("api", "v1", "assistant", "health", "intake"),
                    linkedMapOf("days" to boundedDays.toString(), "space" to AssistantSpace.HEALTH),
                ),
            )
        }
        return decodeIntakeSnapshot(obj)
    }

    override suspend fun logIntake(draft: HealthIntakeDraft): HealthIntakeMutation {
        require(draft.id.isNotBlank()) { "Intake draft requires a caller UUID" }
        require(draft.kind != HealthIntakeKind.UNKNOWN) { "Intake draft requires a known kind" }
        if (!HealthDomain.isValidIntakeNote(draft.note)) {
            throw HubFailure(HubError.Protocol, "Intake note exceeds 4096 bytes or contains NUL", retryable = false)
        }
        val payload = buildJsonObject {
            put("id", draft.id.lowercase())
            put("kind", draft.kind.wireName)
            draft.amount?.let { put("amount", it) }
            draft.at?.takeIf(String::isNotBlank)?.let { put("at", it) }
            if (draft.note.isNotEmpty()) put("note", draft.note)
        }
        val obj = mapUnsupported {
            sendJson(
                path = apiPath(listOf("api", "v1", "assistant", "health", "intake"), mapOf("space" to AssistantSpace.HEALTH)),
                method = "POST",
                body = payload,
            )
        }
        return decodeIntakeMutation(obj)
    }

    override suspend fun undoIntake(id: String): HealthIntakeMutation {
        require(id.isNotBlank() && '/' !in id) { "Invalid intake record id" }
        val obj = mapUnsupported {
            sendJson(
                path = apiPath(
                    listOf("api", "v1", "assistant", "health", "intake", id.lowercase()),
                    mapOf("space" to AssistantSpace.HEALTH),
                ),
                method = "DELETE",
            )
        }
        return decodeIntakeMutation(obj)
    }

    override suspend fun reports(machineId: String): List<HealthReport> {
        require(machineId.isNotBlank()) { "machineId is required" }
        val obj = mapReportErrors {
            sendJson(
                path = apiPath(listOf("api", "v1", "machines", machineId, "health", "reports")),
                readTimeoutSeconds = REPORT_TIMEOUT_SECONDS,
            )
        }
        return (obj["reports"] as? JsonArray).orEmpty().mapNotNull { element ->
            val item = element as? JsonObject ?: return@mapNotNull null
            val name = item.stringOrNull("name")?.takeIf(String::isNotBlank) ?: return@mapNotNull null
            val title = item.stringOrNull("title")?.takeIf(String::isNotBlank) ?: name
            val path = item.stringOrNull("path")?.takeIf(String::isNotBlank)
            val recordPath = item.stringOrNull("record_path")?.takeIf(String::isNotBlank)
            val kind = item.stringOrNull("kind")?.let(HealthReportKind::fromWire) ?: HealthReportKind.CHECKUP
            val status = item.stringOrNull("status")?.let(HealthReportStatus::fromWire)
                ?: if (recordPath != null) HealthReportStatus.RECORDED else HealthReportStatus.UNRECORDED
            HealthReport(
                name = name,
                title = title,
                path = path,
                recordPath = recordPath,
                size = item.longOrNull("size") ?: 0L,
                modifiedAt = item.stringOrNull("modified_at").orEmpty(),
                kind = kind,
                status = status,
            )
        }
    }

    override suspend fun reportRecord(machineId: String, recordPath: String): String {
        require(machineId.isNotBlank() && recordPath.isNotBlank())
        val obj = mapReportErrors {
            sendJson(
                path = apiPath(listOf("api", "v1", "machines", machineId, "file"), mapOf("path" to recordPath)),
                readTimeoutSeconds = REPORT_TIMEOUT_SECONDS,
            )
        }
        return obj.stringOrNull("text").orEmpty()
    }

    override suspend fun deleteReport(machineId: String, name: String) {
        require(machineId.isNotBlank() && name.isNotBlank() && '/' !in name && name != "." && name != "..")
        mapReportErrors {
            sendJson(
                path = apiPath(listOf("api", "v1", "machines", machineId, "health", "reports", name)),
                method = "DELETE",
                readTimeoutSeconds = REPORT_TIMEOUT_SECONDS,
            )
        }
    }

    override suspend fun uploadReport(
        machineId: String,
        fileName: String,
        bytes: ByteArray,
        contentType: String,
    ): HealthUploadedFile = withContext(Dispatchers.IO + RequestManager("")) {
        require(machineId.isNotBlank() && fileName.isNotBlank())
        checkScope()
        val mediaType = try {
            contentType.toMediaType()
        } catch (_: Exception) {
            OctetStreamMediaType
        }
        val path = apiPath(
            listOf("api", "v1", "machines", machineId, "files"),
            linkedMapOf("name" to fileName, "dest" to AssistantSpace.HEALTH),
        )
        val obj = mapReportErrors {
            execute(
                path,
                "POST",
                bytes.toRequestBody(mediaType),
                scopedHeaders(),
                UPLOAD_TIMEOUT_SECONDS,
                UPLOAD_TIMEOUT_SECONDS,
            ).use { response ->
                checkScope()
                if (!response.isSuccessful) throw HubFailure.from(response)
                val text = response.body?.string().orEmpty()
                if (text.isBlank()) buildJsonObject { }
                else JsonCodec.parseToJsonElement(text).jsonObject
            }
        }
        val uploadedPath = obj.stringOrNull("path")?.takeIf(String::isNotBlank)
            ?: throw HubFailure(HubError.Protocol, "Upload returned no path", retryable = false)
        HealthUploadedFile(
            path = uploadedPath,
            name = obj.stringOrNull("name")?.takeIf(String::isNotBlank) ?: fileName,
            size = obj.longOrNull("size") ?: bytes.size.toLong(),
        )
    }

    override suspend fun submitWorkoutReport(report: HealthWorkoutUpload): Boolean {
        val clean = HealthDomain.sanitizeWorkoutUpload(report)
            ?: throw HubFailure(HubError.Protocol, "Invalid workout report payload", retryable = false)
        val activityWire = if (clean.activity == HealthWorkoutActivity.UNKNOWN) {
            clean.rawActivity?.takeIf(String::isNotBlank) ?: HealthWorkoutActivity.UNKNOWN.wireName
        } else {
            clean.activity.wireName
        }
        val payload = buildJsonObject {
            put("id", clean.id)
            put("title", clean.title)
            put("activity", activityWire)
            put("source", clean.source)
            put("start", clean.start)
            put("end", clean.end)
            put("enabled_at", clean.enabledAt)
            put("duration", clean.durationSeconds)
            clean.distanceMeters?.let { put("distance", it) }
            clean.energyKcal?.let { put("energy", it) }
            clean.elevationGainMeters?.let { put("elevation_gain", it) }
            clean.heartRateAvg?.let { put("heart_rate_avg", it) }
            clean.heartRateMax?.let { put("heart_rate_max", it) }
            if (clean.heartRate.isNotEmpty()) {
                put("heart_rate", buildJsonArray {
                    clean.heartRate.forEach { pt ->
                        add(buildJsonObject {
                            put("minute", pt.minute)
                            put("bpm", pt.bpm)
                        })
                    }
                })
            }
            if (clean.splits.isNotEmpty()) {
                put("splits", buildJsonArray {
                    clean.splits.forEach { sp ->
                        add(buildJsonObject {
                            put("km", sp.km)
                            put("seconds", sp.seconds)
                        })
                    }
                })
            }
        }
        val obj = mapUnsupported {
            sendJson(
                path = apiPath(listOf("api", "v1", "assistant", "health", "workouts")),
                method = "POST",
                body = payload,
            )
        }
        return obj["accepted"]?.let { (it as? JsonPrimitive)?.booleanOrNull } ?: true
    }

    override suspend fun memory(): List<HealthMemoryEntry> {
        val obj = mapUnsupported {
            sendJson(apiPath(listOf("api", "v1", "assistant", "memory"), mapOf("space" to AssistantSpace.HEALTH, "view" to "cards")))
        }
        val files = (obj["files"] as? JsonArray).orEmpty().mapNotNull { element ->
            try {
                JsonCodec.decodeFromJsonElement<MemoryFile>(element)
            } catch (_: Exception) {
                null
            }
        }
        return HealthDomain.parseMemoryEntries(files)
    }

    override suspend fun deleteMemory(name: String) {
        require(name.isNotBlank() && '/' !in name && name != "." && name != "..")
        mapUnsupported {
            sendJson(
                path = apiPath(
                    listOf("api", "v1", "assistant", "memory", name),
                    mapOf("space" to AssistantSpace.HEALTH),
                ),
                method = "DELETE",
            )
        }
    }

    private suspend inline fun <T> mapUnsupported(block: () -> T): T = try {
        block()
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        if (isUnsupported(failure)) throw HealthRouteUnsupportedException(failure.message)
        throw failure
    }

    private suspend inline fun <T> mapReportErrors(block: () -> T): T = try {
        block()
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        when {
            failure.status == 409 && failure.code == "node_outdated" ->
                throw HealthNodeOutdatedException(failure.message)
            isUnsupported(failure) -> throw HealthRouteUnsupportedException(failure.message)
            else -> throw failure
        }
    }

    companion object {
        private const val REPORT_TIMEOUT_SECONDS = 35L
        private const val UPLOAD_TIMEOUT_SECONDS = 120L
        private val JsonMediaType = "application/json".toMediaType()
        private val OctetStreamMediaType = "application/octet-stream".toMediaType()
        private val DummyBase = "https://persona.local/".toHttpUrl()

        private fun isUnsupported(failure: HubFailure): Boolean =
            failure.status == 404 || failure.status == 405 || failure.status == 501

        private fun apiPath(segments: List<String>, query: Map<String, String> = emptyMap()): String {
            val url = DummyBase.newBuilder().apply {
                segments.forEach(::addPathSegment)
                query.forEach { (k, v) -> addQueryParameter(k, v) }
            }.build()
            return url.encodedPath + (url.encodedQuery?.let { "?$it" } ?: "")
        }

        private fun directExecutor(
            baseUrl: String,
            token: String,
            client: OkHttpClient,
        ): suspend (String, String, RequestBody?, Map<String, String>, Long?, Long?) -> Response {
            val base = baseUrl.toHttpUrl()
            val http = client.newBuilder()
                .followRedirects(false)
                .followSslRedirects(false)
                .retryOnConnectionFailure(false)
                .build()
            return { path, method, body, headers, readTimeout, writeTimeout ->
                val target = base.resolve(path.removePrefix("/"))
                    ?: throw HubFailure(HubError.Protocol, "Invalid path: $path", retryable = false)
                val reqBuilder = Request.Builder()
                    .url(target)
                    .header("Authorization", "Bearer $token")
                headers.forEach { (k, v) -> reqBuilder.header(k, v) }
                reqBuilder.method(method, body)
                val callClient = if (readTimeout != null || writeTimeout != null) {
                    http.newBuilder().apply {
                        readTimeout?.let { readTimeout(it, java.util.concurrent.TimeUnit.SECONDS) }
                        writeTimeout?.let { writeTimeout(it, java.util.concurrent.TimeUnit.SECONDS) }
                    }.build()
                } else http
                callClient.newCall(reqBuilder.build()).awaitResponse()
            }
        }

        internal fun decodeItemsState(obj: JsonObject): HealthItemsState {
            val catalog = (obj["catalog"] as? JsonArray).orEmpty().mapNotNull { el ->
                val item = el as? JsonObject ?: return@mapNotNull null
                val rawId = item.stringOrNull("id")?.takeIf(String::isNotBlank) ?: return@mapNotNull null
                HealthCatalogItem(
                    id = HealthItemId.parse(rawId),
                    source = HealthItemSource.fromWire(item.stringOrNull("source")),
                )
            }
            val items = (obj["items"] as? JsonArray).orEmpty().mapNotNull { el ->
                (el as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)?.let(HealthItemId::parse)
            }
            val revision = obj.longOrNull("revision") ?: 0L
            val saved = (obj["saved"] as? JsonPrimitive)?.booleanOrNull ?: false
            return HealthItemsState(catalog = catalog, items = items, revision = revision, saved = saved)
        }

        internal fun decodeIntakeSnapshot(obj: JsonObject): HealthIntakeSnapshot {
            val items = (obj["items"] as? JsonArray).orEmpty().mapNotNull { el ->
                (el as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)?.let(HealthItemId::parse)
            }
            val water = decodeKindSummary(obj["water"] as? JsonObject, defaultGoal = 2000)
            val protein = decodeKindSummary(obj["protein"] as? JsonObject, defaultGoal = 60)
            val days = (obj["days"] as? JsonArray).orEmpty().mapNotNull { el ->
                val day = el as? JsonObject ?: return@mapNotNull null
                val date = day.stringOrNull("date")?.takeIf(String::isNotBlank) ?: return@mapNotNull null
                HealthIntakeDay(
                    date = date,
                    water = day.doubleOrNull("water") ?: 0.0,
                    protein = day.doubleOrNull("protein") ?: 0.0,
                )
            }
            val zone = obj.stringOrNull("zone")?.takeIf(String::isNotBlank) ?: "UTC"
            val waterExtensionPending = obj.stringOrNull("water_extension") == "pending"
            return HealthIntakeSnapshot(
                items = items,
                water = water,
                protein = protein,
                days = days,
                zone = zone,
                waterExtensionPending = waterExtensionPending,
            )
        }

        internal fun decodeIntakeMutation(obj: JsonObject): HealthIntakeMutation {
            val entry = (obj["entry"] as? JsonObject)?.let(::decodeIntakeEntry)
            val todayObj = obj["today"] as? JsonObject
            val today = HealthIntakeTotals(
                water = todayObj?.doubleOrNull("water") ?: 0.0,
                protein = todayObj?.doubleOrNull("protein") ?: 0.0,
            )
            val zone = obj.stringOrNull("zone")?.takeIf(String::isNotBlank) ?: "UTC"
            return HealthIntakeMutation(entry = entry, today = today, zone = zone)
        }

        private fun decodeKindSummary(obj: JsonObject?, defaultGoal: Int): HealthIntakeKindSummary {
            if (obj == null) return HealthIntakeKindSummary(0.0, defaultGoal)
            val entries = (obj["entries"] as? JsonArray).orEmpty().mapNotNull { el ->
                (el as? JsonObject)?.let(::decodeIntakeEntry)
            }
            return HealthIntakeKindSummary(
                today = obj.doubleOrNull("today") ?: 0.0,
                goal = obj.intOrNull("goal") ?: defaultGoal,
                entries = entries,
            )
        }

        private fun decodeIntakeEntry(obj: JsonObject): HealthIntakeEntry? {
            val id = obj.stringOrNull("id")?.takeIf(String::isNotBlank) ?: return null
            return HealthIntakeEntry(
                id = id,
                kind = HealthIntakeKind.fromWire(obj.stringOrNull("kind")),
                amount = obj.doubleOrNull("amount") ?: 0.0,
                at = obj.stringOrNull("at").orEmpty(),
                note = obj.stringOrNull("note").orEmpty(),
                seq = obj.longOrNull("seq") ?: 0L,
                createdAt = obj.stringOrNull("created_at").orEmpty(),
                deletedAt = obj.stringOrNull("deleted_at")?.takeIf(String::isNotBlank),
            )
        }

        private fun JsonObject.stringOrNull(key: String): String? =
            (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull

        private fun JsonObject.longOrNull(key: String): Long? =
            (this[key] as? JsonPrimitive)?.longOrNull

        private fun JsonObject.intOrNull(key: String): Int? =
            (this[key] as? JsonPrimitive)?.intOrNull

        private fun JsonObject.doubleOrNull(key: String): Double? =
            (this[key] as? JsonPrimitive)?.doubleOrNull
    }
}
