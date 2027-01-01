package persona.core.contracts.api

import java.util.Locale
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import persona.core.contracts.generated.ExtensionID
import persona.core.contracts.generated.ExtensionMessagingChatOpened
import persona.core.contracts.generated.ExtensionPeopleLookupContributionID

/** Hub capability advertising `/api/v1/people-lookup/...` endpoints and `people_lookup_changed` broadcasts. */
const val PeopleLookupFeature = "people_lookup"

/** Provider-scoped stable person identifier (`PeopleLookupPersonID` in `people_lookup.schema.json`). */
@Serializable
@JvmInline
value class PeopleLookupPersonID(val raw: String) {
    override fun toString(): String = raw
}

/** Target messaging user identifier carried by an `open_chat` card action (`PeopleLookupUserID`). */
@Serializable
@JvmInline
value class PeopleLookupUserID(val raw: String) {
    override fun toString(): String = raw
}

/** Messaging source identifier (e.g. `"lark"`, `"larkx"`, `"collab"`). */
@Serializable
@JvmInline
value class MessagingSourceID(val raw: String) {
    override fun toString(): String = raw
}

/**
 * Validated, lowercase `people_lookup` source prefix (`^[a-z0-9][a-z0-9_-]{0,31}$`, matching
 * `schema/extension/manifest.schema.json` `contributes.people_lookup[].prefixes`).
 * Single canonical Core type shared across contracts, data, domain, and UI boundaries.
 */
@Serializable
@JvmInline
value class PeopleLookupPrefix private constructor(val raw: String) {
    override fun toString(): String = raw

    companion object {
        private val VALID_RE = Regex("^[a-z0-9][a-z0-9_-]{0,31}$")

        /** Parses and canonicalizes [raw] into a [PeopleLookupPrefix], or returns null if invalid. */
        fun parseOrNull(raw: String): PeopleLookupPrefix? {
            val normalized = raw.trim().lowercase(Locale.ROOT)
            if (normalized.isEmpty() || !VALID_RE.matches(normalized)) return null
            return PeopleLookupPrefix(normalized)
        }

        /** Parses and canonicalizes [raw], throwing [IllegalArgumentException] when invalid. */
        fun parse(raw: String): PeopleLookupPrefix =
            requireNotNull(parseOrNull(raw)) { "Invalid people_lookup prefix: '$raw'" }
    }
}

/**
 * Closed set of safe profile-card actions (`PeopleLookupActionKind` in `people_lookup.schema.json`).
 * Any future value from a newer hub decodes to [Unknown] with its raw wire string preserved.
 */
@Serializable(with = PeopleLookupActionKindSerializer::class)
sealed interface PeopleLookupActionKind {
    val raw: String

    data object OpenUrl : PeopleLookupActionKind { override val raw: String = "open_url" }
    data object CopyId : PeopleLookupActionKind { override val raw: String = "copy_id" }
    data object OpenChat : PeopleLookupActionKind { override val raw: String = "open_chat" }

    /** A value this app does not know, preserved verbatim for forward compatibility. */
    data class Unknown(override val raw: String) : PeopleLookupActionKind

    companion object {
        val ALL: List<PeopleLookupActionKind> = listOf(OpenUrl, CopyId, OpenChat)

        fun of(raw: String): PeopleLookupActionKind = when (raw) {
            "open_url" -> OpenUrl
            "copy_id" -> CopyId
            "open_chat" -> OpenChat
            else -> Unknown(raw)
        }
    }
}

object PeopleLookupActionKindSerializer : KSerializer<PeopleLookupActionKind> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.PeopleLookupActionKind", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): PeopleLookupActionKind =
        PeopleLookupActionKind.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: PeopleLookupActionKind) {
        encoder.encodeString(value.raw)
    }
}

@Serializable
data class PeopleLookupProviderState(
    val extension: ExtensionID = ExtensionID(""),
    val contribution: ExtensionPeopleLookupContributionID = ExtensionPeopleLookupContributionID(""),
    val name: String = "",
    val prefixes: List<String> = emptyList(),
)

@Serializable
data class PeopleLookupState(
    val available: Boolean = false,
    @SerialName("supports_sourceless_uri") val supportsSourcelessUri: Boolean = false,
    val providers: List<PeopleLookupProviderState> = emptyList(),
) {
    /** Canonical set of valid provider-declared shorthand prefixes when lookup is available. */
    fun declaredPrefixes(): Set<PeopleLookupPrefix> {
        if (!available || providers.isEmpty()) return emptySet()
        val out = LinkedHashSet<PeopleLookupPrefix>()
        for (provider in providers) {
            for (raw in provider.prefixes) {
                PeopleLookupPrefix.parseOrNull(raw)?.let(out::add)
            }
        }
        return out
    }
}

@Serializable
data class PeopleLookupField(
    val label: String = "",
    val value: String = "",
)

@Serializable
data class PeopleLookupAction(
    val kind: PeopleLookupActionKind = PeopleLookupActionKind.Unknown(""),
    val label: String = "",
    val url: String? = null,
    val value: String? = null,
    @SerialName("messaging_source") val messagingSource: MessagingSourceID? = null,
    @SerialName("user_id") val userId: PeopleLookupUserID? = null,
)

@Serializable
data class ResolvedPerson(
    val query: String = "",
    val extension: ExtensionID = ExtensionID(""),
    val contribution: ExtensionPeopleLookupContributionID = ExtensionPeopleLookupContributionID(""),
    val id: PeopleLookupPersonID = PeopleLookupPersonID(""),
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
    val extension: ExtensionID? = null,
    val contribution: ExtensionPeopleLookupContributionID? = null,
    val id: PeopleLookupPersonID? = null,
    val name: String? = null,
    val handle: String? = null,
    val subtitle: String? = null,
    @SerialName("avatar_url") val avatarUrl: String? = null,
    val url: String? = null,
    @SerialName("source_label") val sourceLabel: String? = null,
    @SerialName("card_fields") val cardFields: List<PeopleLookupField> = emptyList(),
    val actions: List<PeopleLookupAction> = emptyList(),
)

/** Hub HTTP transport for `/api/v1/people-lookup/...`, authenticated `/api/v1/avatars/...` reads, and `open_chat`. */
interface PeopleLookupApi {
    /** `GET /api/v1/people-lookup/state`. */
    suspend fun state(): PeopleLookupState

    /** `POST /api/v1/people-lookup/resolve` with at most 30 queries per request. */
    suspend fun resolve(queries: List<String>, source: String? = null): List<ResolvedPerson>

    /** `POST /api/v1/people-lookup/card` for on-demand localized profile details. */
    suspend fun card(
        extension: ExtensionID,
        contribution: ExtensionPeopleLookupContributionID,
        id: PeopleLookupPersonID,
    ): PeopleLookupCard

    /** Authenticated `GET` of a hub-relative `/api/v1/avatars/...` image path. */
    suspend fun avatar(path: String): ByteArray

    /** `POST /api/v1/messaging/{source}/users/{id}/chat` returning the schema-generated [ExtensionMessagingChatOpened]. */
    suspend fun openChat(messagingSource: MessagingSourceID, userId: PeopleLookupUserID): ExtensionMessagingChatOpened
}

/**
 * Pairing-scoped people-lookup store: checks the `people_lookup` hub capability, debounces & batches
 * resolution queries (<= 30), keeps positive (5m) and short negative (60s) TTL caches without negative-caching
 * transient failures, and clears caches on `people_lookup_changed`, non-resumed reconnects, or scope reset.
 */
interface PeopleLookupStore {
    /** Scope key for image caching (distinct across pairings/hubs). */
    val scopeKey: String

    /** Monotonic revision incremented whenever cached resolution entries or provider prefixes change. */
    val revision: StateFlow<Long>

    /** Canonical provider-declared shorthand prefixes currently known from `/api/v1/people-lookup/state`. */
    fun prefixes(): Set<PeopleLookupPrefix> = emptySet()

    /** Triggers an on-demand `/api/v1/people-lookup/state` probe when the hub advertises `people_lookup`. */
    fun prefetchState() = Unit

    /** Enqueues [queries] for debounced batch resolution when the hub advertises `people_lookup`. */
    fun ask(queries: Collection<String>)

    /** Returns the currently cached [ResolvedPerson] for [query], or null when unknown / unmatched. */
    fun resolved(query: String): ResolvedPerson?

    /** Fetches the full localized profile card for [person] via `POST /api/v1/people-lookup/card`. */
    suspend fun fetchCard(person: ResolvedPerson): PeopleLookupCard

    /** Fetches authenticated avatar bytes for a hub-relative `/api/v1/avatars/...` path. */
    suspend fun loadAvatar(path: String): ByteArray

    /** Opens a direct chat via `POST /api/v1/messaging/{source}/users/{id}/chat`. */
    suspend fun openChat(messagingSource: MessagingSourceID, userId: PeopleLookupUserID): ExtensionMessagingChatOpened

    /** Clears all cached positive, negative, and provider-state entries and notifies subscribers. */
    fun reset()
}
