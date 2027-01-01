package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.MessagingSourceID
import persona.core.contracts.api.PeopleLookupApi
import persona.core.contracts.api.PeopleLookupCard
import persona.core.contracts.api.PeopleLookupPersonID
import persona.core.contracts.api.PeopleLookupResolveResponse
import persona.core.contracts.api.PeopleLookupState
import persona.core.contracts.api.PeopleLookupUserID
import persona.core.contracts.api.ResolvedPerson
import persona.core.contracts.generated.ExtensionID
import persona.core.contracts.generated.ExtensionMessagingChatOpened
import persona.core.contracts.generated.ExtensionPeopleLookupContributionID
import java.io.IOException

/**
 * Hub HTTP transport for `/api/v1/people-lookup/...`, authenticated `/api/v1/avatars/...` images, and
 * `POST /api/v1/messaging/{source}/users/{id}/chat`. `Accept-Language` is attached automatically by
 * [HubHttpClient]'s request interceptor so localized card fields follow the active UI language.
 */
class HttpPeopleLookupApi internal constructor(
    private val request: suspend (path: String, method: String, body: RequestBody?, buffered: Boolean) -> Response,
    private val isCurrent: () -> Boolean = { true },
) : PeopleLookupApi {
    constructor(connection: OkHttpHubConnection, isCurrent: () -> Boolean) : this(
        request = { path, method, body, buffered ->
            connection.request(path = path, method = method, body = body, buffered = buffered)
        },
        isCurrent = isCurrent,
    )

    override suspend fun state(): PeopleLookupState {
        checkCurrent()
        val raw = request("/api/v1/people-lookup/state", "GET", null, true).use { response ->
            checkCurrent()
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }
        return decode(PeopleLookupState.serializer(), raw)
    }

    override suspend fun resolve(queries: List<String>, source: String?): List<ResolvedPerson> {
        checkCurrent()
        if (queries.isEmpty()) return emptyList()
        val payload = buildJsonObject {
            put("queries", JsonArray(queries.take(MAX_BATCH).map(::JsonPrimitive)))
            source?.trim()?.takeIf { it.isNotEmpty() }?.let { put("source", it) }
        }
        val raw = request(
            "/api/v1/people-lookup/resolve",
            "POST",
            payload.toString().toRequestBody(JSON_MEDIA_TYPE),
            true,
        ).use { response ->
            checkCurrent()
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }
        return decode(PeopleLookupResolveResponse.serializer(), raw).matches
    }

    override suspend fun card(
        extension: ExtensionID,
        contribution: ExtensionPeopleLookupContributionID,
        id: PeopleLookupPersonID,
    ): PeopleLookupCard {
        checkCurrent()
        val ext = extension.raw.trim()
        val contrib = contribution.raw.trim()
        val personId = id.raw.trim()
        require(ext.isNotEmpty() && contrib.isNotEmpty() && personId.isNotEmpty())
        val payload = buildJsonObject {
            put("extension", ext)
            put("contribution", contrib)
            put("id", personId)
        }
        val raw = request(
            "/api/v1/people-lookup/card",
            "POST",
            payload.toString().toRequestBody(JSON_MEDIA_TYPE),
            true,
        ).use { response ->
            checkCurrent()
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }
        return decode(PeopleLookupCard.serializer(), raw)
    }

    override suspend fun avatar(path: String): ByteArray {
        checkCurrent()
        val trimmed = path.trim()
        val pathOnly = trimmed.substringBefore('?')
        require(AVATAR_PATH_RE.matches(pathOnly) && '#' !in trimmed && !trimmed.startsWith("//")) {
            "Invalid avatar path"
        }
        return request(trimmed, "GET", null, false).use { response ->
            checkCurrent()
            if (!response.isSuccessful) throw IOException("Avatar request failed (${response.code})")
            withContext(Dispatchers.IO) {
                val body = requireNotNull(response.body)
                if (body.contentLength() > MAX_AVATAR_BYTES || body.source().request(MAX_AVATAR_BYTES + 1)) {
                    throw IOException("Avatar too large")
                }
                body.source().buffer.readByteArray().also { checkCurrent() }
            }
        }
    }

    override suspend fun openChat(messagingSource: MessagingSourceID, userId: PeopleLookupUserID): ExtensionMessagingChatOpened {
        checkCurrent()
        val source = messagingSource.raw.trim()
        val user = userId.raw.trim()
        require(source.isNotEmpty() && user.isNotEmpty())
        val encodedPath = HttpUrl.Builder()
            .scheme("https")
            .host("example.invalid")
            .addPathSegments("api/v1/messaging")
            .addPathSegment(source)
            .addPathSegment("users")
            .addPathSegment(user)
            .addPathSegment("chat")
            .build()
            .encodedPath
        val raw = request(
            encodedPath,
            "POST",
            "{}".toRequestBody(JSON_MEDIA_TYPE),
            true,
        ).use { response ->
            checkCurrent()
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }
        return decode(ExtensionMessagingChatOpened.serializer(), raw)
    }

    private fun <T> decode(serializer: kotlinx.serialization.DeserializationStrategy<T>, raw: String): T = try {
        JsonCodec.decodeFromString(serializer, raw.ifBlank { "{}" })
    } catch (error: Exception) {
        throw HubFailure(HubError.Protocol, retryable = false, cause = error)
    }

    private fun checkCurrent() {
        if (!isCurrent()) throw CancellationException("Pairing changed")
    }

    companion object {
        const val MAX_BATCH = 30
        private const val MAX_AVATAR_BYTES = 10L * 1024 * 1024
        private val JSON_MEDIA_TYPE = "application/json".toMediaType()
        private val AVATAR_PATH_RE = Regex("^/api/v1/avatars/[^/]+/[^/]+$")
    }
}
