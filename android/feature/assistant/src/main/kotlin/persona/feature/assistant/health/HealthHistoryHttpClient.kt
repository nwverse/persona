package persona.feature.assistant.health

import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.remember
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.platform.LocalContext
import dagger.hilt.EntryPoint
import dagger.hilt.InstallIn
import dagger.hilt.android.EntryPointAccessors
import dagger.hilt.components.SingletonComponent
import java.io.OutputStream
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.firstOrNull
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import persona.core.contracts.api.ConnectionEndpoints
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.data.HubCredentials
import persona.core.data.HubDataStore
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubHttpClient
import persona.core.hub.ManagerQuery
import persona.core.hub.OkHttpHubConnection
import persona.core.hub.awaitResponse
import persona.core.hub.hubUrl

private const val EXPORT_READ_TIMEOUT_SECONDS = 120L

@EntryPoint
@InstallIn(SingletonComponent::class)
interface HealthFeatureEntryPoint {
    fun hubDataStore(): HubDataStore
    fun hubConnection(): HubConnection
    fun extensionManagement(): ExtensionManagement
}

/** Optional test/host override for the permanent read-only Health history API. */
val LocalHealthReadOnlyHistoryApi = staticCompositionLocalOf<HealthReadOnlyHistoryApi?> { null }

/** Optional test/host override for [ExtensionManagement] used by Health entry extension-home discovery. */
val LocalHealthExtensionManagement = staticCompositionLocalOf<ExtensionManagement?> { null }

/**
 * Resolves [ExtensionManagement] for Health entry extension-home slot probing without modifying Core DI.
 * Returns null in demo mode or standalone unit tests without Hilt wiring when no test override is supplied.
 */
@Composable
internal fun rememberHealthExtensionManagement(demo: Boolean): ExtensionManagement? {
    if (demo) return null
    val override = LocalHealthExtensionManagement.current
    if (override != null) return override
    val context = LocalContext.current.applicationContext
    return remember(context) {
        runCatching {
            EntryPointAccessors.fromApplication(context, HealthFeatureEntryPoint::class.java).extensionManagement()
        }.getOrNull()
    }
}

/**
 * Resolves the permanent host-owned [HealthReadOnlyHistoryApi] using existing SingletonComponent bindings.
 * Returns null in demo mode or standalone unit tests without Hilt wiring when no test override is supplied.
 */
@Composable
internal fun rememberHealthReadOnlyHistoryApi(demo: Boolean): HealthReadOnlyHistoryApi? {
    if (demo) return null
    val override = LocalHealthReadOnlyHistoryApi.current
    if (override != null) return override
    val context = LocalContext.current.applicationContext
    val client = remember(context) {
        runCatching {
            val entry = EntryPointAccessors.fromApplication(context, HealthFeatureEntryPoint::class.java)
            HttpHealthReadOnlyHistoryApi(
                dataStore = entry.hubDataStore(),
                hubConnection = entry.hubConnection(),
                extensions = entry.extensionManagement(),
            )
        }.getOrNull()
    }
    DisposableEffect(client) {
        onDispose { client?.close() }
    }
    return client
}

/**
 * Permanent host-owned Health read-only history & NDJSON export HTTP client (#41744, #38391).
 *
 * Strictly reuses existing Core Hub primitives (`OkHttpHubConnection` when exposed through the live stream binding,
 * or pinned `HubHttpClient` + `HubDataStore` + `ConnectionEndpoints` active route) without editing `android/core/hub/`.
 *
 * Manager isolation:
 * - Default Manager (omitted, blank, or equal to `defaultManager`): attaches `space=health` and pins an empty
 *   `manager` selector (`RequestManager("")` / `?manager=`), which `HubHttpClient` strips while suppressing any
 *   sidebar secondary-assistant `X-Persona-Manager` header.
 * - Explicit non-default Manager: attaches `space=health`, `RequestManager(target)`, and `X-Persona-Manager: target`.
 */
internal class HttpHealthReadOnlyHistoryApi private constructor(
    private val executePage: suspend (
        path: String,
        headers: Map<String, String>,
        managerOverride: String?,
        dataset: HealthHistoryDataset,
        fallbackAfter: String?,
    ) -> HealthHistoryPage<HealthHistoryRow>,
    private val executeExport: suspend (
        path: String,
        headers: Map<String, String>,
        managerOverride: String?,
        dataset: HealthHistoryDataset,
        destination: OutputStream,
    ) -> HealthHistoryExportResult,
    private val onClose: () -> Unit = {},
) : HealthReadOnlyHistoryApi, AutoCloseable {

    private data class FallbackClientKey(
        val scopePath: String,
        val hubId: String,
        val fingerprint: String?,
        val systemOrigins: Set<String>,
    )

    /** Direct constructor for tests or explicit `OkHttpHubConnection` callers. */
    constructor(connection: OkHttpHubConnection) : this(
        executePage = { path, headers, managerOverride, dataset, fallbackAfter ->
            executeOnConnection(connection, path, headers, managerOverride, buffered = true, isExport = false) { response ->
                parsePageResponse(response, dataset, fallbackAfter)
            }
        },
        executeExport = { path, headers, managerOverride, dataset, destination ->
            executeOnConnection(connection, path, headers, managerOverride, buffered = false, isExport = true) { response ->
                val ctx = currentCoroutineContext()
                streamExportResponse(response, dataset, destination, onChunk = { ctx.ensureActive() })
            }
        },
    )

    /** Direct constructor for tests using an explicit [OkHttpClient], base URL, and token provider. */
    constructor(
        client: OkHttpClient,
        baseUrl: HttpUrl,
        token: () -> String,
        pinDefaultManagerQuery: Boolean = false,
    ) : this(
        executePage = { path, headers, managerOverride, dataset, fallbackAfter ->
            executeOnHttpClient(
                client = client,
                baseUrl = baseUrl,
                token = token(),
                path = path,
                headers = headers,
                managerOverride = managerOverride,
                buffered = true,
                isExport = false,
                pinDefaultManagerQuery = pinDefaultManagerQuery,
            ) { response ->
                parsePageResponse(response, dataset, fallbackAfter)
            }
        },
        executeExport = { path, headers, managerOverride, dataset, destination ->
            executeOnHttpClient(
                client = client,
                baseUrl = baseUrl,
                token = token(),
                path = path,
                headers = headers,
                managerOverride = managerOverride,
                buffered = false,
                isExport = true,
                pinDefaultManagerQuery = pinDefaultManagerQuery,
            ) { response ->
                val ctx = currentCoroutineContext()
                streamExportResponse(response, dataset, destination, onChunk = { ctx.ensureActive() })
            }
        },
    )

    /** Production constructor resolving the live pairing via [HubDataStore], [HubConnection], and [ExtensionManagement]. */
    companion object {
        operator fun invoke(
            dataStore: HubDataStore,
            hubConnection: HubConnection,
            extensions: ExtensionManagement? = null,
        ): HttpHealthReadOnlyHistoryApi {
            val lock = Any()
            var cachedKey: FallbackClientKey? = null
            var cachedHubClient: HubHttpClient? = null

            fun clientFor(scopePath: String, creds: HubCredentials): HubHttpClient {
                val key = FallbackClientKey(scopePath, creds.hubId, creds.fp, creds.systemOrigins.toSet())
                synchronized(lock) {
                    if (cachedKey == key && cachedHubClient != null) return cachedHubClient!!
                    cachedHubClient?.close()
                    val created = HubHttpClient(
                        hubId = creds.hubId,
                        fingerprint = creds.fp,
                        version = "android",
                        systemOrigins = key.systemOrigins,
                    )
                    cachedKey = key
                    cachedHubClient = created
                    return created
                }
            }

            suspend fun <T> dispatch(
                path: String,
                headers: Map<String, String>,
                managerOverride: String?,
                buffered: Boolean,
                isExport: Boolean,
                consume: suspend (Response) -> T,
            ): T {
                val liveConnection = runCatching {
                    extensions?.nativeStream?.firstOrNull()?.connection as? OkHttpHubConnection
                }.getOrNull()
                return if (liveConnection != null) {
                    executeOnConnection(liveConnection, path, headers, managerOverride, buffered, isExport, consume)
                } else {
                    val scoped = dataStore.restore()
                        ?: throw HubFailure(HubError.NoNetwork, retryable = false)
                    val creds = scoped.credentials
                    val rawBase = (hubConnection as? ConnectionEndpoints)?.state?.value?.activeUrl
                        ?.takeIf { it.isNotBlank() }
                        ?: creds.hubAddress
                    val baseUrl = rawBase.toHttpUrlOrNull()
                        ?: throw HubFailure(HubError.Protocol, retryable = false)
                    val access = runCatching { dataStore.tunnels(scoped.scope).access }.getOrNull()
                    val hubClient = clientFor(scoped.scope.path, creds)
                    hubClient.access = { url -> if (url.isHttps) access else null }
                    executeOnHttpClient(
                        client = hubClient.client,
                        baseUrl = baseUrl,
                        token = creds.deviceToken,
                        path = path,
                        headers = headers,
                        managerOverride = managerOverride,
                        buffered = buffered,
                        isExport = isExport,
                        pinDefaultManagerQuery = true,
                        consume = consume,
                    )
                }
            }

            return HttpHealthReadOnlyHistoryApi(
                executePage = { path, headers, managerOverride, dataset, fallbackAfter ->
                    dispatch(path, headers, managerOverride, buffered = true, isExport = false) { response ->
                        parsePageResponse(response, dataset, fallbackAfter)
                    }
                },
                executeExport = { path, headers, managerOverride, dataset, destination ->
                    dispatch(path, headers, managerOverride, buffered = false, isExport = true) { response ->
                        val ctx = currentCoroutineContext()
                        streamExportResponse(response, dataset, destination, onChunk = { ctx.ensureActive() })
                    }
                },
                onClose = {
                    synchronized(lock) {
                        cachedHubClient?.close()
                        cachedHubClient = null
                        cachedKey = null
                    }
                },
            )
        }

        private suspend fun <T> executeOnConnection(
            connection: OkHttpHubConnection,
            path: String,
            headers: Map<String, String>,
            managerOverride: String?,
            buffered: Boolean,
            isExport: Boolean,
            consume: suspend (Response) -> T,
        ): T {
            val pin = managerOverride.orEmpty()
            return withContext(Dispatchers.IO + RequestManager(pin)) {
                connection.request(
                    path = path,
                    method = "GET",
                    headers = headers,
                    buffered = buffered,
                    readTimeoutSeconds = if (isExport) EXPORT_READ_TIMEOUT_SECONDS else null,
                ).use { response ->
                    consume(response)
                }
            }
        }

        private suspend fun <T> executeOnHttpClient(
            client: OkHttpClient,
            baseUrl: HttpUrl,
            token: String,
            path: String,
            headers: Map<String, String>,
            managerOverride: String?,
            buffered: Boolean,
            isExport: Boolean,
            pinDefaultManagerQuery: Boolean,
            consume: suspend (Response) -> T,
        ): T = withContext(Dispatchers.IO) {
            val resolved = baseUrl.hubUrl(path).let { url ->
                if (pinDefaultManagerQuery && managerOverride == null) {
                    // Explicit empty pin causes HubHttpClient's interceptor to strip `?manager=` and skip
                    // AssistantManagerChoice secondary-manager header injection.
                    url.newBuilder().addQueryParameter(ManagerQuery, "").build()
                } else {
                    url
                }
            }
            val request = Request.Builder()
                .url(resolved)
                .get()
                .header("Authorization", "Bearer $token")
                .apply { headers.forEach { (k, v) -> header(k, v) } }
                .build()
            val callClient = if (isExport) {
                client.newBuilder().readTimeout(EXPORT_READ_TIMEOUT_SECONDS, java.util.concurrent.TimeUnit.SECONDS).build()
            } else {
                client
            }
            callClient.newCall(request).awaitResponse(buffered = buffered).use { response ->
                if (!response.isSuccessful) throw HubFailure.from(response)
                consume(response)
            }
        }

        private fun parsePageResponse(
            response: Response,
            dataset: HealthHistoryDataset,
            fallbackAfter: String?,
        ): HealthHistoryPage<HealthHistoryRow> {
            val text = response.body?.string().orEmpty()
            return HealthHistoryContract.parsePage(dataset, text, fallbackAfter = fallbackAfter)
        }

        private fun streamExportResponse(
            response: Response,
            dataset: HealthHistoryDataset,
            destination: OutputStream,
            onChunk: () -> Unit,
        ): HealthHistoryExportResult {
            val filename = HealthHistoryContract.parseExportFilename(response.header("Content-Disposition"), dataset)
            val body = response.body
            val stats = if (body == null) {
                HealthHistoryContract.StreamedNdjsonStats(bytes = 0L, recordCount = 0)
            } else {
                body.byteStream().use { input ->
                    HealthHistoryContract.copyAndCountNdjson(
                        input = input,
                        output = destination,
                        onChunk = onChunk,
                    )
                }
            }
            return HealthHistoryExportResult(
                dataset = dataset,
                filename = filename,
                recordCount = stats.recordCount,
                bytes = stats.bytes,
            )
        }
    }

    override suspend fun readPage(
        dataset: HealthHistoryDataset,
        query: HealthHistoryQuery,
    ): HealthHistoryPage<HealthHistoryRow> {
        val path = HealthHistoryContract.historyPath(dataset, query)
        val managerOverride = HealthHistoryContract.effectiveManagerOverride(query.manager, query.defaultManager)
        val headers = HealthHistoryContract.managerHeaders(query.manager, query.defaultManager)
        return try {
            executePage(path, headers, managerOverride, dataset, query.after)
        } catch (cancelled: CancellationException) {
            throw cancelled
        }
    }

    override suspend fun exportNdjson(
        dataset: HealthHistoryDataset,
        query: HealthHistoryQuery,
        destination: OutputStream,
    ): HealthHistoryExportResult {
        val path = HealthHistoryContract.exportPath(dataset, query)
        val managerOverride = HealthHistoryContract.effectiveManagerOverride(query.manager, query.defaultManager)
        val headers = HealthHistoryContract.managerHeaders(query.manager, query.defaultManager)
        return try {
            executeExport(path, headers, managerOverride, dataset, destination)
        } catch (cancelled: CancellationException) {
            throw cancelled
        }
    }

    override fun close() = onClose()
}
