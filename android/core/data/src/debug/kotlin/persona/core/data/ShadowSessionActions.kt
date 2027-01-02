package persona.core.data

import okhttp3.RequestBody
import okhttp3.Response
import okhttp3.ResponseBody
import persona.core.contracts.Session
import persona.core.contracts.api.AgentArchives
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.SessionLinkLookup
import persona.core.hub.HttpChatActions
import persona.core.hub.HubFailure

/** Observe only link lookups, before group ID translation. The real HTTP reader still owns every request,
 * fallback, row and exception. A returned null row alone cannot distinguish a tombstone from a non-detail. */
internal class ShadowSessionActions(
    private val delegate: ChatActions,
    private val observer: ShadowSessionInfoAdapter,
    private val features: () -> Set<String>,
    private val request: suspend (String, String, RequestBody?) -> Response,
) : ChatActions by delegate {
    override suspend fun completeRow(session: Session, includeArchived: Boolean): Session? =
        if (includeArchived) lookupLink(session).row else delegate.completeRow(session, false)

    override suspend fun lookupLink(session: Session): SessionLinkLookup {
        // Each lookup owns its captures, including across suspension and concurrent calls for the same key.
        var info = false
        var lookup = false
        var detail: ResponseBody? = null
        var listError: HubFailure? = null
        var infoError: HubFailure? = null
        var legacy = false
        val reader = HttpChatActions(
            sessionsLookup = { ("sessions_lookup" in features()).also { lookup = it } },
            agentSessionArchives = { AgentArchives.FEATURE in features() },
            request = { path, method, body ->
                val isInfo = path.endsWith("/info")
                if (isInfo) info = true else if (info) legacy = true
                try {
                    val response = request(path, method, body)
                    if (!response.isSuccessful) response.use { throw HubFailure.from(it) }
                    if (isInfo) {
                        // OkHttpHubConnection.request has already buffered the body. Never consume it or issue a second GET.
                        detail = runCatching {
                            val length = response.body!!.contentLength()
                            if (length in 0L..524288L) response.peekBody(length) else null
                        }.getOrNull()
                    }
                    response
                } catch (failure: HubFailure) {
                    if (isInfo) infoError = failure else if (!legacy) listError = failure
                    throw failure
                }
            },
        )
        var result: SessionLinkLookup? = null
        var thrown: HubFailure? = null
        try {
            return reader.lookupLink(session).also { result = it }
        } catch (failure: HubFailure) {
            thrown = failure
            throw failure
        } finally {
            val local = result
            if (local != null || thrown != null) {
                listError?.let { observer.error(session.key, it, list = true, info, it === thrown, local) }
                infoError?.let { observer.error(session.key, it, list = false, legacy, it === thrown, local) }
                if (info && infoError == null && local != null) observer.detail(session.key, lookup, detail, local)
            }
        }
    }
}
