package persona.core.data

import java.io.File
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.logging.Logger
import kotlinx.coroutines.CompletableDeferred
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.DecodeSequenceMode
import kotlinx.serialization.json.decodeToSequence
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.rustcore.CoreHost
import persona.core.rustcore.RustCore
import persona.core.rustcore.wire.Action
import persona.core.rustcore.wire.ChatEvent
import persona.core.rustcore.wire.ChatPatch
import persona.core.rustcore.wire.ChatSnapshot
import persona.core.rustcore.wire.Config
import persona.core.rustcore.wire.Effect
import persona.core.rustcore.wire.LaunchSnapshot
import persona.core.rustcore.wire.ListOp
import persona.core.rustcore.wire.WireBatch

/** The diagnostic type cannot represent a key, payload, path, exception or native rejection reason. */
internal enum class StorageDifference {
    Window, Order, Content, Cursor, History, HasMore, MissingChat, MissingLaunch,
    Machines, Sessions, Interactions, Timestamp, Busy, Unavailable, Close,
}

internal object ShadowStorageDiagnostics {
    private val worker = Executors.newSingleThreadExecutor { Thread(it, "PersonaStorageShadow").apply { isDaemon = true } }
    private val count = AtomicInteger()
    private val logger = Logger.getLogger("PersonaStorageShadow")
    fun report(rule: StorageDifference) {
        logger.warning("storage field=$rule mismatches=${count.incrementAndGet()}")
    }
    fun enqueue(work: () -> Unit) { worker.execute(work) }
    fun awaitIdle() { worker.submit {}.get(30, TimeUnit.SECONDS) }
}

/** One owner per pairing. Only the FIFO worker touches the files, codecs, native handle and comparison results. */
internal class ShadowStorageAdapter(
    private val scope: HubScope,
    private val directory: File,
    private val sink: (StorageDifference) -> Unit = ShadowStorageDiagnostics::report,
    private val create: (CoreHost) -> RustCore = { RustCore(Config(), it) },
) {
    private val pending = AtomicInteger()
    private val rejected = AtomicBoolean()
    private val dropped = AtomicBoolean()
    private val stopped = CompletableDeferred<Unit>()
    private var closing = false
    private var failed = false
    private var core: RustCore? = null
    private val host = object : CoreHost {
        override fun changed(version: Long) = Unit
        override fun run(effect: Effect) { rejected.set(true) }
    }
    var comparisons = 0
        private set

    private fun report(rule: StorageDifference) {
        try { sink(rule) } catch (_: Throwable) { failed = true }
    }

    @Synchronized private fun submit(control: Boolean = false, compare: (RustCore) -> Unit) {
        if (closing) return
        // Never let a busy disk hold an unbounded number of complete lists. A drop is not a match.
        if (!control && pending.get() >= 8) {
            dropped.set(true)
            return
        }
        pending.incrementAndGet()
        ShadowStorageDiagnostics.enqueue {
            try {
                if (!failed) {
                    val runtime = core ?: create(host).also {
                        core = it
                        it.send(Action.AddScope(scope.path, directory.absolutePath))
                    }
                    compare(runtime)
                }
            } catch (_: Throwable) {
                failed = true
                report(StorageDifference.Unavailable)
                release()
            } finally {
                if (dropped.getAndSet(false)) report(StorageDifference.Busy)
                pending.decrementAndGet()
            }
        }
    }

    private fun RustCore.send(vararg actions: Action) {
        for (action in actions) check(dispatch(action))
        check(flush(5_000) && !rejected.get())
    }

    private fun chat(key: SessionKey): String =
        "${scope.path}|${snapshotHash(key.machineId)}/${snapshotHash(key.sessionId)}"

    fun saved(key: SessionKey, snapshot: CachedChat, ordered: List<Item>, rows: List<ItemRow>) = submit { runtime ->
        // Feed the full committed input, not Room's already-trimmed result. Keep Android's image and refusal policy.
        val json = ordered.joinToString(",", "[", "]") { JsonCodec.encodeToString(it.forItemsCache()) }
        val expected = rows.mapIndexed { i, row -> ListOp.Insert(i.toUInt(), row.id, row.json) }
        writeAndCompare(runtime, key, json, snapshot.history, snapshot.covered, snapshot.hasMore == true, expected,
            rows.size < ordered.size)
    }

    /** The raw path also exercises duplicate-key and whitespace preservation without a Kotlin JSON round trip. */
    internal fun replay(key: SessionKey, json: String, history: String?, covered: Int,
        expected: List<ListOp.Insert>, trimmed: Boolean) = submit {
        writeAndCompare(it, key, json, history, covered, false, expected, trimmed)
    }

    // A delete is an ordering barrier, not an optional comparison. It must follow every earlier accepted write.
    fun cleared(key: SessionKey) = submit(control = true) {
        writeAndCompare(it, key, "[]", null, 0, false, emptyList(), false)
    }

    private fun writeAndCompare(runtime: RustCore, key: SessionKey, json: String, history: String?, covered: Int,
        more: Boolean, expected: List<ListOp.Insert>, trimmed: Boolean) {
        val id = chat(key)
        // A cache save replaces the entire merged window, including on rewind. Never merge into a previous disk tail.
        val batch = WireBatch(json, history, null, covered.toLong(), null, true, more, false)
        runtime.send(Action.OpenChat(id, ChatSnapshot("[]", null, 0L, null, false)),
            Action.Chat(id, ChatEvent.Latest(batch)), Action.CloseChat(id))
        compare(runtime.readChat(id), expected, history, covered, more || trimmed)
    }

    fun loaded(key: SessionKey, snapshot: CachedChat) = submit { runtime ->
        val expected = snapshot.items.mapIndexed { i, item -> ListOp.Insert(i.toUInt(), item.id, JsonCodec.encodeToString(item)) }
        compare(runtime.readChat(chat(key)), expected, snapshot.history, snapshot.covered, snapshot.hasMore)
    }

    private fun RustCore.readChat(id: String): ChatPatch {
        send(Action.OpenChatStored(id))
        val patch = drain(id)
        send(Action.CloseChat(id))
        check(patch.version != 0uL && !patch.verified)
        return patch
    }

    private fun compare(actual: ChatPatch, expected: List<ListOp.Insert>, history: String?, covered: Int, more: Boolean?) {
        comparisons++
        if (expected.isEmpty() && actual.ops.isEmpty() && !actual.loaded_once && actual.covered == 0L) return
        if (!actual.loaded_once) return report(StorageDifference.MissingChat)
        if (actual.covered != covered.toLong()) report(StorageDifference.Cursor)
        if (actual.history != history) report(StorageDifference.History)
        if (actual.has_more != more) report(StorageDifference.HasMore)
        // Room also retains explicitly paged history. Distinguish a different cut from an incorrect retained row.
        if (actual.ops.size != expected.size) report(StorageDifference.Window)
        val overlap = minOf(actual.ops.size, expected.size)
        repeat(overlap) { offset ->
            val i = actual.ops.lastIndex - offset
            val row = actual.ops[i] as? ListOp.Insert
            val wanted = expected[expected.lastIndex - offset]
            if (row == null || row.index != i.toUInt() || row.id != wanted.id) return report(StorageDifference.Order)
            if (row.json != wanted.json) return report(StorageDifference.Content)
        }
    }

    private fun RustCore.restore(): LaunchSnapshot? {
        send(Action.RestoreLaunch(scope.path))
        val patch = drainLaunch(scope.path)
        check(patch.version != 0uL)
        return patch.snapshot
    }

    fun list(key: String, value: String, write: Boolean) {
        if (key != "machines" && key != "sessions" && key != "interactions") return
        submit { runtime ->
            val previous = runtime.restore()
            val base = previous ?: LaunchSnapshot("[]", "[]", "[]", null, null, null, null, null, 0)
            val expected = when (key) {
                "machines" -> base.copy(machines_json = value)
                "sessions" -> base.copy(sessions_json = value)
                else -> base.copy(interactions_json = value)
            }
            if (!write) compare(previous, expected)
            else {
                // Force the comparison file only. Room and the list store never wait for this round trip.
                val now = System.currentTimeMillis() / 1_000
                runtime.send(Action.Tick(now), Action.SaveLaunch(scope.path, expected), Action.FlushStorage)
                compare(runtime.restore(), expected.copy(saved_at_unix = now))
            }
        }
    }

    @OptIn(ExperimentalSerializationApi::class)
    fun window(limit: Int, expected: List<Session>) = submit { runtime ->
        val raw = runtime.restore()?.sessions_json
        val actual = raw?.byteInputStream()?.use { input ->
            JsonCodec.decodeToSequence<Session>(input, DecodeSequenceMode.ARRAY_WRAPPED).take(limit).toList()
        }
        comparisons++
        if (actual == null) report(StorageDifference.MissingLaunch)
        else if (actual != expected) report(StorageDifference.Sessions)
    }

    private fun compare(actual: LaunchSnapshot?, expected: LaunchSnapshot) {
        comparisons++
        if (actual == null) return report(StorageDifference.MissingLaunch)
        if (actual.machines_json != expected.machines_json) report(StorageDifference.Machines)
        if (actual.sessions_json != expected.sessions_json) report(StorageDifference.Sessions)
        if (actual.interactions_json != expected.interactions_json) report(StorageDifference.Interactions)
        if (actual.saved_at_unix != expected.saved_at_unix) report(StorageDifference.Timestamp)
    }

    /** Stop intake synchronously. The scope owner joins this barrier before it can erase the pairing directory. */
    @Synchronized fun close(): CompletableDeferred<Unit> {
        if (!closing) {
            closing = true
            ShadowStorageDiagnostics.enqueue {
                try { release() } finally { stopped.complete(Unit) }
            }
        }
        return stopped
    }

    private fun release() {
        val runtime = core ?: return
        core = null
        try {
            runtime.use { it.send(Action.RemoveScope(scope.path)) }
        } catch (_: Throwable) {
            report(StorageDifference.Close)
        }
    }
}
