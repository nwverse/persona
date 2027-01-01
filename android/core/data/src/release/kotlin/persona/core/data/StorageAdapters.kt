package persona.core.data

import java.io.File
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey

/** The constant folds every call site out of the release bytecode, including argument evaluation. */
internal object StorageAdapters {
    const val enabled = false
    fun open(items: ChatItemsCache, scope: HubScope, directory: File) = Unit
    fun close(items: ChatItemsCache) = Unit
    fun bind(items: ChatItemsCache, lists: ListSnapshotStore) = Unit
    fun saved(items: ChatItemsCache, key: SessionKey, snapshot: CachedChat, ordered: List<Item>, rows: List<ItemRow>) = Unit
    fun loaded(items: ChatItemsCache, key: SessionKey, snapshot: CachedChat) = Unit
    fun cleared(items: ChatItemsCache, key: SessionKey) = Unit
    fun write(lists: ListSnapshotStore, key: String, value: String) = Unit
    fun read(lists: ListSnapshotStore, key: String, value: String) = Unit
    fun window(lists: ListSnapshotStore, limit: Int, sessions: List<Session>) = Unit
}
