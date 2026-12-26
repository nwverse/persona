package persona.linkprobe

import java.io.File

/** What happened, as the log's stable words. */
enum class Mark { START, CONNECTED, LOST, BACKGROUND, FOREGROUND, SCREEN_OFF, SCREEN_ON, DOZE_ON, DOZE_OFF, FROZEN, KILLED, REVOKED, STOP }

/** One line of the log. [at] is wall-clock milliseconds, [note] free of names, addresses and credentials. */
data class Entry(val at: Long, val mark: Mark, val note: String = "")

/** The last session's events, one per line in a private file, so they outlive the process being killed. */
class ProbeLog(private val file: File) {
    @Synchronized fun add(entry: Entry) {
        if (entry.mark == Mark.START) file.writeText("")
        file.appendText("${entry.at}\t${entry.mark}\t${entry.note.replace(Regex("\\s+"), " ")}\n")
    }

    @Synchronized fun read(): List<Entry> = if (!file.exists()) emptyList() else file.readLines().mapNotNull { line ->
        val parts = line.split('\t')
        val mark = Mark.entries.firstOrNull { it.name == parts.getOrNull(1) }
        val at = parts[0].toLongOrNull()
        if (mark == null || at == null) null else Entry(at, mark, parts.getOrElse(2) { "" })
    }
}

/** What the log adds up to, in milliseconds. */
data class Summary(
    val total: Long,
    val connected: Long,
    /** Time the process did not run at all: whether the link held then is unknown, so it is not counted as connected. */
    val frozen: Long,
    val drops: Int,
    val longestGap: Long,
    /** From the first time the app left the screen to the first drop after it; null when it never dropped. */
    val backgroundToDrop: Long?,
    val kills: Int,
) {
    companion object {
        fun of(entries: List<Entry>, now: Long): Summary? {
            val start = entries.firstOrNull { it.mark == Mark.START } ?: return null
            val end = entries.lastOrNull()?.takeIf { it.mark == Mark.STOP || it.mark == Mark.REVOKED }?.at ?: now
            var connected = 0L; var frozen = 0L; var longest = 0L; var drops = 0; var kills = 0
            var up: Long? = null; var down: Long? = start.at
            var background: Long? = null; var toDrop: Long? = null
            fun drop(at: Long) {
                val from = up ?: return
                connected += maxOf(0, at - from)
                up = null; down = at
            }
            fun lost(at: Long) {
                if (up == null) return
                drop(at)
                drops++
                background?.let { if (toDrop == null) toDrop = maxOf(0, at - it) }
            }
            for (e in entries) when (e.mark) {
                Mark.CONNECTED -> if (up == null) {
                    down?.let { longest = maxOf(longest, e.at - it) }
                    up = e.at; down = null
                }
                Mark.LOST -> lost(e.at)
                Mark.KILLED -> { kills++; lost(e.at) }
                Mark.FROZEN -> {
                    val span = e.note.toLongOrNull() ?: 0
                    frozen += span
                    up?.let { connected -= minOf(span, e.at - it) }
                }
                Mark.BACKGROUND -> if (background == null) background = e.at
                Mark.STOP, Mark.REVOKED -> drop(e.at)
                else -> Unit
            }
            up?.let { connected += end - it }
            down?.let { longest = maxOf(longest, end - it) }
            return Summary(end - start.at, maxOf(0, connected), frozen, drops, longest, toDrop, kills)
        }
    }
}
