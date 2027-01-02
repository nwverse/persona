package persona.core.data

import java.io.File
import java.util.WeakHashMap
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.withContext
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey

/** Only the pairing owner registers its caches. Other list stores, including private preferences, are never mirrored. */
internal object StorageAdapters {
    @Volatile internal var enabled = BuildConfig.COMPARE_STORAGE
    private val observers = WeakHashMap<Any, ShadowStorageAdapter>()

    @Synchronized fun open(items: ChatItemsCache, scope: HubScope, directory: File) {
        observers[items] = ShadowStorageAdapter(scope, File(directory, "persona-core"))
    }

    @Synchronized fun bind(items: ChatItemsCache, lists: ListSnapshotStore) {
        observers[items]?.let { observers[lists] = it }
    }

    @Synchronized internal fun observer(cache: Any) = observers[cache]

    fun saved(items: ChatItemsCache, key: SessionKey, snapshot: CachedChat, ordered: List<Item>, rows: List<ItemRow>) {
        observer(items)?.saved(key, snapshot, ordered, rows)
    }
    fun loaded(items: ChatItemsCache, key: SessionKey, snapshot: CachedChat) { observer(items)?.loaded(key, snapshot) }
    fun cleared(items: ChatItemsCache, key: SessionKey) { observer(items)?.cleared(key) }
    fun write(lists: ListSnapshotStore, key: String, value: String) { observer(lists)?.list(key, value, true) }
    fun read(lists: ListSnapshotStore, key: String, value: String) { observer(lists)?.list(key, value, false) }
    fun window(lists: ListSnapshotStore, limit: Int, sessions: List<Session>) { observer(lists)?.window(limit, sessions) }

    suspend fun close(items: ChatItemsCache) {
        val stopped = synchronized(this) {
            val adapter = observers.remove(items) ?: return
            observers.values.removeAll { it === adapter }
            adapter.close()
        }
        withContext(NonCancellable) { stopped.await() }
    }
}
