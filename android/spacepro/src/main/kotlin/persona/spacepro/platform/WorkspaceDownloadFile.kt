package persona.spacepro.platform

import java.io.Closeable
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.MessageDigest

internal interface WorkspaceOutput {
    val stream: OutputStream
    fun commit()
    fun discard()
}

internal class WorkspaceOriginalRestored : IOException()
internal class WorkspaceOriginalRetained : IOException()

/** A newly created document streams straight to its provider. Only an original being replaced needs private storage. */
internal class WorkspaceDownloadFile private constructor(private val original: File, private val open: () -> WorkspaceOutput) : Closeable {
    private var output: WorkspaceOutput? = null
    private var opened = false
    private var committed = false
    var size = 0L
        private set

    private fun writer(): WorkspaceOutput {
        output?.let { return it }
        opened = true // A provider may truncate as part of opening the descriptor.
        return open().also { output = it }
    }

    fun append(chunk: ByteArray) {
        require(chunk.size in 1..32768)
        writer().stream.write(chunk)
        size += chunk.size
    }

    fun complete(expected: Long) {
        if (size != expected) throw IOException("Incomplete document")
        writer().commit()
        committed = true
    }

    override fun close() = close(accept = false)

    fun close(accept: Boolean) {
        if (opened && !(committed && accept)) {
            try { output?.discard() } catch (_: IOException) { /* Restore even if the provider disconnected. */ }
            restore(original, open)
        }
        Files.deleteIfExists(original.toPath())
    }

    companion object {
        private val inspected = mutableSetOf<String>()

        fun prepare(
            directory: File, uri: String, previousSize: Long?, read: () -> InputStream, open: () -> WorkspaceOutput,
            cancelled: () -> Boolean,
        ): WorkspaceDownloadFile {
            if (!directory.isDirectory && !directory.mkdirs() && !directory.isDirectory) throw IOException("Cannot protect the original")
            synchronized(inspected) {
                if (inspected.add(directory.absolutePath)) {
                    // A process may die halfway through snapshotting. Such a file never authorized a write to its provider.
                    directory.listFiles()?.filter { it.name.matches(Regex("[a-f0-9]{64}\\.partial")) }?.forEach { Files.deleteIfExists(it.toPath()) }
                }
            }
            val key = MessageDigest.getInstance("SHA-256").digest(uri.toByteArray()).joinToString("") { "%02x".format(it) }
            val original = File(directory, "$key.original")
            if (original.exists()) {
                if (cancelled()) throw IOException("Document closed")
                restore(original, open)
                Files.deleteIfExists(original.toPath())
                throw WorkspaceOriginalRestored()
            }
            val staging = File(directory, "$key.partial")
            try {
                FileOutputStream(staging).use { snapshot ->
                    if (previousSize != 0L) read().use { source ->
                        val buffer = ByteArray(64 * 1024)
                        var bytes = 0L
                        while (true) {
                            if (cancelled()) throw IOException("Document closed")
                            val count = source.read(buffer)
                            if (count < 0) break
                            snapshot.write(buffer, 0, count)
                            bytes += count
                        }
                        if (previousSize != null && bytes != previousSize) throw IOException("Original changed")
                    }
                    snapshot.fd.sync()
                }
                if (cancelled()) throw IOException("Document closed")
                Files.move(staging.toPath(), original.toPath(), StandardCopyOption.ATOMIC_MOVE)
            } finally { Files.deleteIfExists(staging.toPath()) }
            return WorkspaceDownloadFile(original, open)
        }

        private fun restore(original: File, open: () -> WorkspaceOutput) {
            // A removable drive may be offline. Retain the protected snapshot until this URI is chosen again.
            try {
                val target = open()
                try {
                    original.inputStream().use { it.copyTo(target.stream, 64 * 1024) }
                    target.commit()
                } catch (failure: Exception) {
                    try { target.discard() } catch (_: IOException) { /* Keep the original regardless. */ }
                    throw failure
                }
            } catch (_: Exception) { throw WorkspaceOriginalRetained() }
        }

        fun displayName(raw: String): String {
            val leaf = raw.replace('\\', '/').substringAfterLast('/').filterNot { it.isISOControl() }.trim().trimStart('.').trim()
            if (leaf.isEmpty()) return "download"
            if (leaf.toByteArray().size <= 200) return leaf
            val suffix = leaf.substringAfterLast('.', "").takeIf { it.isNotEmpty() && it.toByteArray().size <= 24 }?.let { ".$it" }.orEmpty()
            val stem = leaf.removeSuffix(suffix)
            val room = 200 - suffix.toByteArray().size
            val head = StringBuilder()
            var used = 0
            for (point in stem.codePoints().toArray()) {
                val bytes = String(Character.toChars(point)).toByteArray().size
                if (used + bytes > room) break
                head.appendCodePoint(point)
                used += bytes
            }
            return head.toString() + suffix
        }
    }
}
