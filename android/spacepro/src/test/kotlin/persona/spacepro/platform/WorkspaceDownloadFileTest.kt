package persona.spacepro.platform

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.io.OutputStream
import java.nio.file.Files
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class WorkspaceDownloadFileTest {
    @get:Rule val temporary = TemporaryFolder()

    private class Provider(var bytes: ByteArray, val directory: File) {
        var connected = true
        var unreadable = false
        var failCommit = false
        fun prepare(size: Long? = bytes.size.toLong()): WorkspaceDownloadFile = WorkspaceDownloadFile.prepare(directory, "content://test/doc", size, read = {
            if (unreadable) throw IOException("No read grant")
            bytes.inputStream()
        }, open = {
            if (!connected) throw IOException("USB removed")
            bytes = ByteArray(0)
            val sink = ByteArrayOutputStream()
            object : WorkspaceOutput {
                override val stream = object : OutputStream() {
                    override fun write(value: Int) { sink.write(value); bytes = sink.toByteArray() }
                    override fun write(data: ByteArray, offset: Int, length: Int) {
                        sink.write(data, offset, length); bytes = sink.toByteArray()
                    }
                }
                override fun commit() { if (failCommit) { failCommit = false; throw IOException("Write failed") } }
                override fun discard() = Unit
            }
        }, cancelled = { false })
    }

    @Test
    fun newDocumentsStreamToTheProviderWithOnlyAnEmptyRecoveryMarker() {
        val p = Provider(byteArrayOf(), temporary.newFolder())
        val job = p.prepare()
        val payload = ByteArray(103123) { (it % 251).toByte() }
        var offset = 0
        while (offset < payload.size) {
            val end = minOf(offset + 32768, payload.size)
            job.append(payload.copyOfRange(offset, end)); offset = end
        }
        assertArrayEquals(payload, p.bytes)
        assertTrue(p.directory.listFiles()!!.all { it.length() == 0L })
        assertThrows(IllegalArgumentException::class.java) { job.append(ByteArray(32769)) }
        job.complete(payload.size.toLong()); job.close(accept = true)
        assertArrayEquals(payload, p.bytes); assertTrue(p.directory.listFiles()!!.isEmpty())
    }

    @Test
    fun cancelledWritesAndFailedCommitsRestoreOriginalOrEmptyContent() {
        for (old in listOf("原文件".toByteArray(), ByteArray(0))) {
            val p = Provider(old, temporary.newFolder())
            val a = p.prepare(); a.append(byteArrayOf(42)); a.close(); assertArrayEquals(old, p.bytes)
            val b = p.prepare(); b.append(byteArrayOf(42)); p.failCommit = true
            assertThrows(IOException::class.java) { b.complete(1) }; b.close(); assertArrayEquals(old, p.bytes)
            val c = p.prepare(); c.append(byteArrayOf(42)); c.complete(1); c.close(accept = false)
            assertArrayEquals(old, p.bytes); assertTrue(p.directory.listFiles()!!.isEmpty())
        }
    }

    @Test
    fun interruptedRemovableDriveKeepsOriginalUntilSameDocumentIsChosenAgain() {
        val old = "原始文件".toByteArray(); val p = Provider(old, temporary.newFolder())
        val pending = p.prepare(); pending.append(byteArrayOf(42)); p.connected = false
        assertThrows(WorkspaceOriginalRetained::class.java) { pending.close() }
        assertArrayEquals(old, p.directory.listFiles()!!.single().readBytes())
        p.connected = true
        assertThrows(WorkspaceOriginalRestored::class.java) { p.prepare() }
        assertArrayEquals(old, p.bytes); assertTrue(p.directory.listFiles()!!.isEmpty())
    }

    @Test
    fun unknownLengthWithoutReadPermissionDoesNotOpenOrTruncateOriginal() {
        val old = "原始文件".toByteArray(); val p = Provider(old, temporary.newFolder()); p.unreadable = true
        assertThrows(IOException::class.java) { p.prepare(size = null) }
        assertArrayEquals(old, p.bytes); assertTrue(p.directory.listFiles()!!.isEmpty())
    }

    @Test
    fun aFreshRunRemovesPartialPreparationsButLeavesUnrelatedOriginalsAlone() {
        val p = Provider(byteArrayOf(), temporary.newFolder())
        val unfinished = File(p.directory, "a".repeat(64) + ".partial").apply { writeText("unfinished") }
        val original = File(p.directory, "b".repeat(64) + ".original").apply { writeText("keep") }
        p.prepare().close(); assertFalse(unfinished.exists()); assertEquals("keep", original.readText())
    }

    @Test
    fun defaultNamesRetainUnicodeAndExtensionsWithoutDirectoriesOrControlCharacters() {
        assertEquals("春分图片.webp", WorkspaceDownloadFile.displayName("..\\prefix/春分图片.webp"))
        assertEquals("说明.txt", WorkspaceDownloadFile.displayName("\n说明.txt"))
        assertEquals("download", WorkspaceDownloadFile.displayName(".."))
        val long = WorkspaceDownloadFile.displayName("🌸".repeat(100) + ".png")
        assertTrue(long.endsWith(".png")); assertTrue(long.toByteArray().size <= 200)
    }
}
