package persona.core.hub

import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonObject
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.Response
import persona.core.contracts.JsonCodec

// Use emptyMap() or optionalManagerHeaders(manager) to avoid overriding the bearer token.
internal fun fixedHubJsonExecutor(
    baseUrl: String,
    token: String,
    client: OkHttpClient,
): suspend (String, String, RequestBody?, Map<String, String>) -> Response {
    val base = baseUrl.toHttpUrl()
    val http = client.newBuilder()
        .followRedirects(false)
        .followSslRedirects(false)
        .retryOnConnectionFailure(false)
        .build()
    return { path, method, body, headers ->
        val url = base.hubUrl(path)
        val builder = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .method(method, body)
        headers.forEach { (k, v) -> builder.header(k, v) }
        http.newCall(builder.build()).awaitResponse()
    }
}

internal fun optionalManagerHeaders(manager: String?): Map<String, String> {
    val trimmed = manager?.trim().orEmpty()
    return if (trimmed.isEmpty()) emptyMap() else mapOf(ManagerHeader to trimmed)
}

internal fun parseHubJsonObject(text: String): JsonObject {
    if (text.isBlank()) return JsonObject(emptyMap())
    return try {
        JsonCodec.parseToJsonElement(text) as? JsonObject ?: throw HubFailure(HubError.Protocol)
    } catch (e: SerializationException) {
        throw HubFailure(HubError.Protocol, cause = e)
    }
}
