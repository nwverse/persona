package persona.platform.notify

import android.app.NotificationChannel
import android.app.NotificationChannelGroup
import android.app.NotificationManager
import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.StateFlow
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
 * One selected-connection hello generation that should drive the channel reconciliation (#13402).
 *
 * @param connectionId stable identity of the selected connection (the selected hub/group in a multi-hub facade);
 *  changes when the owner switches between already-online hubs.
 * @param socketGeneration the identity-checked socket generation ([persona.core.contracts.api.SocketHello.generation])
 *  within that connection; a replacement socket after a drop increments it even while the public connection state
 *  stays Online through the reconnect grace.
 * @param features the feature set of that generation's hello, captured so a generation is gated on its own hello.
 */
internal data class ExtensionChannelSyncKey(
    val connectionId: String,
    val socketGeneration: Long,
    val features: Set<String>,
)

/**
 * Drives the per-extension channel reconciliation once per distinct selected-connection hello generation.
 *
 * The trigger is the identity-checked generation, not an edge on `ConnectionState.Online`: `OkHttpHubConnection`
 * keeps its public state Online during the 8/30-second reconnect grace and republishes Online to a StateFlow that
 * already holds Online (no edge), and switching between two already-online selected hubs likewise leaves the state
 * unchanged. Each non-null key whose hello advertises [ExtensionNotificationChannels.FEATURE] fetches the category
 * list and applies it through [applyCategories] (production: [ExtensionNotificationChannels.sync]).
 *
 * A response is fenced against the latest generation: if a newer key superseded this one while the list was in
 * flight, the stale answer is discarded before applying, so an old list can never reconcile (and delete channels
 * against) the new selected generation. A null answer (older hub, 404 or failure) skips the sync, so no channel is
 * deleted without a successful list. Fetch/apply failures are contained because the resident service's other
 * collectors must keep running; cancellation is rethrown.
 */
internal suspend fun collectExtensionChannelSyncs(
    generations: StateFlow<ExtensionChannelSyncKey?>,
    fetchCategories: suspend (ExtensionChannelSyncKey) -> ExtensionAlertCategories?,
    applyCategories: suspend (ExtensionChannelSyncKey, List<ExtensionAlertCategory>) -> Unit,
) {
    generations.collectLatest { key ->
        if (key == null || ExtensionNotificationChannels.FEATURE !in key.features) return@collectLatest
        val answer = try {
            fetchCategories(key)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            null
        }
        val categories = answer?.categories ?: return@collectLatest
        // Fence: a newer selected generation may have replaced this one while the fetch was in flight.
        if (generations.value != key) return@collectLatest
        try {
            applyCategories(key, categories)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            // The next connection/generation retries the reconciliation; lazy ensure() keeps arriving alerts posted.
        }
    }
}
