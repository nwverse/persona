package persona.core.data

import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import persona.core.contracts.api.ConnectionState
import persona.core.hub.ConnectionDecision
import persona.core.hub.ConnectionObserver
import persona.core.rustcore.CoreHost
import persona.core.rustcore.RustCore
import persona.core.rustcore.wire.Config
import persona.core.rustcore.wire.Effect
import persona.core.rustcore.wire.SyncCommand
import persona.core.rustcore.wire.SyncConfig
import persona.core.rustcore.wire.SyncCursor
import persona.core.rustcore.wire.SyncEffect
import persona.core.rustcore.wire.SyncFrameKind
import persona.core.rustcore.wire.SyncFrameMeta
import persona.core.rustcore.wire.SyncInput
import persona.core.rustcore.wire.SyncPhase
import persona.core.rustcore.wire.SyncReply
import persona.core.rustcore.wire.SyncSocket
import persona.core.rustcore.wire.SyncTimerKind

/** Only closed enums leave the comparison worker. Never stringify a decision, native result or failure. */
data class SyncMismatch(val rule: Rule, val input: Input) {
    enum class Input { Dial, Hello, Frame, Synced, Probe, Closing, Failure, Path, Visibility, Wake, Deadline, Stop, Worker }
    enum class Rule {
        Phase, Cursor, Resume, Refetch, ClientHello, Stalled, RetryDelay, RetryAfter, RetryStopped, Grace,
        EarlyDial, OpenSocket, CloseSocket, RetainedSocket, WakePolicy, BeforeDial, StaleSocket, ClockOrder,
        InvalidCode, Overflow, NativeFailure, CloseFailure,
    }

    override fun toString(): String = "domain=sync rule=$rule input=$input"
}

/** One bounded FIFO and one lazy Rust runtime per connection. No result can reach OkHttp. */
class ShadowSyncDriverAdapter(
    private val sink: (SyncMismatch) -> Unit,
    private val progress: (Int, Int) -> Unit = { _, _ -> },
    private val create: () -> RustCore = { RustCore(Config(), NoChat) },
    private val capacity: Int = 128,
) : ConnectionObserver {
    private object NoChat : CoreHost {
        override fun changed(version: Long) = Unit
        override fun run(effect: Effect) = Unit
    }

    // Reserve one extra slot exclusively for teardown, even if a native call is blocked during overflow.
    private val worker = ThreadPoolExecutor(1, 1, 0L, TimeUnit.MILLISECONDS, ArrayBlockingQueue(capacity + 1)) {
        Thread(it, "PersonaCoreShadow").apply { isDaemon = true }
    }
    private var accepting = true
    private var core: RustCore? = null
    private var replay: SyncReplay? = null
    private var compared = 0
    private var mismatches = 0

    @Synchronized override fun observe(now: Long, state: ConnectionState, decision: ConnectionDecision) {
        if (!accepting) return
        // Dropping even one input invalidates later comparisons. Drain the accepted prefix, report once and stop.
        if (worker.queue.size >= capacity) { finish(overflow = true); return }
        worker.execute {
            try {
                val driver = replay ?: create().let { runtime ->
                    core = runtime
                    SyncReplay(runtime::sync, ::report).also { replay = it }
                }
                driver.compare(now, state, decision)
                if (++compared % 100 == 0) publish()
            } catch (_: Throwable) {
                report(SyncMismatch(SyncMismatch.Rule.NativeFailure, decision.input()))
                synchronized(this) {
                    accepting = false
                    worker.queue.clear()
                    worker.shutdown()
                }
                release()
            }
        }
    }

    private fun report(mismatch: SyncMismatch) {
        mismatches++
        val _ = runCatching { sink(mismatch) }
    }

    private fun publish() { val _ = runCatching { progress(compared, mismatches) } }

    private fun release() {
        replay = null
        try { core?.close() } catch (_: Throwable) {
            report(SyncMismatch(SyncMismatch.Rule.CloseFailure, SyncMismatch.Input.Worker))
        }
        core = null
        publish()
    }

    private fun finish(overflow: Boolean) {
        accepting = false
        worker.execute {
            if (overflow) report(SyncMismatch(SyncMismatch.Rule.Overflow, SyncMismatch.Input.Worker))
            release()
        }
        worker.shutdown()
    }

    @Synchronized override fun close() { if (accepting) finish(overflow = false) }

    /** Test barrier only, after close. */
    internal fun awaitClosed() { check(worker.awaitTermination(30, TimeUnit.SECONDS)) }
}

private fun ConnectionDecision.input() = when (this) {
    is ConnectionDecision.Dial -> SyncMismatch.Input.Dial
    is ConnectionDecision.Hello -> SyncMismatch.Input.Hello
    is ConnectionDecision.Frame -> SyncMismatch.Input.Frame
    is ConnectionDecision.Synced -> SyncMismatch.Input.Synced
    is ConnectionDecision.Probe -> SyncMismatch.Input.Probe
    is ConnectionDecision.Closing -> SyncMismatch.Input.Closing
    is ConnectionDecision.Failure -> SyncMismatch.Input.Failure
    is ConnectionDecision.Path -> SyncMismatch.Input.Path
    is ConnectionDecision.Visibility -> SyncMismatch.Input.Visibility
    is ConnectionDecision.Wake -> SyncMismatch.Input.Wake
    ConnectionDecision.PhaseDeadline -> SyncMismatch.Input.Deadline
    is ConnectionDecision.Stop -> SyncMismatch.Input.Stop
}

/** Replays observations in host time. Timer tickets come only from Rust; never start a second socket or real timer. */
private class SyncReplay(private val sync: (SyncCommand) -> SyncReply, private val report: (SyncMismatch) -> Unit) {
    private var state = checkNotNull(sync(SyncCommand.Start("")).state)
    private var now = 0uL
    private var socket: Long? = null
    private var generation = 0uL
    private var closeCode: Int? = null
    private var opening: SyncEffect.OpenSocket? = null
    private var input = SyncMismatch.Input.Worker

    private fun checkRule(matches: Boolean, rule: SyncMismatch.Rule) {
        if (!matches) report(SyncMismatch(rule, input))
    }

    private fun step(event: SyncInput, at: ULong = now): List<SyncEffect> {
        val result = sync(SyncCommand.Step(at, event, inspect = true))
        state = checkNotNull(result.state)
        for (action in result.actions) when (action) {
            is SyncEffect.OpenSocket -> opening = action
            is SyncEffect.CloseSocket -> opening = null
            else -> Unit
        }
        return result.actions
    }

    private fun current(id: Long): Boolean {
        val live = socket == id && generation == state.generation
        checkRule(live, SyncMismatch.Rule.StaleSocket)
        return live
    }

    private fun cursor(expected: Pair<String, Long>?) {
        checkRule(state.cursor == expected?.let { SyncCursor(it.first, it.second) }, SyncMismatch.Rule.Cursor)
    }

    private fun dial(event: ConnectionDecision.Dial) {
        if (opening == null) {
            // A new explicit Kotlin dial can precede Rust's retry. Keep the discrepancy before rejoining the trace.
            checkRule(state.socket != SyncSocket.Failed, SyncMismatch.Rule.EarlyDial)
            val replacing = socket != null && generation == state.generation
            val actions = step(SyncInput.Connect(SyncConfig(1u, 1u)))
            checkRule(actions.any { it is SyncEffect.CloseSocket && it.generation == generation } == replacing,
                SyncMismatch.Rule.CloseSocket)
        }
        val open = opening
        checkRule(open != null && state.socket == SyncSocket.Connecting && open.generation == state.generation,
            SyncMismatch.Rule.OpenSocket)
        val expected = event.resume?.let { listOf(listOf("event_stream", it.first), listOf("event_seq", it.second.toString())) }
        checkRule(open?.query?.drop(1) == expected.orEmpty(), SyncMismatch.Rule.Cursor)
        generation = state.generation
        socket = event.socket
        closeCode = null
        opening = null
    }

    private fun code(value: Int?): UShort? {
        if (value == null) return null
        if (value in 0..65535) return value.toUShort()
        report(SyncMismatch(SyncMismatch.Rule.InvalidCode, input))
        return null
    }

    private fun failure(event: ConnectionDecision.Failure) {
        if (socket == null) { report(SyncMismatch(SyncMismatch.Rule.BeforeDial, input)); return }
        val actions = step(SyncInput.SocketFailed(generation, code(closeCode), code(event.status),
            closed_quiet = false, jitter = event.sample ?: 0.0))
        val retry = actions.filterIsInstance<SyncEffect.Schedule>().firstOrNull { it.timer.kind == SyncTimerKind.Reconnect }
        val delay = retry?.let { (it.timer.at - now).toLong() }
        checkRule(event.delayMillis == delay, when {
            event.delayMillis == null -> SyncMismatch.Rule.RetryStopped
            event.retryAfter -> SyncMismatch.Rule.RetryAfter
            else -> SyncMismatch.Rule.RetryDelay
        })
        val grace = state.timers.firstOrNull { it.kind == SyncTimerKind.Grace }
        checkRule(event.graceMillis == grace?.let { (it.at - checkNotNull(state.drop).since).toLong() }, SyncMismatch.Rule.Grace)
        checkRule(state.socket == SyncSocket.Failed, SyncMismatch.Rule.CloseSocket)
        socket = null
        closeCode = null
    }

    fun compare(timestamp: Long, published: ConnectionState, event: ConnectionDecision) {
        input = event.input()
        val time = timestamp.coerceAtLeast(0).toULong()
        checkRule(time >= now, SyncMismatch.Rule.ClockOrder)
        now = maxOf(time, now)
        while (true) {
            val due = state.timers.minByOrNull { it.at }?.takeIf { it.at <= now } ?: break
            step(SyncInput.Tick(due), due.at)
        }
        when (event) {
            is ConnectionDecision.Dial -> dial(event)
            is ConnectionDecision.Hello -> if (current(event.socket)) {
                val first = state.socket != SyncSocket.Connected
                val actions = step(SyncInput.Frame(generation,
                    SyncFrameMeta(SyncFrameKind.Hello, event.stream, event.sequence, event.requestedResume)))
                checkRule(state.resumed == event.resumed, SyncMismatch.Rule.Resume)
                checkRule(actions.any { it is SyncEffect.SendWs && it.generation == generation } == event.sendsHello,
                    SyncMismatch.Rule.ClientHello)
                val connected = actions.filterIsInstance<SyncEffect.DidConnect>().singleOrNull()
                checkRule(if (first) connected?.refetch == !event.resumed else connected == null, SyncMismatch.Rule.Refetch)
                cursor(event.cursor)
            }
            is ConnectionDecision.Frame -> if (current(event.socket)) {
                val kind = when (event.kind) {
                    ConnectionDecision.Kind.Private -> SyncFrameKind.PrivateExtension
                    ConnectionDecision.Kind.Restart -> SyncFrameKind.Restarting
                    ConnectionDecision.Kind.Broadcast -> SyncFrameKind.Broadcast
                }
                step(SyncInput.Frame(generation, SyncFrameMeta(kind, null, event.sequence, false)))
                cursor(event.cursor)
            }
            is ConnectionDecision.Synced -> if (current(event.socket)) {
                checkRule(state.socket == SyncSocket.Connected, SyncMismatch.Rule.OpenSocket)
                cursor(event.resume)
            }
            is ConnectionDecision.Probe -> if (current(event.socket)) {
                step(SyncInput.SocketHealth(generation, !event.timely))
                checkRule(state.stalled == event.weak, SyncMismatch.Rule.Stalled)
            }
            is ConnectionDecision.Closing -> if (current(event.socket)) closeCode = event.code
            is ConnectionDecision.Failure -> failure(event)
            is ConnectionDecision.Path -> step(SyncInput.NetworkPath(event.available))
            is ConnectionDecision.Visibility -> {
                val actions = step(if (event.foreground) SyncInput.Foreground else SyncInput.Background)
                checkRule(!event.hasSocket || actions.none { it is SyncEffect.CloseSocket || it is SyncEffect.OpenSocket },
                    SyncMismatch.Rule.RetainedSocket)
            }
            is ConnectionDecision.Wake -> {
                val actions = step(SyncInput.WakePush)
                checkRule(actions.any { it is SyncEffect.OpenSocket } == !event.hasSocket &&
                    actions.none { it is SyncEffect.Schedule && it.timer.kind == SyncTimerKind.Suspend }, SyncMismatch.Rule.WakePolicy)
            }
            ConnectionDecision.PhaseDeadline -> Unit
            is ConnectionDecision.Stop -> {
                val actions = step(SyncInput.Background)
                checkRule(actions.any { it is SyncEffect.CloseSocket } == event.hasSocket, SyncMismatch.Rule.CloseSocket)
                return
            }
        }
        val equivalent = when (published) {
            ConnectionState.Online -> state.shown == SyncPhase.Online
            ConnectionState.Connecting -> state.shown == SyncPhase.Connecting
            ConnectionState.WaitingForNetwork -> state.shown == SyncPhase.Waiting
            ConnectionState.Revoked -> state.shown == SyncPhase.Rejected
            else -> false // Updating, trust, permissions and compatibility have no direct Rust phase.
        }
        checkRule(equivalent, SyncMismatch.Rule.Phase)
    }
}
