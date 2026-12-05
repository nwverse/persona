package persona.platform.notify

import android.app.NotificationChannel
import android.app.NotificationChannelGroup
import android.app.NotificationManager
import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.collectLatest
import persona.core.contracts.generated.ExtensionAlertCategory
import persona.core.contracts.generated.ExtensionAlertCategories
import persona.core.contracts.generated.ExtensionAlertPriority

/**
 * Per-extension notification channels (#13402, design section 9). Each declared alert category posts on its own
 * channel `ext.<extension>.<category>`, inside the extension's group `ext.<extension>`, so the owner can tune
 * that kind of alert in Android's notification settings (the mute itself is the server-side contribution switch).
 *
 * The channel names and importance come from the hub's category list (`GET /api/v1/extensions/-/notification-categories`):
 * P2 is [NotificationManager.IMPORTANCE_LOW], P0/P1 and unknown priorities stay [NotificationManager.IMPORTANCE_HIGH],
 * matching the shared alert channel. A channel an alert names before the first successful sync is created lazily
 * with an id-derived temporary name and HIGH importance; the next sync renames it and applies the priority.
 *
 * Reconciliation deletes only channel ids with the `ext.` prefix that the successful list no longer names; a null
 * list (the call failed or an older hub answered 404) is a complete no-op, so a failed fetch can never remove channels.
 */
object ExtensionNotificationChannels {
    /** Hub hello feature that advertises the category list and hub-side category enforcement (#13402). */
    const val FEATURE = "extension_notify_categories"

    /** Prefix of both the per-category channel ids (`ext.<extension>.<category>`) and the group ids (`ext.<extension>`). */
    const val ID_PREFIX = "ext."

    /** Temporary lazy-created channel name: the wire ids are the only name available before the list loads. */
    private const val TEMP_NAME_SEPARATOR = " · "

    /** Wire id segments are the extension/category slugs; anything else keeps the shared alert channel. */
    private val SAFE_SEGMENT = Regex("[A-Za-z0-9_-]{1,64}")

    fun channelId(extension: String, category: String): String = "$ID_PREFIX$extension.$category"

    fun groupId(extension: String): String = "$ID_PREFIX$extension"

    fun isSafeSegment(value: String): Boolean = SAFE_SEGMENT.matches(value)

    /** P2 is the lower-importance category; every other priority (including a newer unknown one) keeps HIGH. */
    fun importance(priority: ExtensionAlertPriority): Int =
        if (priority == ExtensionAlertPriority.P2) NotificationManager.IMPORTANCE_LOW
        else NotificationManager.IMPORTANCE_HIGH

    /** One desired channel in the reconciliation plan. [exists] says the id was already on the device. */
    data class ChannelSpec(
        val id: String,
        val name: String,
        val importance: Int,
        val groupId: String,
        val groupName: String,
        val exists: Boolean,
    )

    /** One extension group to ensure. */
    data class GroupSpec(val id: String, val name: String)

    /**
     * The pure reconciliation result.
     *
     * @param create desired channels absent from [existing]; created with the server name and importance.
     * @param rename desired channels already present; re-applying the channel with the same id renames a lazy
     *  temporary name to the server title and refreshes the importance metadata.
     * @param groups extension groups to create or update.
     * @param delete `ext.*` channel ids no longer in the successful list; the built-in channels never match the prefix.
     */
    data class Plan(
        val create: List<ChannelSpec>,
        val rename: List<ChannelSpec>,
        val groups: List<GroupSpec>,
        val delete: List<String>,
    ) {
        /** Every desired channel, create-first order for the thin [sync] applier. */
        val upsert: List<ChannelSpec> get() = create + rename
    }

    /**
     * Pure channel reconciliation. [categories] is null when the list could not be fetched: the plan is empty and
     * deletes nothing. A non-null empty list is a successful empty answer, so every `ext.*` channel is deleted.
     */
    fun plan(existing: List<String>, categories: List<ExtensionAlertCategory>?): Plan {
        if (categories == null) return Plan(emptyList(), emptyList(), emptyList(), emptyList())
        val existingIds = existing.toHashSet()
        val specs = categories.map { category ->
            val extension = category.extension.raw
            val categoryId = category.id.raw
            ChannelSpec(
                id = channelId(extension, categoryId),
                name = category.title.ifBlank { categoryId },
                importance = importance(category.priority),
                groupId = groupId(extension),
                groupName = category.extensionName.ifBlank { extension },
                exists = channelId(extension, categoryId) in existingIds,
            )
        }
        val desiredIds = specs.mapTo(HashSet()) { it.id }
        return Plan(
            create = specs.filter { !it.exists },
            rename = specs.filter { it.exists },
            groups = specs.groupBy { it.groupId }.map { (id, rows) -> GroupSpec(id, rows.first().groupName) },
            delete = existing.filter { it.startsWith(ID_PREFIX) && it !in desiredIds },
        )
    }

    /**
     * Merges every connected hub's last-good category lists into the union the device channels must match. Channel
     * ids are global (`ext.<extension>.<category>`, not hub-namespaced), so two hubs declaring the same
     * extension/category share one channel; the first snapshot's row wins for the display name and importance.
     * The id set is what [plan] reconciles deletions against, so a category-empty Hub A cannot drop Hub B's ids.
     */
    fun unionCategories(snapshots: Iterable<List<ExtensionAlertCategory>>): List<ExtensionAlertCategory> {
        val seen = HashSet<String>()
        val union = ArrayList<ExtensionAlertCategory>()
        snapshots.forEach { categories ->
            categories.forEach { category ->
                if (seen.add(channelId(category.extension.raw, category.id.raw))) union.add(category)
            }
        }
        return union
    }

    /**
     * Applies a successful category list to the system NotificationManager: ensure groups, create/rename channels,
     * then delete channels the list no longer names. Callers pass only a non-null answer; [sync] itself also treats
     * null as a no-op so the deletion safety rule lives in one place.
     */
    fun sync(context: Context, categories: List<ExtensionAlertCategory>?) {
        if (categories == null) return
        val manager = context.getSystemService(NotificationManager::class.java) ?: return
        val plan = plan(manager.notificationChannels.map { it.id }, categories)
        plan.groups.forEach { group ->
            manager.createNotificationChannelGroup(NotificationChannelGroup(group.id, group.name))
        }
        plan.upsert.forEach { spec ->
            manager.createNotificationChannel(
                NotificationChannel(spec.id, spec.name, spec.importance).apply {
                    group = spec.groupId
                },
            )
        }
        plan.delete.forEach { id -> manager.deleteNotificationChannel(id) }
    }

    /**
     * Lazily ensures the channel for an alert that arrived before the connect sync (or when the list call failed).
     * A missing channel is created HIGH with the temporary name `<extension> · <category>` and placed in the
     * extension group; the next successful [sync] renames it and applies the category importance. Returns the
     * channel id the notification builder must use.
     */
    fun ensure(context: Context, extension: String, category: String): String {
        val id = channelId(extension, category)
        val manager = context.getSystemService(NotificationManager::class.java)
        if (manager != null && manager.getNotificationChannel(id) == null) {
            val group = groupId(extension)
            manager.createNotificationChannelGroup(NotificationChannelGroup(group, extension))
            manager.createNotificationChannel(
                NotificationChannel(id, "$extension$TEMP_NAME_SEPARATOR$category", NotificationManager.IMPORTANCE_HIGH).apply {
                    this.group = group
                },
            )
        }
        return id
    }
}

/**
 * One live hub group's identity and hello state for channel reconciliation (#13402, multiple hubs).
 *
 * The app emits one key per open group, not only the selected one: `ConnectionRuntime.events` merges every
 * group's alerts and `Notifier` posts them on that hub's `ext.*` channels, so reconciling only the selected
 * hub would let a category-empty selected Hub A delete Hub B's channels while B stays connected and alerts.
 *
 * @param connectionId stable group id (`GroupRuntime.id`).
 * @param socketGeneration the identity-checked socket generation (`SocketHello.generation`); `0` before a hello.
 * @param features that generation's hello feature set; empty while the socket has no hello.
 * @param helloKnown false before the first hello and while a replacement socket opens. Such a connection is
 *  still live and blocks a globally authoritative reconciliation until its hello arrives.
 */
data class ExtensionChannelConnection(
    val connectionId: String,
    val socketGeneration: Long,
    val features: Set<String>,
    val helloKnown: Boolean = true,
) {
    /** The hub advertises the category list route and hub-side category enforcement. */
    val supportsCategories: Boolean
        get() = helloKnown && ExtensionNotificationChannels.FEATURE in features
}

/**
 * Production seam for the multi-hub channel reconciliation. The notify module cannot see the app's
 * `ConnectionRuntime`, so the Hilt binding lives in the app's DI module (`MachineManagementModule`):
 * [connections] is the full live group-key set and [fetchCategories] reads one group's list on that group's
 * own HTTP connection.
 */
interface ExtensionChannelSyncSource {
    /** Full current set of live group keys; emits on group add/remove and on any group's hello generation change. */
    val connections: Flow<List<ExtensionChannelConnection>>

    /** The category list of one group's own hub; null on 404, transport failure or a malformed body. */
    suspend fun fetchCategories(key: ExtensionChannelConnection): ExtensionAlertCategories?
}

/**
 * Per-connection last-good snapshots and the global authority gate for union reconciliation. The collector is
 * the only caller and drives the tracker from one coroutine; the state machine is extracted so the deletion
 * safety rules are unit-tested without Android or coroutines.
 *
 * Safety rules (the multi-hub blocking finding on #23066):
 *  - Every live feature-advertising connection must settle its CURRENT hello generation before a union is
 *    applied: a successful fetch for that generation, or a failed fetch after which a retained earlier snapshot
 *    exists. A fetch still in flight (or never attempted for the current key) keeps the set non-authoritative.
 *  - A failed/null fetch keeps the connection's previous successful list in the union; it never clears it.
 *  - A connection that has never succeeded blocks the first reconciliation, so a fast empty answer from Hub A
 *    cannot delete Hub B's channels before Hub B's list is known.
 *  - A group removed from the live key set leaves the union; its channels become deletable once the remaining
 *    live set is authoritative. A momentary hello-less reconnect keeps the group in the key set as
 *    [ExtensionChannelConnection.helloKnown] `false`, so it cannot silently drop its snapshot.
 */
internal class ExtensionChannelUnionTracker {
    private class Connection(
        var key: ExtensionChannelConnection,
        var lastGood: List<ExtensionAlertCategory>? = null,
        var currentGenerationSucceeded: Boolean = false,
        var currentGenerationFailed: Boolean = false,
    )

    private val connections = LinkedHashMap<String, Connection>()

    /**
     * Replaces the live key set and returns the keys whose current generation still needs a fetch. A generation or
     * feature change resets the per-generation settlement flags; a result for a superseded key is fenced in
     * [recordResult].
     */
    fun updateKeys(keys: List<ExtensionChannelConnection>): List<ExtensionChannelConnection> {
        val liveIds = keys.mapTo(HashSet(keys.size)) { it.connectionId }
        connections.keys.retainAll(liveIds)
        val toFetch = ArrayList<ExtensionChannelConnection>()
        keys.forEach { key ->
            val conn = connections[key.connectionId] ?: Connection(key).also { connections[key.connectionId] = it }
            val generationChanged = conn.key != key
            conn.key = key
            if (generationChanged) {
                conn.currentGenerationSucceeded = false
                conn.currentGenerationFailed = false
            }
            if (key.supportsCategories && !conn.currentGenerationSucceeded && !conn.currentGenerationFailed) {
                toFetch.add(key)
            }
        }
        return toFetch
    }

    /**
     * Records one fetch outcome. Returns the union categories to apply when the whole live set is authoritative,
     * otherwise null (no reconciliation, hence no deletion). A result for a key superseded by a newer emission is
     * ignored without touching the retained snapshot.
     */
    fun recordResult(key: ExtensionChannelConnection, categories: List<ExtensionAlertCategory>?): List<ExtensionAlertCategory>? {
        val conn = connections[key.connectionId] ?: return null
        if (conn.key != key) return null
        if (categories != null) {
            conn.lastGood = categories
            conn.currentGenerationSucceeded = true
            conn.currentGenerationFailed = false
        } else {
            // Retain conn.lastGood (possibly null on this connection's first contact).
            conn.currentGenerationSucceeded = false
            conn.currentGenerationFailed = true
        }
        return unionIfAuthoritative()
    }

    /** The union of every retained last-good snapshot, deduplicated by channel id. */
    fun union(): List<ExtensionAlertCategory> =
        ExtensionNotificationChannels.unionCategories(connections.values.mapNotNull { it.lastGood })

    /** The union when every live connection is globally authoritative; null while any connection is unsettled. */
    fun unionIfAuthoritative(): List<ExtensionAlertCategory>? = if (isAuthoritative()) union() else null

    fun isAuthoritative(): Boolean = connections.values.all { conn ->
        val key = conn.key
        when {
            !key.helloKnown -> false
            !key.supportsCategories -> true
            conn.currentGenerationSucceeded -> true
            // A failed refetch keeps the last successful snapshot, so the union stays complete and safe.
            conn.currentGenerationFailed && conn.lastGood != null -> true
            else -> false
        }
    }
}

/**
 * Drives per-extension channel reconciliation across EVERY connected hub group (#13402 multi-hub fix).
 *
 * Each emission of [connections] is the full live group-key set. The tracker decides which current generations
 * need a fetch; each is fetched through [fetchCategories] (production: that group's own
 * `HttpExtensionManagement.notificationCategories()`), failures are contained per key and keep the retained
 * snapshot, and once the whole live set is authoritative the union is applied through [applyUnion] (production:
 * [ExtensionNotificationChannels.sync], whose `plan` deletes only `ext.*` ids absent from the union).
 *
 * `collectLatest` cancels a sweep superseded by a newer key set; the tracker fences late results by key equality.
 * Fetch/apply failures are contained because the resident service's other collectors must keep running;
 * cancellation is rethrown.
 */
internal suspend fun collectExtensionChannelUnions(
    connections: Flow<List<ExtensionChannelConnection>>,
    fetchCategories: suspend (ExtensionChannelConnection) -> ExtensionAlertCategories?,
    applyUnion: suspend (List<ExtensionAlertCategory>) -> Unit,
) {
    val tracker = ExtensionChannelUnionTracker()
    connections.collectLatest { keys ->
        val toFetch = tracker.updateKeys(keys)
        for (key in toFetch) {
            val answer = try {
                fetchCategories(key)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                null
            }
            tracker.recordResult(key, answer?.categories)
        }
        val union = tracker.unionIfAuthoritative() ?: return@collectLatest
        try {
            applyUnion(union)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            // The next key/generation emission retries the reconciliation; lazy ensure() keeps arriving alerts posted.
        }
    }
}
