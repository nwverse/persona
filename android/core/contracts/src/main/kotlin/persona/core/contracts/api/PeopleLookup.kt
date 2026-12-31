package persona.core.contracts.api

import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/** Hub capability advertising `/api/v1/people-lookup/...` endpoints and `people_lookup_changed` broadcasts. */
const val PeopleLookupFeature = "people_lookup"

@Serializable
data class PeopleLookupProviderState(
    val extension: String = "",
    val contribution: String = "",
    val name: String = "",
    val prefixes: List<String> = emptyList(),
)

@Serializable
data class PeopleLookupState(
    val available: Boolean = false,
    val providers: List<PeopleLookupProviderState> = emptyList(),
)

@Serializable
data class PeopleLookupField(
    val label: String = "",
    val value: String = "",
)

@Serializable
data class PeopleLookupAction(
    val kind: String = "",
    val label: String = "",
    val url: String? = null,
    val value: String? = null,
    @SerialName("messaging_source") val messagingSource: String? = null,
    @SerialName("user_id") val userId: String? = null,
) {
    companion object {
        const val KIND_OPEN_URL = "open_url"
        const val KIND_COPY_ID = "copy_id"
        const val KIND_OPEN_CHAT = "open_chat"
    }
}

@Serializable
data class ResolvedPerson(
    val query: String = "",
    val extension: String = "",
    val contribution: String = "",
    val id: String = "",
    val name: String = "",
    val handle: String? = null,
    val subtitle: String? = null,
    @SerialName("avatar_url") val avatarUrl: String? = null,
    val url: String? = null,
    @SerialName("source_label") val sourceLabel: String = "",
    @SerialName("card_fields") val cardFields: List<PeopleLookupField> = emptyList(),
    val actions: List<PeopleLookupAction> = emptyList(),
    @SerialName("has_card") val hasCard: Boolean = false,
)

@Serializable
data class PeopleLookupResolveResponse(
    val matches: List<ResolvedPerson> = emptyList(),
)

@Serializable
data class PeopleLookupCard(
    val found: Boolean = false,
    val extension: String? = null,
    val contribution: String? = null,
    val id: String? = null,
    val name: String? = null,
    val handle: String? = null,
    val subtitle: String? = null,
    @SerialName("avatar_url") val avatarUrl: String? = null,
    val url: String? = null,
    @SerialName("source_label") val sourceLabel: String? = null,
    @SerialName("card_fields") val cardFields: List<PeopleLookupField> = emptyList(),
    val actions: List<PeopleLookupAction> = emptyList(),
)

@Serializable
data class MessagingChatOpened(
    @SerialName("conversation_id") val conversationId: String = "",
)

/** Hub HTTP transport for `/api/v1/people-lookup/...`, authenticated `/api/v1/avatars/...` reads, and `open_chat`. */
interface PeopleLookupApi {
    /** `GET /api/v1/people-lookup/state`. */
    suspend fun state(): PeopleLookupState

    /** `POST /api/v1/people-lookup/resolve` with at most 30 queries per request. */
    suspend fun resolve(queries: List<String>, source: String? = null): List<ResolvedPerson>

    /** `POST /api/v1/people-lookup/card` for on-demand localized profile details. */
    suspend fun card(extension: String, contribution: String, id: String): PeopleLookupCard

    /** Authenticated `GET` of a hub-relative `/api/v1/avatars/...` image path. */
    suspend fun avatar(path: String): ByteArray

    /** `POST /api/v1/messaging/{source}/users/{id}/chat` returning the opened conversation ID. */
    suspend fun openChat(messagingSource: String, userId: String): MessagingChatOpened
}

/**
 * Pairing-scoped people-lookup store: checks the `people_lookup` hub capability, debounces & batches
 * resolution queries (<= 30), keeps positive (5m) and short negative (60s) TTL caches without negative-caching
 * transient failures, and clears caches on `people_lookup_changed`, non-resumed reconnects, or scope reset.
 */
interface PeopleLookupStore {
    /** Scope key for image caching (distinct across pairings/hubs). */
    val scopeKey: String

    /** Monotonic revision incremented whenever cached resolution entries change or are invalidated. */
    val revision: StateFlow<Long>

    /** Enqueues [queries] for debounced batch resolution when the hub advertises `people_lookup`. */
    fun ask(queries: Collection<String>)

    /** Returns the currently cached [ResolvedPerson] for [query], or null when unknown / unmatched. */
    fun resolved(query: String): ResolvedPerson?

    /** Fetches the full localized profile card for [person] via `POST /api/v1/people-lookup/card`. */
    suspend fun fetchCard(person: ResolvedPerson): PeopleLookupCard

    /** Fetches authenticated avatar bytes for a hub-relative `/api/v1/avatars/...` path. */
    suspend fun loadAvatar(path: String): ByteArray

    /** Opens a direct chat via `POST /api/v1/messaging/{source}/users/{id}/chat`. */
    suspend fun openChat(messagingSource: String, userId: String): MessagingChatOpened

    /** Clears all cached positive, negative, and provider-state entries and notifies subscribers. */
    fun reset()
}
